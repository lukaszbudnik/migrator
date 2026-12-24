package db

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/graph-gophers/graphql-go"
	"github.com/lukaszbudnik/migrator/v2027/common"
	"github.com/lukaszbudnik/migrator/v2027/config"
	"github.com/lukaszbudnik/migrator/v2027/types"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// Lock acquisition order: initMu -> initDDLMu -> connMu -> lockMu.
type mongoDBConnector struct {
	config            *config.Config
	initMu            sync.Mutex
	initDDLMu         sync.Mutex
	connMu            sync.RWMutex
	client            *mongo.Client
	db                *mongo.Database
	initialised       bool
	seqMu             sync.Mutex
	lockMu            sync.Mutex
	lockOwner         string
	lockTTL           time.Duration
	lockRetryInterval time.Duration
	lockStop          context.CancelFunc
	lockRenewEnd      chan struct{}
}

func newMongoDBConnector(_ context.Context, config *config.Config) Connector {
	return &mongoDBConnector{
		config:      config,
		initialised: false,
	}
}

func (mc *mongoDBConnector) isInitialised() bool {
	mc.connMu.RLock()
	defer mc.connMu.RUnlock()
	return mc.initialised
}

func (mc *mongoDBConnector) markInitialised() {
	mc.connMu.Lock()
	mc.initialised = true
	mc.connMu.Unlock()
}

func (mc *mongoDBConnector) getClientAndDB(ctx context.Context) (*mongo.Client, *mongo.Database, error) {
	mc.connMu.RLock()
	client := mc.client
	mdb := mc.db
	mc.connMu.RUnlock()
	if client != nil && mdb != nil {
		return client, mdb, nil
	}

	mc.connMu.Lock()
	defer mc.connMu.Unlock()
	if mc.client != nil && mc.db != nil {
		return mc.client, mc.db, nil
	}

	clientOptions := options.Client().ApplyURI(mc.config.DataSource)
	opened, err := mongo.Connect(ctx, clientOptions)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to connect to MongoDB: %w", err)
	}

	if err := opened.Ping(ctx, nil); err != nil {
		discCtx, cancel := context.WithTimeout(context.Background(), defaultLockReleaseTimeout)
		_ = opened.Disconnect(discCtx)
		cancel()
		return nil, nil, fmt.Errorf("failed to ping MongoDB: %w", err)
	}

	mc.client = opened
	mc.db = opened.Database(migratorSchema)
	return mc.client, mc.db, nil
}

func (mc *mongoDBConnector) hasLock() bool {
	mc.lockMu.Lock()
	defer mc.lockMu.Unlock()
	return mc.lockOwner != ""
}

func (mc *mongoDBConnector) isMetadataReady(ctx context.Context, mdb *mongo.Database) (bool, error) {
	names, err := mdb.ListCollectionNames(ctx, bson.M{})
	if err != nil {
		return false, err
	}
	existing := make(map[string]bool, len(names))
	for _, n := range names {
		existing[n] = true
	}
	return existing[migratorTenantsTable] && existing[migratorVersionsTable] && existing[migratorMigrationsTable] && existing[migratorLocksTable], nil
}

func (mc *mongoDBConnector) init(ctx context.Context) (*mongo.Client, *mongo.Database, error) {
	ctx = normalizeCtx(ctx)
	if mc.isInitialised() {
		return mc.getClientAndDB(ctx)
	}

	mc.initMu.Lock()
	defer mc.initMu.Unlock()

	if mc.isInitialised() {
		return mc.getClientAndDB(ctx)
	}

	client, mdb, err := mc.getClientAndDB(ctx)
	if err != nil {
		return nil, nil, err
	}

	// Fast path: if all metadata collections already exist, avoid taking the lock on read-only requests
	ready, err := mc.isMetadataReady(ctx, mdb)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to check MongoDB metadata collections: %w", err)
	}
	if ready {
		mc.markInitialised()
		return client, mdb, nil
	}

	// Slow path (first startup): serialize collection & index creation under the DB lock
	mc.initDDLMu.Lock()
	if mc.hasLock() {
		err := mc.createCollections(ctx, mdb)
		mc.initDDLMu.Unlock()
		if err != nil {
			return nil, nil, err
		}
		mc.markInitialised()
		return client, mdb, nil
	}
	mc.initDDLMu.Unlock()

	if err := mc.acquireLockCore(ctx); err != nil {
		return nil, nil, fmt.Errorf("could not acquire lock for initialisation: %w", err)
	}
	defer func() {
		if err := mc.releaseLockCore(context.WithoutCancel(ctx)); err != nil {
			common.LogError(ctx, "Failed to release lock after initialisation: %v", err)
		}
	}()

	ready, err = mc.isMetadataReady(ctx, mdb)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to check MongoDB metadata collections: %w", err)
	}
	if ready {
		mc.markInitialised()
		return client, mdb, nil
	}

	// Create collections and indexes
	if err := mc.createCollections(ctx, mdb); err != nil {
		return nil, nil, err
	}

	mc.markInitialised()
	return client, mdb, nil
}

func (mc *mongoDBConnector) ensureLockIndex(ctx context.Context, mdb *mongo.Database) error {
	locksCol := mdb.Collection(migratorLocksTable)
	_, err := locksCol.Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys:    bson.D{{Key: "expires_at", Value: 1}},
		Options: options.Index().SetExpireAfterSeconds(0),
	})
	if err != nil {
		return fmt.Errorf("failed to create locks index: %w", err)
	}
	return nil
}

func (mc *mongoDBConnector) createCollections(ctx context.Context, mdb *mongo.Database) error {
	// Create tenants collection
	tenantsCol := mdb.Collection(migratorTenantsTable)
	_, err := tenantsCol.Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys:    bson.D{{Key: "name", Value: 1}},
		Options: options.Index().SetUnique(true),
	})
	if err != nil {
		return fmt.Errorf("failed to create tenants index: %w", err)
	}

	// Create versions collection
	versionsCol := mdb.Collection(migratorVersionsTable)
	_, err = versionsCol.Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys: bson.D{{Key: "created", Value: -1}},
	})
	if err != nil {
		return fmt.Errorf("failed to create versions index: %w", err)
	}

	// Create migrations collection
	migrationsCol := mdb.Collection(migratorMigrationsTable)
	_, err = migrationsCol.Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys: bson.D{{Key: "version_id", Value: 1}},
	})
	if err != nil {
		return fmt.Errorf("failed to create migrations index: %w", err)
	}

	if err := mc.ensureLockIndex(ctx, mdb); err != nil {
		return err
	}

	return nil
}

