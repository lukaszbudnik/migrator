package db

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/lukaszbudnik/migrator/v2027/config"
	"github.com/lukaszbudnik/migrator/v2027/types"
	"github.com/stretchr/testify/assert"
)

func expectInitSlowPathLock(mock sqlmock.Sqlmock) {
	mock.ExpectQuery("select .*information_schema.tables").WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(0))
	mock.ExpectQuery(`select pg_try_advisory_lock\(\$1\)`).WithArgs(migratorAdvisoryLockID).WillReturnRows(sqlmock.NewRows([]string{"pg_try_advisory_lock"}).AddRow(true))
	mock.ExpectQuery("select .*information_schema.tables").WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(0))
}

func expectInitSlowPathUnlock(mock sqlmock.Sqlmock) {
	mock.ExpectQuery(`select pg_advisory_unlock\(\$1\)`).WithArgs(migratorAdvisoryLockID).WillReturnRows(sqlmock.NewRows([]string{"pg_advisory_unlock"}).AddRow(true))
}

func TestInitCannotBeginTransactionError(t *testing.T) {
	db, mock, err := sqlmock.New()
	assert.Nil(t, err)

	config := &config.Config{}
	config.Driver = "sqlmock"
	connector := baseConnector{config: config, dialect: nil, db: db, initialised: false}

	mock.ExpectBegin().WillReturnError(errors.New("trouble maker"))

	_, initErr := connector.init(context.Background())

	assert.NotNil(t, initErr)
	assert.Contains(t, initErr.Error(), "could not start DB transaction: trouble maker")

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("there were unfulfilled expectations: %s", err)
	}
}

func TestInitCannotCreateMigratorSchema(t *testing.T) {
	db, mock, err := sqlmock.New()
	assert.Nil(t, err)

	config := &config.Config{}
	config.Driver = "postgres"
	dialect, err := newDialect(config)
	assert.Nil(t, err)
	connector := baseConnector{config: config, dialect: dialect, db: db, initialised: false}

	expectInitSlowPathLock(mock)
	mock.ExpectBegin()
	// don't have to provide full SQL here - patterns at work
	mock.ExpectExec("create schema").WillReturnError(errors.New("trouble maker"))
	mock.ExpectRollback()
	expectInitSlowPathUnlock(mock)

	_, initErr := connector.init(context.Background())

	assert.NotNil(t, initErr)
	assert.Contains(t, initErr.Error(), "could not create migrator schema: trouble maker")
	assert.False(t, connector.initialised)

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("there were unfulfilled expectations: %s", err)
	}
}

func TestInitCannotCreateMigratorMigrationsTable(t *testing.T) {
	db, mock, err := sqlmock.New()
	assert.Nil(t, err)

	config := &config.Config{}
	config.Driver = "postgres"
	dialect, err := newDialect(config)
	assert.Nil(t, err)
	connector := baseConnector{config: config, dialect: dialect, db: db, initialised: false}

	expectInitSlowPathLock(mock)
	mock.ExpectBegin()
	// don't have to provide full SQL here - patterns at work
	mock.ExpectExec("create schema").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("create table").WillReturnError(errors.New("trouble maker"))
	mock.ExpectRollback()
	expectInitSlowPathUnlock(mock)

	_, initErr := connector.init(context.Background())

	assert.NotNil(t, initErr)
	assert.Contains(t, initErr.Error(), "could not create migrations table: trouble maker")
	assert.False(t, connector.initialised)

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("there were unfulfilled expectations: %s", err)
	}
}

func TestInitCannotCreateMigratorVersionsTable(t *testing.T) {
	db, mock, err := sqlmock.New()
	assert.Nil(t, err)

	config := &config.Config{}
	config.Driver = "postgres"
	dialect, err := newDialect(config)
	assert.Nil(t, err)
	connector := baseConnector{config: config, dialect: dialect, db: db, initialised: false}

	expectInitSlowPathLock(mock)
	mock.ExpectBegin()
	// don't have to provide full SQL here - patterns at work
	mock.ExpectExec("create schema").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("create table").WillReturnResult(sqlmock.NewResult(0, 0))
	// create versions table is a script
	mock.ExpectExec("begin").WillReturnError(errors.New("trouble maker"))
	mock.ExpectRollback()
	expectInitSlowPathUnlock(mock)

	_, initErr := connector.init(context.Background())

	assert.NotNil(t, initErr)
	assert.Contains(t, initErr.Error(), "could not create versions table: trouble maker")
	assert.False(t, connector.initialised)

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("there were unfulfilled expectations: %s", err)
	}
}

