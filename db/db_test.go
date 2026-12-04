package db

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/lukaszbudnik/migrator/common"
	"github.com/lukaszbudnik/migrator/config"
	"github.com/lukaszbudnik/migrator/types"
	"github.com/stretchr/testify/assert"
)

func newTestContext() context.Context {
	ctx := context.TODO()
	ctx = context.WithValue(ctx, common.RequestIDKey{}, time.Now().Nanosecond())
	return ctx
}

func TestDBCreateConnectorPanicUnknownDriver(t *testing.T) {
	config := &config.Config{}
	config.Driver = "abcxyz"

	assert.PanicsWithValue(t, "Failed to create Connector unknown driver: abcxyz", func() {
		New(newTestContext(), config)
	})
}

func TestConnectorInitPanicConnectionError(t *testing.T) {
	config, err := config.FromFile("../test/migrator-postgresql.yaml")
	assert.Nil(t, err)

	config.DataSource = strings.Replace(config.DataSource, "127.0.0.1", "1.0.0.1", -1)

	didPanic := false
	var message interface{}
	func() {

		defer func() {
			if message = recover(); message != nil {
				didPanic = true
			}
		}()

		db := New(newTestContext(), config)
		db.GetTenants()

	}()
	assert.True(t, didPanic)
	assert.Contains(t, message, "Error initialising migrator: failed to connect to database")
}

func TestCreateVersionDryRunMode(t *testing.T) {
	db, mock, err := sqlmock.New()
	assert.Nil(t, err)

	config := &config.Config{}
	config.Driver = "postgres"
	dialect := newDialect(config)
	connector := baseConnector{ctx: newTestContext(), config: config, dialect: dialect, db: db, initialised: true}

	tn := time.Now().UnixNano()
	m := types.Migration{Name: fmt.Sprintf("%v.sql", tn), SourceDir: "tenants", File: fmt.Sprintf("tenants/%v.sql", tn), MigrationType: types.MigrationTypeTenantMigration, Contents: "insert into {schema}.settings values (456, '456') "}
	migrationsToApply := []types.Migration{m}

	tenant := "tenantname"
	tenants := sqlmock.NewRows([]string{"name"}).AddRow(tenant)
	mock.ExpectQuery("select").WillReturnRows(tenants)
	mock.ExpectBegin()
	// version
	mock.ExpectPrepare("insert into migrator.migrator_versions")
	mock.ExpectPrepare("insert into migrator.migrator_versions").ExpectQuery().WithArgs("commit-sha", "completed")
	// migration
	mock.ExpectPrepare("insert into migrator.migrator_migrations")
	mock.ExpectExec("insert into").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectPrepare("insert into migrator.migrator_migrations").ExpectExec().WithArgs(m.Name, m.SourceDir, m.File, m.MigrationType, tenant, m.Contents, m.CheckSum, 0, "applied", "").WillReturnResult(sqlmock.NewResult(0, 0))
	// get version
	rows := sqlmock.NewRows([]string{"vid", "vname", "vstatus", "vcreated", "mid", "name", "source_dir", "filename", "type", "db_schema", "created", "contents", "checksum", "mstatus", "error"}).AddRow("123", "vname", "completed", time.Now(), "456", m.Name, m.SourceDir, m.File, m.MigrationType, tenant, time.Now(), m.Contents, m.CheckSum, "applied", "")
	mock.ExpectQuery("select").WillReturnRows(rows)
	// dry-run mode calls rollback instead of commit
	mock.ExpectRollback()

	// however the results contain correct dry-run data like number of applied migrations/scripts
	results, version := connector.CreateVersion("commit-sha", types.ActionApply, migrationsToApply, true)
	assert.NotNil(t, version)
	assert.True(t, version.ID > 0)
	assert.Equal(t, results.MigrationsGrandTotal+results.ScriptsGrandTotal, int32(len(version.DBMigrations)))
	assert.Equal(t, int32(1), results.MigrationsGrandTotal)

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("there were unfulfilled expectations: %s", err)
	}
}