func (mc *mongoDBConnector) GetTenants(ctx context.Context) ([]types.Tenant, error) {
	ctx = normalizeCtx(ctx)
	_, mdb, err := mc.init(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize MongoDB: %w", err)
	}

	// Support custom tenant collection via config
	collectionName := mc.getTenantCollectionName(ctx)
	col := mdb.Collection(collectionName)

	// Support custom field name via config
	fieldName := mc.getTenantFieldName()

	cursor, err := col.Find(ctx, bson.M{})
	if err != nil {
		return nil, fmt.Errorf("failed to get tenants: %w", err)
	}
	defer func() { _ = cursor.Close(context.WithoutCancel(ctx)) }()

	tenants := []types.Tenant{}
	for cursor.Next(ctx) {
		var doc bson.M
		if err := cursor.Decode(&doc); err != nil {
			return nil, fmt.Errorf("failed to decode tenant document: %w", err)
		}
		if name, ok := doc[fieldName].(string); ok {
			tenants = append(tenants, types.Tenant{Name: name})
		}
	}
	if err := cursor.Err(); err != nil {
		return nil, fmt.Errorf("failed to iterate tenants cursor: %w", err)
	}

	return tenants, nil
}

func (mc *mongoDBConnector) GetVersions(ctx context.Context) ([]types.Version, error) {
	ctx = normalizeCtx(ctx)
	_, mdb, err := mc.init(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize MongoDB: %w", err)
	}

	versionsCol := mdb.Collection(migratorVersionsTable)
	migrationsCol := mdb.Collection(migratorMigrationsTable)

	cursor, err := versionsCol.Find(ctx, bson.M{}, options.Find().SetSort(bson.D{{Key: "_id", Value: -1}}))
	if err != nil {
		return nil, fmt.Errorf("failed to get versions: %w", err)
	}
	defer func() { _ = cursor.Close(context.WithoutCancel(ctx)) }()

	versions := []types.Version{}
	for cursor.Next(ctx) {
		var doc bson.M
		if err := cursor.Decode(&doc); err != nil {
			return nil, fmt.Errorf("failed to decode version document: %w", err)
		}

		versionID := bsonInt32(doc, "_id")
		version := types.Version{
			ID:           versionID,
			Name:         bsonString(doc, "name"),
			Status:       types.NormalizeVersionStatus(bsonString(doc, "status")),
			Created:      graphql.Time{Time: mc.convertToTime(doc["created"])},
			DBMigrations: []types.DBMigration{},
		}

		// Get migrations for this version
		migCursor, err := migrationsCol.Find(ctx, bson.M{"version_id": versionID}, options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}))
		if err != nil {
			return nil, fmt.Errorf("failed to get migrations for version %d: %w", versionID, err)
		}
		for migCursor.Next(ctx) {
			var migDoc bson.M
			if err := migCursor.Decode(&migDoc); err != nil {
				_ = migCursor.Close(context.WithoutCancel(ctx))
				return nil, fmt.Errorf("failed to decode migration document for version %d: %w", versionID, err)
			}
			version.DBMigrations = append(version.DBMigrations, mc.docToDBMigration(migDoc))
		}
		migErr := migCursor.Err()
		_ = migCursor.Close(context.WithoutCancel(ctx))
		if migErr != nil {
			return nil, fmt.Errorf("failed to iterate migrations cursor for version %d: %w", versionID, migErr)
		}

		versions = append(versions, version)
	}
	if err := cursor.Err(); err != nil {
		return nil, fmt.Errorf("failed to iterate versions cursor: %w", err)
	}

	return versions, nil
}

func (mc *mongoDBConnector) GetVersionsByFile(ctx context.Context, file string) ([]types.Version, error) {
	ctx = normalizeCtx(ctx)
	_, mdb, err := mc.init(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize MongoDB: %w", err)
	}

	migrationsCol := mdb.Collection(migratorMigrationsTable)
	cursor, err := migrationsCol.Find(ctx, bson.M{"filename": file})
	if err != nil {
		return nil, fmt.Errorf("failed to query versions by file %q: %w", file, err)
	}
	defer func() { _ = cursor.Close(context.WithoutCancel(ctx)) }()

	versionIDs := make(map[int32]bool)
	for cursor.Next(ctx) {
		var doc bson.M
		if err := cursor.Decode(&doc); err != nil {
			return nil, fmt.Errorf("failed to decode migration document: %w", err)
		}
		versionIDs[bsonInt32(doc, "version_id")] = true
	}
	if err := cursor.Err(); err != nil {
		return nil, fmt.Errorf("failed to iterate migrations cursor: %w", err)
	}

	versions := []types.Version{}
	for versionID := range versionIDs {
		version, err := mc.GetVersionByID(ctx, versionID)
		if err != nil {
			if errors.Is(err, types.ErrNotFound) {
				continue
			}
			return nil, err
		}
		versions = append(versions, *version)
	}

	sort.Slice(versions, func(i, j int) bool {
		return versions[i].ID > versions[j].ID
	})

	return versions, nil
}

func (mc *mongoDBConnector) GetVersionByID(ctx context.Context, ID int32) (*types.Version, error) {
	ctx = normalizeCtx(ctx)
	_, mdb, err := mc.init(ctx)
	if err != nil {
		return nil, err
	}

	versionsCol := mdb.Collection(migratorVersionsTable)
	var doc bson.M
	err = versionsCol.FindOne(ctx, bson.M{"_id": ID}).Decode(&doc)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, fmt.Errorf("%w: version ID %v", types.ErrNotFound, ID)
		}
		return nil, err
	}

	version := &types.Version{
		ID:           bsonInt32(doc, "_id"),
		Name:         bsonString(doc, "name"),
		Status:       types.NormalizeVersionStatus(bsonString(doc, "status")),
		Created:      graphql.Time{Time: mc.convertToTime(doc["created"])},
		DBMigrations: []types.DBMigration{},
	}

	migrationsCol := mdb.Collection(migratorMigrationsTable)
	cursor, err := migrationsCol.Find(ctx, bson.M{"version_id": ID}, options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}))
	if err != nil {
		return nil, fmt.Errorf("failed to get migrations for version %d: %w", ID, err)
	}
	defer func() { _ = cursor.Close(context.WithoutCancel(ctx)) }()
	for cursor.Next(ctx) {
		var migDoc bson.M
		if err := cursor.Decode(&migDoc); err != nil {
			return nil, fmt.Errorf("failed to decode migration document for version %d: %w", ID, err)
		}
		version.DBMigrations = append(version.DBMigrations, mc.docToDBMigration(migDoc))
	}
	if err := cursor.Err(); err != nil {
		return nil, fmt.Errorf("failed to iterate migrations cursor for version %d: %w", ID, err)
	}

	return version, nil
}