func TestInitCannotCreateMigratorTenantsTable(t *testing.T) {
	db, mock, err := sqlmock.New()
	assert.Nil(t, err)

	config := &config.Config{}
	config.Driver = "postgres"
	dialect, err := newDialect(config)
	assert.Nil(t, err)
	connector := baseConnector{config: config, dialect: dialect, db: db, initialised: false}

	expectInitSlowPathLock(mock)
	mock.ExpectBegin()
	// don't have to provide full SQL here - patterns at work
	mock.ExpectExec("create schema").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("create table").WillReturnResult(sqlmock.NewResult(0, 0))
	// create versions table is a script
	mock.ExpectExec("begin").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("create table").WillReturnError(errors.New("trouble maker"))
	mock.ExpectRollback()
	expectInitSlowPathUnlock(mock)

	_, initErr := connector.init(context.Background())

	assert.NotNil(t, initErr)
	assert.Contains(t, initErr.Error(), "could not create default tenants table: trouble maker")
	assert.False(t, connector.initialised)

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("there were unfulfilled expectations: %s", err)
	}
}

func TestInitCannotCommitTransaction(t *testing.T) {
	db, mock, err := sqlmock.New()
	assert.Nil(t, err)

	config := &config.Config{}
	config.Driver = "postgres"
	dialect, err := newDialect(config)
	assert.Nil(t, err)
	connector := baseConnector{config: config, dialect: dialect, db: db, initialised: false}

	expectInitSlowPathLock(mock)
	mock.ExpectBegin()
	// don't have to provide full SQL here - patterns at work
	mock.ExpectExec("create schema").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("create table").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("begin").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("create table").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("alter table").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectCommit().WillReturnError(errors.New("trouble maker"))
	expectInitSlowPathUnlock(mock)

	_, initErr := connector.init(context.Background())

	assert.NotNil(t, initErr)
	assert.Contains(t, initErr.Error(), "could not commit transaction: trouble maker")
	assert.False(t, connector.initialised)

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("there were unfulfilled expectations: %s", err)
	}
}

func TestInitFastPathSkipsLockAndTxWhenMetadataReady(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	assert.Nil(t, err)

	cfg := &config.Config{Driver: "postgres"}
	d, err := newDialect(cfg)
	assert.Nil(t, err)
	connector := baseConnector{config: cfg, dialect: d, db: sqlDB, initialised: false}

	// All 3 metadata tables + 3 status/error columns already exist -> no lock, no transaction, no DDL
	mock.ExpectQuery("select .*information_schema.tables").WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(6))

	_, initErr := connector.init(context.Background())
	assert.Nil(t, initErr)
	assert.True(t, connector.initialised)
	assert.Nil(t, mock.ExpectationsWereMet())
}

func TestInitDoubleCheckSkipsDDLAfterLockAcquired(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	assert.Nil(t, err)

	cfg := &config.Config{Driver: "postgres"}
	d, err := newDialect(cfg)
	assert.Nil(t, err)
	connector := baseConnector{config: cfg, dialect: d, db: sqlDB, initialised: false}

	// First check returns 0; another replica finishes while we wait for lock; second check returns 6
	mock.ExpectQuery("select .*information_schema.tables").WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(0))
	mock.ExpectQuery(`select pg_try_advisory_lock\(\$1\)`).WithArgs(migratorAdvisoryLockID).WillReturnRows(sqlmock.NewRows([]string{"pg_try_advisory_lock"}).AddRow(true))
	mock.ExpectQuery("select .*information_schema.tables").WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(6))
	expectInitSlowPathUnlock(mock)

	_, initErr := connector.init(context.Background())
	assert.Nil(t, initErr)
	assert.True(t, connector.initialised)
	assert.Nil(t, mock.ExpectationsWereMet())
}

func TestInitUsesAlreadyHeldLockAndSkipsTenantsTableWithCustomTenantSelect(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	assert.Nil(t, err)
	defer sqlDB.Close()

	cfg := &config.Config{
		Driver:       "postgres",
		TenantSelect: "select name from global.customers",
	}
	d, err := newDialect(cfg)
	assert.Nil(t, err)
	connector := baseConnector{config: cfg, dialect: d, db: sqlDB, initialised: false}

	// Acquire lock first (as coordinator does before CreateVersion)
	mock.ExpectQuery(`select pg_try_advisory_lock\(\$1\)`).WithArgs(migratorAdvisoryLockID).WillReturnRows(sqlmock.NewRows([]string{"pg_try_advisory_lock"}).AddRow(true))
	assert.Nil(t, connector.AcquireLock(context.Background()))

	// init() sees lock already held -> does NOT re-acquire or release lock, and does NOT create migrator_tenants
	mock.ExpectQuery("select .*information_schema.tables").WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(0))
	mock.ExpectBegin()
	mock.ExpectExec("create schema").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("create table").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("begin").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("alter table").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectCommit()

	_, initErr := connector.init(context.Background())
	assert.Nil(t, initErr)
	assert.True(t, connector.initialised)
	assert.True(t, connector.hasLock(), "caller's lock must remain held after init()")

	mock.ExpectQuery(`select pg_advisory_unlock\(\$1\)`).WithArgs(migratorAdvisoryLockID).WillReturnRows(sqlmock.NewRows([]string{"pg_advisory_unlock"}).AddRow(true))
	assert.Nil(t, connector.ReleaseLock(context.Background()))
	assert.Nil(t, mock.ExpectationsWereMet())
}