func TestCreateVersionSyncMode(t *testing.T) {
	db, mock, err := sqlmock.New()
	assert.Nil(t, err)

	config := &config.Config{}
	config.Driver = "postgres"
	dialect := newDialect(config)
	connector := baseConnector{ctx: newTestContext(), config: config, dialect: dialect, db: db, initialised: true}

	tn := time.Now().UnixNano()
	m := types.Migration{Name: fmt.Sprintf("%v.sql", tn), SourceDir: "tenants", File: fmt.Sprintf("tenants/%v.sql", tn), MigrationType: types.MigrationTypeTenantMigration, Contents: "insert into {schema}.settings values (456, '456') "}
	migrationsToApply := []types.Migration{m}

	tenant := "tenantname"
	tenants := sqlmock.NewRows([]string{"name"}).AddRow(tenant)
	mock.ExpectQuery("select").WillReturnRows(tenants)
	mock.ExpectBegin()
	// version
	mock.ExpectPrepare("insert into migrator.migrator_versions")
	mock.ExpectPrepare("insert into migrator.migrator_versions").ExpectQuery().WithArgs("commit-sha", "completed")
	// migration
	mock.ExpectPrepare("insert into migrator.migrator_migrations")
	mock.ExpectPrepare("insert into").ExpectExec().WithArgs(m.Name, m.SourceDir, m.File, m.MigrationType, tenant, m.Contents, m.CheckSum, 0, "applied", "").WillReturnResult(sqlmock.NewResult(0, 0))
	// get version
	rows := sqlmock.NewRows([]string{"vid", "vname", "vstatus", "vcreated", "mid", "name", "source_dir", "filename", "type", "db_schema", "created", "contents", "checksum", "mstatus", "error"}).AddRow("123", "vname", "completed", time.Now(), "456", m.Name, m.SourceDir, m.File, m.MigrationType, tenant, time.Now(), m.Contents, m.CheckSum, "applied", "")
	mock.ExpectQuery("select").WillReturnRows(rows)
	mock.ExpectCommit()

	// sync the results contain correct data like number of applied migrations/scripts
	results, version := connector.CreateVersion("commit-sha", types.ActionSync, migrationsToApply, false)
	assert.NotNil(t, version)
	assert.True(t, version.ID > 0)
	assert.Equal(t, results.MigrationsGrandTotal+results.ScriptsGrandTotal, int32(len(version.DBMigrations)))
	assert.Equal(t, int32(1), results.MigrationsGrandTotal)

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("there were unfulfilled expectations: %s", err)
	}
}

func TestCreateVersionRepairMode(t *testing.T) {
	db, mock, err := sqlmock.New()
	assert.Nil(t, err)

	cfg := &config.Config{Driver: "postgres"}
	dialect := newDialect(cfg)
	connector := baseConnector{ctx: newTestContext(), config: cfg, dialect: dialect, db: db, initialised: true}

	tn := time.Now().UnixNano()
	m := types.Migration{
		Name:          fmt.Sprintf("%v.sql", tn),
		SourceDir:     "tenants",
		File:          fmt.Sprintf("tenants/%v.sql", tn),
		MigrationType: types.MigrationTypeTenantMigration,
		Contents:      "insert into {schema}.settings values (456, '456') -- updated comment",
		CheckSum:      "new-checksum",
	}
	migrationsToRepair := []types.Migration{m}

	tenant := "tenantname"
	tenants := sqlmock.NewRows([]string{"name"}).AddRow(tenant)
	mock.ExpectQuery("select").WillReturnRows(tenants)
	mock.ExpectBegin()
	// version insert
	mock.ExpectPrepare("insert into migrator.migrator_versions")
	mock.ExpectPrepare("insert into migrator.migrator_versions").ExpectQuery().WithArgs("repair-sha", "completed")
	// migration metadata insert only — NO migration SQL execution!
	mock.ExpectPrepare("insert into migrator.migrator_migrations")
	mock.ExpectPrepare("insert into").ExpectExec().WithArgs(m.Name, m.SourceDir, m.File, m.MigrationType, tenant, m.Contents, m.CheckSum, 0, "applied", "").WillReturnResult(sqlmock.NewResult(0, 0))
	// get version
	rows := sqlmock.NewRows([]string{"vid", "vname", "vstatus", "vcreated", "mid", "name", "source_dir", "filename", "type", "db_schema", "created", "contents", "checksum", "mstatus", "error"}).
		AddRow("123", "repair-sha", "completed", time.Now(), "456", m.Name, m.SourceDir, m.File, m.MigrationType, tenant, time.Now(), m.Contents, m.CheckSum, "applied", "")
	mock.ExpectQuery("select").WillReturnRows(rows)
	mock.ExpectCommit()

	results, version := connector.CreateVersion("repair-sha", types.ActionRepair, migrationsToRepair, false)
	assert.NotNil(t, version)
	assert.Equal(t, "repair-sha", version.Name)
	assert.Equal(t, int32(1), results.MigrationsGrandTotal)
	assert.Equal(t, "new-checksum", version.DBMigrations[0].CheckSum)

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("there were unfulfilled expectations: %s", err)
	}
}

