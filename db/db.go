package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/graph-gophers/graphql-go"

	"github.com/lukaszbudnik/migrator/v5/common"
	"github.com/lukaszbudnik/migrator/v5/config"
	"github.com/lukaszbudnik/migrator/v5/types"
)

// Connector interface abstracts all DB operations performed by migrator
type Connector interface {
	GetTenants(ctx context.Context) ([]types.Tenant, error)
	GetVersions(ctx context.Context) ([]types.Version, error)
	GetVersionsByFile(ctx context.Context, file string) ([]types.Version, error)
	GetVersionByID(ctx context.Context, ID int32) (*types.Version, error)
	GetDBMigrationByID(ctx context.Context, ID int32) (*types.DBMigration, error)
	GetAppliedMigrations(ctx context.Context) ([]types.DBMigration, error)
	CreateVersion(ctx context.Context, versionName string, action types.Action, migrations []types.Migration, dryRun bool) (*types.Summary, *types.Version, error)
	CreateVersionWithPlan(ctx context.Context, versionName string, action types.Action, plan []types.PlannedMigration, totalTenants int32, dryRun bool) (*types.Summary, *types.Version, error)
	ExecutePlan(ctx context.Context, versionName string, action types.Action, plan []types.PlannedMigration, totalTenants int32, dryRun bool, opts PlanOptions) (*types.Summary, *types.Version, error)
	CreateTenant(ctx context.Context, tenant string, versionName string, action types.Action, migrations []types.Migration, dryRun bool) (*types.Summary, *types.Version, error)
	AcquireLock(ctx context.Context) error
	ReleaseLock(ctx context.Context) error
	HealthCheck(ctx context.Context) error
	Dispose()
}

// baseConnector struct is a base struct for implementing DB specific dialects.
// Lock acquisition order: initMu -> initDDLMu -> connMu -> lockMu.
type baseConnector struct {
	config            *config.Config
	dialect           dialect
	initMu            sync.Mutex
	initDDLMu         sync.Mutex
	connMu            sync.RWMutex
	db                *sql.DB
	initialised       bool
	lockMu            sync.Mutex
	lockConn          *sql.Conn
	lockRetryInterval time.Duration
}

// Factory is a factory method for creating Connector instance
type Factory func(context.Context, *config.Config) (Connector, error)