func TestGetTenantsError(t *testing.T) {
	db, mock, err := sqlmock.New()
	assert.Nil(t, err)

	config := &config.Config{}
	config.Driver = "postgres"
	dialect, err := newDialect(config)
	assert.Nil(t, err)
	connector := baseConnector{config: config, dialect: dialect, db: db, initialised: true}

	// don't have to provide full SQL here - patterns at work
	mock.ExpectQuery("select").WillReturnError(errors.New("trouble maker"))

	tenants, err := connector.GetTenants(context.Background())
	assert.Nil(t, tenants)
	assert.EqualError(t, err, "could not query tenants: trouble maker")

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("there were unfulfilled expectations: %s", err)
	}
}

func TestGetAppliedMigrationsError(t *testing.T) {
	db, mock, err := sqlmock.New()
	assert.Nil(t, err)

	config := &config.Config{}
	config.Driver = "postgres"
	dialect, err := newDialect(config)
	assert.Nil(t, err)
	connector := baseConnector{config: config, dialect: dialect, db: db, initialised: true}

	// don't have to provide full SQL here - patterns at work
	mock.ExpectQuery("select").WillReturnError(errors.New("trouble maker"))

	applied, err := connector.GetAppliedMigrations(context.Background())
	assert.Nil(t, applied)
	assert.EqualError(t, err, "could not query DB migrations: trouble maker")

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("there were unfulfilled expectations: %s", err)
	}
}

func TestCreateVersionTransactionBeginError(t *testing.T) {
	db, mock, err := sqlmock.New()
	assert.Nil(t, err)

	config := &config.Config{}
	config.Driver = "postgres"
	dialect, err := newDialect(config)
	assert.Nil(t, err)
	connector := baseConnector{config: config, dialect: dialect, db: db, initialised: true}

	rows := sqlmock.NewRows([]string{"name"}).AddRow("tenantname")
	mock.ExpectQuery("select").WillReturnRows(rows)
	mock.ExpectBegin().WillReturnError(errors.New("trouble maker tx.Begin()"))

	t1 := time.Now().UnixNano()
	tenant1 := types.Migration{Name: fmt.Sprintf("%v.sql", t1), SourceDir: "tenants", File: fmt.Sprintf("tenants/%v.sql", t1), MigrationType: types.MigrationTypeTenantMigration, Contents: "insert into {schema}.settings values (456, '456') "}
	migrationsToApply := []types.Migration{tenant1}

	_, _, err = connector.CreateVersion(context.Background(), "commit-sha", types.ActionApply, migrationsToApply, false)
	assert.EqualError(t, err, "could not start transaction: trouble maker tx.Begin()")

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("there were unfulfilled expectations: %s", err)
	}
}

func TestCreateVersionInsertVersionPreparedStatementError(t *testing.T) {
	db, mock, err := sqlmock.New()
	assert.Nil(t, err)

	config := &config.Config{}
	config.Driver = "postgres"
	dialect, err := newDialect(config)
	assert.Nil(t, err)
	connector := baseConnector{config: config, dialect: dialect, db: db, initialised: true}

	tenants := sqlmock.NewRows([]string{"name"}).AddRow("tenantname")
	mock.ExpectQuery("select").WillReturnRows(tenants)
	mock.ExpectBegin()
	mock.ExpectPrepare("insert into").WillReturnError(errors.New("trouble maker"))
	mock.ExpectRollback()

	t1 := time.Now().UnixNano()
	tenant1 := types.Migration{Name: fmt.Sprintf("%v.sql", t1), SourceDir: "tenants", File: fmt.Sprintf("tenants/%v.sql", t1), MigrationType: types.MigrationTypeTenantMigration, Contents: "insert into {schema}.settings values (456, '456') "}
	migrationsToApply := []types.Migration{tenant1}

	_, _, err = connector.CreateVersion(context.Background(), "commit-sha", types.ActionApply, migrationsToApply, false)
	assert.EqualError(t, err, "could not create prepared statement for version: trouble maker")

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("there were unfulfilled expectations: %s", err)
	}
}

