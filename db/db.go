package db

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/graph-gophers/graphql-go"

	"github.com/lukaszbudnik/migrator/common"
	"github.com/lukaszbudnik/migrator/config"
	"github.com/lukaszbudnik/migrator/types"
)

// Connector interface abstracts all DB operations performed by migrator
type Connector interface {
	GetTenants() []types.Tenant
	GetVersions() []types.Version
	GetVersionsByFile(file string) []types.Version
	GetVersionByID(ID int32) (*types.Version, error)
	GetDBMigrationByID(ID int32) (*types.DBMigration, error)
	GetAppliedMigrations() []types.DBMigration
	CreateVersion(string, types.Action, []types.Migration, bool) (*types.Summary, *types.Version)
	CreateVersionWithPlan(string, types.Action, []types.PlannedMigration, int32, bool) (*types.Summary, *types.Version)
	CreateTenant(string, string, types.Action, []types.Migration, bool) (*types.Summary, *types.Version)
	AcquireLock() error
	ReleaseLock() error
	HealthCheck() error
	Dispose()
}

// baseConnector struct is a base struct for implementing DB specific dialects
type baseConnector struct {
	ctx               context.Context
	config            *config.Config
	dialect           dialect
	db                *sql.DB
	initialised       bool
	lockMu            sync.Mutex
	lockConn          *sql.Conn
	lockRetryInterval time.Duration
}

// Factory is a factory method for creating Loader instance
type Factory func(context.Context, *config.Config) Connector

// New constructs Connector instance based on the passed Config
func New(ctx context.Context, config *config.Config) Connector {
	if config.Driver == "mongodb" {
		return newMongoDBConnector(ctx, config)
	}
	dialect := newDialect(config)
	connector := &baseConnector{ctx: ctx, config: config, dialect: dialect}
	return connector
}

const (
	migratorSchema            = "migrator"
	migratorTenantsTable      = "migrator_tenants"
	migratorMigrationsTable   = "migrator_migrations"
	migratorVersionsTable     = "migrator_versions"
	migratorLocksTable        = "migrator_locks"
	migratorLockName          = "migrator"
	migratorAdvisoryLockID    = int64(7883946363647717234) // big-endian ASCII "migrator"
	defaultSchemaPlaceHolder  = "{schema}"
	defaultLockRetryInterval  = 50 * time.Millisecond
	defaultLockReleaseTimeout = 5 * time.Second
	defaultMongoLockTTL       = 30 * time.Second
	metadataUpgradeColumns    = 3 // migrator_versions.status, migrator_migrations.status, migrator_migrations.error
)

// connect opens and verifies a database connection pool if not yet connected
func (bc *baseConnector) connect() error {
	if bc.db != nil {
		return nil
	}
	driverName := bc.config.Driver
	if bc.dialect != nil {
		driverName = bc.dialect.GetDriverName()
	}
	db, err := sql.Open(driverName, bc.config.DataSource)
	if err != nil {
		return fmt.Errorf("failed to open connection to DB: %v", err.Error())
	}
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return fmt.Errorf("failed to connect to database: %v", err)
	}
	bc.db = db
	return nil
}

func (bc *baseConnector) hasLock() bool {
	bc.lockMu.Lock()
	defer bc.lockMu.Unlock()
	return bc.lockConn != nil
}

func (bc *baseConnector) isMetadataReady() (bool, error) {
	if bc.dialect == nil {
		return false, nil
	}
	includeTenants := bc.config.GetTenantSelect() == ""
	expectedTables := 2
	if includeTenants {
		expectedTables = 3
	}
	expectedCount := expectedTables + metadataUpgradeColumns
	var count int
	if err := bc.db.QueryRow(bc.dialect.GetCheckInitTablesSQL(includeTenants)).Scan(&count); err != nil {
		return false, err
	}
	return count >= expectedCount, nil
}

// init initialises migrator by making sure proper schema/table and metadata columns are created
func (bc *baseConnector) init() error {
	if bc.initialised {
		return nil
	}
	if err := bc.connect(); err != nil {
		return err
	}

	// Fast path: if all metadata tables and upgrade columns already exist, mark initialised without acquiring the DB lock
	// or running DDL, so read-only calls (/health, versions, tenants, pending, status) never block behind an active migration.
	if bc.dialect != nil {
		ready, err := bc.isMetadataReady()
		if err != nil {
			return fmt.Errorf("could not check migrator metadata tables: %v", err)
		}
		if ready {
			bc.initialised = true
			return nil
		}
	}

	// Slow path (first startup or seamless schema upgrade): serialize metadata initialisation under the DB lock.
	if bc.dialect != nil && !bc.hasLock() {
		if err := bc.AcquireLock(); err != nil {
			return fmt.Errorf("could not acquire lock for initialisation: %v", err)
		}
		defer func() {
			if err := bc.ReleaseLock(); err != nil {
				common.LogError(bc.ctx, "Failed to release lock after initialisation: %v", err)
			}
		}()

		// Double-check after acquiring the lock in case another replica just finished initialising.
		ready, err := bc.isMetadataReady()
		if err != nil {
			return fmt.Errorf("could not check migrator metadata tables: %v", err)
		}
		if ready {
			bc.initialised = true
			return nil
		}
	}

	if err := bc.initMetadataInTx(); err != nil {
		return err
	}

	bc.initialised = true

	return nil
}