// New constructs Connector instance based on the passed Config
func New(ctx context.Context, config *config.Config) (Connector, error) {
	if config == nil {
		return nil, fmt.Errorf("%w: config must not be nil", types.ErrInvalidConfig)
	}
	if config.Driver == "mongodb" {
		return newMongoDBConnector(ctx, config), nil
	}
	dialect, err := newDialect(config)
	if err != nil {
		return nil, err
	}
	connector := &baseConnector{config: config, dialect: dialect}
	return connector, nil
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

func normalizeCtx(ctx context.Context) context.Context {
	return common.NormalizeContext(ctx)
}

func (bc *baseConnector) isInitialised() bool {
	bc.connMu.RLock()
	defer bc.connMu.RUnlock()
	return bc.initialised
}

func (bc *baseConnector) markInitialised() {
	bc.connMu.Lock()
	bc.initialised = true
	bc.connMu.Unlock()
}

// getDB opens and verifies a database connection pool if not yet connected.
func (bc *baseConnector) getDB(ctx context.Context) (*sql.DB, error) {
	bc.connMu.RLock()
	sqlDB := bc.db
	bc.connMu.RUnlock()
	if sqlDB != nil {
		return sqlDB, nil
	}

	bc.connMu.Lock()
	defer bc.connMu.Unlock()
	if bc.db != nil {
		return bc.db, nil
	}

	driverName := bc.config.Driver
	if bc.dialect != nil {
		driverName = bc.dialect.GetDriverName()
	}
	opened, err := sql.Open(driverName, bc.config.DataSource)
	if err != nil {
		return nil, fmt.Errorf("failed to open connection to DB: %w", err)
	}
	if err := opened.PingContext(ctx); err != nil {
		_ = opened.Close()
		return nil, fmt.Errorf("failed to connect to database: %w", err)
	}
	bc.db = opened
	return opened, nil
}

func (bc *baseConnector) hasLock() bool {
	bc.lockMu.Lock()
	defer bc.lockMu.Unlock()
	return bc.lockConn != nil
}

func (bc *baseConnector) isMetadataReady(ctx context.Context, sqlDB *sql.DB) (bool, error) {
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
	if err := sqlDB.QueryRowContext(ctx, bc.dialect.GetCheckInitTablesSQL(includeTenants)).Scan(&count); err != nil {
		return false, err
	}
	return count >= expectedCount, nil
}

// init initialises migrator by making sure proper schema/table and metadata columns are created.
func (bc *baseConnector) init(ctx context.Context) (*sql.DB, error) {
	ctx = normalizeCtx(ctx)
	if bc.isInitialised() {
		return bc.getDB(ctx)
	}

	bc.initMu.Lock()
	defer bc.initMu.Unlock()

	if bc.isInitialised() {
		return bc.getDB(ctx)
	}

	sqlDB, err := bc.getDB(ctx)
	if err != nil {
		return nil, err
	}

	// Fast path: if all metadata tables and upgrade columns already exist, mark initialised without acquiring the DB lock
	// or running DDL, so read-only calls (/health, versions, tenants, pending, status) never block behind an active migration.
	if bc.dialect != nil {
		ready, err := bc.isMetadataReady(ctx, sqlDB)
		if err != nil {
			return nil, fmt.Errorf("could not check migrator metadata tables: %w", err)
		}
		if ready {
			bc.markInitialised()
			return sqlDB, nil
		}
	}

	// Slow path (first startup or seamless schema upgrade): serialize metadata initialisation under the DB lock.
	if bc.dialect != nil {
		bc.initDDLMu.Lock()
		if bc.hasLock() {
			err := bc.initMetadataInTx(ctx, sqlDB)
			bc.initDDLMu.Unlock()
			if err != nil {
				return nil, err
			}
			bc.markInitialised()
			return sqlDB, nil
		}
		bc.initDDLMu.Unlock()

		if err := bc.acquireLockCore(ctx); err != nil {
			return nil, fmt.Errorf("could not acquire lock for initialisation: %w", err)
		}
		defer func() {
			if err := bc.releaseLockCore(context.WithoutCancel(ctx)); err != nil {
				common.LogError(ctx, "Failed to release lock after initialisation: %v", err)
			}
		}()

		// Double-check after acquiring the lock in case another replica just finished initialising.
		ready, err := bc.isMetadataReady(ctx, sqlDB)
		if err != nil {
			return nil, fmt.Errorf("could not check migrator metadata tables: %w", err)
		}
		if ready {
			bc.markInitialised()
			return sqlDB, nil
		}
	}

	if err := bc.initMetadataInTx(ctx, sqlDB); err != nil {
		return nil, err
	}

	bc.markInitialised()
	return sqlDB, nil
}

func (bc *baseConnector) initMetadataInTx(ctx context.Context, sqlDB *sql.DB) error {
	tx, err := sqlDB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("could not start DB transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// make sure migrator schema exists
	createSchema, err := bc.dialect.GetCreateSchemaSQL(migratorSchema)
	if err != nil {
		return fmt.Errorf("could not build create schema SQL: %w", err)
	}
	if _, err := tx.ExecContext(ctx, createSchema); err != nil {
		return fmt.Errorf("could not create migrator schema: %w", err)
	}

	// make sure migrations table exists
	createMigrationsTable := bc.dialect.GetCreateMigrationsTableSQL()
	if _, err := tx.ExecContext(ctx, createMigrationsTable); err != nil {
		return fmt.Errorf("could not create migrations table: %w", err)
	}

	// make sure versions table exists
	createVersionsTableSQLs := bc.dialect.GetCreateVersionsTableSQL()
	for _, createVersionsTableSQL := range createVersionsTableSQLs {
		if _, err := tx.ExecContext(ctx, createVersionsTableSQL); err != nil {
			return fmt.Errorf("could not create versions table: %w", err)
		}
	}

	// if using default migrator tenants table make sure it exists
	if bc.config.GetTenantSelect() == "" {
		createTenantsTable := bc.dialect.GetCreateTenantsTableSQL()
		if _, err := tx.ExecContext(ctx, createTenantsTable); err != nil {
			return fmt.Errorf("could not create default tenants table: %w", err)
		}
	}

	// seamlessly upgrade pre-1.5 metadata tables with status and error columns
	for _, upgradeSQL := range bc.dialect.GetUpgradeMetadataSQL() {
		if _, err := tx.ExecContext(ctx, upgradeSQL); err != nil {
			return fmt.Errorf("could not upgrade migrator metadata tables: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("could not commit transaction: %w", err)
	}

	return nil
}

func (bc *baseConnector) getLockRetryInterval() time.Duration {
	if bc.lockRetryInterval > 0 {
		return bc.lockRetryInterval
	}
	return defaultLockRetryInterval
}

// AcquireLock acquires a DB-level exclusive lock on a dedicated connection until ReleaseLock or Dispose is called.
func (bc *baseConnector) AcquireLock(ctx context.Context) error {
	ctx = normalizeCtx(ctx)
	// Serialize behind any in-flight init() and check lock state without holding initMu during lock wait.
	bc.initMu.Lock()
	alreadyHeld := bc.hasLock()
	bc.initMu.Unlock()
	if alreadyHeld {
		return fmt.Errorf("%w: lock is already held by this connector", types.ErrLockAlreadyHeld)
	}
	return bc.acquireLockCore(ctx)
}

// retryLockUntilDeadline polls tryAcquire until it succeeds, fails, ctx is canceled,
// or the lock timeout deadline expires. If ctx carries an earlier common.LockDeadlineKey
// deadline, that shared deadline is honored so multi-layer waits share one LockTimeout budget.
func retryLockUntilDeadline(
	ctx context.Context,
	timeout time.Duration,
	retryInterval time.Duration,
	tryAcquire func() (bool, error),
) error {
	deadline := time.Now().Add(timeout)
	if shared, ok := ctx.Value(common.LockDeadlineKey{}).(time.Time); ok && shared.Before(deadline) {
		deadline = shared
	}

	for {
		acquired, err := tryAcquire()
		if err != nil {
			return err
		}
		if acquired {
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

func (bc *baseConnector) acquireLockCore(ctx context.Context) error {
	bc.lockMu.Lock()
	if bc.lockConn != nil {
		bc.lockMu.Unlock()
		return fmt.Errorf("%w: lock is already held by this connector", types.ErrLockAlreadyHeld)
	}
	bc.lockMu.Unlock()

	sqlDB, err := bc.getDB(ctx)
	if err != nil {
		return err
	}

	timeout := bc.config.GetLockTimeout()
	conn, err := sqlDB.Conn(ctx)
	if err != nil {
		return fmt.Errorf("failed to obtain DB connection for lock: %w", err)
	}

	err = retryLockUntilDeadline(ctx, timeout, bc.getLockRetryInterval(), func() (bool, error) {
		acquired, tryErr := bc.dialect.TryAcquireLock(ctx, conn)
		if tryErr != nil {
			return false, fmt.Errorf("failed to acquire database lock: %w", tryErr)
		}
		return acquired, nil
	})
	if err != nil {
		_ = conn.Close()
		return err
	}

	bc.lockMu.Lock()
	if bc.lockConn != nil {
		bc.lockMu.Unlock()
		releaseCtx, cancel := context.WithTimeout(context.Background(), defaultLockReleaseTimeout)
		_ = bc.dialect.ReleaseLock(releaseCtx, conn)
		cancel()
		_ = conn.Close()
		return fmt.Errorf("%w: lock is already held by this connector", types.ErrLockAlreadyHeld)
	}
	bc.lockConn = conn
	bc.lockMu.Unlock()
	common.LogDebug(ctx, "Database lock acquired")
	return nil
}

// ReleaseLock releases the DB-level exclusive lock and closes the dedicated lock connection.
func (bc *baseConnector) ReleaseLock(ctx context.Context) error {
	ctx = normalizeCtx(ctx)
	// Atomically wait for any in-flight initMetadataInTx() piggybacking on this held lock and take ownership of conn.
	bc.initDDLMu.Lock()
	conn := bc.takeLockConn()
	bc.initDDLMu.Unlock()
	return bc.releaseLockConn(ctx, conn)
}

func (bc *baseConnector) takeLockConn() *sql.Conn {
	bc.lockMu.Lock()
	conn := bc.lockConn
	bc.lockConn = nil
	bc.lockMu.Unlock()
	return conn
}

func (bc *baseConnector) releaseLockCore(ctx context.Context) error {
	return bc.releaseLockConn(ctx, bc.takeLockConn())
}

func (bc *baseConnector) releaseLockConn(ctx context.Context, conn *sql.Conn) error {
	if conn == nil {
		return nil
	}

	releaseCtx, cancel := context.WithTimeout(context.Background(), defaultLockReleaseTimeout)
	defer cancel()

	releaseErr := bc.dialect.ReleaseLock(releaseCtx, conn)
	closeErr := conn.Close()
	if releaseErr != nil {
		return fmt.Errorf("failed to release database lock: %w", releaseErr)
	}
	if closeErr != nil {
		return fmt.Errorf("failed to close lock connection: %w", closeErr)
	}
	common.LogDebug(ctx, "Database lock released")
	return nil
}

// Dispose closes all resources allocated by connector.
func (bc *baseConnector) Dispose() {
	disposeCtx := context.Background()
	if err := bc.ReleaseLock(disposeCtx); err != nil {
		common.LogError(disposeCtx, "Failed to release lock during dispose: %v", err)
	}
	bc.connMu.Lock()
	sqlDB := bc.db
	bc.db = nil
	bc.initialised = false
	bc.connMu.Unlock()
	if sqlDB != nil {
		_ = sqlDB.Close()
	}
}

// getTenantSelectSQL returns SQL to be executed to list all DB tenants
func (bc *baseConnector) getTenantSelectSQL(ctx context.Context) string {
	var tenantSelectSQL string
	tenantSelect := bc.config.GetTenantSelect()
	if tenantSelect != "" {
		// Log warning if using deprecated field
		if bc.config.IsUsingDeprecatedTenantSelectSQL() {
			common.LogWarn(ctx, "tenantSelectSQL is deprecated since v2025.1.0 and will be removed in v2027.0.0. Use tenantSelect instead.")
		}
		tenantSelectSQL = tenantSelect
	} else {
		tenantSelectSQL = bc.dialect.GetTenantSelectSQL()
	}
	return tenantSelectSQL
}

// GetTenants returns a list of all DB tenants
func (bc *baseConnector) GetTenants(ctx context.Context) ([]types.Tenant, error) {
	ctx = normalizeCtx(ctx)
	sqlDB, err := bc.init(ctx)
	if err != nil {
		return nil, fmt.Errorf("error initialising migrator: %w", err)
	}

	tenantSelectSQL := bc.getTenantSelectSQL(ctx)

	tenants := []types.Tenant{}

	rows, err := sqlDB.QueryContext(ctx, tenantSelectSQL)
	if err != nil {
		return nil, fmt.Errorf("could not query tenants: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var name string
		if err = rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("could not read tenants: %w", err)
		}
		tenants = append(tenants, types.Tenant{Name: name})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating tenants: %w", err)
	}

	return tenants, nil
}

func (bc *baseConnector) GetVersions(ctx context.Context) ([]types.Version, error) {
	ctx = normalizeCtx(ctx)
	sqlDB, err := bc.init(ctx)
	if err != nil {
		return nil, fmt.Errorf("error initialising migrator: %w", err)
	}

	versionsSelectSQL := bc.dialect.GetVersionsSelectSQL()

	rows, err := sqlDB.QueryContext(ctx, versionsSelectSQL)
	if err != nil {
		return nil, fmt.Errorf("could not query versions: %w", err)
	}
	defer rows.Close()

	return bc.readVersions(rows)
}

func (bc *baseConnector) GetVersionsByFile(ctx context.Context, file string) ([]types.Version, error) {
	ctx = normalizeCtx(ctx)
	sqlDB, err := bc.init(ctx)
	if err != nil {
		return nil, fmt.Errorf("error initialising migrator: %w", err)
	}

	versionsSelectSQL := bc.dialect.GetVersionsByFileSQL()

	rows, err := sqlDB.QueryContext(ctx, versionsSelectSQL, file)
	if err != nil {
		return nil, fmt.Errorf("could not query versions: %w", err)
	}
	defer rows.Close()

	return bc.readVersions(rows)
}

func (bc *baseConnector) GetVersionByID(ctx context.Context, ID int32) (*types.Version, error) {
	ctx = normalizeCtx(ctx)
	sqlDB, err := bc.init(ctx)
	if err != nil {
		return nil, fmt.Errorf("error initialising migrator: %w", err)
	}

	versionsSelectSQL := bc.dialect.GetVersionByIDSQL()

	rows, err := sqlDB.QueryContext(ctx, versionsSelectSQL, ID)
	if err != nil {
		return nil, fmt.Errorf("could not query versions: %w", err)
	}
	defer rows.Close()

	versions, err := bc.readVersions(rows)
	if err != nil {
		return nil, err
	}

	if len(versions) == 0 {
		return nil, fmt.Errorf("%w: version ID %v", types.ErrNotFound, ID)
	}

	return &versions[0], nil
}

func (bc *baseConnector) getVersionByIDInTx(ctx context.Context, tx *sql.Tx, ID int32) (*types.Version, error) {
	versionsSelectSQL := bc.dialect.GetVersionByIDSQL()

	rows, err := tx.QueryContext(ctx, versionsSelectSQL, ID)
	if err != nil {
		return nil, fmt.Errorf("could not query versions: %w", err)
	}
	defer rows.Close()

	versions, err := bc.readVersions(rows)
	if err != nil {
		return nil, err
	}

	// when running in transaction version must be found
	if len(versions) == 0 {
		return nil, fmt.Errorf("%w: version ID %v", types.ErrNotFound, ID)
	}

	return &versions[0], nil
}

func (bc *baseConnector) readVersions(rows *sql.Rows) ([]types.Version, error) {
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
			return nil, fmt.Errorf("could not read versions: %w", err)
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
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating versions: %w", err)
	}

	for _, v := range versionsMap {
		versions = append(versions, *v)
	}
	sort.Slice(versions, func(i, j int) bool {
		return versions[i].ID > versions[j].ID
	})
	return versions, nil
}

func (bc *baseConnector) GetDBMigrationByID(ctx context.Context, ID int32) (*types.DBMigration, error) {
	ctx = normalizeCtx(ctx)
	sqlDB, err := bc.init(ctx)
	if err != nil {
		return nil, fmt.Errorf("error initialising migrator: %w", err)
	}

	query := bc.dialect.GetMigrationByIDSQL()

	rows, err := sqlDB.QueryContext(ctx, query, ID)
	if err != nil {
		return nil, fmt.Errorf("could not query DB migrations: %w", err)
	}
	defer rows.Close()

	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("error iterating DB migrations: %w", err)
		}
		return nil, fmt.Errorf("%w: DB migration ID %v", types.ErrNotFound, ID)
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
		return nil, fmt.Errorf("could not read DB migration: %w", err)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating DB migrations: %w", err)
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
func (bc *baseConnector) GetAppliedMigrations(ctx context.Context) ([]types.DBMigration, error) {
	ctx = normalizeCtx(ctx)
	sqlDB, err := bc.init(ctx)
	if err != nil {
		return nil, fmt.Errorf("error initialising migrator: %w", err)
	}

	query := bc.dialect.GetMigrationSelectSQL()

	dbMigrations := []types.DBMigration{}

	rows, err := sqlDB.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("could not query DB migrations: %w", err)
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
			return nil, fmt.Errorf("could not read DB migration: %w", err)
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
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating DB migrations: %w", err)
	}
	return collapseActiveAppliedMigrations(dbMigrations), nil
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

func splitPlanIntoSchemaTasks(plan []types.PlannedMigration) (singleTasks []schemaTask, tenantTasks []schemaTask) {
	singleIdx := map[string]int{}
	tenantIdx := map[string]int{}

	for pIdx, pm := range plan {
		m := pm.Migration
		item := plannedItem{planIdx: pIdx, migration: m}
		isTenant := m.MigrationType == types.MigrationTypeTenantMigration || m.MigrationType == types.MigrationTypeTenantScript
		for _, s := range pm.Schemas {
			if isTenant {
				pos, ok := tenantIdx[s]
				if !ok {
					pos = len(tenantTasks)
					tenantIdx[s] = pos
					tenantTasks = append(tenantTasks, schemaTask{schema: s})
				}
				tenantTasks[pos].items = append(tenantTasks[pos].items, item)
			} else {
				pos, ok := singleIdx[s]
				if !ok {
					pos = len(singleTasks)
					singleIdx[s] = pos
					singleTasks = append(singleTasks, schemaTask{schema: s})
				}
				singleTasks[pos].items = append(singleTasks[pos].items, item)
			}
		}
	}
	return singleTasks, tenantTasks
}

func computeFinalVersionStatus(appliedTotal int32, failedTotal int32) types.VersionStatus {
	if failedTotal == 0 {
		return types.VersionStatusCompleted
	}
	if appliedTotal == 0 {
		return types.VersionStatusFailed
	}
	return types.VersionStatusPartial
}

func buildDryRunResults(versionName string, totalTenants int32, plan []types.PlannedMigration) (*types.Summary, *types.Version) {
	return buildDryRunResultsWithStatus(versionName, totalTenants, plan, types.MigrationStatusApplied)
}

func buildDryRunResultsWithStatus(versionName string, totalTenants int32, plan []types.PlannedMigration, rowStatus types.MigrationStatus) (*types.Summary, *types.Version) {
	now := time.Now()
	summary := &types.Summary{
		Status:    types.VersionStatusCompleted,
		StartedAt: graphql.Time{Time: now},
		Tenants:   totalTenants,
	}
	version := &types.Version{
		ID:           0,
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
				Status:    rowStatus,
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
func (bc *baseConnector) CreateVersion(ctx context.Context, versionName string, action types.Action, migrations []types.Migration, dryRun bool) (*types.Summary, *types.Version, error) {
	ctx = normalizeCtx(ctx)
	if len(migrations) == 0 {
		return &types.Summary{
			Status:    types.VersionStatusCompleted,
			StartedAt: graphql.Time{Time: time.Now()},
			Duration:  0,
		}, nil, nil
	}

	tenants, err := bc.GetTenants(ctx)
	if err != nil {
		return nil, nil, err
	}
	plan := buildPlanForTenants(migrations, tenants)
	return bc.CreateVersionWithPlan(ctx, versionName, action, plan, int32(len(tenants)), dryRun)
}

// CreateVersionWithPlan creates a new DB version and executes each planned migration against its target schemas
func (bc *baseConnector) CreateVersionWithPlan(ctx context.Context, versionName string, action types.Action, plan []types.PlannedMigration, totalTenants int32, dryRun bool) (*types.Summary, *types.Version, error) {
	return bc.ExecutePlan(ctx, versionName, action, plan, totalTenants, dryRun, PlanOptions{})
}

// ExecutePlan executes a migration plan with optional recovery settings (e.g., ContinueOnError for ActionUndo).
func (bc *baseConnector) ExecutePlan(ctx context.Context, versionName string, action types.Action, plan []types.PlannedMigration, totalTenants int32, dryRun bool, opts PlanOptions) (*types.Summary, *types.Version, error) {
	ctx = normalizeCtx(ctx)
	if !hasPlannedWork(plan) {
		return &types.Summary{
			Status:    types.VersionStatusCompleted,
			StartedAt: graphql.Time{Time: time.Now()},
			Duration:  0,
			Tenants:   totalTenants,
		}, nil, nil
	}

	sqlDB, err := bc.init(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("error initialising migrator: %w", err)
	}

	mode := bc.config.GetTransactionMode()
	if dryRun && (action == types.ActionUndo || mode != config.TransactionModeVersion) {
		common.LogInfo(ctx, "Running in dry-run mode (action=%v, transactionMode=%s), skipping DB execution", action, mode)
		summary, version := buildDryRunResultsWithStatus(versionName, totalTenants, plan, recordedStatusForAction(action))
		return summary, version, nil
	}

	if action == types.ActionUndo && opts.ContinueOnError {
		return bc.createVersionUndoContinueOnError(ctx, sqlDB, versionName, plan, totalTenants)
	}

	if mode == config.TransactionModeVersion {
		if bc.config.GetTenantConcurrency() > 1 {
			common.LogWarn(ctx, "tenantConcurrency=%d is ignored when transactionMode=version; use transactionMode=tenant or migration for parallel tenant execution", bc.config.GetTenantConcurrency())
		}
		return bc.createVersionSingleTx(ctx, sqlDB, versionName, action, plan, totalTenants, dryRun)
	}

	return bc.createVersionGranular(ctx, sqlDB, versionName, action, plan, totalTenants, mode)
}

func (bc *baseConnector) createVersionSingleTx(ctx context.Context, sqlDB *sql.DB, versionName string, action types.Action, plan []types.PlannedMigration, totalTenants int32, dryRun bool) (*types.Summary, *types.Version, error) {
	tx, err := sqlDB.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("could not start transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	results, execFail, err := bc.applyPlanInTx(ctx, sqlDB, tx, versionName, action, totalTenants, plan)
	if err != nil {
		return nil, nil, err
	}
	if execFail != nil {
		_ = tx.Rollback()
		if !dryRun {
			bc.recordFailedAuditVersion(ctx, sqlDB, versionName, execFail.migration, execFail.schema, execFail.err.Error())
		}
		return nil, nil, fmt.Errorf("SQL migration %v failed with error: %w", execFail.migration.File, execFail.err)
	}

	version, err := bc.getVersionByIDInTx(ctx, tx, results.VersionID)
	if err != nil {
		return nil, nil, err
	}

	if dryRun {
		common.LogInfo(ctx, "Running in dry-run mode, calling rollback")
		_ = tx.Rollback()
		return results, version, nil
	}

	common.LogInfo(ctx, "Running %v, committing transaction", action)
	if err := tx.Commit(); err != nil {
		return nil, nil, fmt.Errorf("could not commit transaction: %w", err)
	}
	return results, version, nil
}

func (bc *baseConnector) insertVersionStandalone(ctx context.Context, sqlDB *sql.DB, versionName string, status types.VersionStatus) (int32, error) {
	versionInsertSQL := bc.dialect.GetVersionInsertSQL()
	var versionID int64
	if bc.dialect.LastInsertIDSupported() {
		result, err := sqlDB.ExecContext(ctx, versionInsertSQL, versionName, string(status))
		if err != nil {
			return 0, fmt.Errorf("failed to create version record: %w", err)
		}
		versionID, err = result.LastInsertId()
		if err != nil {
			return 0, fmt.Errorf("failed to read inserted version ID: %w", err)
		}
	} else {
		if err := sqlDB.QueryRowContext(ctx, versionInsertSQL, versionName, string(status)).Scan(&versionID); err != nil {
			return 0, fmt.Errorf("failed to create version record: %w", err)
		}
	}
	return int32(versionID), nil
}

func (bc *baseConnector) updateVersionStatusStandalone(ctx context.Context, sqlDB *sql.DB, versionID int32, status types.VersionStatus) {
	auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultLockReleaseTimeout)
	defer cancel()
	if _, err := sqlDB.ExecContext(auditCtx, bc.dialect.GetVersionUpdateStatusSQL(), string(status), versionID); err != nil {
		common.LogError(ctx, "Failed to update version %d status to %s: %v", versionID, status, err)
	}
}

func (bc *baseConnector) insertFailedMigrationStandalone(ctx context.Context, sqlDB *sql.DB, versionID int32, m types.Migration, schema string, errMsg string) {
	auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultLockReleaseTimeout)
	defer cancel()
	insertSQL := bc.dialect.GetMigrationInsertSQL()
	if _, err := sqlDB.ExecContext(auditCtx, insertSQL, m.Name, m.SourceDir, m.File, m.MigrationType, schema, m.Contents, m.CheckSum, versionID, string(types.MigrationStatusFailed), errMsg); err != nil {
		common.LogError(ctx, "Failed to record failed migration %s on schema %s: %v", m.File, schema, err)
	}
}

// recordFailedAuditVersion persists a standalone 'failed' version and migration row after a rolled-back
// version-mode transaction so operators can inspect the exact DB error via GraphQL versions and status.
func (bc *baseConnector) recordFailedAuditVersion(ctx context.Context, sqlDB *sql.DB, versionName string, m types.Migration, schema string, errMsg string) {
	auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultLockReleaseTimeout)
	defer cancel()
	versionID, err := bc.insertVersionStandalone(auditCtx, sqlDB, versionName, types.VersionStatusFailed)
	if err != nil {
		common.LogWarn(ctx, "Could not record failed audit version %s: %v", versionName, err)
		return
	}
	bc.insertFailedMigrationStandalone(ctx, sqlDB, versionID, m, schema, errMsg)
}

type schemaRunOutcome struct {
	schema    string
	isTenant  bool
	applied   []plannedItem
	failedMig *types.Migration
	failedErr error
}

func (bc *baseConnector) execMigrationStepInTx(
	ctx context.Context,
	sqlDB *sql.DB,
	tx *sql.Tx,
	versionID int32,
	action types.Action,
	schema string,
	schemaPlaceHolder string,
	insertMigrationSQL string,
	m types.Migration,
	outcome *schemaRunOutcome,
) bool {
	if action == types.ActionApply || action == types.ActionUndo {
		contents := strings.ReplaceAll(m.Contents, schemaPlaceHolder, schema)
		if _, err := tx.ExecContext(ctx, contents); err != nil {
			_ = tx.Rollback()
			mCopy := m
			outcome.failedMig = &mCopy
			outcome.failedErr = err
			bc.insertFailedMigrationStandalone(ctx, sqlDB, versionID, mCopy, schema, err.Error())
			return false
		}
	}
	recordedStatus := recordedStatusForAction(action)
	if _, err := tx.ExecContext(ctx, insertMigrationSQL, m.Name, m.SourceDir, m.File, m.MigrationType, schema, m.Contents, m.CheckSum, versionID, string(recordedStatus), ""); err != nil {
		_ = tx.Rollback()
		mCopy := m
		outcome.failedMig = &mCopy
		outcome.failedErr = fmt.Errorf("failed to record migration metadata: %w", err)
		bc.insertFailedMigrationStandalone(ctx, sqlDB, versionID, mCopy, schema, outcome.failedErr.Error())
		return false
	}
	return true
}

func (bc *baseConnector) executeSchemaTask(ctx context.Context, sqlDB *sql.DB, versionID int32, action types.Action, mode string, task schemaTask, isTenant bool) schemaRunOutcome {
	outcome := schemaRunOutcome{schema: task.schema, isTenant: isTenant}
	if len(task.items) == 0 {
		return outcome
	}
	schemaPlaceHolder := bc.getSchemaPlaceHolder()
	insertMigrationSQL := bc.dialect.GetMigrationInsertSQL()

	if mode == config.TransactionModeTenant {
		if ctx.Err() != nil {
			return outcome
		}
		tx, err := sqlDB.BeginTx(ctx, nil)
		if err != nil {
			m := task.items[0].migration
			outcome.failedMig = &m
			outcome.failedErr = fmt.Errorf("could not start transaction for schema %s: %w", task.schema, err)
			bc.insertFailedMigrationStandalone(ctx, sqlDB, versionID, m, task.schema, outcome.failedErr.Error())
			return outcome
		}

		var appliedInTx []plannedItem
		for _, item := range task.items {
			if ctx.Err() != nil {
				_ = tx.Rollback()
				return outcome
			}
			m := item.migration
			common.LogDebug(ctx, "Applying migration type: %d, schema: %s, file: %s (mode=tenant)", m.MigrationType, task.schema, m.File)
			if !bc.execMigrationStepInTx(ctx, sqlDB, tx, versionID, action, task.schema, schemaPlaceHolder, insertMigrationSQL, m, &outcome) {
				return outcome
			}
			appliedInTx = append(appliedInTx, item)
		}

		if err := tx.Commit(); err != nil {
			_ = tx.Rollback()
			last := task.items[len(task.items)-1].migration
			outcome.failedMig = &last
			outcome.failedErr = fmt.Errorf("could not commit transaction for schema %s: %w", task.schema, err)
			bc.insertFailedMigrationStandalone(ctx, sqlDB, versionID, last, task.schema, outcome.failedErr.Error())
			return outcome
		}
		outcome.applied = appliedInTx
		return outcome
	}

	// mode == config.TransactionModeMigration: one transaction per migration file per schema
	for _, item := range task.items {
		if ctx.Err() != nil {
			return outcome
		}
		m := item.migration
		common.LogDebug(ctx, "Applying migration type: %d, schema: %s, file: %s (mode=migration)", m.MigrationType, task.schema, m.File)
		tx, err := sqlDB.BeginTx(ctx, nil)
		if err != nil {
			mCopy := m
			outcome.failedMig = &mCopy
			outcome.failedErr = fmt.Errorf("could not start transaction: %w", err)
			bc.insertFailedMigrationStandalone(ctx, sqlDB, versionID, mCopy, task.schema, outcome.failedErr.Error())
			return outcome
		}

		if !bc.execMigrationStepInTx(ctx, sqlDB, tx, versionID, action, task.schema, schemaPlaceHolder, insertMigrationSQL, m, &outcome) {
			return outcome
		}

		if err := tx.Commit(); err != nil {
			_ = tx.Rollback()
			mCopy := m
			outcome.failedMig = &mCopy
			outcome.failedErr = fmt.Errorf("could not commit transaction: %w", err)
			bc.insertFailedMigrationStandalone(ctx, sqlDB, versionID, mCopy, task.schema, outcome.failedErr.Error())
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

// runSchemaTasks executes Phase 1 (single-schema migrations sequentially)
// followed by Phase 2 (tenant migrations sequentially or in a bounded worker pool).
// Unstarted tasks skipped due to context cancellation are NOT fabricated as failed
// outcomes; instead ctxErr is returned so callers always surface ctx.Err().
func runSchemaTasks(
	ctx context.Context,
	singleTasks []schemaTask,
	tenantTasks []schemaTask,
	stopOnFailure bool,
	concurrency int,
	execFn func(task schemaTask, isTenant bool) schemaRunOutcome,
) (allOutcomes []schemaRunOutcome, singleFailed bool, ctxErr error) {
	// Phase 1: Single-schema migrations always execute sequentially before tenant fan-out.
	for _, task := range singleTasks {
		if err := ctx.Err(); err != nil {
			return allOutcomes, false, err
		}
		outcome := execFn(task, false)
		allOutcomes = append(allOutcomes, outcome)
		if outcome.failedMig != nil {
			return allOutcomes, true, ctx.Err()
		}
	}

	// Phase 2: Tenant migrations execute sequentially or in a bounded worker pool.
	if len(tenantTasks) == 0 {
		return allOutcomes, false, ctx.Err()
	}
	if concurrency <= 1 || len(tenantTasks) == 1 {
		for _, task := range tenantTasks {
			if err := ctx.Err(); err != nil {
				return allOutcomes, false, err
			}
			outcome := execFn(task, true)
			allOutcomes = append(allOutcomes, outcome)
			if outcome.failedMig != nil && stopOnFailure {
				break
			}
		}
		return allOutcomes, false, ctx.Err()
	}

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
				if stopFlag.Load() {
					return
				}
				if ctx.Err() != nil {
					stopFlag.Store(true)
					return
				}
				outcome := execFn(tenantTasks[idx], true)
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
	return allOutcomes, false, ctx.Err()
}

func adjustStatusForCancellation(summary *types.Summary, ctxErr error) {
	if ctxErr == nil || summary.Status != types.VersionStatusCompleted {
		return
	}
	if summary.MigrationsGrandTotal+summary.ScriptsGrandTotal > 0 {
		summary.Status = types.VersionStatusPartial
	} else {
		summary.Status = types.VersionStatusFailed
	}
}

type granularFinalizerConfig struct {
	versionID     int32
	versionName   string
	startedAt     time.Time
	totalTenants  int32
	outcomes      []schemaRunOutcome
	ctxErr        error
	returnFailErr bool
	driverLabel   string
	targetLabel   string
	updateStatus  func(types.VersionStatus)
	loadVersion   func(context.Context, int32) (*types.Version, error)
}

func finalizeGranularVersion(ctx context.Context, cfg granularFinalizerConfig) (*types.Summary, *types.Version, error) {
	summary := &types.Summary{
		VersionID: cfg.versionID,
		StartedAt: graphql.Time{Time: cfg.startedAt},
		Tenants:   cfg.totalTenants,
	}
	firstFailure := aggregateOutcomesIntoSummary(summary, cfg.outcomes)
	adjustStatusForCancellation(summary, cfg.ctxErr)
	summary.Duration = time.Since(cfg.startedAt).Seconds()

	cfg.updateStatus(summary.Status)

	readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultLockReleaseTimeout)
	version, err := cfg.loadVersion(readCtx, cfg.versionID)
	cancel()
	if err != nil {
		version = &types.Version{
			ID:           cfg.versionID,
			Name:         cfg.versionName,
			Status:       summary.Status,
			Created:      graphql.Time{Time: cfg.startedAt},
			DBMigrations: []types.DBMigration{},
		}
	}

	if cfg.ctxErr != nil {
		if firstFailure != nil && errors.Is(firstFailure.err, cfg.ctxErr) {
			return summary, version, fmt.Errorf("%s migration %v on %s %s failed with error: %w (version %d status: %s)", cfg.driverLabel, firstFailure.migration.File, cfg.targetLabel, firstFailure.schema, firstFailure.err, cfg.versionID, summary.Status)
		}
		return summary, version, fmt.Errorf("%s migration run canceled: %w (version %d status: %s)", cfg.driverLabel, cfg.ctxErr, cfg.versionID, summary.Status)
	}

	if firstFailure != nil && cfg.returnFailErr {
		return summary, version, fmt.Errorf("%s migration %v on %s %s failed with error: %w (version %d status: %s)", cfg.driverLabel, firstFailure.migration.File, cfg.targetLabel, firstFailure.schema, firstFailure.err, cfg.versionID, summary.Status)
	}

	return summary, version, nil
}

func (bc *baseConnector) createVersionGranular(ctx context.Context, sqlDB *sql.DB, versionName string, action types.Action, plan []types.PlannedMigration, totalTenants int32, mode string) (*types.Summary, *types.Version, error) {
	startedAt := time.Now()
	versionID, err := bc.insertVersionStandalone(ctx, sqlDB, versionName, types.VersionStatusInProgress)
	if err != nil {
		return nil, nil, err
	}

	stopOnFailure := bc.config.GetOnTenantFailure() == config.OnTenantFailureStop
	execTask := func(task schemaTask, isTenant bool) schemaRunOutcome {
		return bc.executeSchemaTask(ctx, sqlDB, versionID, action, mode, task, isTenant)
	}
	var (
		allOutcomes  []schemaRunOutcome
		singleFailed bool
		ctxErr       error
	)
	if action == types.ActionUndo {
		groups := splitPlanIntoPhaseGroups(plan)
		allOutcomes, singleFailed, ctxErr = runPhaseGroups(ctx, groups, stopOnFailure, bc.config.GetTenantConcurrency(), execTask)
	} else {
		singleTasks, tenantTasks := splitPlanIntoSchemaTasks(plan)
		allOutcomes, singleFailed, ctxErr = runSchemaTasks(ctx, singleTasks, tenantTasks, stopOnFailure, bc.config.GetTenantConcurrency(), execTask)
	}
	if ctxErr == nil {
		ctxErr = ctx.Err()
	}

	return finalizeGranularVersion(ctx, granularFinalizerConfig{
		versionID:     versionID,
		versionName:   versionName,
		startedAt:     startedAt,
		totalTenants:  totalTenants,
		outcomes:      allOutcomes,
		ctxErr:        ctxErr,
		returnFailErr: singleFailed || stopOnFailure,
		driverLabel:   "SQL",
		targetLabel:   "schema",
		updateStatus:  func(status types.VersionStatus) { bc.updateVersionStatusStandalone(ctx, sqlDB, versionID, status) },
		loadVersion:   bc.GetVersionByID,
	})
}

// CreateTenant creates new tenant and applies passed tenant migrations
func (bc *baseConnector) CreateTenant(ctx context.Context, tenant string, versionName string, action types.Action, migrations []types.Migration, dryRun bool) (*types.Summary, *types.Version, error) {
	ctx = normalizeCtx(ctx)
	sqlDB, err := bc.init(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("error initialising migrator: %w", err)
	}

	tenantInsertSQL := bc.getTenantInsertSQL(ctx)
	mode := bc.config.GetTransactionMode()

	if mode == config.TransactionModeMigration && !dryRun {
		createSchema, err := bc.dialect.GetCreateSchemaSQL(tenant)
		if err != nil {
			return nil, nil, err
		}
		if _, err := sqlDB.ExecContext(ctx, createSchema); err != nil {
			return nil, nil, fmt.Errorf("create schema failed: %w", err)
		}
		if _, err := sqlDB.ExecContext(ctx, tenantInsertSQL, tenant); err != nil {
			return nil, nil, fmt.Errorf("failed to add tenant entry: %w", err)
		}
		plan := buildPlanForTenants(migrations, []types.Tenant{{Name: tenant}})
		if !hasPlannedWork(plan) {
			versionID, err := bc.insertVersionStandalone(ctx, sqlDB, versionName, types.VersionStatusCompleted)
			if err != nil {
				return nil, nil, err
			}
			version, err := bc.GetVersionByID(ctx, versionID)
			if err != nil {
				return nil, nil, err
			}
			return &types.Summary{
				VersionID: versionID,
				Status:    types.VersionStatusCompleted,
				StartedAt: graphql.Time{Time: time.Now()},
				Tenants:   1,
			}, version, nil
		}
		return bc.createVersionGranular(ctx, sqlDB, versionName, action, plan, 1, mode)
	}

	createSchema, err := bc.dialect.GetCreateSchemaSQL(tenant)
	if err != nil {
		return nil, nil, err
	}

	tx, err := sqlDB.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("could not start transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err = tx.ExecContext(ctx, createSchema); err != nil {
		return nil, nil, fmt.Errorf("create schema failed: %w", err)
	}

	insert, err := sqlDB.PrepareContext(ctx, tenantInsertSQL)
	if err != nil {
		return nil, nil, fmt.Errorf("could not create prepared statement: %w", err)
	}
	defer insert.Close()

	txInsert := tx.StmtContext(ctx, insert)
	defer txInsert.Close()
	if _, err = txInsert.ExecContext(ctx, tenant); err != nil {
		return nil, nil, fmt.Errorf("failed to add tenant entry: %w", err)
	}

	tenantStruct := types.Tenant{Name: tenant}
	plan := buildPlanForTenants(migrations, []types.Tenant{tenantStruct})
	results, execFail, err := bc.applyPlanInTx(ctx, sqlDB, tx, versionName, action, 1, plan)
	if err != nil {
		return nil, nil, err
	}
	if execFail != nil {
		_ = tx.Rollback()
		if !dryRun {
			bc.recordFailedAuditVersion(ctx, sqlDB, versionName, execFail.migration, execFail.schema, execFail.err.Error())
		}
		return nil, nil, fmt.Errorf("SQL migration %v failed with error: %w", execFail.migration.File, execFail.err)
	}

	version, err := bc.getVersionByIDInTx(ctx, tx, results.VersionID)
	if err != nil {
		return nil, nil, err
	}

	if dryRun {
		common.LogInfo(ctx, "Running in dry-run mode, calling rollback")
		_ = tx.Rollback()
		return results, version, nil
	}

	common.LogInfo(ctx, "Running %v action, committing transaction", action)
	if err := tx.Commit(); err != nil {
		return nil, nil, fmt.Errorf("could not commit transaction: %w", err)
	}
	return results, version, nil
}

// getTenantInsertSQL returns tenant insert SQL statement from configuration file
// or, if absent, returns default Dialect-specific migrator tenant insert SQL
func (bc *baseConnector) getTenantInsertSQL(ctx context.Context) string {
	var tenantInsertSQL string
	tenantInsert := bc.config.GetTenantInsert()
	if tenantInsert != "" {
		if bc.config.IsUsingDeprecatedTenantInsertSQL() {
			common.LogWarn(ctx, "tenantInsertSQL is deprecated since v2025.1.0 and will be removed in v2027.0.0. Use tenantInsert instead.")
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

func (bc *baseConnector) applyPlanInTx(ctx context.Context, sqlDB *sql.DB, tx *sql.Tx, versionName string, action types.Action, totalTenants int32, plan []types.PlannedMigration) (*types.Summary, *migrationExecFailure, error) {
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
	versionInsert, err := sqlDB.PrepareContext(ctx, versionInsertSQL)
	if err != nil {
		return nil, nil, fmt.Errorf("could not create prepared statement for version: %w", err)
	}
	defer versionInsert.Close()

	stmt := tx.StmtContext(ctx, versionInsert)
	defer stmt.Close()
	if bc.dialect.LastInsertIDSupported() {
		result, err := stmt.ExecContext(ctx, versionName, string(types.VersionStatusCompleted))
		if err != nil {
			return nil, nil, fmt.Errorf("failed to create version record: %w", err)
		}
		versionID, err = result.LastInsertId()
		if err != nil {
			return nil, nil, fmt.Errorf("failed to read inserted version ID: %w", err)
		}
	} else {
		if err := stmt.QueryRowContext(ctx, versionName, string(types.VersionStatusCompleted)).Scan(&versionID); err != nil {
			return nil, nil, fmt.Errorf("failed to create version record: %w", err)
		}
	}

	insertMigrationSQL := bc.dialect.GetMigrationInsertSQL()
	insert, err := sqlDB.PrepareContext(ctx, insertMigrationSQL)
	if err != nil {
		return nil, nil, fmt.Errorf("could not create prepared statement for migration: %w", err)
	}
	defer insert.Close()

	txInsert := tx.StmtContext(ctx, insert)
	defer txInsert.Close()

	for _, pm := range plan {
		if len(pm.Schemas) == 0 {
			continue
		}
		m := pm.Migration
		for _, s := range pm.Schemas {
			common.LogDebug(ctx, "Applying migration type: %d, schema: %s, file: %s ", m.MigrationType, s, m.File)

			if action == types.ActionApply || action == types.ActionUndo {
				contents := strings.Replace(m.Contents, schemaPlaceHolder, s, -1)
				if _, err = tx.ExecContext(ctx, contents); err != nil {
					return nil, &migrationExecFailure{migration: m, schema: s, err: err}, nil
				}
			}

			if _, err = txInsert.ExecContext(ctx, m.Name, m.SourceDir, m.File, m.MigrationType, s, m.Contents, m.CheckSum, versionID, string(recordedStatusForAction(action)), ""); err != nil {
				return nil, nil, fmt.Errorf("failed to add migration entry: %w", err)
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

	return results, nil, nil
}

// HealthCheck verifies database connectivity and ensures metadata tables are initialised
func (bc *baseConnector) HealthCheck(ctx context.Context) error {
	ctx = normalizeCtx(ctx)
	bc.connMu.RLock()
	initDone := bc.initialised
	sqlDB := bc.db
	bc.connMu.RUnlock()
	if !initDone || sqlDB == nil {
		_, err := bc.init(ctx)
		return err
	}
	return sqlDB.PingContext(ctx)
}