func (mc *mongoDBConnector) GetDBMigrationByID(ctx context.Context, ID int32) (*types.DBMigration, error) {
	ctx = normalizeCtx(ctx)
	_, mdb, err := mc.init(ctx)
	if err != nil {
		return nil, err
	}

	col := mdb.Collection(migratorMigrationsTable)
	var doc bson.M
	err = col.FindOne(ctx, bson.M{"_id": ID}).Decode(&doc)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, fmt.Errorf("%w: DB migration ID %v", types.ErrNotFound, ID)
		}
		return nil, err
	}

	migration := mc.docToDBMigration(doc)
	return &migration, nil
}

func (mc *mongoDBConnector) GetAppliedMigrations(ctx context.Context) ([]types.DBMigration, error) {
	ctx = normalizeCtx(ctx)
	_, mdb, err := mc.init(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize MongoDB: %w", err)
	}

	col := mdb.Collection(migratorMigrationsTable)
	// Exclude failed rows while remaining backward-compatible with legacy documents that have no status field
	filter := bson.M{"status": bson.M{"$ne": string(types.MigrationStatusFailed)}}
	cursor, err := col.Find(ctx, filter, options.Find().SetSort(bson.D{{Key: "name", Value: 1}, {Key: "source_dir", Value: 1}, {Key: "_id", Value: 1}}))
	if err != nil {
		return nil, fmt.Errorf("failed to get applied migrations: %w", err)
	}
	defer func() { _ = cursor.Close(context.WithoutCancel(ctx)) }()

	migrations := []types.DBMigration{}
	for cursor.Next(ctx) {
		var doc bson.M
		if err := cursor.Decode(&doc); err != nil {
			return nil, fmt.Errorf("failed to decode migration document: %w", err)
		}
		migrations = append(migrations, mc.docToDBMigration(doc))
	}
	if err := cursor.Err(); err != nil {
		return nil, fmt.Errorf("failed to iterate applied migrations cursor: %w", err)
	}

	return migrations, nil
}

func (mc *mongoDBConnector) CreateVersion(ctx context.Context, versionName string, action types.Action, migrations []types.Migration, dryRun bool) (*types.Summary, *types.Version, error) {
	ctx = normalizeCtx(ctx)
	if len(migrations) == 0 {
		return &types.Summary{
			Status:    types.VersionStatusCompleted,
			StartedAt: graphql.Time{Time: time.Now()},
			Duration:  0,
		}, nil, nil
	}

	if _, _, err := mc.init(ctx); err != nil {
		return nil, nil, fmt.Errorf("failed to initialize MongoDB: %w", err)
	}

	tenants, err := mc.GetTenants(ctx)
	if err != nil {
		return nil, nil, err
	}
	plan := buildPlanForTenants(migrations, tenants)
	return mc.CreateVersionWithPlan(ctx, versionName, action, plan, int32(len(tenants)), dryRun)
}

func (mc *mongoDBConnector) updateVersionStatus(ctx context.Context, mdb *mongo.Database, versionID int32, status types.VersionStatus) {
	auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultLockReleaseTimeout)
	defer cancel()
	versionsCol := mdb.Collection(migratorVersionsTable)
	if _, err := versionsCol.UpdateOne(auditCtx, bson.M{"_id": versionID}, bson.M{"$set": bson.M{"status": string(status)}}); err != nil {
		common.LogError(ctx, "Failed to update MongoDB version %d status to %s: %v", versionID, status, err)
	}
}

func (mc *mongoDBConnector) executeMongoSchemaTask(ctx context.Context, client *mongo.Client, mdb *mongo.Database, versionID int32, action types.Action, task schemaTask, isTenant bool) schemaRunOutcome {
	outcome := schemaRunOutcome{schema: task.schema, isTenant: isTenant}
	for _, item := range task.items {
		m := item.migration
		if action == types.ActionApply {
			if err := mc.executeMigration(ctx, client, m, task.schema); err != nil {
				mCopy := m
				outcome.failedMig = &mCopy
				outcome.failedErr = err
				auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultLockReleaseTimeout)
				recErr := mc.recordMigration(auditCtx, mdb, versionID, mCopy, task.schema, types.MigrationStatusFailed, err.Error())
				cancel()
				if recErr != nil {
					common.LogError(ctx, "Failed to record failed MongoDB migration %s on %s: %v", mCopy.File, task.schema, recErr)
				}
				return outcome
			}
		}
		if err := mc.recordMigration(ctx, mdb, versionID, m, task.schema, types.MigrationStatusApplied, ""); err != nil {
			mCopy := m
			outcome.failedMig = &mCopy
			outcome.failedErr = fmt.Errorf("failed to record migration metadata: %w", err)
			return outcome
		}
		outcome.applied = append(outcome.applied, item)
	}
	return outcome
}