func (bc *baseConnector) initMetadataInTx() error {
	tx, err := bc.db.Begin()
	if err != nil {
		return fmt.Errorf("could not start DB transaction: %v", err)
	}
	finished := false
	defer func() {
		if !finished {
			_ = tx.Rollback()
		}
	}()

	// make sure migrator schema exists
	createSchema := bc.dialect.GetCreateSchemaSQL(migratorSchema)
	if _, err := tx.Exec(createSchema); err != nil {
		return fmt.Errorf("could not create migrator schema: %v", err)
	}

	// make sure migrations table exists
	createMigrationsTable := bc.dialect.GetCreateMigrationsTableSQL()
	if _, err := tx.Exec(createMigrationsTable); err != nil {
		return fmt.Errorf("could not create migrations table: %v", err)
	}

	// make sure versions table exists
	createVersionsTableSQLs := bc.dialect.GetCreateVersionsTableSQL()
	for _, createVersionsTableSQL := range createVersionsTableSQLs {
		if _, err := tx.Exec(createVersionsTableSQL); err != nil {
			return fmt.Errorf("could not create versions table: %v", err)
		}
	}

	// if using default migrator tenants table make sure it exists
	if bc.config.GetTenantSelect() == "" {
		createTenantsTable := bc.dialect.GetCreateTenantsTableSQL()
		if _, err := tx.Exec(createTenantsTable); err != nil {
			return fmt.Errorf("could not create default tenants table: %v", err)
		}
	}

	// seamlessly upgrade pre-1.5 metadata tables with status and error columns
	for _, upgradeSQL := range bc.dialect.GetUpgradeMetadataSQL() {
		if _, err := tx.Exec(upgradeSQL); err != nil {
			return fmt.Errorf("could not upgrade migrator metadata tables: %v", err)
		}
	}

	finished = true
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("could not commit transaction: %v", err)
	}

	return nil
}

func (bc *baseConnector) initOrPanic() {
	if err := bc.init(); err != nil {
		panic(fmt.Sprintf("Error initialising migrator: %v", err))
	}
}

func (bc *baseConnector) getLockRetryInterval() time.Duration {
	if bc.lockRetryInterval > 0 {
		return bc.lockRetryInterval
	}
	return defaultLockRetryInterval
}

// AcquireLock acquires a DB-level exclusive lock on a dedicated connection until ReleaseLock or Dispose is called
func (bc *baseConnector) AcquireLock() error {
	bc.lockMu.Lock()
	if bc.lockConn != nil {
		bc.lockMu.Unlock()
		return fmt.Errorf("lock is already held by this connector")
	}
	bc.lockMu.Unlock()

	if err := bc.connect(); err != nil {
		return err
	}

	timeout := bc.config.GetLockTimeout()
	deadline := time.Now().Add(timeout)

	conn, err := bc.db.Conn(bc.ctx)
	if err != nil {
		return fmt.Errorf("failed to obtain DB connection for lock: %v", err)
	}

	retryInterval := bc.getLockRetryInterval()
	for {
		acquired, err := bc.dialect.TryAcquireLock(bc.ctx, conn)
		if err != nil {
			_ = conn.Close()
			return fmt.Errorf("failed to acquire database lock: %v", err)
		}
		if acquired {
			bc.lockMu.Lock()
			if bc.lockConn != nil {
				bc.lockMu.Unlock()
				releaseCtx, cancel := context.WithTimeout(context.Background(), defaultLockReleaseTimeout)
				_ = bc.dialect.ReleaseLock(releaseCtx, conn)
				cancel()
				_ = conn.Close()
				return fmt.Errorf("lock is already held by this connector")
			}
			bc.lockConn = conn
			bc.lockMu.Unlock()
			common.LogDebug(bc.ctx, "Database lock acquired")
			return nil
		}

		remaining := time.Until(deadline)
		if remaining <= 0 {
			_ = conn.Close()
			return fmt.Errorf("timed out after %v waiting for database lock", timeout)
		}

		wait := retryInterval
		if remaining < wait {
			wait = remaining
		}
		timer := time.NewTimer(wait)
		select {
		case <-bc.ctx.Done():
			timer.Stop()
			_ = conn.Close()
			return fmt.Errorf("context canceled while waiting for database lock: %v", bc.ctx.Err())
		case <-timer.C:
		}
	}
}

// ReleaseLock releases the DB-level exclusive lock and closes the dedicated lock connection
func (bc *baseConnector) ReleaseLock() error {
	bc.lockMu.Lock()
	conn := bc.lockConn
	bc.lockConn = nil
	bc.lockMu.Unlock()

	if conn == nil {
		return nil
	}

	releaseCtx, cancel := context.WithTimeout(context.Background(), defaultLockReleaseTimeout)
	defer cancel()

	releaseErr := bc.dialect.ReleaseLock(releaseCtx, conn)
	closeErr := conn.Close()
	if releaseErr != nil {
		return fmt.Errorf("failed to release database lock: %v", releaseErr)
	}
	if closeErr != nil {
		return fmt.Errorf("failed to close lock connection: %v", closeErr)
	}
	common.LogDebug(bc.ctx, "Database lock released")
	return nil
}

// Dispose closes all resources allocated by connector
func (bc *baseConnector) Dispose() {
	if err := bc.ReleaseLock(); err != nil {
		common.LogError(bc.ctx, "Failed to release lock during dispose: %v", err)
	}
	if bc.db != nil {
		bc.db.Close()
	}
}

// getTenantSelectSQL returns SQL to be executed to list all DB tenants
func (bc *baseConnector) getTenantSelectSQL() string {
	var tenantSelectSQL string
	tenantSelect := bc.config.GetTenantSelect()
	if tenantSelect != "" {
		// Log warning if using deprecated field
		if bc.config.IsUsingDeprecatedTenantSelectSQL() {
			common.LogWarn(bc.ctx, "tenantSelectSQL is deprecated since v2025.1.0 and will be removed in v2027.0.0. Use tenantSelect instead.")
		}
		tenantSelectSQL = tenantSelect
	} else {
		tenantSelectSQL = bc.dialect.GetTenantSelectSQL()
	}
	return tenantSelectSQL
}