func TestCreateVersionInsertMigrationPreparedStatementError(t *testing.T) {
	db, mock, err := sqlmock.New()
	assert.Nil(t, err)

	config := &config.Config{}
	config.Driver = "postgres"
	dialect, err := newDialect(config)
	assert.Nil(t, err)
	connector := baseConnector{config: config, dialect: dialect, db: db, initialised: true}

	tenants := sqlmock.NewRows([]string{"name"}).AddRow("tenantname")
	mock.ExpectQuery("select").WillReturnRows(tenants)
	mock.ExpectBegin()
	// version
	mock.ExpectPrepare("insert into migrator.migrator_versions")
	mock.ExpectPrepare("insert into migrator.migrator_versions").ExpectQuery().WithArgs("commit-sha", "completed").WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(0))
	// migration
	mock.ExpectPrepare("insert into migrator.migrator_migrations").WillReturnError(errors.New("trouble maker"))
	mock.ExpectRollback()

	t1 := time.Now().UnixNano()
	tenant1 := types.Migration{Name: fmt.Sprintf("%v.sql", t1), SourceDir: "tenants", File: fmt.Sprintf("tenants/%v.sql", t1), MigrationType: types.MigrationTypeTenantMigration, Contents: "insert into {schema}.settings values (456, '456') "}
	migrationsToApply := []types.Migration{tenant1}

	_, _, err = connector.CreateVersion(context.Background(), "commit-sha", types.ActionApply, migrationsToApply, false)
	assert.EqualError(t, err, "could not create prepared statement for migration: trouble maker")

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("there were unfulfilled expectations: %s", err)
	}
}

func TestCreateVersionMigrationSQLError(t *testing.T) {
	db, mock, err := sqlmock.New()
	assert.Nil(t, err)

	config := &config.Config{}
	config.Driver = "postgres"
	dialect, err := newDialect(config)
	assert.Nil(t, err)
	connector := baseConnector{config: config, dialect: dialect, db: db, initialised: true}

	t1 := time.Now().UnixNano()
	tenant1 := types.Migration{Name: fmt.Sprintf("%v.sql", t1), SourceDir: "tenants", File: fmt.Sprintf("tenants/%v.sql", t1), MigrationType: types.MigrationTypeTenantMigration, Contents: "insert into {schema}.settings values (456, '456') "}
	migrationsToApply := []types.Migration{tenant1}

	tenants := sqlmock.NewRows([]string{"name"}).AddRow("tenantname")
	mock.ExpectQuery("select").WillReturnRows(tenants)
	mock.ExpectBegin()
	// version
	mock.ExpectPrepare("insert into migrator.migrator_versions")
	mock.ExpectPrepare("insert into migrator.migrator_versions").ExpectQuery().WithArgs("commit-sha", "completed").WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(0))
	// migration
	mock.ExpectPrepare("insert into migrator.migrator_migrations")
	mock.ExpectExec("insert into").WillReturnError(errors.New("trouble maker"))
	mock.ExpectRollback()
	// best-effort failed audit version persisted after rollback
	mock.ExpectQuery("insert into migrator.migrator_versions").WithArgs("commit-sha", "failed").WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(99))
	mock.ExpectExec("insert into migrator.migrator_migrations").WithArgs(tenant1.Name, tenant1.SourceDir, tenant1.File, tenant1.MigrationType, "tenantname", tenant1.Contents, tenant1.CheckSum, 99, "failed", "trouble maker").WillReturnResult(sqlmock.NewResult(1, 1))

	_, _, err = connector.CreateVersion(context.Background(), "commit-sha", types.ActionApply, migrationsToApply, false)
	assert.EqualError(t, err, fmt.Sprintf("SQL migration %v failed with error: trouble maker", tenant1.File))

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("there were unfulfilled expectations: %s", err)
	}
}