func (mc *mongoDBConnector) CreateVersionWithPlan(ctx context.Context, versionName string, action types.Action, plan []types.PlannedMigration, totalTenants int32, dryRun bool) (*types.Summary, *types.Version, error) {
	ctx = normalizeCtx(ctx)
	if !hasPlannedWork(plan) {
		return &types.Summary{
			Status:    types.VersionStatusCompleted,
			StartedAt: graphql.Time{Time: time.Now()},
			Duration:  0,
			Tenants:   totalTenants,
		}, nil, nil
	}

	client, mdb, err := mc.init(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to initialize MongoDB: %w", err)
	}

	if dryRun {
		summary, version := buildDryRunResults(versionName, totalTenants, plan)
		return summary, version, nil
	}

	if mc.config.GetTransactionMode() != config.TransactionModeMigration {
		common.LogWarn(ctx, "MongoDB DDL operations are non-transactional; recording each migration individually (requested transactionMode=%s)", mc.config.GetTransactionMode())
	}

	startTime := time.Now()

	// Create version in_progress
	versionsCol := mdb.Collection(migratorVersionsTable)
	versionID, err := mc.getNextSequence(ctx, mdb, "version_id")
	if err != nil {
		return nil, nil, fmt.Errorf("failed to allocate version ID: %w", err)
	}
	versionDoc := bson.M{
		"_id":     versionID,
		"name":    versionName,
		"status":  string(types.VersionStatusInProgress),
		"created": startTime,
	}
	_, err = versionsCol.InsertOne(ctx, versionDoc)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to create version: %w", err)
	}

	singleTasks, tenantTasks := splitPlanIntoSchemaTasks(plan)
	var allOutcomes []schemaRunOutcome

	// Phase 1: Single-schema migrations run sequentially before tenant fan-out
	singleFailed := false
	for _, task := range singleTasks {
		if err := ctx.Err(); err != nil {
			m := task.items[0].migration
			allOutcomes = append(allOutcomes, schemaRunOutcome{schema: task.schema, isTenant: false, failedMig: &m, failedErr: err})
			singleFailed = true
			break
		}
		outcome := mc.executeMongoSchemaTask(ctx, client, mdb, versionID, action, task, false)
		allOutcomes = append(allOutcomes, outcome)
		if outcome.failedMig != nil {
			singleFailed = true
			break
		}
	}

	// Phase 2: Tenant migrations run sequentially or with bounded concurrency
	if !singleFailed && len(tenantTasks) > 0 {
		stopOnFailure := mc.config.GetOnTenantFailure() == config.OnTenantFailureStop
		concurrency := mc.config.GetTenantConcurrency()
		if concurrency <= 1 || len(tenantTasks) == 1 {
			for _, task := range tenantTasks {
				if err := ctx.Err(); err != nil {
					m := task.items[0].migration
					allOutcomes = append(allOutcomes, schemaRunOutcome{schema: task.schema, isTenant: true, failedMig: &m, failedErr: err})
					break
				}
				outcome := mc.executeMongoSchemaTask(ctx, client, mdb, versionID, action, task, true)
				allOutcomes = append(allOutcomes, outcome)
				if outcome.failedMig != nil && stopOnFailure {
					break
				}
			}
		} else {
			if concurrency > len(tenantTasks) {
				concurrency = len(tenantTasks)
			}
			var stopFlag atomic.Bool
			taskCh := make(chan int, len(tenantTasks))
			for i := range tenantTasks {
				taskCh <- i
			}
			close(taskCh)

			tenantOutcomes := make([]schemaRunOutcome, len(tenantTasks))
			ran := make([]bool, len(tenantTasks))
			var wg sync.WaitGroup
			for w := 0; w < concurrency; w++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for idx := range taskCh {
						if stopOnFailure && stopFlag.Load() {
							return
						}
						if err := ctx.Err(); err != nil {
							m := tenantTasks[idx].items[0].migration
							tenantOutcomes[idx] = schemaRunOutcome{schema: tenantTasks[idx].schema, isTenant: true, failedMig: &m, failedErr: err}
							ran[idx] = true
							stopFlag.Store(true)
							return
						}
						outcome := mc.executeMongoSchemaTask(ctx, client, mdb, versionID, action, tenantTasks[idx], true)
						tenantOutcomes[idx] = outcome
						ran[idx] = true
						if outcome.failedMig != nil && stopOnFailure {
							stopFlag.Store(true)
						}
					}
				}()
			}
			wg.Wait()
			for i := range tenantOutcomes {
				if ran[i] {
					allOutcomes = append(allOutcomes, tenantOutcomes[i])
				}
			}
		}
	}

	summary := &types.Summary{
		VersionID: versionID,
		StartedAt: graphql.Time{Time: startTime},
		Tenants:   totalTenants,
	}
	firstFailure := aggregateOutcomesIntoSummary(summary, allOutcomes)
	summary.Duration = time.Since(startTime).Seconds()

	mc.updateVersionStatus(ctx, mdb, versionID, summary.Status)

	readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultLockReleaseTimeout)
	version, err := mc.GetVersionByID(readCtx, versionID)
	cancel()
	if err != nil {
		version = &types.Version{
			ID:           versionID,
			Name:         versionName,
			Status:       summary.Status,
			Created:      graphql.Time{Time: startTime},
			DBMigrations: []types.DBMigration{},
		}
	}

	if firstFailure != nil && mc.config.GetOnTenantFailure() == config.OnTenantFailureStop {
		return summary, version, fmt.Errorf("MongoDB migration %v on database %s failed with error: %w (version %d status: %s)", firstFailure.migration.File, firstFailure.schema, firstFailure.err, versionID, summary.Status)
	}

	return summary, version, nil
}

func (mc *mongoDBConnector) CreateTenant(ctx context.Context, tenantName string, versionName string, action types.Action, migrations []types.Migration, dryRun bool) (*types.Summary, *types.Version, error) {
	ctx = normalizeCtx(ctx)
	client, mdb, err := mc.init(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to initialize MongoDB: %w", err)
	}

	var tenantMigrations []types.Migration
	for _, m := range migrations {
		if m.MigrationType == types.MigrationTypeTenantMigration || m.MigrationType == types.MigrationTypeTenantScript {
			tenantMigrations = append(tenantMigrations, m)
		}
	}

	if dryRun {
		plan := buildPlanForTenants(tenantMigrations, []types.Tenant{{Name: tenantName}})
		summary, version := buildDryRunResults(versionName, 1, plan)
		return summary, version, nil
	}

	startTime := time.Now()

	// Create tenant
	collectionName := mc.getTenantCollectionName(ctx)
	fieldName := mc.getTenantFieldName()
	tenantsCol := mdb.Collection(collectionName)
	tenantDoc := bson.M{fieldName: tenantName, "created": startTime}
	_, err = tenantsCol.InsertOne(ctx, tenantDoc)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to create tenant: %w", err)
	}

	// Create version in_progress
	versionsCol := mdb.Collection(migratorVersionsTable)
	versionID, err := mc.getNextSequence(ctx, mdb, "version_id")
	if err != nil {
		return nil, nil, fmt.Errorf("failed to allocate version ID: %w", err)
	}
	versionDoc := bson.M{
		"_id":     versionID,
		"name":    versionName,
		"status":  string(types.VersionStatusInProgress),
		"created": startTime,
	}
	_, err = versionsCol.InsertOne(ctx, versionDoc)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to create version: %w", err)
	}

	items := make([]plannedItem, 0, len(tenantMigrations))
	for i, m := range tenantMigrations {
		items = append(items, plannedItem{planIdx: i, migration: m})
	}
	outcome := mc.executeMongoSchemaTask(ctx, client, mdb, versionID, action, schemaTask{schema: tenantName, items: items}, true)
	summary := &types.Summary{
		VersionID: versionID,
		StartedAt: graphql.Time{Time: startTime},
		Tenants:   1,
	}
	firstFailure := aggregateOutcomesIntoSummary(summary, []schemaRunOutcome{outcome})
	summary.Duration = time.Since(startTime).Seconds()

	mc.updateVersionStatus(ctx, mdb, versionID, summary.Status)

	readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultLockReleaseTimeout)
	version, err := mc.GetVersionByID(readCtx, versionID)
	cancel()
	if err != nil {
		version = &types.Version{
			ID:           versionID,
			Name:         versionName,
			Status:       summary.Status,
			Created:      graphql.Time{Time: startTime},
			DBMigrations: []types.DBMigration{},
		}
	}

	if firstFailure != nil && mc.config.GetOnTenantFailure() == config.OnTenantFailureStop {
		return summary, version, fmt.Errorf("MongoDB migration %v on database %s failed with error: %w (version %d status: %s)", firstFailure.migration.File, firstFailure.schema, firstFailure.err, versionID, summary.Status)
	}

	return summary, version, nil
}

