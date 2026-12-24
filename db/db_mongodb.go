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
	"github.com/lukaszbudnik/migrator/common"
	"github.com/lukaszbudnik/migrator/config"
	"github.com/lukaszbudnik/migrator/types"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

type mongoDBConnector struct {
	ctx               context.Context
	config            *config.Config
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

func newMongoDBConnector(ctx context.Context, config *config.Config) Connector {
	return &mongoDBConnector{
		ctx:         ctx,
		config:      config,
		initialised: false,
	}
}

func (mc *mongoDBConnector) connect() error {
	if mc.client != nil {
		return nil
	}

	clientOptions := options.Client().ApplyURI(mc.config.DataSource)
	client, err := mongo.Connect(mc.ctx, clientOptions)
	if err != nil {
		return fmt.Errorf("failed to connect to MongoDB: %v", err)
	}

	if err := client.Ping(mc.ctx, nil); err != nil {
		_ = client.Disconnect(mc.ctx)
		return fmt.Errorf("failed to ping MongoDB: %v", err)
	}

	mc.client = client
	mc.db = client.Database(migratorSchema)
	return nil
}

func (mc *mongoDBConnector) hasLock() bool {
	mc.lockMu.Lock()
	defer mc.lockMu.Unlock()
	return mc.lockOwner != ""
}

func (mc *mongoDBConnector) isMetadataReady() (bool, error) {
	names, err := mc.db.ListCollectionNames(mc.ctx, bson.M{})
	if err != nil {
		return false, err
	}
	existing := make(map[string]bool, len(names))
	for _, n := range names {
		existing[n] = true
	}
	return existing[migratorTenantsTable] && existing[migratorVersionsTable] && existing[migratorMigrationsTable] && existing[migratorLocksTable], nil
}

func (mc *mongoDBConnector) init() error {
	if mc.initialised {
		return nil
	}

	if err := mc.connect(); err != nil {
		return err
	}

	// Fast path: if all metadata collections already exist, avoid taking the lock on read-only requests
	ready, err := mc.isMetadataReady()
	if err != nil {
		return fmt.Errorf("failed to check MongoDB metadata collections: %v", err)
	}
	if ready {
		mc.initialised = true
		return nil
	}

	// Slow path (first startup): serialize collection & index creation under the DB lock
	if !mc.hasLock() {
		if err := mc.AcquireLock(); err != nil {
			return fmt.Errorf("could not acquire lock for initialisation: %v", err)
		}
		defer func() {
			if err := mc.ReleaseLock(); err != nil {
				common.LogError(mc.ctx, "Failed to release lock after initialisation: %v", err)
			}
		}()

		ready, err := mc.isMetadataReady()
		if err != nil {
			return fmt.Errorf("failed to check MongoDB metadata collections: %v", err)
		}
		if ready {
			mc.initialised = true
			return nil
		}
	}

	// Create collections and indexes
	if err := mc.createCollections(); err != nil {
		return err
	}

	mc.initialised = true
	return nil
}

func (mc *mongoDBConnector) ensureLockIndex() error {
	locksCol := mc.db.Collection(migratorLocksTable)
	_, err := locksCol.Indexes().CreateOne(mc.ctx, mongo.IndexModel{
		Keys:    bson.D{{Key: "expires_at", Value: 1}},
		Options: options.Index().SetExpireAfterSeconds(0),
	})
	if err != nil {
		return fmt.Errorf("failed to create locks index: %v", err)
	}
	return nil
}

func (mc *mongoDBConnector) createCollections() error {
	// Create tenants collection
	tenantsCol := mc.db.Collection(migratorTenantsTable)
	_, err := tenantsCol.Indexes().CreateOne(mc.ctx, mongo.IndexModel{
		Keys:    bson.D{{Key: "name", Value: 1}},
		Options: options.Index().SetUnique(true),
	})
	if err != nil {
		return fmt.Errorf("failed to create tenants index: %v", err)
	}

	// Create versions collection
	versionsCol := mc.db.Collection(migratorVersionsTable)
	_, err = versionsCol.Indexes().CreateOne(mc.ctx, mongo.IndexModel{
		Keys: bson.D{{Key: "created", Value: -1}},
	})
	if err != nil {
		return fmt.Errorf("failed to create versions index: %v", err)
	}

	// Create migrations collection
	migrationsCol := mc.db.Collection(migratorMigrationsTable)
	_, err = migrationsCol.Indexes().CreateOne(mc.ctx, mongo.IndexModel{
		Keys: bson.D{{Key: "version_id", Value: 1}},
	})
	if err != nil {
		return fmt.Errorf("failed to create migrations index: %v", err)
	}

	if err := mc.ensureLockIndex(); err != nil {
		return err
	}

	return nil
}

func (mc *mongoDBConnector) GetTenants() ([]types.Tenant, error) {
	if err := mc.init(); err != nil {
		return nil, fmt.Errorf("failed to initialize MongoDB: %w", err)
	}

	// Support custom tenant collection via config
	collectionName := mc.getTenantCollectionName()
	col := mc.db.Collection(collectionName)

	// Support custom field name via config
	fieldName := mc.getTenantFieldName()

	cursor, err := col.Find(mc.ctx, bson.M{})
	if err != nil {
		return nil, fmt.Errorf("failed to get tenants: %w", err)
	}
	defer cursor.Close(mc.ctx)

	tenants := []types.Tenant{}
	for cursor.Next(mc.ctx) {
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

func (mc *mongoDBConnector) GetVersions() ([]types.Version, error) {
	if err := mc.init(); err != nil {
		return nil, fmt.Errorf("failed to initialize MongoDB: %w", err)
	}

	versionsCol := mc.db.Collection(migratorVersionsTable)
	migrationsCol := mc.db.Collection(migratorMigrationsTable)

	cursor, err := versionsCol.Find(mc.ctx, bson.M{}, options.Find().SetSort(bson.D{{Key: "_id", Value: -1}}))
	if err != nil {
		return nil, fmt.Errorf("failed to get versions: %w", err)
	}
	defer cursor.Close(mc.ctx)

	versions := []types.Version{}
	for cursor.Next(mc.ctx) {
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
		migCursor, err := migrationsCol.Find(mc.ctx, bson.M{"version_id": versionID}, options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}))
		if err != nil {
			return nil, fmt.Errorf("failed to get migrations for version %d: %w", versionID, err)
		}
		for migCursor.Next(mc.ctx) {
			var migDoc bson.M
			if err := migCursor.Decode(&migDoc); err != nil {
				_ = migCursor.Close(mc.ctx)
				return nil, fmt.Errorf("failed to decode migration document for version %d: %w", versionID, err)
			}
			version.DBMigrations = append(version.DBMigrations, mc.docToDBMigration(migDoc))
		}
		migErr := migCursor.Err()
		_ = migCursor.Close(mc.ctx)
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

func (mc *mongoDBConnector) GetVersionsByFile(file string) ([]types.Version, error) {
	if err := mc.init(); err != nil {
		return nil, fmt.Errorf("failed to initialize MongoDB: %w", err)
	}

	migrationsCol := mc.db.Collection(migratorMigrationsTable)
	cursor, err := migrationsCol.Find(mc.ctx, bson.M{"filename": file})
	if err != nil {
		return nil, fmt.Errorf("failed to query versions by file %q: %w", file, err)
	}
	defer cursor.Close(mc.ctx)

	versionIDs := make(map[int32]bool)
	for cursor.Next(mc.ctx) {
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
		version, err := mc.GetVersionByID(versionID)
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

func (mc *mongoDBConnector) GetVersionByID(ID int32) (*types.Version, error) {
	if err := mc.init(); err != nil {
		return nil, err
	}

	versionsCol := mc.db.Collection(migratorVersionsTable)
	var doc bson.M
	err := versionsCol.FindOne(mc.ctx, bson.M{"_id": ID}).Decode(&doc)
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

	migrationsCol := mc.db.Collection(migratorMigrationsTable)
	cursor, err := migrationsCol.Find(mc.ctx, bson.M{"version_id": ID}, options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}))
	if err != nil {
		return nil, fmt.Errorf("failed to get migrations for version %d: %w", ID, err)
	}
	defer cursor.Close(mc.ctx)
	for cursor.Next(mc.ctx) {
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

func (mc *mongoDBConnector) GetDBMigrationByID(ID int32) (*types.DBMigration, error) {
	if err := mc.init(); err != nil {
		return nil, err
	}

	col := mc.db.Collection(migratorMigrationsTable)
	var doc bson.M
	err := col.FindOne(mc.ctx, bson.M{"_id": ID}).Decode(&doc)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, fmt.Errorf("%w: DB migration ID %v", types.ErrNotFound, ID)
		}
		return nil, err
	}

	migration := mc.docToDBMigration(doc)
	return &migration, nil
}

func (mc *mongoDBConnector) GetAppliedMigrations() ([]types.DBMigration, error) {
	if err := mc.init(); err != nil {
		return nil, fmt.Errorf("failed to initialize MongoDB: %w", err)
	}

	col := mc.db.Collection(migratorMigrationsTable)
	// Exclude failed rows while remaining backward-compatible with legacy documents that have no status field
	filter := bson.M{"status": bson.M{"$ne": string(types.MigrationStatusFailed)}}
	cursor, err := col.Find(mc.ctx, filter, options.Find().SetSort(bson.D{{Key: "name", Value: 1}, {Key: "source_dir", Value: 1}, {Key: "_id", Value: 1}}))
	if err != nil {
		return nil, fmt.Errorf("failed to get applied migrations: %w", err)
	}
	defer cursor.Close(mc.ctx)

	migrations := []types.DBMigration{}
	for cursor.Next(mc.ctx) {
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

func (mc *mongoDBConnector) CreateVersion(versionName string, action types.Action, migrations []types.Migration, dryRun bool) (*types.Summary, *types.Version, error) {
	if len(migrations) == 0 {
		return &types.Summary{
			Status:    types.VersionStatusCompleted,
			StartedAt: graphql.Time{Time: time.Now()},
			Duration:  0,
		}, nil, nil
	}

	if err := mc.init(); err != nil {
		return nil, nil, fmt.Errorf("failed to initialize MongoDB: %w", err)
	}

	tenants, err := mc.GetTenants()
	if err != nil {
		return nil, nil, err
	}
	plan := buildPlanForTenants(migrations, tenants)
	return mc.CreateVersionWithPlan(versionName, action, plan, int32(len(tenants)), dryRun)
}

func (mc *mongoDBConnector) updateVersionStatus(versionID int32, status types.VersionStatus) {
	versionsCol := mc.db.Collection(migratorVersionsTable)
	if _, err := versionsCol.UpdateOne(mc.ctx, bson.M{"_id": versionID}, bson.M{"$set": bson.M{"status": string(status)}}); err != nil {
		common.LogError(mc.ctx, "Failed to update MongoDB version %d status to %s: %v", versionID, status, err)
	}
}

func (mc *mongoDBConnector) executeMongoSchemaTask(versionID int32, action types.Action, task schemaTask, isTenant bool) schemaRunOutcome {
	outcome := schemaRunOutcome{schema: task.schema, isTenant: isTenant}
	for _, item := range task.items {
		m := item.migration
		if action == types.ActionApply {
			if err := mc.executeMigration(m, task.schema); err != nil {
				mCopy := m
				outcome.failedMig = &mCopy
				outcome.failedErr = err
				if recErr := mc.recordMigration(versionID, mCopy, task.schema, types.MigrationStatusFailed, err.Error()); recErr != nil {
					common.LogError(mc.ctx, "Failed to record failed MongoDB migration %s on %s: %v", mCopy.File, task.schema, recErr)
				}
				return outcome
			}
		}
		if err := mc.recordMigration(versionID, m, task.schema, types.MigrationStatusApplied, ""); err != nil {
			mCopy := m
			outcome.failedMig = &mCopy
			outcome.failedErr = fmt.Errorf("failed to record migration metadata: %w", err)
			return outcome
		}
		outcome.applied = append(outcome.applied, item)
	}
	return outcome
}

func (mc *mongoDBConnector) CreateVersionWithPlan(versionName string, action types.Action, plan []types.PlannedMigration, totalTenants int32, dryRun bool) (*types.Summary, *types.Version, error) {
	if !hasPlannedWork(plan) {
		return &types.Summary{
			Status:    types.VersionStatusCompleted,
			StartedAt: graphql.Time{Time: time.Now()},
			Duration:  0,
			Tenants:   totalTenants,
		}, nil, nil
	}

	if err := mc.init(); err != nil {
		return nil, nil, fmt.Errorf("failed to initialize MongoDB: %w", err)
	}

	if dryRun {
		summary, version := buildDryRunResults(versionName, totalTenants, plan)
		return summary, version, nil
	}

	if mc.config.GetTransactionMode() != config.TransactionModeMigration {
		common.LogWarn(mc.ctx, "MongoDB DDL operations are non-transactional; recording each migration individually (requested transactionMode=%s)", mc.config.GetTransactionMode())
	}

	startTime := time.Now()

	// Create version in_progress
	versionsCol := mc.db.Collection(migratorVersionsTable)
	versionID, err := mc.getNextSequence("version_id")
	if err != nil {
		return nil, nil, fmt.Errorf("failed to allocate version ID: %w", err)
	}
	versionDoc := bson.M{
		"_id":     versionID,
		"name":    versionName,
		"status":  string(types.VersionStatusInProgress),
		"created": startTime,
	}
	_, err = versionsCol.InsertOne(mc.ctx, versionDoc)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to create version: %w", err)
	}

	singleTasks, tenantTasks := splitPlanIntoSchemaTasks(plan)
	var allOutcomes []schemaRunOutcome

	// Phase 1: Single-schema migrations run sequentially before tenant fan-out
	singleFailed := false
	for _, task := range singleTasks {
		outcome := mc.executeMongoSchemaTask(versionID, action, task, false)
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
				outcome := mc.executeMongoSchemaTask(versionID, action, task, true)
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
						outcome := mc.executeMongoSchemaTask(versionID, action, tenantTasks[idx], true)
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

	mc.updateVersionStatus(versionID, summary.Status)

	version, err := mc.GetVersionByID(versionID)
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

func (mc *mongoDBConnector) CreateTenant(tenantName string, versionName string, action types.Action, migrations []types.Migration, dryRun bool) (*types.Summary, *types.Version, error) {
	if err := mc.init(); err != nil {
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
	collectionName := mc.getTenantCollectionName()
	fieldName := mc.getTenantFieldName()
	tenantsCol := mc.db.Collection(collectionName)
	tenantDoc := bson.M{fieldName: tenantName, "created": startTime}
	_, err := tenantsCol.InsertOne(mc.ctx, tenantDoc)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to create tenant: %w", err)
	}

	// Create version in_progress
	versionsCol := mc.db.Collection(migratorVersionsTable)
	versionID, err := mc.getNextSequence("version_id")
	if err != nil {
		return nil, nil, fmt.Errorf("failed to allocate version ID: %w", err)
	}
	versionDoc := bson.M{
		"_id":     versionID,
		"name":    versionName,
		"status":  string(types.VersionStatusInProgress),
		"created": startTime,
	}
	_, err = versionsCol.InsertOne(mc.ctx, versionDoc)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to create version: %w", err)
	}

	items := make([]plannedItem, 0, len(tenantMigrations))
	for i, m := range tenantMigrations {
		items = append(items, plannedItem{planIdx: i, migration: m})
	}
	outcome := mc.executeMongoSchemaTask(versionID, action, schemaTask{schema: tenantName, items: items}, true)
	summary := &types.Summary{
		VersionID: versionID,
		StartedAt: graphql.Time{Time: startTime},
		Tenants:   1,
	}
	firstFailure := aggregateOutcomesIntoSummary(summary, []schemaRunOutcome{outcome})
	summary.Duration = time.Since(startTime).Seconds()

	mc.updateVersionStatus(versionID, summary.Status)

	version, err := mc.GetVersionByID(versionID)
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

func (mc *mongoDBConnector) tryAcquireLock(ownerID string, ttl time.Duration) (bool, error) {
	locksCol := mc.db.Collection(migratorLocksTable)
	now := time.Now().UTC()
	doc := bson.M{
		"_id":        migratorLockName,
		"owner":      ownerID,
		"created_at": now,
		"expires_at": now.Add(ttl),
	}

	_, err := locksCol.InsertOne(mc.ctx, doc)
	if err == nil {
		return true, nil
	}
	if !mongo.IsDuplicateKeyError(err) {
		return false, fmt.Errorf("failed to acquire MongoDB lock: %v", err)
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
	res, err := locksCol.UpdateOne(mc.ctx, filter, update)
	if err != nil {
		return false, fmt.Errorf("failed to check expired MongoDB lock: %v", err)
	}
	return res.ModifiedCount == 1, nil
}

func (mc *mongoDBConnector) startLockRenewal(ownerID string, ttl time.Duration) (context.CancelFunc, chan struct{}) {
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
		locksCol := mc.db.Collection(migratorLocksTable)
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
					common.LogWarn(mc.ctx, "Failed to renew MongoDB lock: %v", err)
				}
			}
		}
	}()

	return cancel, done
}

func (mc *mongoDBConnector) AcquireLock() error {
	mc.lockMu.Lock()
	if mc.lockOwner != "" {
		mc.lockMu.Unlock()
		return fmt.Errorf("%w: lock is already held by this connector", types.ErrLockAlreadyHeld)
	}
	mc.lockMu.Unlock()

	if err := mc.connect(); err != nil {
		return err
	}
	if err := mc.ensureLockIndex(); err != nil {
		return err
	}

	ownerID, err := generateLockOwnerID()
	if err != nil {
		return fmt.Errorf("failed to generate lock owner ID: %v", err)
	}

	timeout := mc.config.GetLockTimeout()
	deadline := time.Now().Add(timeout)
	ttl := mc.getLockTTL()
	retryInterval := mc.getLockRetryInterval()

	for {
		acquired, err := mc.tryAcquireLock(ownerID, ttl)
		if err != nil {
			return err
		}
		if acquired {
			stop, done := mc.startLockRenewal(ownerID, ttl)
			mc.lockMu.Lock()
			if mc.lockOwner != "" {
				mc.lockMu.Unlock()
				stop()
				<-done
				releaseCtx, cancel := context.WithTimeout(context.Background(), defaultLockReleaseTimeout)
				_, _ = mc.db.Collection(migratorLocksTable).DeleteOne(releaseCtx, bson.M{"_id": migratorLockName, "owner": ownerID})
				cancel()
				return fmt.Errorf("%w: lock is already held by this connector", types.ErrLockAlreadyHeld)
			}
			mc.lockOwner = ownerID
			mc.lockStop = stop
			mc.lockRenewEnd = done
			mc.lockMu.Unlock()
			common.LogDebug(mc.ctx, "MongoDB lock acquired")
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
		case <-mc.ctx.Done():
			timer.Stop()
			return fmt.Errorf("context canceled while waiting for database lock: %v", mc.ctx.Err())
		case <-timer.C:
		}
	}
}

func (mc *mongoDBConnector) ReleaseLock() error {
	mc.lockMu.Lock()
	owner := mc.lockOwner
	stop := mc.lockStop
	done := mc.lockRenewEnd
	mc.lockOwner = ""
	mc.lockStop = nil
	mc.lockRenewEnd = nil
	mc.lockMu.Unlock()

	if owner == "" {
		return nil
	}

	if stop != nil {
		stop()
		<-done
	}

	if mc.db == nil {
		return nil
	}

	releaseCtx, cancel := context.WithTimeout(context.Background(), defaultLockReleaseTimeout)
	defer cancel()

	locksCol := mc.db.Collection(migratorLocksTable)
	_, err := locksCol.DeleteOne(releaseCtx, bson.M{"_id": migratorLockName, "owner": owner})
	if err != nil {
		return fmt.Errorf("failed to release MongoDB lock: %v", err)
	}
	common.LogDebug(mc.ctx, "MongoDB lock released")
	return nil
}

func (mc *mongoDBConnector) HealthCheck() error {
	if !mc.initialised {
		return mc.init()
	}
	return mc.client.Ping(mc.ctx, nil)
}

func (mc *mongoDBConnector) Dispose() {
	if err := mc.ReleaseLock(); err != nil {
		common.LogError(mc.ctx, "Failed to release MongoDB lock during dispose: %v", err)
	}
	if mc.client != nil {
		mc.client.Disconnect(mc.ctx)
	}
}

// Helper methods

func (mc *mongoDBConnector) getTenantCollectionName() string {
	// Check if custom tenant select is configured
	// Format: "collection_name" or "collection_name.field_name"
	tenantSelect := mc.config.GetTenantSelect()
	if tenantSelect != "" {
		// Log warning if using deprecated field
		if mc.config.IsUsingDeprecatedTenantSelectSQL() {
			common.LogWarn(mc.ctx, "tenantSelectSQL is deprecated since v2025.1.0 and will be removed in v2027.0.0. Use tenantSelect instead.")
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

func (mc *mongoDBConnector) executeMigration(migration types.Migration, dbName string) error {
	targetDB := mc.client.Database(dbName)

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

		if err := mc.executeMongoDBCommand(targetDB, line); err != nil {
			common.LogError(mc.ctx, "Failed to execute command in migration %s (database %s): %v", migration.File, dbName, err)
			return err
		}
	}
	return nil
}

// executeMongoDBCommand parses and executes a MongoDB command
func (mc *mongoDBConnector) executeMongoDBCommand(targetDB *mongo.Database, command string) error {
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
		targetDB = mc.client.Database(dbName)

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
		return mc.handleInsertOne(col, rest[opEnd:])
	case "createIndex":
		return mc.handleCreateIndex(col, rest[opEnd:])
	case "updateMany":
		return mc.handleUpdateMany(col, rest[opEnd:])
	case "updateOne":
		return mc.handleUpdateOne(col, rest[opEnd:])
	default:
		common.LogWarn(mc.ctx, "Unsupported operation: %s", operation)
		return nil
	}
}

// handleInsertOne executes insertOne operation
func (mc *mongoDBConnector) handleInsertOne(col *mongo.Collection, args string) error {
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
		return fmt.Errorf("failed to parse document: %v", err)
	}

	_, err := col.InsertOne(mc.ctx, doc)
	return err
}

// handleCreateIndex executes createIndex operation
func (mc *mongoDBConnector) handleCreateIndex(col *mongo.Collection, args string) error {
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
		return fmt.Errorf("failed to parse index spec: %v", err)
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

	_, err := col.Indexes().CreateOne(mc.ctx, mongo.IndexModel{
		Keys:    keys,
		Options: opts,
	})
	return err
}

// handleUpdateMany executes updateMany operation
func (mc *mongoDBConnector) handleUpdateMany(col *mongo.Collection, args string) error {
	return mc.handleUpdate(col, args, true)
}

// handleUpdateOne executes updateOne operation
func (mc *mongoDBConnector) handleUpdateOne(col *mongo.Collection, args string) error {
	return mc.handleUpdate(col, args, false)
}

// handleUpdate executes update operations (updateOne or updateMany)
func (mc *mongoDBConnector) handleUpdate(col *mongo.Collection, args string, many bool) error {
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
		return fmt.Errorf("failed to parse filter: %v", err)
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
		return fmt.Errorf("failed to parse update document: %v", err)
	}

	// Execute update
	if many {
		_, err := col.UpdateMany(mc.ctx, filter, update)
		return err
	}
	_, err := col.UpdateOne(mc.ctx, filter, update)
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

func (mc *mongoDBConnector) recordMigration(versionID int32, migration types.Migration, schema string, status types.MigrationStatus, errMsg string) error {
	col := mc.db.Collection(migratorMigrationsTable)
	migrationID, err := mc.getNextSequence("migration_id")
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

	_, err = col.InsertOne(mc.ctx, doc)
	if err != nil {
		common.LogError(mc.ctx, "Failed to record migration: %v", err)
		return err
	}
	return nil
}

func (mc *mongoDBConnector) getNextSequence(name string) (int32, error) {
	mc.seqMu.Lock()
	defer mc.seqMu.Unlock()

	col := mc.db.Collection("migrator_counters")
	filter := bson.M{"_id": name}
	update := bson.M{"$inc": bson.M{"seq": 1}}
	opts := options.FindOneAndUpdate().SetUpsert(true).SetReturnDocument(options.After)

	var result bson.M
	err := col.FindOneAndUpdate(mc.ctx, filter, update, opts).Decode(&result)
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