func TestCreateVersionInsertMigrationError(t *testing.T) {
	db, mock, err := sqlmock.New()
	assert.Nil(t, err)

	config := &config.Config{}
	config.Driver = "postgres"
	dialect, err := newDialect(config)
	assert.Nil(t, err)
	connector := baseConnector{config: config, dialect: dialect, db: db, initialised: true}

	time := time.Now().UnixNano()
	m := types.Migration{Name: fmt.Sprintf("%v.sql", time), SourceDir: "tenants", File: fmt.Sprintf("tenants/%v.sql", time), MigrationType: types.MigrationTypeTenantMigration, Contents: "insert into {schema}.settings values (456, '456') "}
	migrationsToApply := []types.Migration{m}

	tenant := "tenantname"
	tenants := sqlmock.NewRows([]string{"name"}).AddRow(tenant)
	mock.ExpectQuery("select").WillReturnRows(tenants)
	mock.ExpectBegin()
	// version
	mock.ExpectPrepare("insert into migrator.migrator_versions")
	mock.ExpectPrepare("insert into migrator.migrator_versions").ExpectQuery().WithArgs("commit-sha", "completed").WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(0))
	// migration
	mock.ExpectPrepare("insert into migrator.migrator_migrations")
	txInsertMigration := mock.ExpectPrepare("insert into migrator.migrator_migrations")
	mock.ExpectExec("insert into").WillReturnResult(sqlmock.NewResult(0, 0))
	txInsertMigration.ExpectExec().WithArgs(m.Name, m.SourceDir, m.File, m.MigrationType, tenant, m.Contents, m.CheckSum, 0, "applied", "").WillReturnError(errors.New("trouble maker"))
	mock.ExpectRollback()

	_, _, err = connector.CreateVersion(context.Background(), "commit-sha", types.ActionApply, migrationsToApply, false)
	assert.EqualError(t, err, "failed to add migration entry: trouble maker")

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("there were unfulfilled expectations: %s", err)
	}
}

func TestCreateVersionGetVersionError(t *testing.T) {
	db, mock, err := sqlmock.New()
	assert.Nil(t, err)

	config := &config.Config{}
	config.Driver = "postgres"
	dialect, err := newDialect(config)
	assert.Nil(t, err)
	connector := baseConnector{config: config, dialect: dialect, db: db, initialised: true}

	tn := time.Now().UnixNano()
	m := types.Migration{Name: fmt.Sprintf("%v.sql", tn), SourceDir: "tenants", File: fmt.Sprintf("tenants/%v.sql", tn), MigrationType: types.MigrationTypeTenantMigration, Contents: "insert into {schema}.settings values (456, '456') "}
	migrationsToApply := []types.Migration{m}

	tenant := "tenantname"
	tenants := sqlmock.NewRows([]string{"name"}).AddRow(tenant)
	mock.ExpectQuery("select").WillReturnRows(tenants)
	mock.ExpectBegin()
	// version
	mock.ExpectPrepare("insert into migrator.migrator_versions")
	mock.ExpectPrepare("insert into migrator.migrator_versions").ExpectQuery().WithArgs("commit-sha", "completed").WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(0))
	// migration
	mock.ExpectPrepare("insert into migrator.migrator_migrations")
	txInsertMigration := mock.ExpectPrepare("insert into migrator.migrator_migrations")
	mock.ExpectExec("insert into").WillReturnResult(sqlmock.NewResult(0, 0))
	txInsertMigration.ExpectExec().WithArgs(m.Name, m.SourceDir, m.File, m.MigrationType, tenant, m.Contents, m.CheckSum, 0, "applied", "").WillReturnResult(sqlmock.NewResult(0, 0))
	// get version
	mock.ExpectQuery("select").WillReturnError(errors.New("get version trouble maker"))

	mock.ExpectRollback()

	_, _, err = connector.CreateVersion(context.Background(), "commit-sha", types.ActionApply, migrationsToApply, false)
	assert.EqualError(t, err, "could not query versions: get version trouble maker")

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("there were unfulfilled expectations: %s", err)
	}
}

func TestCreateVersionVersionNotFound(t *testing.T) {
	db, mock, err := sqlmock.New()
	assert.Nil(t, err)

	config := &config.Config{}
	config.Driver = "postgres"
	dialect, err := newDialect(config)
	assert.Nil(t, err)
	connector := baseConnector{config: config, dialect: dialect, db: db, initialised: true}

	tn := time.Now().UnixNano()
	m := types.Migration{Name: fmt.Sprintf("%v.sql", tn), SourceDir: "tenants", File: fmt.Sprintf("tenants/%v.sql", tn), MigrationType: types.MigrationTypeTenantMigration, Contents: "insert into {schema}.settings values (456, '456') "}
	migrationsToApply := []types.Migration{m}

	tenant := "tenantname"
	tenants := sqlmock.NewRows([]string{"name"}).AddRow(tenant)
	mock.ExpectQuery("select").WillReturnRows(tenants)
	mock.ExpectBegin()
	// version
	mock.ExpectPrepare("insert into migrator.migrator_versions")
	mock.ExpectPrepare("insert into migrator.migrator_versions").ExpectQuery().WithArgs("commit-sha", "completed").WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(0))
	// migration
	mock.ExpectPrepare("insert into migrator.migrator_migrations")
	txInsertMigration := mock.ExpectPrepare("insert into migrator.migrator_migrations")
	mock.ExpectExec("insert into").WillReturnResult(sqlmock.NewResult(0, 0))
	txInsertMigration.ExpectExec().WithArgs(m.Name, m.SourceDir, m.File, m.MigrationType, tenant, m.Contents, m.CheckSum, 0, "applied", "").WillReturnResult(sqlmock.NewResult(0, 0))
	// get version
	rows := sqlmock.NewRows([]string{"vid", "vname", "vstatus", "vcreated", "mid", "name", "source_dir", "filename", "type", "db_schema", "created", "contents", "checksum", "mstatus", "error"})
	mock.ExpectQuery("select").WillReturnRows(rows)

	mock.ExpectRollback()

	_, _, err = connector.CreateVersion(context.Background(), "commit-sha", types.ActionApply, migrationsToApply, false)
	assert.ErrorIs(t, err, types.ErrNotFound)
	assert.EqualError(t, err, "not found: version ID 0")

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("there were unfulfilled expectations: %s", err)
	}
}