func (mc *mongoDBConnector) getLockTTL() time.Duration {
	if mc.lockTTL > 0 {
		return mc.lockTTL
	}
	return defaultMongoLockTTL
}

func (mc *mongoDBConnector) getLockRetryInterval() time.Duration {
	if mc.lockRetryInterval > 0 {
		return mc.lockRetryInterval
	}
	return defaultLockRetryInterval
}

func generateLockOwnerID() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

func (mc *mongoDBConnector) tryAcquireLock(ctx context.Context, mdb *mongo.Database, ownerID string, ttl time.Duration) (bool, error) {
	locksCol := mdb.Collection(migratorLocksTable)
	now := time.Now().UTC()
	doc := bson.M{
		"_id":        migratorLockName,
		"owner":      ownerID,
		"created_at": now,
		"expires_at": now.Add(ttl),
	}

	_, err := locksCol.InsertOne(ctx, doc)
	if err == nil {
		return true, nil
	}
	if !mongo.IsDuplicateKeyError(err) {
		return false, fmt.Errorf("failed to acquire MongoDB lock: %w", err)
	}

	// Lock document exists; attempt atomic takeover if its lease has expired
	filter := bson.M{
		"_id":        migratorLockName,
		"expires_at": bson.M{"$lte": now},
	}
	update := bson.M{
		"$set": bson.M{
			"owner":      ownerID,
			"created_at": now,
			"expires_at": now.Add(ttl),
		},
	}
	res, err := locksCol.UpdateOne(ctx, filter, update)
	if err != nil {
		return false, fmt.Errorf("failed to check expired MongoDB lock: %w", err)
	}
	return res.ModifiedCount == 1, nil
}

func (mc *mongoDBConnector) startLockRenewal(logCtx context.Context, locksCol *mongo.Collection, ownerID string, ttl time.Duration) (context.CancelFunc, chan struct{}) {
	renewCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	interval := ttl / 3
	if interval < 10*time.Millisecond {
		interval = 10 * time.Millisecond
	}

	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-renewCtx.Done():
				return
			case <-ticker.C:
				opCtx, opCancel := context.WithTimeout(renewCtx, defaultLockReleaseTimeout)
				_, err := locksCol.UpdateOne(
					opCtx,
					bson.M{"_id": migratorLockName, "owner": ownerID},
					bson.M{"$set": bson.M{"expires_at": time.Now().UTC().Add(ttl)}},
				)
				opCancel()
				if err != nil && renewCtx.Err() == nil {
					common.LogWarn(logCtx, "Failed to renew MongoDB lock: %v", err)
				}
			}
		}
	}()

	return cancel, done
}

func (mc *mongoDBConnector) AcquireLock(ctx context.Context) error {
	ctx = normalizeCtx(ctx)
	// Serialize behind any in-flight init() and check lock state without holding initMu during lock wait.
	mc.initMu.Lock()
	alreadyHeld := mc.hasLock()
	mc.initMu.Unlock()
	if alreadyHeld {
		return fmt.Errorf("%w: lock is already held by this connector", types.ErrLockAlreadyHeld)
	}
	return mc.acquireLockCore(ctx)
}

func (mc *mongoDBConnector) acquireLockCore(ctx context.Context) error {
	mc.lockMu.Lock()
	if mc.lockOwner != "" {
		mc.lockMu.Unlock()
		return fmt.Errorf("%w: lock is already held by this connector", types.ErrLockAlreadyHeld)
	}
	mc.lockMu.Unlock()

	_, mdb, err := mc.getClientAndDB(ctx)
	if err != nil {
		return err
	}
	if err := mc.ensureLockIndex(ctx, mdb); err != nil {
		return err
	}

	ownerID, err := generateLockOwnerID()
	if err != nil {
		return fmt.Errorf("failed to generate lock owner ID: %w", err)
	}

	timeout := mc.config.GetLockTimeout()
	deadline := time.Now().Add(timeout)
	ttl := mc.getLockTTL()
	retryInterval := mc.getLockRetryInterval()
	locksCol := mdb.Collection(migratorLocksTable)

	for {
		acquired, err := mc.tryAcquireLock(ctx, mdb, ownerID, ttl)
		if err != nil {
			return err
		}
		if acquired {
			stop, done := mc.startLockRenewal(context.WithoutCancel(ctx), locksCol, ownerID, ttl)
			mc.lockMu.Lock()
			if mc.lockOwner != "" {
				mc.lockMu.Unlock()
				stop()
				<-done
				releaseCtx, cancel := context.WithTimeout(context.Background(), defaultLockReleaseTimeout)
				_, _ = locksCol.DeleteOne(releaseCtx, bson.M{"_id": migratorLockName, "owner": ownerID})
				cancel()
				return fmt.Errorf("%w: lock is already held by this connector", types.ErrLockAlreadyHeld)
			}
			mc.lockOwner = ownerID
			mc.lockStop = stop
			mc.lockRenewEnd = done
			mc.lockMu.Unlock()
			common.LogDebug(ctx, "MongoDB lock acquired")
			return nil
		}

		remaining := time.Until(deadline)
		if remaining <= 0 {
			return fmt.Errorf("%w: timed out after %v waiting for database lock", types.ErrLockTimeout, timeout)
		}

		wait := retryInterval
		if remaining < wait {
			wait = remaining
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("context canceled while waiting for database lock: %w", ctx.Err())
		case <-timer.C:
		}
	}
}

