package db

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/lukaszbudnik/migrator/v5/common"
	"github.com/lukaszbudnik/migrator/v5/config"
	"github.com/lukaszbudnik/migrator/v5/types"
	"github.com/stretchr/testify/assert"
)

func newTestContext() context.Context {
	ctx := context.TODO()
	ctx = context.WithValue(ctx, common.RequestIDKey{}, time.Now().Nanosecond())
	return ctx
}

func TestDBCreateConnectorUnknownDriverError(t *testing.T) {
	config := &config.Config{}
	config.Driver = "abcxyz"

	conn, err := New(newTestContext(), config)
	assert.Nil(t, conn)
	assert.ErrorIs(t, err, types.ErrUnsupportedDriver)
	assert.Contains(t, err.Error(), "abcxyz")
}

func TestConnectorInitConnectionError(t *testing.T) {
	config, err := config.FromFile("../test/migrator-postgresql.yaml")
	assert.Nil(t, err)

	config.DataSource = strings.Replace(config.DataSource, "127.0.0.1", "1.0.0.1", -1)

	db, err := New(newTestContext(), config)
	assert.Nil(t, err)
	tenants, err := db.GetTenants(context.Background())
	assert.Nil(t, tenants)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "error initialising migrator: failed to connect to database")
}

func TestCreateVersionDryRunMode(t *testing.T) {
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
	// dry-run mode calls rollback instead of commit
	mock.ExpectRollback()

	// however the results contain correct dry-run data like number of applied migrations/scripts
	results, version, err := connector.CreateVersion(context.Background(), "commit-sha", types.ActionApply, migrationsToApply, true)
	assert.Nil(t, err)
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
	mock.ExpectPrepare("insert into").ExpectExec().WithArgs(m.Name, m.SourceDir, m.File, m.MigrationType, tenant, m.Contents, m.CheckSum, 0, "applied", "").WillReturnResult(sqlmock.NewResult(0, 0))
	// get version
	rows := sqlmock.NewRows([]string{"vid", "vname", "vstatus", "vcreated", "mid", "name", "source_dir", "filename", "type", "db_schema", "created", "contents", "checksum", "mstatus", "error"}).AddRow("123", "vname", "completed", time.Now(), "456", m.Name, m.SourceDir, m.File, m.MigrationType, tenant, time.Now(), m.Contents, m.CheckSum, "applied", "")
	mock.ExpectQuery("select").WillReturnRows(rows)
	mock.ExpectCommit()

	// sync the results contain correct data like number of applied migrations/scripts
	results, version, err := connector.CreateVersion(context.Background(), "commit-sha", types.ActionSync, migrationsToApply, false)
	assert.Nil(t, err)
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
	dialect, err := newDialect(cfg)
	assert.Nil(t, err)
	connector := baseConnector{config: cfg, dialect: dialect, db: db, initialised: true}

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
	mock.ExpectPrepare("insert into migrator.migrator_versions").ExpectQuery().WithArgs("repair-sha", "completed").WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(0))
	// migration metadata insert only — NO migration SQL execution!
	mock.ExpectPrepare("insert into migrator.migrator_migrations")
	mock.ExpectPrepare("insert into").ExpectExec().WithArgs(m.Name, m.SourceDir, m.File, m.MigrationType, tenant, m.Contents, m.CheckSum, 0, "applied", "").WillReturnResult(sqlmock.NewResult(0, 0))
	// get version
	rows := sqlmock.NewRows([]string{"vid", "vname", "vstatus", "vcreated", "mid", "name", "source_dir", "filename", "type", "db_schema", "created", "contents", "checksum", "mstatus", "error"}).
		AddRow("123", "repair-sha", "completed", time.Now(), "456", m.Name, m.SourceDir, m.File, m.MigrationType, tenant, time.Now(), m.Contents, m.CheckSum, "applied", "")
	mock.ExpectQuery("select").WillReturnRows(rows)
	mock.ExpectCommit()

	results, version, err := connector.CreateVersion(context.Background(), "repair-sha", types.ActionRepair, migrationsToRepair, false)
	assert.Nil(t, err)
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

	dialect, err := newDialect(config)
	assert.Nil(t, err)
	connector := baseConnector{config: config, dialect: dialect, db: nil, initialised: false}
	defer connector.Dispose()

	tenantSelectSQL := connector.getTenantSelectSQL(context.Background())

	assert.Equal(t, "select somename from someschema.sometable", tenantSelectSQL)
}

func TestGetSchemaPlaceHolderDefault(t *testing.T) {
	config, err := config.FromFile("../test/migrator-postgresql.yaml")
	assert.Nil(t, err)

	dialect, err := newDialect(config)
	assert.Nil(t, err)
	connector := baseConnector{config: config, dialect: dialect, db: nil, initialised: false}
	defer connector.Dispose()

	placeholder := connector.getSchemaPlaceHolder()

	assert.Equal(t, "{schema}", placeholder)
}