func TestGetTenantsSQLOverride(t *testing.T) {
	config, err := config.FromFile("../test/migrator-overrides.yaml")
	assert.Nil(t, err)

	dialect := newDialect(config)
	connector := baseConnector{ctx: newTestContext(), config: config, dialect: dialect, db: nil, initialised: false}
	defer connector.Dispose()

	tenantSelectSQL := connector.getTenantSelectSQL()

	assert.Equal(t, "select somename from someschema.sometable", tenantSelectSQL)
}

func TestGetSchemaPlaceHolderDefault(t *testing.T) {
	config, err := config.FromFile("../test/migrator-postgresql.yaml")
	assert.Nil(t, err)

	dialect := newDialect(config)
	connector := baseConnector{ctx: newTestContext(), config: config, dialect: dialect, db: nil, initialised: false}
	defer connector.Dispose()

	placeholder := connector.getSchemaPlaceHolder()

	assert.Equal(t, "{schema}", placeholder)
}

func TestGetSchemaPlaceHolderOverride(t *testing.T) {
	config, err := config.FromFile("../test/migrator-overrides.yaml")
	assert.Nil(t, err)

	dialect := newDialect(config)
	connector := baseConnector{ctx: newTestContext(), config: config, dialect: dialect, db: nil, initialised: false}
	defer connector.Dispose()

	placeholder := connector.getSchemaPlaceHolder()

	assert.Equal(t, "[schema]", placeholder)
}

func TestCreateTenantDryRunMode(t *testing.T) {
	db, mock, err := sqlmock.New()
	assert.Nil(t, err)

	config := &config.Config{}
	config.Driver = "postgres"
	dialect := newDialect(config)
	connector := baseConnector{ctx: newTestContext(), config: config, dialect: dialect, db: db, initialised: true}

	tn := time.Now().UnixNano()
	m := types.Migration{Name: fmt.Sprintf("%v.sql", tn), SourceDir: "tenants", File: fmt.Sprintf("tenants/%v.sql", tn), MigrationType: types.MigrationTypeTenantMigration, Contents: "insert into {schema}.settings values (456, '456') "}
	migrationsToApply := []types.Migration{m}

	tenant := "tenantname"

	mock.ExpectBegin()
	mock.ExpectExec("create schema").WillReturnResult(sqlmock.NewResult(0, 0))
	// tenant
	mock.ExpectPrepare("insert into")
	mock.ExpectPrepare("insert into").ExpectExec().WithArgs(tenant).WillReturnResult(sqlmock.NewResult(1, 1))
	// version
	mock.ExpectPrepare("insert into migrator.migrator_versions")
	mock.ExpectPrepare("insert into migrator.migrator_versions").ExpectQuery().WithArgs("commit-sha", "completed")
	// migration
	mock.ExpectPrepare("insert into migrator.migrator_migrations")
	mock.ExpectExec("insert into").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectPrepare("insert into migrator.migrator_migrations").ExpectExec().WithArgs(m.Name, m.SourceDir, m.File, m.MigrationType, tenant, m.Contents, m.CheckSum, 0, "applied", "").WillReturnResult(sqlmock.NewResult(0, 0))
	// get version
	rows := sqlmock.NewRows([]string{"vid", "vname", "vstatus", "vcreated", "mid", "name", "source_dir", "filename", "type", "db_schema", "created", "contents", "checksum", "mstatus", "error"}).AddRow("123", "vname", "completed", time.Now(), "456", m.Name, m.SourceDir, m.File, m.MigrationType, tenant, time.Now(), m.Contents, m.CheckSum, "applied", "")
	mock.ExpectQuery("select").WillReturnRows(rows)
	// dry-run mode calls rollback instead of commit
	mock.ExpectRollback()

	// however the results contain correct dry-run data like number of applied migrations/scripts
	results, version := connector.CreateTenant(tenant, "commit-sha", types.ActionApply, migrationsToApply, true)
	assert.NotNil(t, version)
	assert.True(t, version.ID > 0)
	assert.Equal(t, results.MigrationsGrandTotal+results.ScriptsGrandTotal, int32(len(version.DBMigrations)))
	assert.Equal(t, int32(1), results.MigrationsGrandTotal)

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("there were unfulfilled expectations: %s", err)
	}
}