func (mc *mongoDBConnector) ReleaseLock(ctx context.Context) error {
	ctx = normalizeCtx(ctx)
	mc.initDDLMu.Lock()
	owner, stop, done := mc.takeLockState()
	mc.initDDLMu.Unlock()
	return mc.releaseLockState(ctx, owner, stop, done)
}

func (mc *mongoDBConnector) takeLockState() (string, context.CancelFunc, chan struct{}) {
	mc.lockMu.Lock()
	owner := mc.lockOwner
	stop := mc.lockStop
	done := mc.lockRenewEnd
	mc.lockOwner = ""
	mc.lockStop = nil
	mc.lockRenewEnd = nil
	mc.lockMu.Unlock()
	return owner, stop, done
}

func (mc *mongoDBConnector) releaseLockCore(ctx context.Context) error {
	owner, stop, done := mc.takeLockState()
	return mc.releaseLockState(ctx, owner, stop, done)
}

func (mc *mongoDBConnector) releaseLockState(ctx context.Context, owner string, stop context.CancelFunc, done chan struct{}) error {

	if owner == "" {
		return nil
	}

	if stop != nil {
		stop()
		<-done
	}

	mc.connMu.RLock()
	mdb := mc.db
	mc.connMu.RUnlock()
	if mdb == nil {
		return nil
	}

	releaseCtx, cancel := context.WithTimeout(context.Background(), defaultLockReleaseTimeout)
	defer cancel()

	locksCol := mdb.Collection(migratorLocksTable)
	_, err := locksCol.DeleteOne(releaseCtx, bson.M{"_id": migratorLockName, "owner": owner})
	if err != nil {
		return fmt.Errorf("failed to release MongoDB lock: %w", err)
	}
	common.LogDebug(ctx, "MongoDB lock released")
	return nil
}

func (mc *mongoDBConnector) HealthCheck(ctx context.Context) error {
	ctx = normalizeCtx(ctx)
	mc.connMu.RLock()
	initDone := mc.initialised
	client := mc.client
	mc.connMu.RUnlock()
	if !initDone || client == nil {
		_, _, err := mc.init(ctx)
		return err
	}
	return client.Ping(ctx, nil)
}

func (mc *mongoDBConnector) Dispose() {
	disposeCtx := context.Background()
	if err := mc.ReleaseLock(disposeCtx); err != nil {
		common.LogError(disposeCtx, "Failed to release MongoDB lock during dispose: %v", err)
	}
	mc.connMu.Lock()
	client := mc.client
	mc.client = nil
	mc.db = nil
	mc.initialised = false
	mc.connMu.Unlock()
	if client != nil {
		discCtx, cancel := context.WithTimeout(context.Background(), defaultLockReleaseTimeout)
		defer cancel()
		_ = client.Disconnect(discCtx)
	}
}

// Helper methods

func (mc *mongoDBConnector) getTenantCollectionName(ctx context.Context) string {
	// Check if custom tenant select is configured
	// Format: "collection_name" or "collection_name.field_name"
	tenantSelect := mc.config.GetTenantSelect()
	if tenantSelect != "" {
		// Log warning if using deprecated field
		if mc.config.IsUsingDeprecatedTenantSelectSQL() {
			common.LogWarn(ctx, "tenantSelectSQL is deprecated since v2025.1.0 and will be removed in v2027.0.0. Use tenantSelect instead.")
		}
		// Parse collection name (before dot if present)
		parts := strings.Split(tenantSelect, ".")
		return parts[0]
	}
	return migratorTenantsTable
}

func (mc *mongoDBConnector) getTenantFieldName() string {
	// Check if custom tenant select is configured
	// Format: "collection_name" or "collection_name.field_name"
	tenantSelect := mc.config.GetTenantSelect()
	if tenantSelect != "" {
		parts := strings.Split(tenantSelect, ".")
		if len(parts) > 1 {
			return parts[1]
		}
	}
	return "name"
}

func (mc *mongoDBConnector) convertToTime(v interface{}) time.Time {
	switch t := v.(type) {
	case time.Time:
		return t
	case primitive.DateTime:
		return t.Time()
	default:
		return time.Time{}
	}
}

func (mc *mongoDBConnector) executeMigration(ctx context.Context, client *mongo.Client, migration types.Migration, dbName string) error {
	targetDB := client.Database(dbName)

	// Replace schema placeholder
	schemaPlaceHolder := mc.config.SchemaPlaceHolder
	if schemaPlaceHolder == "" {
		schemaPlaceHolder = defaultSchemaPlaceHolder
	}
	contents := strings.ReplaceAll(migration.Contents, schemaPlaceHolder, dbName)

	// Parse and execute JavaScript-like MongoDB commands
	// This handles common patterns like db.collection.insertOne(), db.collection.createIndex(), etc.
	lines := strings.Split(contents, ";")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "//") {
			continue
		}

		if err := mc.executeMongoDBCommand(ctx, client, targetDB, line); err != nil {
			common.LogError(ctx, "Failed to execute command in migration %s (database %s): %v", migration.File, dbName, err)
			return err
		}
	}
	return nil
}

// executeMongoDBCommand parses and executes a MongoDB command
func (mc *mongoDBConnector) executeMongoDBCommand(ctx context.Context, client *mongo.Client, targetDB *mongo.Database, command string) error {
	command = strings.TrimSpace(command)

	// Match pattern: db.collectionName.operation(...) or db.getSiblingDB('dbname').collectionName.operation(...)
	if !strings.HasPrefix(command, "db.") {
		return nil // Skip non-db commands
	}

	// Check for getSiblingDB pattern
	if strings.HasPrefix(command, "db.getSiblingDB(") {
		// Extract database name from getSiblingDB('dbname')
		start := strings.Index(command, "'")
		if start == -1 {
			start = strings.Index(command, "\"")
		}
		if start == -1 {
			return fmt.Errorf("invalid getSiblingDB syntax: %s", command)
		}

		end := strings.Index(command[start+1:], "'")
		if end == -1 {
			end = strings.Index(command[start+1:], "\"")
		}
		if end == -1 {
			return fmt.Errorf("invalid getSiblingDB syntax: %s", command)
		}

		dbName := command[start+1 : start+1+end]
		targetDB = client.Database(dbName)

		// Find the collection part after getSiblingDB('dbname').
		dotAfterDB := strings.Index(command[start+1+end:], ".")
		if dotAfterDB == -1 {
			return fmt.Errorf("invalid getSiblingDB syntax: %s", command)
		}
		command = "db." + command[start+1+end+dotAfterDB+1:]
	}

	// Extract collection name and operation
	parts := strings.SplitN(command[3:], ".", 2) // Remove "db." prefix
	if len(parts) < 2 {
		return fmt.Errorf("invalid command format: %s", command)
	}

	collectionName := parts[0]
	rest := parts[1]

	// Extract operation name and arguments
	opEnd := strings.Index(rest, "(")
	if opEnd == -1 {
		return fmt.Errorf("no operation found in: %s", command)
	}

	operation := rest[:opEnd]
	col := targetDB.Collection(collectionName)

	// Handle different operations
	switch operation {
	case "insertOne":
		return mc.handleInsertOne(ctx, col, rest[opEnd:])
	case "createIndex":
		return mc.handleCreateIndex(ctx, col, rest[opEnd:])
	case "updateMany":
		return mc.handleUpdateMany(ctx, col, rest[opEnd:])
	case "updateOne":
		return mc.handleUpdateOne(ctx, col, rest[opEnd:])
	default:
		common.LogWarn(ctx, "Unsupported operation: %s", operation)
		return nil
	}
}