// GetTenants returns a list of all DB tenants
func (bc *baseConnector) GetTenants() []types.Tenant {
	bc.initOrPanic()

	tenantSelectSQL := bc.getTenantSelectSQL()

	tenants := []types.Tenant{}

	rows, err := bc.db.Query(tenantSelectSQL)
	if err != nil {
		panic(fmt.Sprintf("Could not query tenants: %v", err))
	}
	defer rows.Close()

	for rows.Next() {
		var name string
		if err = rows.Scan(&name); err != nil {
			panic(fmt.Sprintf("Could not read tenants: %v", err))
		}
		tenants = append(tenants, types.Tenant{Name: name})
	}

	return tenants
}

func (bc *baseConnector) GetVersions() []types.Version {
	bc.initOrPanic()

	versionsSelectSQL := bc.dialect.GetVersionsSelectSQL()

	rows, err := bc.db.Query(versionsSelectSQL)
	if err != nil {
		panic(fmt.Sprintf("Could not query versions: %v", err))
	}
	defer rows.Close()

	return bc.readVersions(rows)
}

func (bc *baseConnector) GetVersionsByFile(file string) []types.Version {
	bc.initOrPanic()

	versionsSelectSQL := bc.dialect.GetVersionsByFileSQL()

	rows, err := bc.db.Query(versionsSelectSQL, file)
	if err != nil {
		panic(fmt.Sprintf("Could not query versions: %v", err))
	}
	defer rows.Close()

	return bc.readVersions(rows)
}

func (bc *baseConnector) GetVersionByID(ID int32) (*types.Version, error) {
	bc.initOrPanic()

	versionsSelectSQL := bc.dialect.GetVersionByIDSQL()

	rows, err := bc.db.Query(versionsSelectSQL, ID)
	if err != nil {
		panic(fmt.Sprintf("Could not query versions: %v", err))
	}
	defer rows.Close()

	versions := bc.readVersions(rows)

	if len(versions) == 0 {
		return nil, fmt.Errorf("version not found ID: %v", ID)
	}

	return &versions[0], nil
}

func (bc *baseConnector) getVersionByIDInTx(tx *sql.Tx, ID int32) *types.Version {
	versionsSelectSQL := bc.dialect.GetVersionByIDSQL()

	rows, err := tx.Query(versionsSelectSQL, ID)
	if err != nil {
		panic(fmt.Sprintf("Could not query versions: %v", err))
	}
	defer rows.Close()

	versions := bc.readVersions(rows)

	// when running in transaction version must be found
	if len(versions) == 0 {
		panic(fmt.Sprintf("Version not found ID: %v", ID))
	}

	return &versions[0]
}

func (bc *baseConnector) readVersions(rows *sql.Rows) []types.Version {
	versions := []types.Version{}
	versionsMap := map[int64]*types.Version{}

	for rows.Next() {
		var (
			vid           int64
			vname         string
			vstatus       sql.NullString
			vcreated      time.Time
			mid           sql.NullInt64
			name          sql.NullString
			sourceDir     sql.NullString
			filename      sql.NullString
			migrationType sql.NullInt64
			schema        sql.NullString
			created       sql.NullTime
			contents      sql.NullString
			checksum      sql.NullString
			mstatus       sql.NullString
			merror        sql.NullString
		)

		if err := rows.Scan(&vid, &vname, &vstatus, &vcreated, &mid, &name, &sourceDir, &filename, &migrationType, &schema, &created, &contents, &checksum, &mstatus, &merror); err != nil {
			panic(fmt.Sprintf("Could not read versions: %v", err))
		}
		if versionsMap[vid] == nil {
			version := types.Version{
				ID:           int32(vid),
				Name:         vname,
				Status:       types.NormalizeVersionStatus(vstatus.String),
				Created:      graphql.Time{Time: vcreated},
				DBMigrations: []types.DBMigration{},
			}
			versionsMap[vid] = &version
		}

		version := versionsMap[vid]
		if mid.Valid {
			migration := types.Migration{
				Name:          name.String,
				SourceDir:     sourceDir.String,
				File:          filename.String,
				MigrationType: types.MigrationType(migrationType.Int64),
				Contents:      contents.String,
				CheckSum:      checksum.String,
			}
			version.DBMigrations = append(version.DBMigrations, types.DBMigration{
				Migration: migration,
				ID:        int32(mid.Int64),
				VersionID: int32(vid),
				Schema:    schema.String,
				Status:    types.NormalizeMigrationStatus(mstatus.String),
				Error:     merror.String,
				Created:   graphql.Time{Time: created.Time},
			})
		}
	}

	for _, v := range versionsMap {
		versions = append(versions, *v)
	}
	sort.Slice(versions, func(i, j int) bool {
		return versions[i].ID > versions[j].ID
	})
	return versions
}

func (bc *baseConnector) GetDBMigrationByID(ID int32) (*types.DBMigration, error) {
	bc.initOrPanic()

	query := bc.dialect.GetMigrationByIDSQL()

	rows, err := bc.db.Query(query, ID)
	if err != nil {
		panic(fmt.Sprintf("Could not query DB migrations: %v", err.Error()))
	}
	defer rows.Close()

	if !rows.Next() {
		return nil, fmt.Errorf("DB migration not found ID: %v", ID)
	}

	var (
		id            int64
		versionID     sql.NullInt64
		name          string
		sourceDir     string
		filename      string
		migrationType types.MigrationType
		schema        string
		created       time.Time
		contents      string
		checksum      string
		status        sql.NullString
		errMsg        sql.NullString
	)
	if err = rows.Scan(&id, &versionID, &name, &sourceDir, &filename, &migrationType, &schema, &created, &contents, &checksum, &status, &errMsg); err != nil {
		panic(fmt.Sprintf("Could not read DB migration: %v", err.Error()))
	}
	m := types.Migration{Name: name, SourceDir: sourceDir, File: filename, MigrationType: migrationType, Contents: contents, CheckSum: checksum}
	dbm := types.DBMigration{
		Migration: m,
		ID:        int32(id),
		VersionID: int32(versionID.Int64),
		Schema:    schema,
		Status:    types.NormalizeMigrationStatus(status.String),
		Error:     errMsg.String,
		Created:   graphql.Time{Time: created},
	}

	return &dbm, nil
}