func TestCreateVersionMigrationsCommitError(t *testing.T) {
	db, mock, err := sqlmock.New()
	assert.Nil(t, err)

	config := &config.Config{}
	config.Driver = "postgres"
	dialect, err := newDialect(config)
	assert.Nil(t, err)
	connector := baseConnector{config: config, dialect: dialect, db: db, initialised: true}

	tn := time.Now().UnixNano()
	m := types.Migration{Name: fmt.Sprintf("%v.sql", tn), SourceDir: "tenants", File: fmt.Sprintf("tenants/%v.sql", tn), MigrationType: types.MigrationTypeTenantMigration, Contents: "insert into {schema}.settings values (456, '456') "}
	migrationsToApply := []types.Migration{m}

	tenant := "tenantname"
	tenants := sqlmock.NewRows([]string{"name"}).AddRow(tenant)
	mock.ExpectQuery("select").WillReturnRows(tenants)
	mock.ExpectBegin()
	// version
	mock.ExpectPrepare("insert into migrator.migrator_versions")
	mock.ExpectPrepare("insert into migrator.migrator_versions").ExpectQuery().WithArgs("commit-sha", "completed").WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(0))
	// migration
	mock.ExpectPrepare("insert into migrator.migrator_migrations")
	txInsertMigration := mock.ExpectPrepare("insert into migrator.migrator_migrations")
	mock.ExpectExec("insert into").WillReturnResult(sqlmock.NewResult(0, 0))
	txInsertMigration.ExpectExec().WithArgs(m.Name, m.SourceDir, m.File, m.MigrationType, tenant, m.Contents, m.CheckSum, 0, "applied", "").WillReturnResult(sqlmock.NewResult(0, 0))
	// get version
	rows := sqlmock.NewRows([]string{"vid", "vname", "vstatus", "vcreated", "mid", "name", "source_dir", "filename", "type", "db_schema", "created", "contents", "checksum", "mstatus", "error"}).AddRow("123", "vname", "completed", time.Now(), "456", m.Name, m.SourceDir, m.File, m.MigrationType, tenant, time.Now(), m.Contents, m.CheckSum, "applied", "")
	mock.ExpectQuery("select").WillReturnRows(rows)
	mock.ExpectCommit().WillReturnError(errors.New("tx trouble maker"))

	_, _, err = connector.CreateVersion(context.Background(), "commit-sha", types.ActionApply, migrationsToApply, false)
	assert.EqualError(t, err, "could not commit transaction: tx trouble maker")

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("there were unfulfilled expectations: %s", err)
	}
}

func TestCreateTenantTransactionBeginError(t *testing.T) {
	db, mock, err := sqlmock.New()
	assert.Nil(t, err)

	config := &config.Config{}
	config.Driver = "postgres"
	dialect, err := newDialect(config)
	assert.Nil(t, err)
	connector := baseConnector{config: config, dialect: dialect, db: db, initialised: true}

	mock.ExpectBegin().WillReturnError(errors.New("trouble maker tx.Begin()"))

	t1 := time.Now().UnixNano()
	tenant1 := types.Migration{Name: fmt.Sprintf("%v.sql", t1), SourceDir: "tenants", File: fmt.Sprintf("tenants/%v.sql", t1), MigrationType: types.MigrationTypeTenantMigration, Contents: "insert into {schema}.settings values (456, '456') "}
	migrationsToApply := []types.Migration{tenant1}

	_, _, err = connector.CreateTenant(context.Background(), "newtenant", "commit-sha", types.ActionApply, migrationsToApply, false)
	assert.EqualError(t, err, "could not start transaction: trouble maker tx.Begin()")

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("there were unfulfilled expectations: %s", err)
	}
}