// handleInsertOne executes insertOne operation
func (mc *mongoDBConnector) handleInsertOne(ctx context.Context, col *mongo.Collection, args string) error {
	// Extract JSON document from insertOne({...})
	start := strings.Index(args, "{")
	end := strings.LastIndex(args, "}")
	if start == -1 || end == -1 {
		return fmt.Errorf("invalid insertOne syntax")
	}

	jsonDoc := args[start : end+1]

	// Convert JavaScript object notation to proper JSON
	jsonDoc = mc.jsToJSON(jsonDoc)

	// Parse JSON to BSON
	var doc bson.M
	if err := bson.UnmarshalExtJSON([]byte(jsonDoc), false, &doc); err != nil {
		return fmt.Errorf("failed to parse document: %w", err)
	}

	_, err := col.InsertOne(ctx, doc)
	return err
}

// handleCreateIndex executes createIndex operation
func (mc *mongoDBConnector) handleCreateIndex(ctx context.Context, col *mongo.Collection, args string) error {
	// Extract index spec and options from createIndex({...}, {...})
	start := strings.Index(args, "{")
	if start == -1 {
		return fmt.Errorf("invalid createIndex syntax")
	}

	// Find the matching closing brace for the first argument
	braceCount := 0
	firstArgEnd := -1
	for i := start; i < len(args); i++ {
		if args[i] == '{' {
			braceCount++
		} else if args[i] == '}' {
			braceCount--
			if braceCount == 0 {
				firstArgEnd = i
				break
			}
		}
	}

	if firstArgEnd == -1 {
		return fmt.Errorf("invalid createIndex syntax")
	}

	indexSpec := args[start : firstArgEnd+1]

	// Convert JavaScript to JSON
	indexSpec = mc.jsToJSON(indexSpec)

	// Parse index specification
	var keys bson.D
	if err := bson.UnmarshalExtJSON([]byte(indexSpec), false, &keys); err != nil {
		return fmt.Errorf("failed to parse index spec: %w", err)
	}

	// Check for options (second argument)
	opts := options.Index()
	remaining := strings.TrimSpace(args[firstArgEnd+1:])
	if strings.HasPrefix(remaining, ",") {
		remaining = strings.TrimSpace(remaining[1:])
		optStart := strings.Index(remaining, "{")
		optEnd := strings.LastIndex(remaining, "}")
		if optStart != -1 && optEnd != -1 {
			optJSON := remaining[optStart : optEnd+1]
			optJSON = mc.jsToJSON(optJSON)
			var optDoc bson.M
			if err := bson.UnmarshalExtJSON([]byte(optJSON), false, &optDoc); err == nil {
				if unique, ok := optDoc["unique"].(bool); ok {
					opts.SetUnique(unique)
				}
			}
		}
	}

	_, err := col.Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys:    keys,
		Options: opts,
	})
	return err
}

// handleUpdateMany executes updateMany operation
func (mc *mongoDBConnector) handleUpdateMany(ctx context.Context, col *mongo.Collection, args string) error {
	return mc.handleUpdate(ctx, col, args, true)
}

// handleUpdateOne executes updateOne operation
func (mc *mongoDBConnector) handleUpdateOne(ctx context.Context, col *mongo.Collection, args string) error {
	return mc.handleUpdate(ctx, col, args, false)
}

// handleUpdate executes update operations (updateOne or updateMany)
func (mc *mongoDBConnector) handleUpdate(ctx context.Context, col *mongo.Collection, args string, many bool) error {
	// Extract filter and update documents from updateMany({filter}, {update}, {options})
	start := strings.Index(args, "{")
	if start == -1 {
		return fmt.Errorf("invalid update syntax")
	}

	// Find the matching closing brace for the first argument (filter)
	braceCount := 0
	firstArgEnd := -1
	for i := start; i < len(args); i++ {
		if args[i] == '{' {
			braceCount++
		} else if args[i] == '}' {
			braceCount--
			if braceCount == 0 {
				firstArgEnd = i
				break
			}
		}
	}

	if firstArgEnd == -1 {
		return fmt.Errorf("invalid update syntax")
	}

	filterJSON := args[start : firstArgEnd+1]
	filterJSON = mc.jsToJSON(filterJSON)

	// Parse filter
	var filter bson.M
	if err := bson.UnmarshalExtJSON([]byte(filterJSON), false, &filter); err != nil {
		return fmt.Errorf("failed to parse filter: %w", err)
	}

	// Find second argument (update document)
	remaining := strings.TrimSpace(args[firstArgEnd+1:])
	if !strings.HasPrefix(remaining, ",") {
		return fmt.Errorf("missing update document")
	}
	remaining = strings.TrimSpace(remaining[1:])

	updateStart := strings.Index(remaining, "{")
	if updateStart == -1 {
		return fmt.Errorf("invalid update document")
	}

	// Find the matching closing brace for the update document
	braceCount = 0
	updateEnd := -1
	for i := updateStart; i < len(remaining); i++ {
		if remaining[i] == '{' {
			braceCount++
		} else if remaining[i] == '}' {
			braceCount--
			if braceCount == 0 {
				updateEnd = i
				break
			}
		}
	}

	if updateEnd == -1 {
		return fmt.Errorf("invalid update document")
	}

	updateJSON := remaining[updateStart : updateEnd+1]
	updateJSON = mc.jsToJSON(updateJSON)

	// Handle new Date() - replace with current time in extended JSON format
	updateJSON = strings.ReplaceAll(updateJSON, "new Date()", fmt.Sprintf("{\"$date\":\"%s\"}", time.Now().Format(time.RFC3339Nano)))

	// Parse update document
	var update bson.M
	if err := bson.UnmarshalExtJSON([]byte(updateJSON), false, &update); err != nil {
		return fmt.Errorf("failed to parse update document: %w", err)
	}

	// Execute update
	if many {
		_, err := col.UpdateMany(ctx, filter, update)
		return err
	}
	_, err := col.UpdateOne(ctx, filter, update)
	return err
}