// GetAppliedMigrations returns a list of all successfully applied DB migrations (excluding failed rows)
func (bc *baseConnector) GetAppliedMigrations() []types.DBMigration {
	bc.initOrPanic()

	query := bc.dialect.GetMigrationSelectSQL()

	dbMigrations := []types.DBMigration{}

	rows, err := bc.db.Query(query)
	if err != nil {
		panic(fmt.Sprintf("Could not query DB migrations: %v", err.Error()))
	}
	defer rows.Close()

	for rows.Next() {
		var (
			id            int64
			versionID     sql.NullInt64
			name          string
			sourceDir     string
			filename      string
			migrationType types.MigrationType
			schema        string
			created       time.Time
			contents      string
			checksum      string
			status        sql.NullString
			errMsg        sql.NullString
		)
		if err = rows.Scan(&id, &versionID, &name, &sourceDir, &filename, &migrationType, &schema, &created, &contents, &checksum, &status, &errMsg); err != nil {
			panic(fmt.Sprintf("Could not read DB migration: %v", err.Error()))
		}
		mdef := types.Migration{Name: name, SourceDir: sourceDir, File: filename, MigrationType: migrationType, Contents: contents, CheckSum: checksum}
		dbMigrations = append(dbMigrations, types.DBMigration{
			Migration: mdef,
			ID:        int32(id),
			VersionID: int32(versionID.Int64),
			Schema:    schema,
			Status:    types.NormalizeMigrationStatus(status.String),
			Error:     errMsg.String,
			Created:   graphql.Time{Time: created},
		})
	}
	return dbMigrations
}

func buildPlanForTenants(migrations []types.Migration, tenants []types.Tenant) []types.PlannedMigration {
	tenantSchemas := make([]string, 0, len(tenants))
	for _, t := range tenants {
		tenantSchemas = append(tenantSchemas, t.Name)
	}
	plan := make([]types.PlannedMigration, 0, len(migrations))
	for _, m := range migrations {
		var schemas []string
		if m.MigrationType == types.MigrationTypeTenantMigration || m.MigrationType == types.MigrationTypeTenantScript {
			schemas = tenantSchemas
		} else {
			schemas = []string{filepath.Base(m.SourceDir)}
		}
		plan = append(plan, types.PlannedMigration{Migration: m, Schemas: schemas})
	}
	return plan
}

func hasPlannedWork(plan []types.PlannedMigration) bool {
	for _, pm := range plan {
		if len(pm.Schemas) > 0 {
			return true
		}
	}
	return false
}

type plannedItem struct {
	planIdx   int
	migration types.Migration
}

type schemaTask struct {
	schema string
	items  []plannedItem
}

// splitPlanIntoSchemaTasks groups planned migrations by schema while preserving deterministic
// schema discovery order and exact source file ordering per schema.
func splitPlanIntoSchemaTasks(plan []types.PlannedMigration) ([]schemaTask, []schemaTask) {
	singleIndex := map[string]int{}
	tenantIndex := map[string]int{}
	var singleTasks []schemaTask
	var tenantTasks []schemaTask

	for planIdx, pm := range plan {
		if len(pm.Schemas) == 0 {
			continue
		}
		item := plannedItem{planIdx: planIdx, migration: pm.Migration}
		isTenant := pm.Migration.MigrationType == types.MigrationTypeTenantMigration || pm.Migration.MigrationType == types.MigrationTypeTenantScript
		for _, schema := range pm.Schemas {
			if isTenant {
				idx, exists := tenantIndex[schema]
				if !exists {
					idx = len(tenantTasks)
					tenantIndex[schema] = idx
					tenantTasks = append(tenantTasks, schemaTask{schema: schema})
				}
				tenantTasks[idx].items = append(tenantTasks[idx].items, item)
			} else {
				idx, exists := singleIndex[schema]
				if !exists {
					idx = len(singleTasks)
					singleIndex[schema] = idx
					singleTasks = append(singleTasks, schemaTask{schema: schema})
				}
				singleTasks[idx].items = append(singleTasks[idx].items, item)
			}
		}
	}
	return singleTasks, tenantTasks
}

func computeFinalVersionStatus(appliedTotal int32, failedCount int32) types.VersionStatus {
	if failedCount == 0 {
		return types.VersionStatusCompleted
	}
	if appliedTotal > 0 {
		return types.VersionStatusPartial
	}
	return types.VersionStatusFailed
}