func TestCreateTenantSyncMode(t *testing.T) {
	db, mock, err := sqlmock.New()
	assert.Nil(t, err)

	config := &config.Config{}
	config.Driver = "postgres"
	dialect := newDialect(config)
	connector := baseConnector{ctx: newTestContext(), config: config, dialect: dialect, db: db, initialised: true}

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
	mock.ExpectPrepare("insert into migrator.migrator_versions").ExpectQuery().WithArgs("commit-sha", "completed")
	// migration
	mock.ExpectPrepare("insert into migrator.migrator_migrations")
	mock.ExpectPrepare("insert into").ExpectExec().WithArgs(m.Name, m.SourceDir, m.File, m.MigrationType, tenant, m.Contents, m.CheckSum, 0, "applied", "").WillReturnResult(sqlmock.NewResult(0, 0))
	// get version
	rows := sqlmock.NewRows([]string{"vid", "vname", "vstatus", "vcreated", "mid", "name", "source_dir", "filename", "type", "db_schema", "created", "contents", "checksum", "mstatus", "error"}).AddRow("123", "vname", "completed", time.Now(), "456", m.Name, m.SourceDir, m.File, m.MigrationType, tenant, time.Now(), m.Contents, m.CheckSum, "applied", "")
	mock.ExpectQuery("select").WillReturnRows(rows)
	mock.ExpectCommit()

	// sync results contain correct data like number of applied migrations/scripts
	results, version := connector.CreateTenant(tenant, "commit-sha", types.ActionSync, migrationsToApply, false)
	assert.NotNil(t, version)
	assert.True(t, version.ID > 0)
	assert.Equal(t, results.MigrationsGrandTotal+results.ScriptsGrandTotal, int32(len(version.DBMigrations)))
	assert.Equal(t, int32(1), results.MigrationsGrandTotal)

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("there were unfulfilled expectations: %s", err)
	}
}

func TestGetTenantInsertSQLOverride(t *testing.T) {
	config, err := config.FromFile("../test/migrator-overrides.yaml")
	assert.Nil(t, err)

	dialect := newDialect(config)
	connector := baseConnector{ctx: newTestContext(), config: config, dialect: dialect, db: nil, initialised: false}
	defer connector.Dispose()

	tenantInsertSQL := connector.getTenantInsertSQL()

	assert.Equal(t, "insert into someschema.sometable (somename) values ($1)", tenantInsertSQL)
}

func TestHealthCheck(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.MonitorPingsOption(true))
	assert.Nil(t, err)

	config := &config.Config{}
	config.Driver = "postgres"
	dialect := newDialect(config)
	connector := baseConnector{ctx: newTestContext(), config: config, dialect: dialect, db: db, initialised: true}

	mock.ExpectPing().WillReturnError(errors.New("trouble maker"))

	// sync the results contain correct data like number of applied migrations/scripts
	healthCheckErr := connector.HealthCheck()
	assert.NotNil(t, healthCheckErr)
	assert.Equal(t, "trouble maker", healthCheckErr.Error())

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("there were unfulfilled expectations: %s", err)
	}
}