// jsToJSON converts JavaScript object notation to proper JSON
// Handles: {key: value} -> {"key": value}, {key: 'value'} -> {"key": "value"}
func (mc *mongoDBConnector) jsToJSON(js string) string {
	// Replace single quotes with double quotes
	result := strings.ReplaceAll(js, "'", "\"")

	// Add quotes around unquoted keys
	// Match pattern: {word: or ,word: and replace with {"word":
	result = strings.ReplaceAll(result, "{", "{ ")
	result = strings.ReplaceAll(result, ",", ", ")

	// Simple regex-like replacement for unquoted keys
	var builder strings.Builder
	inQuotes := false
	i := 0
	for i < len(result) {
		ch := result[i]

		if ch == '"' {
			inQuotes = !inQuotes
			builder.WriteByte(ch)
			i++
			continue
		}

		if !inQuotes && (ch == '{' || ch == ',' || ch == ' ') {
			builder.WriteByte(ch)
			i++
			// Skip whitespace
			for i < len(result) && result[i] == ' ' {
				builder.WriteByte(result[i])
				i++
			}
			// Check if next is an unquoted key
			if i < len(result) && result[i] != '"' && result[i] != '}' {
				// Find the key
				keyStart := i
				for i < len(result) && result[i] != ':' && result[i] != ' ' {
					i++
				}
				if i < len(result) && result[i] == ':' || (i < len(result)-1 && result[i] == ' ' && result[i+1] == ':') {
					key := result[keyStart:i]
					key = strings.TrimSpace(key)
					if key != "" && key[0] != '"' {
						builder.WriteByte('"')
						builder.WriteString(key)
						builder.WriteByte('"')
						continue
					}
				}
				// Not a key, write as-is
				builder.WriteString(result[keyStart:i])
			}
		} else {
			builder.WriteByte(ch)
			i++
		}
	}

	return builder.String()
}

func (mc *mongoDBConnector) recordMigration(ctx context.Context, mdb *mongo.Database, versionID int32, migration types.Migration, schema string, status types.MigrationStatus, errMsg string) error {
	col := mdb.Collection(migratorMigrationsTable)
	migrationID, err := mc.getNextSequence(ctx, mdb, "migration_id")
	if err != nil {
		return fmt.Errorf("failed to allocate migration ID: %w", err)
	}

	doc := bson.M{
		"_id":        migrationID,
		"name":       migration.Name,
		"source_dir": migration.SourceDir,
		"filename":   migration.File,
		"type":       int(migration.MigrationType),
		"db_schema":  schema,
		"created":    time.Now(),
		"contents":   migration.Contents,
		"checksum":   migration.CheckSum,
		"version_id": versionID,
		"status":     string(status),
		"error":      errMsg,
	}

	_, err = col.InsertOne(ctx, doc)
	if err != nil {
		common.LogError(ctx, "Failed to record migration: %v", err)
		return err
	}
	return nil
}

func (mc *mongoDBConnector) getNextSequence(ctx context.Context, mdb *mongo.Database, name string) (int32, error) {
	mc.seqMu.Lock()
	defer mc.seqMu.Unlock()

	col := mdb.Collection("migrator_counters")
	filter := bson.M{"_id": name}
	update := bson.M{"$inc": bson.M{"seq": 1}}
	opts := options.FindOneAndUpdate().SetUpsert(true).SetReturnDocument(options.After)

	var result bson.M
	err := col.FindOneAndUpdate(ctx, filter, update, opts).Decode(&result)
	if err != nil {
		return 0, fmt.Errorf("failed to increment sequence %q: %w", name, err)
	}

	return bsonInt32(result, "seq"), nil
}

func bsonString(doc bson.M, key string) string {
	if v, ok := doc[key]; ok && v != nil {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

func bsonInt32(doc bson.M, key string) int32 {
	if v, ok := doc[key]; ok && v != nil {
		switch n := v.(type) {
		case int32:
			return n
		case int64:
			return int32(n)
		case int:
			return int32(n)
		}
	}
	return 0
}

func (mc *mongoDBConnector) docToDBMigration(doc bson.M) types.DBMigration {
	return types.DBMigration{
		Migration: types.Migration{
			Name:          bsonString(doc, "name"),
			SourceDir:     bsonString(doc, "source_dir"),
			File:          bsonString(doc, "filename"),
			MigrationType: types.MigrationType(bsonInt32(doc, "type")),
			Contents:      bsonString(doc, "contents"),
			CheckSum:      bsonString(doc, "checksum"),
		},
		ID:        bsonInt32(doc, "_id"),
		VersionID: bsonInt32(doc, "version_id"),
		Schema:    bsonString(doc, "db_schema"),
		Status:    types.NormalizeMigrationStatus(bsonString(doc, "status")),
		Error:     bsonString(doc, "error"),
		Created:   graphql.Time{Time: mc.convertToTime(doc["created"])},
	}
}

func (mc *mongoDBConnector) computeSummary(summary *types.Summary, migrations []types.Migration, tenants []types.Tenant) {
	mc.computePlanSummary(summary, buildPlanForTenants(migrations, tenants))
}

func (mc *mongoDBConnector) computePlanSummary(summary *types.Summary, plan []types.PlannedMigration) {
	for _, pm := range plan {
		if len(pm.Schemas) == 0 {
			continue
		}
		switch pm.Migration.MigrationType {
		case types.MigrationTypeSingleMigration:
			summary.SingleMigrations++
		case types.MigrationTypeSingleScript:
			summary.SingleScripts++
		case types.MigrationTypeTenantMigration:
			summary.TenantMigrations++
			summary.TenantMigrationsTotal += int32(len(pm.Schemas))
		case types.MigrationTypeTenantScript:
			summary.TenantScripts++
			summary.TenantScriptsTotal += int32(len(pm.Schemas))
		}
	}
	summary.MigrationsGrandTotal = summary.SingleMigrations + summary.TenantMigrationsTotal
	summary.ScriptsGrandTotal = summary.SingleScripts + summary.TenantScriptsTotal
}