func buildDryRunResults(versionName string, totalTenants int32, plan []types.PlannedMigration) (*types.Summary, *types.Version) {
	now := time.Now()
	summary := &types.Summary{
		Status:    types.VersionStatusCompleted,
		StartedAt: graphql.Time{Time: now},
		Tenants:   totalTenants,
	}
	version := &types.Version{
		Name:         versionName,
		Status:       types.VersionStatusCompleted,
		Created:      graphql.Time{Time: now},
		DBMigrations: []types.DBMigration{},
	}

	var syntheticID int32 = 1
	for _, pm := range plan {
		if len(pm.Schemas) == 0 {
			continue
		}
		m := pm.Migration
		for _, s := range pm.Schemas {
			version.DBMigrations = append(version.DBMigrations, types.DBMigration{
				Migration: m,
				ID:        syntheticID,
				Schema:    s,
				Status:    types.MigrationStatusApplied,
				Created:   graphql.Time{Time: now},
			})
			syntheticID++
		}
		switch m.MigrationType {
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
	summary.Duration = time.Since(now).Seconds()
	return summary, version
}

type migrationExecFailure struct {
	migration types.Migration
	schema    string
	err       error
}

// CreateVersion creates new DB version and applies passed migrations across all tenants
func (bc *baseConnector) CreateVersion(versionName string, action types.Action, migrations []types.Migration, dryRun bool) (*types.Summary, *types.Version) {
	if len(migrations) == 0 {
		return &types.Summary{
			Status:    types.VersionStatusCompleted,
			StartedAt: graphql.Time{Time: time.Now()},
			Duration:  0,
		}, nil
	}

	tenants := bc.GetTenants()
	plan := buildPlanForTenants(migrations, tenants)
	return bc.CreateVersionWithPlan(versionName, action, plan, int32(len(tenants)), dryRun)
}

// CreateVersionWithPlan creates a new DB version and executes each planned migration against its target schemas
func (bc *baseConnector) CreateVersionWithPlan(versionName string, action types.Action, plan []types.PlannedMigration, totalTenants int32, dryRun bool) (*types.Summary, *types.Version) {
	if !hasPlannedWork(plan) {
		return &types.Summary{
			Status:    types.VersionStatusCompleted,
			StartedAt: graphql.Time{Time: time.Now()},
			Duration:  0,
			Tenants:   totalTenants,
		}, nil
	}

	bc.initOrPanic()

	mode := bc.config.GetTransactionMode()
	if mode == config.TransactionModeVersion {
		if bc.config.GetTenantConcurrency() > 1 {
			common.LogWarn(bc.ctx, "tenantConcurrency=%d is ignored when transactionMode=version; use transactionMode=tenant or migration for parallel tenant execution", bc.config.GetTenantConcurrency())
		}
		return bc.createVersionSingleTx(versionName, action, plan, totalTenants, dryRun)
	}

	if dryRun {
		common.LogInfo(bc.ctx, "Running in dry-run mode (transactionMode=%s), skipping DB execution", mode)
		return buildDryRunResults(versionName, totalTenants, plan)
	}

	return bc.createVersionGranular(versionName, action, plan, totalTenants, mode)
}

func (bc *baseConnector) createVersionSingleTx(versionName string, action types.Action, plan []types.PlannedMigration, totalTenants int32, dryRun bool) (*types.Summary, *types.Version) {
	tx, err := bc.db.Begin()
	if err != nil {
		panic(fmt.Sprintf("Could not start transaction: %v", err.Error()))
	}

	var failedExec *migrationExecFailure
	committed := false
	defer func() {
		r := recover()
		if r == nil && failedExec == nil {
			if dryRun {
				common.LogInfo(bc.ctx, "Running in dry-run mode, calling rollback")
				_ = tx.Rollback()
			} else {
				common.LogInfo(bc.ctx, "Running %v, committing transaction", action)
				if err := tx.Commit(); err != nil {
					panic(fmt.Sprintf("Could not commit transaction: %v", err.Error()))
				}
				committed = true
			}
			return
		}
		if !committed {
			common.LogInfo(bc.ctx, "Recovered in CreateVersion. Transaction rollback.")
			_ = tx.Rollback()
		}
		if failedExec != nil {
			if !dryRun {
				bc.recordFailedAuditVersion(versionName, failedExec.migration, failedExec.schema, failedExec.err.Error())
			}
			panic(fmt.Sprintf("SQL migration %v failed with error: %v", failedExec.migration.File, failedExec.err.Error()))
		}
		panic(r)
	}()

	results, execFail := bc.applyPlanInTx(tx, versionName, action, totalTenants, plan)
	if execFail != nil {
		failedExec = execFail
		return nil, nil
	}
	version := bc.getVersionByIDInTx(tx, results.VersionID)

	return results, version
}

func (bc *baseConnector) insertVersionStandalone(versionName string, status types.VersionStatus) int32 {
	versionInsertSQL := bc.dialect.GetVersionInsertSQL()
	var versionID int64
	if bc.dialect.LastInsertIDSupported() {
		result, err := bc.db.Exec(versionInsertSQL, versionName, string(status))
		if err != nil {
			panic(fmt.Sprintf("Failed to create version record: %v", err.Error()))
		}
		versionID, err = result.LastInsertId()
		if err != nil {
			panic(fmt.Sprintf("Failed to read inserted version ID: %v", err.Error()))
		}
	} else {
		if err := bc.db.QueryRow(versionInsertSQL, versionName, string(status)).Scan(&versionID); err != nil {
			panic(fmt.Sprintf("Failed to create version record: %v", err.Error()))
		}
	}
	return int32(versionID)
}

func (bc *baseConnector) updateVersionStatusStandalone(versionID int32, status types.VersionStatus) {
	if _, err := bc.db.Exec(bc.dialect.GetVersionUpdateStatusSQL(), string(status), versionID); err != nil {
		common.LogError(bc.ctx, "Failed to update version %d status to %s: %v", versionID, status, err)
	}
}

func (bc *baseConnector) insertFailedMigrationStandalone(versionID int32, m types.Migration, schema string, errMsg string) {
	insertSQL := bc.dialect.GetMigrationInsertSQL()
	if _, err := bc.db.Exec(insertSQL, m.Name, m.SourceDir, m.File, m.MigrationType, schema, m.Contents, m.CheckSum, versionID, string(types.MigrationStatusFailed), errMsg); err != nil {
		common.LogError(bc.ctx, "Failed to record failed migration %s on schema %s: %v", m.File, schema, err)
	}
}

// recordFailedAuditVersion persists a standalone 'failed' version and migration row after a rolled-back
// version-mode transaction so operators can inspect the exact DB error via GraphQL versions and status.
func (bc *baseConnector) recordFailedAuditVersion(versionName string, m types.Migration, schema string, errMsg string) {
	versionInsertSQL := bc.dialect.GetVersionInsertSQL()
	var versionID int64
	if bc.dialect.LastInsertIDSupported() {
		res, err := bc.db.Exec(versionInsertSQL, versionName, string(types.VersionStatusFailed))
		if err != nil {
			common.LogWarn(bc.ctx, "Could not record failed audit version %s: %v", versionName, err)
			return
		}
		versionID, err = res.LastInsertId()
		if err != nil {
			common.LogWarn(bc.ctx, "Could not retrieve failed audit version ID for %s: %v", versionName, err)
			return
		}
	} else {
		if err := bc.db.QueryRow(versionInsertSQL, versionName, string(types.VersionStatusFailed)).Scan(&versionID); err != nil {
			common.LogWarn(bc.ctx, "Could not record failed audit version %s: %v", versionName, err)
			return
		}
	}
	bc.insertFailedMigrationStandalone(int32(versionID), m, schema, errMsg)
}

type schemaRunOutcome struct {
	schema    string
	isTenant  bool
	applied   []plannedItem
	failedMig *types.Migration
	failedErr error
}

func (bc *baseConnector) executeSchemaTask(versionID int32, action types.Action, mode string, task schemaTask, isTenant bool) schemaRunOutcome {
	outcome := schemaRunOutcome{schema: task.schema, isTenant: isTenant}
	if len(task.items) == 0 {
		return outcome
	}
	schemaPlaceHolder := bc.getSchemaPlaceHolder()
	insertMigrationSQL := bc.dialect.GetMigrationInsertSQL()

	if mode == config.TransactionModeTenant {
		tx, err := bc.db.Begin()
		if err != nil {
			m := task.items[0].migration
			outcome.failedMig = &m
			outcome.failedErr = fmt.Errorf("could not start transaction for schema %s: %w", task.schema, err)
			bc.insertFailedMigrationStandalone(versionID, m, task.schema, outcome.failedErr.Error())
			return outcome
		}

		var appliedInTx []plannedItem
		for _, item := range task.items {
			m := item.migration
			common.LogDebug(bc.ctx, "Applying migration type: %d, schema: %s, file: %s (mode=tenant)", m.MigrationType, task.schema, m.File)
			if action == types.ActionApply {
				contents := strings.ReplaceAll(m.Contents, schemaPlaceHolder, task.schema)
				if _, err := tx.Exec(contents); err != nil {
					_ = tx.Rollback()
					mCopy := m
					outcome.failedMig = &mCopy
					outcome.failedErr = err
					bc.insertFailedMigrationStandalone(versionID, mCopy, task.schema, err.Error())
					return outcome
				}
			}
			if _, err := tx.Exec(insertMigrationSQL, m.Name, m.SourceDir, m.File, m.MigrationType, task.schema, m.Contents, m.CheckSum, versionID, string(types.MigrationStatusApplied), ""); err != nil {
				_ = tx.Rollback()
				mCopy := m
				outcome.failedMig = &mCopy
				outcome.failedErr = fmt.Errorf("failed to record migration metadata: %w", err)
				bc.insertFailedMigrationStandalone(versionID, mCopy, task.schema, outcome.failedErr.Error())
				return outcome
			}
			appliedInTx = append(appliedInTx, item)
		}

		if err := tx.Commit(); err != nil {
			_ = tx.Rollback()
			last := task.items[len(task.items)-1].migration
			outcome.failedMig = &last
			outcome.failedErr = fmt.Errorf("could not commit transaction for schema %s: %w", task.schema, err)
			bc.insertFailedMigrationStandalone(versionID, last, task.schema, outcome.failedErr.Error())
			return outcome
		}
		outcome.applied = appliedInTx
		return outcome
	}

	// mode == config.TransactionModeMigration: one transaction per migration file per schema
	for _, item := range task.items {
		m := item.migration
		common.LogDebug(bc.ctx, "Applying migration type: %d, schema: %s, file: %s (mode=migration)", m.MigrationType, task.schema, m.File)
		tx, err := bc.db.Begin()
		if err != nil {
			mCopy := m
			outcome.failedMig = &mCopy
			outcome.failedErr = fmt.Errorf("could not start transaction: %w", err)
			bc.insertFailedMigrationStandalone(versionID, mCopy, task.schema, outcome.failedErr.Error())
			return outcome
		}

		if action == types.ActionApply {
			contents := strings.ReplaceAll(m.Contents, schemaPlaceHolder, task.schema)
			if _, err := tx.Exec(contents); err != nil {
				_ = tx.Rollback()
				mCopy := m
				outcome.failedMig = &mCopy
				outcome.failedErr = err
				bc.insertFailedMigrationStandalone(versionID, mCopy, task.schema, err.Error())
				return outcome
			}
		}

		if _, err := tx.Exec(insertMigrationSQL, m.Name, m.SourceDir, m.File, m.MigrationType, task.schema, m.Contents, m.CheckSum, versionID, string(types.MigrationStatusApplied), ""); err != nil {
			_ = tx.Rollback()
			mCopy := m
			outcome.failedMig = &mCopy
			outcome.failedErr = fmt.Errorf("failed to record migration metadata: %w", err)
			bc.insertFailedMigrationStandalone(versionID, mCopy, task.schema, outcome.failedErr.Error())
			return outcome
		}

		if err := tx.Commit(); err != nil {
			_ = tx.Rollback()
			mCopy := m
			outcome.failedMig = &mCopy
			outcome.failedErr = fmt.Errorf("could not commit transaction: %w", err)
			bc.insertFailedMigrationStandalone(versionID, mCopy, task.schema, outcome.failedErr.Error())
			return outcome
		}

		outcome.applied = append(outcome.applied, item)
	}
	return outcome
}

func aggregateOutcomesIntoSummary(summary *types.Summary, outcomes []schemaRunOutcome) *migrationExecFailure {
	seenTenantMigPlanIdx := map[int]bool{}
	seenTenantScriptPlanIdx := map[int]bool{}
	var firstFailure *migrationExecFailure

	for _, o := range outcomes {
		for _, item := range o.applied {
			m := item.migration
			switch m.MigrationType {
			case types.MigrationTypeSingleMigration:
				summary.SingleMigrations++
			case types.MigrationTypeSingleScript:
				summary.SingleScripts++
			case types.MigrationTypeTenantMigration:
				summary.TenantMigrationsTotal++
				if !seenTenantMigPlanIdx[item.planIdx] {
					seenTenantMigPlanIdx[item.planIdx] = true
					summary.TenantMigrations++
				}
			case types.MigrationTypeTenantScript:
				summary.TenantScriptsTotal++
				if !seenTenantScriptPlanIdx[item.planIdx] {
					seenTenantScriptPlanIdx[item.planIdx] = true
					summary.TenantScripts++
				}
			}
		}
		if o.failedMig != nil {
			summary.FailedMigrations++
			if o.isTenant {
				summary.FailedTenants++
			}
			if firstFailure == nil {
				firstFailure = &migrationExecFailure{
					migration: *o.failedMig,
					schema:    o.schema,
					err:       o.failedErr,
				}
			}
		}
	}

	summary.MigrationsGrandTotal = summary.SingleMigrations + summary.TenantMigrationsTotal
	summary.ScriptsGrandTotal = summary.SingleScripts + summary.TenantScriptsTotal
	summary.Status = computeFinalVersionStatus(summary.MigrationsGrandTotal+summary.ScriptsGrandTotal, summary.FailedMigrations)
	return firstFailure
}

func (bc *baseConnector) createVersionGranular(versionName string, action types.Action, plan []types.PlannedMigration, totalTenants int32, mode string) (*types.Summary, *types.Version) {
	startedAt := time.Now()
	versionID := bc.insertVersionStandalone(versionName, types.VersionStatusInProgress)

	singleTasks, tenantTasks := splitPlanIntoSchemaTasks(plan)
	var allOutcomes []schemaRunOutcome

	// Phase 1: Single-schema migrations always execute sequentially before tenant fan-out.
	singleFailed := false
	for _, task := range singleTasks {
		outcome := bc.executeSchemaTask(versionID, action, mode, task, false)
		allOutcomes = append(allOutcomes, outcome)
		if outcome.failedMig != nil {
			singleFailed = true
			break
		}
	}

	// Phase 2: Tenant migrations execute sequentially or in a bounded worker pool.
	if !singleFailed && len(tenantTasks) > 0 {
		stopOnFailure := bc.config.GetOnTenantFailure() == config.OnTenantFailureStop
		concurrency := bc.config.GetTenantConcurrency()
		if concurrency <= 1 || len(tenantTasks) == 1 {
			for _, task := range tenantTasks {
				outcome := bc.executeSchemaTask(versionID, action, mode, task, true)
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
						outcome := bc.executeSchemaTask(versionID, action, mode, tenantTasks[idx], true)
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
		StartedAt: graphql.Time{Time: startedAt},
		Tenants:   totalTenants,
	}
	firstFailure := aggregateOutcomesIntoSummary(summary, allOutcomes)
	summary.Duration = time.Since(startedAt).Seconds()

	bc.updateVersionStatusStandalone(versionID, summary.Status)

	version, err := bc.GetVersionByID(versionID)
	if err != nil {
		version = &types.Version{
			ID:           versionID,
			Name:         versionName,
			Status:       summary.Status,
			Created:      graphql.Time{Time: startedAt},
			DBMigrations: []types.DBMigration{},
		}
	}

	if firstFailure != nil && bc.config.GetOnTenantFailure() == config.OnTenantFailureStop {
		panic(fmt.Sprintf("SQL migration %v on schema %s failed with error: %v (version %d status: %s)", firstFailure.migration.File, firstFailure.schema, firstFailure.err.Error(), versionID, summary.Status))
	}

	return summary, version
}

// CreateTenant creates new tenant and applies passed tenant migrations
func (bc *baseConnector) CreateTenant(tenant string, versionName string, action types.Action, migrations []types.Migration, dryRun bool) (*types.Summary, *types.Version) {
	bc.initOrPanic()

	tenantInsertSQL := bc.getTenantInsertSQL()
	mode := bc.config.GetTransactionMode()

	if mode == config.TransactionModeMigration && !dryRun {
		createSchema := bc.dialect.GetCreateSchemaSQL(tenant)
		if _, err := bc.db.Exec(createSchema); err != nil {
			panic(fmt.Sprintf("Create schema failed: %v", err))
		}
		if _, err := bc.db.Exec(tenantInsertSQL, tenant); err != nil {
			panic(fmt.Sprintf("Failed to add tenant entry: %v", err))
		}
		plan := buildPlanForTenants(migrations, []types.Tenant{{Name: tenant}})
		if !hasPlannedWork(plan) {
			versionID := bc.insertVersionStandalone(versionName, types.VersionStatusCompleted)
			version, _ := bc.GetVersionByID(versionID)
			return &types.Summary{
				VersionID: versionID,
				Status:    types.VersionStatusCompleted,
				StartedAt: graphql.Time{Time: time.Now()},
				Tenants:   1,
			}, version
		}
		return bc.createVersionGranular(versionName, action, plan, 1, mode)
	}

	tx, err := bc.db.Begin()
	if err != nil {
		panic(fmt.Sprintf("Could not start transaction: %v", err.Error()))
	}

	var failedExec *migrationExecFailure
	committed := false
	defer func() {
		r := recover()
		if r == nil && failedExec == nil {
			if dryRun {
				common.LogInfo(bc.ctx, "Running in dry-run mode, calling rollback")
				_ = tx.Rollback()
			} else {
				common.LogInfo(bc.ctx, "Running %v action, committing transaction", action)
				if err := tx.Commit(); err != nil {
					panic(fmt.Sprintf("Could not commit transaction: %v", err.Error()))
				}
				committed = true
			}
			return
		}
		if !committed {
			common.LogInfo(bc.ctx, "Recovered in CreateTenant. Transaction rollback.")
			_ = tx.Rollback()
		}
		if failedExec != nil {
			if !dryRun {
				bc.recordFailedAuditVersion(versionName, failedExec.migration, failedExec.schema, failedExec.err.Error())
			}
			panic(fmt.Sprintf("SQL migration %v failed with error: %v", failedExec.migration.File, failedExec.err.Error()))
		}
		panic(r)
	}()

	createSchema := bc.dialect.GetCreateSchemaSQL(tenant)
	if _, err = tx.Exec(createSchema); err != nil {
		panic(fmt.Sprintf("Create schema failed: %v", err))
	}

	insert, err := bc.db.Prepare(tenantInsertSQL)
	if err != nil {
		panic(fmt.Sprintf("Could not create prepared statement: %v", err))
	}

	_, err = tx.Stmt(insert).Exec(tenant)
	if err != nil {
		panic(fmt.Sprintf("Failed to add tenant entry: %v", err))
	}

	tenantStruct := types.Tenant{Name: tenant}
	plan := buildPlanForTenants(migrations, []types.Tenant{tenantStruct})
	results, execFail := bc.applyPlanInTx(tx, versionName, action, 1, plan)
	if execFail != nil {
		failedExec = execFail
		return nil, nil
	}

	version := bc.getVersionByIDInTx(tx, results.VersionID)

	return results, version
}

// getTenantInsertSQL returns tenant insert SQL statement from configuration file
// or, if absent, returns default Dialect-specific migrator tenant insert SQL
func (bc *baseConnector) getTenantInsertSQL() string {
	var tenantInsertSQL string
	tenantInsert := bc.config.GetTenantInsert()
	if tenantInsert != "" {
		if bc.config.IsUsingDeprecatedTenantInsertSQL() {
			common.LogWarn(bc.ctx, "tenantInsertSQL is deprecated since v2025.1.0 and will be removed in v2027.0.0. Use tenantInsert instead.")
		}
		tenantInsertSQL = tenantInsert
	} else {
		tenantInsertSQL = bc.dialect.GetTenantInsertSQL()
	}
	return tenantInsertSQL
}

// getSchemaPlaceHolder returns a schema placeholder which is
// either the default one or overridden by user in config
func (bc *baseConnector) getSchemaPlaceHolder() string {
	var schemaPlaceHolder string
	if bc.config.SchemaPlaceHolder != "" {
		schemaPlaceHolder = bc.config.SchemaPlaceHolder
	} else {
		schemaPlaceHolder = defaultSchemaPlaceHolder
	}
	return schemaPlaceHolder
}

func (bc *baseConnector) applyPlanInTx(tx *sql.Tx, versionName string, action types.Action, totalTenants int32, plan []types.PlannedMigration) (*types.Summary, *migrationExecFailure) {
	results := &types.Summary{
		Status:    types.VersionStatusCompleted,
		StartedAt: graphql.Time{Time: time.Now()},
		Tenants:   totalTenants,
	}

	defer func() {
		results.Duration = time.Since(results.StartedAt.Time).Seconds()
		results.MigrationsGrandTotal = results.TenantMigrationsTotal + results.SingleMigrations
		results.ScriptsGrandTotal = results.TenantScriptsTotal + results.SingleScripts
	}()

	schemaPlaceHolder := bc.getSchemaPlaceHolder()

	var versionID int64
	versionInsertSQL := bc.dialect.GetVersionInsertSQL()
	versionInsert, err := bc.db.Prepare(versionInsertSQL)
	if err != nil {
		panic(fmt.Sprintf("Could not create prepared statement for version: %v", err))
	}
	stmt := tx.Stmt(versionInsert)
	if bc.dialect.LastInsertIDSupported() {
		result, _ := stmt.Exec(versionName, string(types.VersionStatusCompleted))
		versionID, _ = result.LastInsertId()
	} else {
		stmt.QueryRow(versionName, string(types.VersionStatusCompleted)).Scan(&versionID)
	}

	insertMigrationSQL := bc.dialect.GetMigrationInsertSQL()
	insert, err := bc.db.Prepare(insertMigrationSQL)
	if err != nil {
		panic(fmt.Sprintf("Could not create prepared statement for migration: %v", err))
	}

	for _, pm := range plan {
		if len(pm.Schemas) == 0 {
			continue
		}
		m := pm.Migration
		for _, s := range pm.Schemas {
			common.LogDebug(bc.ctx, "Applying migration type: %d, schema: %s, file: %s ", m.MigrationType, s, m.File)

			if action == types.ActionApply {
				contents := strings.Replace(m.Contents, schemaPlaceHolder, s, -1)
				if _, err = tx.Exec(contents); err != nil {
					return nil, &migrationExecFailure{migration: m, schema: s, err: err}
				}
			}

			if _, err = tx.Stmt(insert).Exec(m.Name, m.SourceDir, m.File, m.MigrationType, s, m.Contents, m.CheckSum, versionID, string(types.MigrationStatusApplied), ""); err != nil {
				panic(fmt.Sprintf("Failed to add migration entry: %v", err.Error()))
			}
		}

		if m.MigrationType == types.MigrationTypeSingleMigration {
			results.SingleMigrations++
		}
		if m.MigrationType == types.MigrationTypeSingleScript {
			results.SingleScripts++
		}
		if m.MigrationType == types.MigrationTypeTenantMigration {
			results.TenantMigrations++
			results.TenantMigrationsTotal += int32(len(pm.Schemas))
		}
		if m.MigrationType == types.MigrationTypeTenantScript {
			results.TenantScripts++
			results.TenantScriptsTotal += int32(len(pm.Schemas))
		}
	}

	results.VersionID = int32(versionID)

	return results, nil
}

// HealthCheck verifies database connectivity and ensures metadata tables are initialised
func (bc *baseConnector) HealthCheck() error {
	if !bc.initialised {
		return bc.init()
	}
	return bc.db.Ping()
}