func TestGetSchemaPlaceHolderOverride(t *testing.T) {
	config, err := config.FromFile("../test/migrator-overrides.yaml")
	assert.Nil(t, err)

	dialect, err := newDialect(config)
	assert.Nil(t, err)
	connector := baseConnector{config: config, dialect: dialect, db: nil, initialised: false}
	defer connector.Dispose()

	placeholder := connector.getSchemaPlaceHolder()

	assert.Equal(t, "[schema]", placeholder)
}

func TestCreateTenantDryRunMode(t *testing.T) {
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
	mock.ExpectPrepare("insert into").ExpectExec().WithArgs(tenant).WillReturnResult(sqlmock.NewResult(1, 1))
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
	// dry-run mode calls rollback instead of commit
	mock.ExpectRollback()

	// however the results contain correct dry-run data like number of applied migrations/scripts
	results, version, err := connector.CreateTenant(context.Background(), tenant, "commit-sha", types.ActionApply, migrationsToApply, true)
	assert.Nil(t, err)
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
	mock.ExpectPrepare("insert into").ExpectExec().WithArgs(m.Name, m.SourceDir, m.File, m.MigrationType, tenant, m.Contents, m.CheckSum, 0, "applied", "").WillReturnResult(sqlmock.NewResult(0, 0))
	// get version
	rows := sqlmock.NewRows([]string{"vid", "vname", "vstatus", "vcreated", "mid", "name", "source_dir", "filename", "type", "db_schema", "created", "contents", "checksum", "mstatus", "error"}).AddRow("123", "vname", "completed", time.Now(), "456", m.Name, m.SourceDir, m.File, m.MigrationType, tenant, time.Now(), m.Contents, m.CheckSum, "applied", "")
	mock.ExpectQuery("select").WillReturnRows(rows)
	mock.ExpectCommit()

	// sync results contain correct data like number of applied migrations/scripts
	results, version, err := connector.CreateTenant(context.Background(), tenant, "commit-sha", types.ActionSync, migrationsToApply, false)
	assert.Nil(t, err)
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

	dialect, err := newDialect(config)
	assert.Nil(t, err)
	connector := baseConnector{config: config, dialect: dialect, db: nil, initialised: false}
	defer connector.Dispose()

	tenantInsertSQL := connector.getTenantInsertSQL(context.Background())

	assert.Equal(t, "insert into someschema.sometable (somename) values ($1)", tenantInsertSQL)
}

func TestHealthCheck(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.MonitorPingsOption(true))
	assert.Nil(t, err)

	config := &config.Config{}
	config.Driver = "postgres"
	dialect, err := newDialect(config)
	assert.Nil(t, err)
	connector := baseConnector{config: config, dialect: dialect, db: db, initialised: true}

	mock.ExpectPing().WillReturnError(errors.New("trouble maker"))

	// sync the results contain correct data like number of applied migrations/scripts
	healthCheckErr := connector.HealthCheck(context.Background())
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
	d, err := newDialect(cfg)
	assert.Nil(t, err)
	connector := baseConnector{config: cfg, dialect: d, db: sqlDB, initialised: true}

	m1 := types.Migration{Name: "001.sql", SourceDir: "tenants", File: "tenants/001.sql", MigrationType: types.MigrationTypeTenantMigration, Contents: "insert into {schema}.settings values (1, 'a')", CheckSum: "chk1"}
	m2 := types.Migration{Name: "002.sql", SourceDir: "tenants", File: "tenants/002.sql", MigrationType: types.MigrationTypeTenantMigration, Contents: "insert into {schema}.settings values (2, 'b')", CheckSum: "chk2"}

	plan := []types.PlannedMigration{
		{Migration: m1, Schemas: []string{"xyz"}},
		{Migration: m2, Schemas: []string{"abc", "xyz"}},
	}

	mock.ExpectBegin()
	mock.ExpectPrepare("insert into migrator.migrator_versions")
	mock.ExpectPrepare("insert into migrator.migrator_versions").ExpectQuery().WithArgs("plan-sha", "completed").WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(0))
	mock.ExpectPrepare("insert into migrator.migrator_migrations")
	txInsert := mock.ExpectPrepare("insert into migrator.migrator_migrations")
	// m1 applied only to xyz
	mock.ExpectExec("insert into xyz.settings").WillReturnResult(sqlmock.NewResult(0, 0))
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

	summary, version, err := connector.CreateVersionWithPlan(context.Background(), "plan-sha", types.ActionApply, plan, 2, false)
	assert.Nil(t, err)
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
	d, err := newDialect(cfg)
	assert.Nil(t, err)
	connector := baseConnector{config: cfg, dialect: d, db: sqlDB, initialised: true}

	// Plan with zero target schemas must not begin a transaction or create a version
	summary, version, err := connector.CreateVersionWithPlan(context.Background(), "empty-sha", types.ActionApply, []types.PlannedMigration{{Migration: types.Migration{File: "tenants/001.sql"}, Schemas: nil}}, 0, false)
	assert.Nil(t, err)
	assert.Nil(t, version)
	assert.Equal(t, int32(0), summary.MigrationsGrandTotal)
	assert.Nil(t, mock.ExpectationsWereMet())
}