func TestCreateTenantCreateSchemaError(t *testing.T) {
	db, mock, err := sqlmock.New()
	assert.Nil(t, err)

	config := &config.Config{}
	config.Driver = "postgres"
	dialect, err := newDialect(config)
	assert.Nil(t, err)
	connector := baseConnector{config: config, dialect: dialect, db: db, initialised: true}

	mock.ExpectBegin()
	mock.ExpectExec("create schema").WillReturnError(errors.New("trouble maker"))
	mock.ExpectRollback()

	t1 := time.Now().UnixNano()
	tenant1 := types.Migration{Name: fmt.Sprintf("%v.sql", t1), SourceDir: "tenants", File: fmt.Sprintf("tenants/%v.sql", t1), MigrationType: types.MigrationTypeTenantMigration, Contents: "insert into {schema}.settings values (456, '456') "}
	migrationsToApply := []types.Migration{tenant1}

	_, _, err = connector.CreateTenant(context.Background(), "newtenant", "commit-sha", types.ActionApply, migrationsToApply, false)
	assert.EqualError(t, err, "create schema failed: trouble maker")

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("there were unfulfilled expectations: %s", err)
	}
}

func TestCreateTenantInsertTenantPreparedStatementError(t *testing.T) {
	db, mock, err := sqlmock.New()
	assert.Nil(t, err)

	config := &config.Config{}
	config.Driver = "postgres"
	dialect, err := newDialect(config)
	assert.Nil(t, err)
	connector := baseConnector{config: config, dialect: dialect, db: db, initialised: true}

	mock.ExpectBegin()
	mock.ExpectExec("create schema").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectPrepare("insert into").WillReturnError(errors.New("trouble maker"))
	mock.ExpectRollback()

	t1 := time.Now().UnixNano()
	tenant1 := types.Migration{Name: fmt.Sprintf("%v.sql", t1), SourceDir: "tenants", File: fmt.Sprintf("tenants/%v.sql", t1), MigrationType: types.MigrationTypeTenantMigration, Contents: "insert into {schema}.settings values (456, '456') "}
	migrationsToApply := []types.Migration{tenant1}

	_, _, err = connector.CreateTenant(context.Background(), "newtenant", "commit-sha", types.ActionApply, migrationsToApply, false)
	assert.EqualError(t, err, "could not create prepared statement: trouble maker")

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("there were unfulfilled expectations: %s", err)
	}
}

func TestCreateTenantInsertTenantError(t *testing.T) {
	db, mock, err := sqlmock.New()
	assert.Nil(t, err)

	config := &config.Config{}
	config.Driver = "postgres"
	dialect, err := newDialect(config)
	assert.Nil(t, err)
	connector := baseConnector{config: config, dialect: dialect, db: db, initialised: true}

	tenant := "tenant"

	mock.ExpectBegin()
	mock.ExpectExec("create schema").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectPrepare("insert into")
	mock.ExpectPrepare("insert into").ExpectExec().WithArgs(tenant).WillReturnError(errors.New("trouble maker"))
	mock.ExpectRollback()

	t1 := time.Now().UnixNano()
	m1 := types.Migration{Name: fmt.Sprintf("%v.sql", t1), SourceDir: "tenants", File: fmt.Sprintf("tenants/%v.sql", t1), MigrationType: types.MigrationTypeTenantMigration, Contents: "insert into {schema}.settings values (456, '456') "}
	migrationsToApply := []types.Migration{m1}

	_, _, err = connector.CreateTenant(context.Background(), tenant, "commit-sha", types.ActionApply, migrationsToApply, false)
	assert.EqualError(t, err, "failed to add tenant entry: trouble maker")

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("there were unfulfilled expectations: %s", err)
	}
}