func TestCreateVersionWithPlanSubsetOfTenants(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	assert.Nil(t, err)

	cfg := &config.Config{Driver: "postgres"}
	d := newDialect(cfg)
	connector := baseConnector{ctx: newTestContext(), config: cfg, dialect: d, db: sqlDB, initialised: true}

	m1 := types.Migration{Name: "001.sql", SourceDir: "tenants", File: "tenants/001.sql", MigrationType: types.MigrationTypeTenantMigration, Contents: "insert into {schema}.settings values (1, 'a')", CheckSum: "chk1"}
	m2 := types.Migration{Name: "002.sql", SourceDir: "tenants", File: "tenants/002.sql", MigrationType: types.MigrationTypeTenantMigration, Contents: "insert into {schema}.settings values (2, 'b')", CheckSum: "chk2"}

	plan := []types.PlannedMigration{
		{Migration: m1, Schemas: []string{"xyz"}},
		{Migration: m2, Schemas: []string{"abc", "xyz"}},
	}

	mock.ExpectBegin()
	mock.ExpectPrepare("insert into migrator.migrator_versions")
	mock.ExpectPrepare("insert into migrator.migrator_versions").ExpectQuery().WithArgs("plan-sha", "completed")
	mock.ExpectPrepare("insert into migrator.migrator_migrations")
	// m1 applied only to xyz
	mock.ExpectExec("insert into xyz.settings").WillReturnResult(sqlmock.NewResult(0, 0))
	txInsert := mock.ExpectPrepare("insert into migrator.migrator_migrations")
	txInsert.ExpectExec().WithArgs(m1.Name, m1.SourceDir, m1.File, m1.MigrationType, "xyz", m1.Contents, m1.CheckSum, 0, "applied", "").WillReturnResult(sqlmock.NewResult(0, 0))
	// m2 applied to abc and xyz
	mock.ExpectExec("insert into abc.settings").WillReturnResult(sqlmock.NewResult(0, 0))
	txInsert.ExpectExec().WithArgs(m2.Name, m2.SourceDir, m2.File, m2.MigrationType, "abc", m2.Contents, m2.CheckSum, 0, "applied", "").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("insert into xyz.settings").WillReturnResult(sqlmock.NewResult(0, 0))
	txInsert.ExpectExec().WithArgs(m2.Name, m2.SourceDir, m2.File, m2.MigrationType, "xyz", m2.Contents, m2.CheckSum, 0, "applied", "").WillReturnResult(sqlmock.NewResult(0, 0))

	rows := sqlmock.NewRows([]string{"vid", "vname", "vstatus", "vcreated", "mid", "name", "source_dir", "filename", "type", "db_schema", "created", "contents", "checksum", "mstatus", "error"}).
		AddRow("1", "plan-sha", "completed", time.Now(), "10", m1.Name, m1.SourceDir, m1.File, m1.MigrationType, "xyz", time.Now(), m1.Contents, m1.CheckSum, "applied", "").
		AddRow("1", "plan-sha", "completed", time.Now(), "11", m2.Name, m2.SourceDir, m2.File, m2.MigrationType, "abc", time.Now(), m2.Contents, m2.CheckSum, "applied", "").
		AddRow("1", "plan-sha", "completed", time.Now(), "12", m2.Name, m2.SourceDir, m2.File, m2.MigrationType, "xyz", time.Now(), m2.Contents, m2.CheckSum, "applied", "")
	mock.ExpectQuery("select").WillReturnRows(rows)
	mock.ExpectCommit()

	summary, version := connector.CreateVersionWithPlan("plan-sha", types.ActionApply, plan, 2, false)
	assert.NotNil(t, version)
	assert.Equal(t, int32(2), summary.Tenants)
	assert.Equal(t, int32(2), summary.TenantMigrations)
	assert.Equal(t, int32(3), summary.TenantMigrationsTotal)
	assert.Equal(t, int32(3), summary.MigrationsGrandTotal)
	assert.Len(t, version.DBMigrations, 3)

	assert.Nil(t, mock.ExpectationsWereMet())
}

func TestCreateVersionWithPlanEmptyNoOp(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	assert.Nil(t, err)

	cfg := &config.Config{Driver: "postgres"}
	d := newDialect(cfg)
	connector := baseConnector{ctx: newTestContext(), config: cfg, dialect: d, db: sqlDB, initialised: true}

	// Plan with zero target schemas must not begin a transaction or create a version
	summary, version := connector.CreateVersionWithPlan("empty-sha", types.ActionApply, []types.PlannedMigration{{Migration: types.Migration{File: "tenants/001.sql"}, Schemas: nil}}, 0, false)
	assert.Nil(t, version)
	assert.Equal(t, int32(0), summary.MigrationsGrandTotal)
	assert.Nil(t, mock.ExpectationsWereMet())
}