func TestRunSchemaTasksContextCanceledOmitsSyntheticFailures(t *testing.T) {
	m1 := types.Migration{Name: "001.sql", SourceDir: "tenants", File: "tenants/001.sql", MigrationType: types.MigrationTypeTenantMigration}
	tenantTasks := []schemaTask{
		{schema: "t1", items: []plannedItem{{planIdx: 0, migration: m1}}},
		{schema: "t2", items: []plannedItem{{planIdx: 0, migration: m1}}},
		{schema: "t3", items: []plannedItem{{planIdx: 0, migration: m1}}},
	}

	for _, concurrency := range []int{1, 3} {
		t.Run(fmt.Sprintf("concurrency=%d", concurrency), func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			var started atomic.Int32
			outcomes, singleFailed, ctxErr := runSchemaTasks(ctx, nil, tenantTasks, false, concurrency, func(task schemaTask, isTenant bool) schemaRunOutcome {
				if started.Add(1) == 1 {
					cancel()
				}
				return schemaRunOutcome{schema: task.schema, isTenant: isTenant, applied: task.items}
			})

			assert.False(t, singleFailed)
			assert.ErrorIs(t, ctxErr, context.Canceled)
			assert.NotEmpty(t, outcomes)
			for _, o := range outcomes {
				assert.Nil(t, o.failedMig, "unstarted canceled tasks must not fabricate failed migrations")
				assert.Nil(t, o.failedErr)
			}

			summary := &types.Summary{Tenants: int32(len(tenantTasks))}
			firstFailure := aggregateOutcomesIntoSummary(summary, outcomes)
			adjustStatusForCancellation(summary, ctxErr)
			assert.Nil(t, firstFailure)
			assert.Equal(t, int32(0), summary.FailedMigrations)
			assert.Equal(t, types.VersionStatusPartial, summary.Status)
		})
	}
}

func TestCreateVersionGranularContextCanceledUnderContinue(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	assert.NoError(t, err)
	defer sqlDB.Close()

	cfg := &config.Config{
		Driver:          "postgres",
		TransactionMode: config.TransactionModeTenant,
		OnTenantFailure: config.OnTenantFailureContinue,
	}
	d, err := newDialect(cfg)
	assert.NoError(t, err)
	connector := baseConnector{config: cfg, dialect: d, db: sqlDB, initialised: true}

	m1 := types.Migration{
		Name:          "001.sql",
		SourceDir:     "tenants",
		File:          "tenants/001.sql",
		MigrationType: types.MigrationTypeTenantMigration,
		Contents:      "create table {schema}.t1 (id int)",
		CheckSum:      "chk1",
	}
	plan := []types.PlannedMigration{
		{Migration: m1, Schemas: []string{"t1", "t2"}},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()

	// insertVersionStandalone returns quickly
	mock.ExpectQuery("insert into migrator.migrator_versions").
		WithArgs("cancel-sha", "in_progress").
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(7))
	// Tenant t1 starts and delays long enough for ctx to expire before t2 starts
	mock.ExpectBegin()
	mock.ExpectExec("create table t1.t1").
		WillDelayFor(120 * time.Millisecond).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectRollback()
	// updateVersionStatusStandalone and GetVersionByID run under context.WithoutCancel
	mock.ExpectExec("insert into migrator.migrator_migrations").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("update migrator.migrator_versions").
		WithArgs(sqlmock.AnyArg(), 7).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery("select").
		WillReturnRows(sqlmock.NewRows([]string{"vid", "vname", "vstatus", "vcreated", "mid", "name", "source_dir", "filename", "type", "db_schema", "created", "contents", "checksum", "mstatus", "error"}).
			AddRow(7, "cancel-sha", "failed", time.Now(), nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil))

	summary, version, runErr := connector.CreateVersionWithPlan(ctx, "cancel-sha", types.ActionApply, plan, 2, false)
	assert.ErrorIs(t, runErr, context.DeadlineExceeded)
	assert.NotNil(t, summary)
	assert.NotNil(t, version)
	assert.NotEqual(t, types.VersionStatusCompleted, summary.Status)
	// t2 was never started, so FailedTenants must be at most 1 (only t1 if its in-flight query failed)
	assert.LessOrEqual(t, summary.FailedTenants, int32(1))
	assert.LessOrEqual(t, summary.FailedMigrations, int32(1))
}

func TestRetryLockUntilDeadlineHonorsSharedDeadline(t *testing.T) {
	shared := time.Now().Add(35 * time.Millisecond)
	ctx := context.WithValue(context.Background(), common.LockDeadlineKey{}, shared)

	start := time.Now()
	err := retryLockUntilDeadline(ctx, 5*time.Second, 10*time.Millisecond, func() (bool, error) {
		return false, nil
	})
	elapsed := time.Since(start)
	assert.ErrorIs(t, err, types.ErrLockTimeout)
	assert.Less(t, elapsed, 500*time.Millisecond, "shared LockDeadlineKey must cap lock wait instead of waiting full timeout")
}