func TestCreateTenantCommitError(t *testing.T) {
	db, mock, err := sqlmock.New()
	assert.Nil(t, err)

	config := &config.Config{}
	config.Driver = "postgres"
	dialect, err := newDialect(config)
	assert.Nil(t, err)
	connector := baseConnector{config: config, dialect: dialect, db: db, initialised: true}

	tn := time.Now().UnixNano()
	m := types.Migration{Name: fmt.Sprintf("%v.sql", tn), SourceDir: "tenants", File: fmt.Sprintf("tenants/%v.sql", tn), MigrationType: types.MigrationTypeTenantMigration, Contents: "insert into {schema}.settings values (456, '456') "}
	migrationsToApply := []types.Migration{m}

	tenant := "tenantname"
	mock.ExpectBegin()
	mock.ExpectExec("create schema").WillReturnResult(sqlmock.NewResult(0, 0))
	// tenant
	mock.ExpectPrepare("insert into")
	mock.ExpectPrepare("insert into").ExpectExec().WithArgs(tenant).WillReturnResult(sqlmock.NewResult(0, 0))
	// version
	mock.ExpectPrepare("insert into migrator.migrator_versions")
	mock.ExpectPrepare("insert into migrator.migrator_versions").ExpectQuery().WithArgs("commit-sha", "completed").WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(0))
	// migration
	mock.ExpectPrepare("insert into migrator.migrator_migrations")
	txInsertMigration := mock.ExpectPrepare("insert into")
	mock.ExpectExec("insert into").WillReturnResult(sqlmock.NewResult(0, 0))
	txInsertMigration.ExpectExec().WithArgs(m.Name, m.SourceDir, m.File, m.MigrationType, tenant, m.Contents, m.CheckSum, 0, "applied", "").WillReturnResult(sqlmock.NewResult(0, 0))
	// get version
	rows := sqlmock.NewRows([]string{"vid", "vname", "vstatus", "vcreated", "mid", "name", "source_dir", "filename", "type", "db_schema", "created", "contents", "checksum", "mstatus", "error"}).AddRow("123", "vname", "completed", time.Now(), "456", m.Name, m.SourceDir, m.File, m.MigrationType, tenant, time.Now(), m.Contents, m.CheckSum, "applied", "")
	mock.ExpectQuery("select").WillReturnRows(rows)
	mock.ExpectCommit().WillReturnError(errors.New("tx trouble maker"))

	_, _, err = connector.CreateTenant(context.Background(), tenant, "commit-sha", types.ActionApply, migrationsToApply, false)
	assert.EqualError(t, err, "could not commit transaction: tx trouble maker")

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("there were unfulfilled expectations: %s", err)
	}
}

func TestGetVersionsError(t *testing.T) {
	db, mock, err := sqlmock.New()
	assert.Nil(t, err)

	config := &config.Config{}
	config.Driver = "postgres"
	dialect, err := newDialect(config)
	assert.Nil(t, err)
	connector := baseConnector{config: config, dialect: dialect, db: db, initialised: true}

	// don't have to provide full SQL here - patterns at work
	mock.ExpectQuery("select").WillReturnError(errors.New("trouble maker"))

	_, err = connector.GetVersions(context.Background())
	assert.EqualError(t, err, "could not query versions: trouble maker")

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("there were unfulfilled expectations: %s", err)
	}
}

func TestGetVersionsByFileError(t *testing.T) {
	db, mock, err := sqlmock.New()
	assert.Nil(t, err)

	config := &config.Config{}
	config.Driver = "postgres"
	dialect, err := newDialect(config)
	assert.Nil(t, err)
	connector := baseConnector{config: config, dialect: dialect, db: db, initialised: true}

	// don't have to provide full SQL here - patterns at work
	mock.ExpectQuery("select").WillReturnError(errors.New("trouble maker"))

	_, err = connector.GetVersionsByFile(context.Background(), "file")
	assert.EqualError(t, err, "could not query versions: trouble maker")

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("there were unfulfilled expectations: %s", err)
	}
}

func TestGetVersionsByIDError(t *testing.T) {
	db, mock, err := sqlmock.New()
	assert.Nil(t, err)

	config := &config.Config{}
	config.Driver = "postgres"
	dialect, err := newDialect(config)
	assert.Nil(t, err)
	connector := baseConnector{config: config, dialect: dialect, db: db, initialised: true}

	// don't have to provide full SQL here - patterns at work
	mock.ExpectQuery("select").WillReturnError(errors.New("trouble maker"))

	_, err = connector.GetVersionByID(context.Background(), 0)
	assert.EqualError(t, err, "could not query versions: trouble maker")

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("there were unfulfilled expectations: %s", err)
	}
}

func TestGetDBMigrationByIDError(t *testing.T) {
	db, mock, err := sqlmock.New()
	assert.Nil(t, err)

	config := &config.Config{}
	config.Driver = "postgres"
	dialect, err := newDialect(config)
	assert.Nil(t, err)
	connector := baseConnector{config: config, dialect: dialect, db: db, initialised: true}

	// don't have to provide full SQL here - patterns at work
	mock.ExpectQuery("select").WillReturnError(errors.New("trouble maker"))

	_, err = connector.GetDBMigrationByID(context.Background(), 0)
	assert.EqualError(t, err, "could not query DB migrations: trouble maker")

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("there were unfulfilled expectations: %s", err)
	}
}
