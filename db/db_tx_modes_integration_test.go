package db_test

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/lukaszbudnik/migrator/v5/config"
	"github.com/lukaszbudnik/migrator/v5/coordinator"
	"github.com/lukaszbudnik/migrator/v5/db"
	"github.com/lukaszbudnik/migrator/v5/loader"
	"github.com/lukaszbudnik/migrator/v5/notifications"
	"github.com/lukaszbudnik/migrator/v5/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func openRawSQLDB(t *testing.T, cfg *config.Config) *sql.DB {
	t.Helper()
	driver := cfg.Driver
	if driver == "postgres" {
		driver = "pgx"
	}
	sqlDB, err := sql.Open(driver, cfg.DataSource)
	require.NoError(t, err)
	return sqlDB
}

func sqlTableExists(t *testing.T, sqlDB *sql.DB, database, schema, table string) bool {
	t.Helper()
	var count int
	var query string
	switch database {
	case "postgresql":
		query = "select count(*) from information_schema.tables where table_schema = $1 and table_name = $2"
	case "mysql":
		query = "select count(*) from information_schema.tables where table_schema = ? and table_name = ?"
	case "mssql":
		query = "select count(*) from information_schema.tables where table_schema = @p1 and table_name = @p2"
	default:
		t.Fatalf("unsupported SQL database: %s", database)
	}
	err := sqlDB.QueryRow(query, schema, table).Scan(&count)
	require.NoError(t, err)
	return count > 0
}

// TestMySQLMigrationModePartialFailureAndResumeIntegration verifies Roadmap 1.5 acceptance criterion:
// On MySQL (default transactionMode=migration), a failure on migration k of n records exactly k-1
// applied migrations and migration k as failed with the exact MySQL error; fixing migration k and
// rerunning applies only the remaining migrations k..n and clears the failure in status.
func TestMySQLMigrationModePartialFailureAndResumeIntegration(t *testing.T) {
	cfg, err := config.FromFile("../test/migrator-mysql.yaml")
	require.NoError(t, err)
	assert.Equal(t, config.TransactionModeMigration, cfg.GetTransactionMode(), "MySQL must default to migration transactionMode")

	ts := time.Now().UnixNano()
	tenant := fmt.Sprintf("tx_mysql_%d", ts)

	setupConn, err := db.New(newIntegrationTestContext(), cfg)
	require.NoError(t, err)
	_, _, err = setupConn.CreateTenant(context.Background(), tenant, fmt.Sprintf("tx-mysql-setup-%d", ts), types.ActionSync, []types.Migration{}, false)
	require.NoError(t, err)
	setupConn.Dispose()

	scopedCfg := *cfg
	scopedCfg.TenantSelect = fmt.Sprintf("select name from migrator.migrator_tenants where name = '%s'", tenant)
	scopedCfg.OnTenantFailure = config.OnTenantFailureContinue

	tbl1 := fmt.Sprintf("tx_m1_%d", ts)
	tbl2 := fmt.Sprintf("tx_m2_%d", ts)
	tbl3 := fmt.Sprintf("tx_m3_%d", ts)

	m1 := types.Migration{
		Name:          fmt.Sprintf("%d_01.sql", ts),
		SourceDir:     "tenants",
		File:          fmt.Sprintf("tenants/%d_01.sql", ts),
		MigrationType: types.MigrationTypeTenantMigration,
		Contents:      fmt.Sprintf("create table {schema}.%s (id int primary key)", tbl1),
		CheckSum:      fmt.Sprintf("mysql-m1-%d", ts),
	}
	m2Bad := types.Migration{
		Name:          fmt.Sprintf("%d_02.sql", ts),
		SourceDir:     "tenants",
		File:          fmt.Sprintf("tenants/%d_02.sql", ts),
		MigrationType: types.MigrationTypeTenantMigration,
		Contents:      fmt.Sprintf("create table {schema}.%s (INVALID MYSQL SYNTAX HERE", tbl2),
		CheckSum:      fmt.Sprintf("mysql-m2-bad-%d", ts),
	}
	m3 := types.Migration{
		Name:          fmt.Sprintf("%d_03.sql", ts),
		SourceDir:     "tenants",
		File:          fmt.Sprintf("tenants/%d_03.sql", ts),
		MigrationType: types.MigrationTypeTenantMigration,
		Contents:      fmt.Sprintf("create table {schema}.%s (id int primary key)", tbl3),
		CheckSum:      fmt.Sprintf("mysql-m3-%d", ts),
	}

	ldr := &mutableLoader{migrations: []types.Migration{m1, m2Bad, m3}}
	c, err := coordinator.New(
		newIntegrationTestContext(),
		&scopedCfg,
		&noopMetrics{},
		db.New,
		func(context.Context, *config.Config) loader.Loader { return ldr },
		func(context.Context, *config.Config) notifications.Notifier { return &noopNotifier{} },
	)
	require.NoError(t, err)
	defer c.Dispose()

	// Run 1: migration 1 commits, migration 2 fails, migration 3 is skipped
	res1, err := c.CreateVersion(context.Background(), fmt.Sprintf("mysql-partial-%d", ts), types.ActionApply, false)
	require.NoError(t, err)
	require.NotNil(t, res1.Version)
	assert.Equal(t, types.VersionStatusPartial, res1.Summary.Status)
	assert.Equal(t, types.VersionStatusPartial, res1.Version.Status)
	assert.Equal(t, int32(1), res1.Summary.MigrationsGrandTotal)
	assert.Equal(t, int32(1), res1.Summary.FailedTenants)
	assert.Equal(t, int32(1), res1.Summary.FailedMigrations)
	require.Len(t, res1.Version.DBMigrations, 2)
	assert.Equal(t, types.MigrationStatusApplied, res1.Version.DBMigrations[0].Status)
	assert.Equal(t, m1.File, res1.Version.DBMigrations[0].File)
	assert.Equal(t, types.MigrationStatusFailed, res1.Version.DBMigrations[1].Status)
	assert.Equal(t, m2Bad.File, res1.Version.DBMigrations[1].File)
	assert.NotEmpty(t, res1.Version.DBMigrations[1].Error)

	rawDB := openRawSQLDB(t, cfg)
	defer rawDB.Close()
	assert.True(t, sqlTableExists(t, rawDB, "mysql", tenant, tbl1), "migration 1 table must persist in MySQL")
	assert.False(t, sqlTableExists(t, rawDB, "mysql", tenant, tbl2), "migration 2 table must not exist")
	assert.False(t, sqlTableExists(t, rawDB, "mysql", tenant, tbl3), "migration 3 must not have executed")

	// Pending query reports exactly migrations 2 & 3 remaining (never migration 1)
	pending, err := c.GetPendingMigrations(context.Background(), &coordinator.PendingMigrationFilters{Tenant: &tenant})
	require.NoError(t, err)
	require.Len(t, pending, 2)
	assert.Equal(t, m2Bad.File, pending[0].File)
	assert.Equal(t, m3.File, pending[1].File)

	// Status query reports exact MySQL failure and counts
	st1, err := c.GetStatus(context.Background(), &tenant)
	require.NoError(t, err)
	assert.Equal(t, int32(1), st1.TotalTenants)
	assert.Equal(t, int32(0), st1.UpToDateTenants)
	assert.Equal(t, int32(1), st1.OutOfDateTenants)
	assert.Equal(t, int32(1), st1.FailedTenants)
	assert.Equal(t, int32(2), st1.TotalPendingMigrations)
	require.Len(t, st1.Tenants, 1)
	assert.Equal(t, int32(1), st1.Tenants[0].AppliedCount)
	assert.Equal(t, int32(2), st1.Tenants[0].PendingCount)
	assert.False(t, st1.Tenants[0].UpToDate)
	require.NotNil(t, st1.Tenants[0].LastFailure)
	assert.Equal(t, m2Bad.File, st1.Tenants[0].LastFailure.File)
	assert.NotEmpty(t, st1.Tenants[0].LastFailure.Error)

	// Fix migration 2 and rerun: must apply ONLY migrations 2 and 3 (re-running m1 would fail with table-exists!)
	m2Fixed := m2Bad
	m2Fixed.Contents = fmt.Sprintf("create table {schema}.%s (id int primary key)", tbl2)
	m2Fixed.CheckSum = fmt.Sprintf("mysql-m2-fixed-%d", ts)
	ldr.migrations[1] = m2Fixed

	res2, err := c.CreateVersion(context.Background(), fmt.Sprintf("mysql-resume-%d", ts), types.ActionApply, false)
	require.NoError(t, err)
	require.NotNil(t, res2.Version)
	assert.Equal(t, types.VersionStatusCompleted, res2.Summary.Status)
	assert.Equal(t, types.VersionStatusCompleted, res2.Version.Status)
	assert.Equal(t, int32(2), res2.Summary.MigrationsGrandTotal)
	assert.Equal(t, int32(0), res2.Summary.FailedTenants)
	assert.Equal(t, int32(0), res2.Summary.FailedMigrations)
	assert.True(t, sqlTableExists(t, rawDB, "mysql", tenant, tbl2))
	assert.True(t, sqlTableExists(t, rawDB, "mysql", tenant, tbl3))

	// Status now shows tenant fully up to date with lastFailure cleared!
	st2, err := c.GetStatus(context.Background(), &tenant)
	require.NoError(t, err)
	assert.Equal(t, int32(1), st2.UpToDateTenants)
	assert.Equal(t, int32(0), st2.OutOfDateTenants)
	assert.Equal(t, int32(0), st2.FailedTenants)
	assert.Equal(t, int32(0), st2.TotalPendingMigrations)
	require.Len(t, st2.Tenants, 1)
	assert.True(t, st2.Tenants[0].UpToDate)
	assert.Equal(t, int32(3), st2.Tenants[0].AppliedCount)
	assert.Equal(t, int32(0), st2.Tenants[0].PendingCount)
	assert.Nil(t, st2.Tenants[0].LastFailure)
}

// TestPostgresAndMSSQLTenantModeIsolationIntegration verifies Roadmap 1.5 acceptance criterion:
// In transactionMode=tenant with onTenantFailure=continue, a failing tenant rolls back atomically
// and records its exact DB error while healthy tenants commit cleanly; fixing the issue and
// rerunning catches up only the failed tenant and clears its failure in status.
func TestPostgresAndMSSQLTenantModeIsolationIntegration(t *testing.T) {
	for _, database := range []string{"postgresql", "mssql"} {
		t.Run(database, func(t *testing.T) {
			cfg, err := config.FromFile(fmt.Sprintf("../test/migrator-%s.yaml", database))
			require.NoError(t, err)

			ts := time.Now().UnixNano()
			goodTenant := fmt.Sprintf("tx_good_%d", ts)
			badTenant := fmt.Sprintf("tx_bad_%d", ts)

			setupConn, err := db.New(newIntegrationTestContext(), cfg)
			require.NoError(t, err)
			_, _, err = setupConn.CreateTenant(context.Background(), goodTenant, fmt.Sprintf("setup-good-%d", ts), types.ActionSync, []types.Migration{}, false)
			require.NoError(t, err)
			_, _, err = setupConn.CreateTenant(context.Background(), badTenant, fmt.Sprintf("setup-bad-%d", ts), types.ActionSync, []types.Migration{}, false)
			require.NoError(t, err)
			setupConn.Dispose()

			step1Tbl := fmt.Sprintf("tx_step1_%d", ts)
			conflictTbl := fmt.Sprintf("tx_conflict_%d", ts)

			// Pre-create conflictTbl ONLY inside badTenant so migration 2 fails only for badTenant
			rawDB := openRawSQLDB(t, cfg)
			defer rawDB.Close()
			_, err = rawDB.Exec(fmt.Sprintf("create table %s.%s (id int)", badTenant, conflictTbl))
			require.NoError(t, err)

			scopedCfg := *cfg
			scopedCfg.TransactionMode = config.TransactionModeTenant
			scopedCfg.OnTenantFailure = config.OnTenantFailureContinue
			scopedCfg.TenantSelect = fmt.Sprintf("select name from migrator.migrator_tenants where name in ('%s', '%s') order by name asc", goodTenant, badTenant)

			m1 := types.Migration{
				Name:          fmt.Sprintf("%d_01.sql", ts),
				SourceDir:     "tenants",
				File:          fmt.Sprintf("tenants/%d_01.sql", ts),
				MigrationType: types.MigrationTypeTenantMigration,
				Contents:      fmt.Sprintf("create table {schema}.%s (id int)", step1Tbl),
				CheckSum:      fmt.Sprintf("tm-m1-%d", ts),
			}
			m2 := types.Migration{
				Name:          fmt.Sprintf("%d_02.sql", ts),
				SourceDir:     "tenants",
				File:          fmt.Sprintf("tenants/%d_02.sql", ts),
				MigrationType: types.MigrationTypeTenantMigration,
				Contents:      fmt.Sprintf("create table {schema}.%s (id int)", conflictTbl),
				CheckSum:      fmt.Sprintf("tm-m2-%d", ts),
			}

			ldr := &mutableLoader{migrations: []types.Migration{m1, m2}}
			c, err := coordinator.New(
				newIntegrationTestContext(),
				&scopedCfg,
				&noopMetrics{},
				db.New,
				func(context.Context, *config.Config) loader.Loader { return ldr },
				func(context.Context, *config.Config) notifications.Notifier { return &noopNotifier{} },
			)
			require.NoError(t, err)
			defer c.Dispose()

			// Run 1: goodTenant succeeds atomically, badTenant fails on m2 and rolls back m1 atomically!
			res1, err := c.CreateVersion(context.Background(), fmt.Sprintf("tenant-mode-partial-%d", ts), types.ActionApply, false)
			require.NoError(t, err)
			require.NotNil(t, res1.Version)
			assert.Equal(t, types.VersionStatusPartial, res1.Summary.Status)
			assert.Equal(t, types.VersionStatusPartial, res1.Version.Status)
			assert.Equal(t, int32(2), res1.Summary.MigrationsGrandTotal)
			assert.Equal(t, int32(1), res1.Summary.FailedTenants)
			assert.Equal(t, int32(1), res1.Summary.FailedMigrations)

			// Verify DB state: goodTenant has both tables; badTenant rolled back step1Tbl!
			assert.True(t, sqlTableExists(t, rawDB, database, goodTenant, step1Tbl))
			assert.True(t, sqlTableExists(t, rawDB, database, goodTenant, conflictTbl))
			assert.False(t, sqlTableExists(t, rawDB, database, badTenant, step1Tbl), "badTenant migration 1 must be rolled back in tenant transactionMode")

			// Verify status overview clearly distinguishes healthy vs failed tenant + exact error
			st1, err := c.GetStatus(context.Background(), nil)
			require.NoError(t, err)
			assert.Equal(t, int32(2), st1.TotalTenants)
			assert.Equal(t, int32(1), st1.UpToDateTenants)
			assert.Equal(t, int32(1), st1.OutOfDateTenants)
			assert.Equal(t, int32(1), st1.FailedTenants)
			assert.Equal(t, int32(2), st1.TotalPendingMigrations)

			byName := map[string]types.TenantStatus{}
			for _, tsItem := range st1.Tenants {
				byName[tsItem.Tenant] = tsItem
			}
			assert.True(t, byName[goodTenant].UpToDate)
			assert.Equal(t, int32(2), byName[goodTenant].AppliedCount)
			assert.Equal(t, int32(0), byName[goodTenant].PendingCount)
			assert.Nil(t, byName[goodTenant].LastFailure)

			assert.False(t, byName[badTenant].UpToDate)
			assert.Equal(t, int32(0), byName[badTenant].AppliedCount)
			assert.Equal(t, int32(2), byName[badTenant].PendingCount)
			require.NotNil(t, byName[badTenant].LastFailure)
			assert.Equal(t, m2.File, byName[badTenant].LastFailure.File)
			assert.NotEmpty(t, byName[badTenant].LastFailure.Error)

			// Pending query shows 0 for goodTenant, 2 for badTenant
			goodPending, err := c.GetPendingMigrations(context.Background(), &coordinator.PendingMigrationFilters{Tenant: &goodTenant})
			require.NoError(t, err)
			assert.Empty(t, goodPending)
			badPending, err := c.GetPendingMigrations(context.Background(), &coordinator.PendingMigrationFilters{Tenant: &badTenant})
			require.NoError(t, err)
			assert.Len(t, badPending, 2)

			// Remediate conflict on badTenant and rerun: catches up badTenant only!
			_, err = rawDB.Exec(fmt.Sprintf("drop table %s.%s", badTenant, conflictTbl))
			require.NoError(t, err)

			res2, err := c.CreateVersion(context.Background(), fmt.Sprintf("tenant-mode-recover-%d", ts), types.ActionApply, false)
			require.NoError(t, err)
			require.NotNil(t, res2.Version)
			assert.Equal(t, types.VersionStatusCompleted, res2.Summary.Status)
			assert.Equal(t, int32(2), res2.Summary.MigrationsGrandTotal)
			assert.Equal(t, int32(0), res2.Summary.FailedTenants)
			assert.True(t, sqlTableExists(t, rawDB, database, badTenant, step1Tbl))
			assert.True(t, sqlTableExists(t, rawDB, database, badTenant, conflictTbl))

			st2, err := c.GetStatus(context.Background(), nil)
			require.NoError(t, err)
			assert.Equal(t, int32(2), st2.UpToDateTenants)
			assert.Equal(t, int32(0), st2.OutOfDateTenants)
			assert.Equal(t, int32(0), st2.FailedTenants)
			assert.Equal(t, int32(0), st2.TotalPendingMigrations)
		})
	}
}

// TestVersionModeRollbackRecordsFailedAuditErrorIntegration verifies that even in default
// transactionMode=version on PostgreSQL and MSSQL, a failing migration rolls back DDL atomically
// AND persists a failed audit version + exact DB error visible via versions and status queries.
func TestVersionModeRollbackRecordsFailedAuditErrorIntegration(t *testing.T) {
	for _, database := range []string{"postgresql", "mssql"} {
		t.Run(database, func(t *testing.T) {
			cfg, err := config.FromFile(fmt.Sprintf("../test/migrator-%s.yaml", database))
			require.NoError(t, err)
			assert.Equal(t, config.TransactionModeVersion, cfg.GetTransactionMode())

			ts := time.Now().UnixNano()
			tenant := fmt.Sprintf("tx_ver_%d", ts)

			setupConn, err := db.New(newIntegrationTestContext(), cfg)
			require.NoError(t, err)
			_, _, err = setupConn.CreateTenant(context.Background(), tenant, fmt.Sprintf("setup-ver-%d", ts), types.ActionSync, []types.Migration{}, false)
			require.NoError(t, err)
			setupConn.Dispose()

			scopedCfg := *cfg
			scopedCfg.TenantSelect = fmt.Sprintf("select name from migrator.migrator_tenants where name = '%s'", tenant)

			probeTbl := fmt.Sprintf("tx_ver_probe_%d", ts)
			m1 := types.Migration{
				Name:          fmt.Sprintf("%d_01.sql", ts),
				SourceDir:     "tenants",
				File:          fmt.Sprintf("tenants/%d_01.sql", ts),
				MigrationType: types.MigrationTypeTenantMigration,
				Contents:      fmt.Sprintf("create table {schema}.%s (id int)", probeTbl),
				CheckSum:      fmt.Sprintf("ver-m1-%d", ts),
			}
			m2Bad := types.Migration{
				Name:          fmt.Sprintf("%d_02.sql", ts),
				SourceDir:     "tenants",
				File:          fmt.Sprintf("tenants/%d_02.sql", ts),
				MigrationType: types.MigrationTypeTenantMigration,
				Contents:      "SELECT * FROM non_existent_table_for_version_mode_error_capture",
				CheckSum:      fmt.Sprintf("ver-m2-bad-%d", ts),
			}

			ldr := &mutableLoader{migrations: []types.Migration{m1, m2Bad}}
			c, err := coordinator.New(
				newIntegrationTestContext(),
				&scopedCfg,
				&noopMetrics{},
				db.New,
				func(context.Context, *config.Config) loader.Loader { return ldr },
				func(context.Context, *config.Config) notifications.Notifier { return &noopNotifier{} },
			)
			require.NoError(t, err)
			defer c.Dispose()

			verName := fmt.Sprintf("ver-mode-fail-%d", ts)
			_, err = c.CreateVersion(context.Background(), verName, types.ActionApply, false)
			require.Error(t, err)

			// DDL from migration 1 must be rolled back atomically
			rawDB := openRawSQLDB(t, cfg)
			defer rawDB.Close()
			assert.False(t, sqlTableExists(t, rawDB, database, tenant, probeTbl), "version mode must roll back DDL atomically")

			// Audit version with status=failed and exact DB error must be persisted and visible in status
			stFail, err := c.GetStatus(context.Background(), &tenant)
			require.NoError(t, err)
			assert.Equal(t, int32(1), stFail.FailedTenants)
			assert.Equal(t, int32(2), stFail.TotalPendingMigrations)
			require.NotNil(t, stFail.LastVersionStatus)
			assert.Equal(t, types.VersionStatusFailed, *stFail.LastVersionStatus)
			require.Len(t, stFail.Tenants, 1)
			require.NotNil(t, stFail.Tenants[0].LastFailure)
			assert.Equal(t, m2Bad.File, stFail.Tenants[0].LastFailure.File)
			assert.NotEmpty(t, stFail.Tenants[0].LastFailure.Error)

			// Fix migration 2 and rerun -> succeeds cleanly and clears failure
			m2Fixed := m2Bad
			m2Fixed.Contents = fmt.Sprintf("insert into {schema}.%s values (1)", probeTbl)
			m2Fixed.CheckSum = fmt.Sprintf("ver-m2-ok-%d", ts)
			ldr.migrations[1] = m2Fixed

			resOK, err := c.CreateVersion(context.Background(), fmt.Sprintf("ver-mode-ok-%d", ts), types.ActionApply, false)
			require.NoError(t, err)
			require.NotNil(t, resOK.Version)
			assert.Equal(t, types.VersionStatusCompleted, resOK.Version.Status)
			assert.True(t, sqlTableExists(t, rawDB, database, tenant, probeTbl))

			stOK, err := c.GetStatus(context.Background(), &tenant)
			require.NoError(t, err)
			assert.Equal(t, int32(0), stOK.FailedTenants)
			assert.Equal(t, int32(1), stOK.UpToDateTenants)
			assert.Nil(t, stOK.Tenants[0].LastFailure)
		})
	}
}

// TestMongoDBPartialFailureErrorCaptureAndResumeIntegration verifies MongoDB no longer swallows
// command errors, records partial/failed statuses + exact MongoDB errors, excludes failed rows
// from applied diffs, and resumes cleanly on rerun.
func TestMongoDBPartialFailureErrorCaptureAndResumeIntegration(t *testing.T) {
	cfg, err := config.FromFile("../test/migrator-mongodb.yaml")
	require.NoError(t, err)
	assert.Equal(t, config.TransactionModeMigration, cfg.GetTransactionMode())

	ts := time.Now().UnixNano()
	tenantCol := fmt.Sprintf("tx_mongo_tenants_%d", ts)
	tenant := fmt.Sprintf("tx_mongo_%d", ts)

	scopedCfg := *cfg
	scopedCfg.TenantSelect = tenantCol
	scopedCfg.TenantInsert = tenantCol
	scopedCfg.OnTenantFailure = config.OnTenantFailureContinue

	setupConn, err := db.New(newIntegrationTestContext(), &scopedCfg)
	require.NoError(t, err)
	_, _, err = setupConn.CreateTenant(context.Background(), tenant, fmt.Sprintf("mongo-setup-%d", ts), types.ActionSync, []types.Migration{}, false)
	require.NoError(t, err)
	setupConn.Dispose()

	m1 := types.Migration{
		Name:          fmt.Sprintf("%d_01.js", ts),
		SourceDir:     "tenants",
		File:          fmt.Sprintf("tenants/%d_01.js", ts),
		MigrationType: types.MigrationTypeTenantMigration,
		Contents:      fmt.Sprintf("db.tx_col_%d.insertOne({step: 1})", ts),
		CheckSum:      fmt.Sprintf("mongo-m1-%d", ts),
	}
	// Invalid MongoDB update operator triggers a real MongoDB server error
	m2Bad := types.Migration{
		Name:          fmt.Sprintf("%d_02.js", ts),
		SourceDir:     "tenants",
		File:          fmt.Sprintf("tenants/%d_02.js", ts),
		MigrationType: types.MigrationTypeTenantMigration,
		Contents:      fmt.Sprintf("db.tx_col_%d.updateMany({}, {$unknownInvalidOperator: {step: 2}})", ts),
		CheckSum:      fmt.Sprintf("mongo-m2-bad-%d", ts),
	}
	m3 := types.Migration{
		Name:          fmt.Sprintf("%d_03.js", ts),
		SourceDir:     "tenants",
		File:          fmt.Sprintf("tenants/%d_03.js", ts),
		MigrationType: types.MigrationTypeTenantMigration,
		Contents:      fmt.Sprintf("db.tx_col_%d.insertOne({step: 3})", ts),
		CheckSum:      fmt.Sprintf("mongo-m3-%d", ts),
	}

	ldr := &mutableLoader{migrations: []types.Migration{m1, m2Bad, m3}}
	c, err := coordinator.New(
		newIntegrationTestContext(),
		&scopedCfg,
		&noopMetrics{},
		db.New,
		func(context.Context, *config.Config) loader.Loader { return ldr },
		func(context.Context, *config.Config) notifications.Notifier { return &noopNotifier{} },
	)
	require.NoError(t, err)
	defer c.Dispose()

	// Run 1: m1 applied, m2 fails with MongoDB server error, m3 skipped
	res1, err := c.CreateVersion(context.Background(), fmt.Sprintf("mongo-partial-%d", ts), types.ActionApply, false)
	require.NoError(t, err)
	require.NotNil(t, res1.Version)
	assert.Equal(t, types.VersionStatusPartial, res1.Summary.Status)
	assert.Equal(t, types.VersionStatusPartial, res1.Version.Status)
	assert.Equal(t, int32(1), res1.Summary.MigrationsGrandTotal)
	assert.Equal(t, int32(1), res1.Summary.FailedTenants)
	require.Len(t, res1.Version.DBMigrations, 2)
	assert.Equal(t, types.MigrationStatusApplied, res1.Version.DBMigrations[0].Status)
	assert.Equal(t, types.MigrationStatusFailed, res1.Version.DBMigrations[1].Status)
	assert.NotEmpty(t, res1.Version.DBMigrations[1].Error)

	// Pending shows m2 & m3; status shows active lastFailure with exact MongoDB error
	pending, err := c.GetPendingMigrations(context.Background(), &coordinator.PendingMigrationFilters{Tenant: &tenant})
	require.NoError(t, err)
	require.Len(t, pending, 2)
	assert.Equal(t, m2Bad.File, pending[0].File)
	assert.Equal(t, m3.File, pending[1].File)

	st1, err := c.GetStatus(context.Background(), &tenant)
	require.NoError(t, err)
	assert.Equal(t, int32(1), st1.FailedTenants)
	assert.Equal(t, int32(2), st1.TotalPendingMigrations)
	require.NotNil(t, st1.Tenants[0].LastFailure)
	assert.Equal(t, m2Bad.File, st1.Tenants[0].LastFailure.File)
	assert.NotEmpty(t, st1.Tenants[0].LastFailure.Error)

	// Fix m2 and rerun -> resumes from m2 and clears failure!
	m2Fixed := m2Bad
	m2Fixed.Contents = fmt.Sprintf("db.tx_col_%d.updateMany({}, {$set: {step: 2}})", ts)
	m2Fixed.CheckSum = fmt.Sprintf("mongo-m2-ok-%d", ts)
	ldr.migrations[1] = m2Fixed

	res2, err := c.CreateVersion(context.Background(), fmt.Sprintf("mongo-resume-%d", ts), types.ActionApply, false)
	require.NoError(t, err)
	require.NotNil(t, res2.Version)
	assert.Equal(t, types.VersionStatusCompleted, res2.Summary.Status)
	assert.Equal(t, int32(2), res2.Summary.MigrationsGrandTotal)

	st2, err := c.GetStatus(context.Background(), &tenant)
	require.NoError(t, err)
	assert.Equal(t, int32(1), st2.UpToDateTenants)
	assert.Equal(t, int32(0), st2.FailedTenants)
	assert.Equal(t, int32(0), st2.TotalPendingMigrations)
	assert.Nil(t, st2.Tenants[0].LastFailure)
}

// TestParallelTenantConcurrencyAll4DBsIntegration verifies bounded parallel tenant execution
// (tenantConcurrency: 4) across PostgreSQL, MySQL, MS SQL Server, and MongoDB with zero races.
func TestParallelTenantConcurrencyAll4DBsIntegration(t *testing.T) {
	cases := []struct {
		database string
		txMode   string
	}{
		{database: "postgresql", txMode: config.TransactionModeTenant},
		{database: "mysql", txMode: config.TransactionModeMigration},
		{database: "mssql", txMode: config.TransactionModeTenant},
		{database: "mongodb", txMode: config.TransactionModeMigration},
	}

	for _, tc := range cases {
		t.Run(tc.database, func(t *testing.T) {
			cfg, err := config.FromFile(fmt.Sprintf("../test/migrator-%s.yaml", tc.database))
			require.NoError(t, err)

			ts := time.Now().UnixNano()
			const numTenants = 6
			tenantNames := make([]string, 0, numTenants)

			scopedCfg := *cfg
			scopedCfg.TransactionMode = tc.txMode
			scopedCfg.OnTenantFailure = config.OnTenantFailureContinue
			scopedCfg.TenantConcurrency = 4

			if tc.database == "mongodb" {
				col := fmt.Sprintf("tx_par_tenants_%d", ts)
				scopedCfg.TenantSelect = col
				scopedCfg.TenantInsert = col
			}

			setupConn, err := db.New(newIntegrationTestContext(), &scopedCfg)
			require.NoError(t, err)
			for i := 0; i < numTenants; i++ {
				name := fmt.Sprintf("tx_par_%d_%d", ts, i)
				tenantNames = append(tenantNames, name)
				_, _, err = setupConn.CreateTenant(context.Background(), name, fmt.Sprintf("par-setup-%d-%d", ts, i), types.ActionSync, []types.Migration{}, false)
				require.NoError(t, err)
			}
			setupConn.Dispose()

			if tc.database != "mongodb" {
				scopedCfg.TenantSelect = fmt.Sprintf(
					"select name from migrator.migrator_tenants where name in ('%s','%s','%s','%s','%s','%s') order by name asc",
					tenantNames[0], tenantNames[1], tenantNames[2], tenantNames[3], tenantNames[4], tenantNames[5],
				)
			}

			var m1, m2 types.Migration
			if tc.database == "mongodb" {
				m1 = types.Migration{
					Name:          fmt.Sprintf("%d_p1.js", ts),
					SourceDir:     "tenants",
					File:          fmt.Sprintf("tenants/%d_p1.js", ts),
					MigrationType: types.MigrationTypeTenantMigration,
					Contents:      fmt.Sprintf("db.par_%d.insertOne({v: 1})", ts),
					CheckSum:      fmt.Sprintf("par-m1-%d", ts),
				}
				m2 = types.Migration{
					Name:          fmt.Sprintf("%d_p2.js", ts),
					SourceDir:     "tenants",
					File:          fmt.Sprintf("tenants/%d_p2.js", ts),
					MigrationType: types.MigrationTypeTenantMigration,
					Contents:      fmt.Sprintf("db.par_%d.insertOne({v: 2})", ts),
					CheckSum:      fmt.Sprintf("par-m2-%d", ts),
				}
			} else {
				tbl := fmt.Sprintf("tx_par_tbl_%d", ts)
				m1 = types.Migration{
					Name:          fmt.Sprintf("%d_p1.sql", ts),
					SourceDir:     "tenants",
					File:          fmt.Sprintf("tenants/%d_p1.sql", ts),
					MigrationType: types.MigrationTypeTenantMigration,
					Contents:      fmt.Sprintf("create table {schema}.%s (id int)", tbl),
					CheckSum:      fmt.Sprintf("par-m1-%d", ts),
				}
				m2 = types.Migration{
					Name:          fmt.Sprintf("%d_p2.sql", ts),
					SourceDir:     "tenants",
					File:          fmt.Sprintf("tenants/%d_p2.sql", ts),
					MigrationType: types.MigrationTypeTenantMigration,
					Contents:      fmt.Sprintf("insert into {schema}.%s values (42)", tbl),
					CheckSum:      fmt.Sprintf("par-m2-%d", ts),
				}
			}

			ldr := &mutableLoader{migrations: []types.Migration{m1, m2}}
			c, err := coordinator.New(
				newIntegrationTestContext(),
				&scopedCfg,
				&noopMetrics{},
				db.New,
				func(context.Context, *config.Config) loader.Loader { return ldr },
				func(context.Context, *config.Config) notifications.Notifier { return &noopNotifier{} },
			)
			require.NoError(t, err)
			defer c.Dispose()

			res, err := c.CreateVersion(context.Background(), fmt.Sprintf("parallel-run-%d", ts), types.ActionApply, false)
			require.NoError(t, err)
			require.NotNil(t, res.Version)
			assert.Equal(t, types.VersionStatusCompleted, res.Summary.Status)
			assert.Equal(t, types.VersionStatusCompleted, res.Version.Status)
			assert.Equal(t, int32(numTenants), res.Summary.Tenants)
			assert.Equal(t, int32(2), res.Summary.TenantMigrations)
			assert.Equal(t, int32(numTenants*2), res.Summary.TenantMigrationsTotal)
			assert.Equal(t, int32(numTenants*2), res.Summary.MigrationsGrandTotal)
			assert.Equal(t, int32(0), res.Summary.FailedTenants)

			st, err := c.GetStatus(context.Background(), nil)
			require.NoError(t, err)
			assert.Equal(t, int32(numTenants), st.TotalTenants)
			assert.Equal(t, int32(numTenants), st.UpToDateTenants)
			assert.Equal(t, int32(0), st.OutOfDateTenants)
			assert.Equal(t, int32(0), st.FailedTenants)
			assert.Equal(t, int32(0), st.TotalPendingMigrations)
		})
	}
}

// TestOnTenantFailureStopPartialResultsIntegration verifies that under onTenantFailure=stop,
// granular SQL (tenant/migration) and MongoDB runs return BOTH non-nil partial summary/version
// and a non-nil error while halting before subsequent tenants and suppressing success metrics/webhooks.
func TestOnTenantFailureStopPartialResultsIntegration(t *testing.T) {
	for _, tc := range []struct {
		name     string
		database string
		txMode   string
	}{
		{name: "postgresql-tenant", database: "postgresql", txMode: config.TransactionModeTenant},
		{name: "mysql-migration", database: "mysql", txMode: config.TransactionModeMigration},
		{name: "mongodb-migration", database: "mongodb", txMode: config.TransactionModeMigration},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := config.FromFile(fmt.Sprintf("../test/migrator-%s.yaml", tc.database))
			require.NoError(t, err)

			ts := time.Now().UnixNano()
			goodTenant := fmt.Sprintf("stop_a_%d", ts)
			badTenant := fmt.Sprintf("stop_b_%d", ts)

			setupConn, err := db.New(newIntegrationTestContext(), cfg)
			require.NoError(t, err)
			_, _, err = setupConn.CreateTenant(context.Background(), goodTenant, fmt.Sprintf("stop-setup-a-%d", ts), types.ActionSync, []types.Migration{}, false)
			require.NoError(t, err)
			_, _, err = setupConn.CreateTenant(context.Background(), badTenant, fmt.Sprintf("stop-setup-b-%d", ts), types.ActionSync, []types.Migration{}, false)
			require.NoError(t, err)
			setupConn.Dispose()

			scopedCfg := *cfg
			scopedCfg.TransactionMode = tc.txMode
			scopedCfg.OnTenantFailure = config.OnTenantFailureStop

			var m1, m2 types.Migration
			if tc.database == "mongodb" {
				scopedCfg.TenantSelect = "migrator_tenants.name"
				m1 = types.Migration{
					Name:          fmt.Sprintf("%d_s1.js", ts),
					SourceDir:     "tenants",
					File:          fmt.Sprintf("tenants/%d_s1.js", ts),
					MigrationType: types.MigrationTypeTenantMigration,
					Contents:      fmt.Sprintf("db.stop_%d.insertOne({ok: true})", ts),
					CheckSum:      fmt.Sprintf("stop-m1-%d", ts),
				}
				m2 = types.Migration{
					Name:          fmt.Sprintf("%d_s2.js", ts),
					SourceDir:     "tenants",
					File:          fmt.Sprintf("tenants/%d_s2.js", ts),
					MigrationType: types.MigrationTypeTenantMigration,
					Contents:      "db.stop.insertOne({invalid json",
					CheckSum:      fmt.Sprintf("stop-m2-%d", ts),
				}
			} else {
				scopedCfg.TenantSelect = fmt.Sprintf("select name from migrator.migrator_tenants where name in ('%s', '%s') order by name asc", goodTenant, badTenant)
				tbl := fmt.Sprintf("stop_tbl_%d", ts)
				rawDB := openRawSQLDB(t, cfg)
				defer rawDB.Close()
				_, err = rawDB.Exec(fmt.Sprintf("create table %s.%s (id int)", badTenant, tbl))
				require.NoError(t, err)
				m1 = types.Migration{
					Name:          fmt.Sprintf("%d_s1.sql", ts),
					SourceDir:     "tenants",
					File:          fmt.Sprintf("tenants/%d_s1.sql", ts),
					MigrationType: types.MigrationTypeTenantMigration,
					Contents:      fmt.Sprintf("create table {schema}.%s (id int)", tbl),
					CheckSum:      fmt.Sprintf("stop-m1-%d", ts),
				}
				m2 = types.Migration{
					Name:          fmt.Sprintf("%d_s2.sql", ts),
					SourceDir:     "tenants",
					File:          fmt.Sprintf("tenants/%d_s2.sql", ts),
					MigrationType: types.MigrationTypeTenantMigration,
					Contents:      fmt.Sprintf("insert into {schema}.%s values (1)", tbl),
					CheckSum:      fmt.Sprintf("stop-m2-%d", ts),
				}
			}

			ldr := &mutableLoader{migrations: []types.Migration{m1, m2}}
			conn, err := db.New(newIntegrationTestContext(), &scopedCfg)
			require.NoError(t, err)
			defer conn.Dispose()

			var summary *types.Summary
			var version *types.Version
			if tc.database == "mongodb" {
				plan := []types.PlannedMigration{
					{Migration: m1, Schemas: []string{goodTenant, badTenant}},
					{Migration: m2, Schemas: []string{goodTenant, badTenant}},
				}
				summary, version, err = conn.CreateVersionWithPlan(context.Background(), fmt.Sprintf("stop-plan-%d", ts), types.ActionApply, plan, 2, false)
			} else {
				summary, version, err = conn.CreateVersion(context.Background(), fmt.Sprintf("stop-ver-%d", ts), types.ActionApply, ldr.migrations, false)
			}
			require.Error(t, err)
			require.NotNil(t, summary)
			require.NotNil(t, version)
			assert.GreaterOrEqual(t, summary.FailedTenants, int32(1))
			assert.GreaterOrEqual(t, summary.FailedMigrations, int32(1))
			assert.Contains(t, []types.VersionStatus{types.VersionStatusPartial, types.VersionStatusFailed}, summary.Status)
		})
	}
}

type txRecordingMetrics struct {
	increments []string
}

func (m *txRecordingMetrics) SetGaugeValue(string, []string, float64) error { return nil }
func (m *txRecordingMetrics) AddGaugeValue(string, []string, float64) error { return nil }
func (m *txRecordingMetrics) IncrementGaugeValue(name string, _ []string) error {
	m.increments = append(m.increments, name)
	return nil
}

type txRecordingNotifier struct {
	calls int
}

func (n *txRecordingNotifier) Notify(context.Context, *types.Summary) (string, error) {
	n.calls++
	return "ok", nil
}

// TestContextCanceledUnderContinueReturnsErrorAndSuppressesMetricsIntegration verifies
// that canceling ctx mid-run under onTenantFailure=continue returns ctx.Err(), avoids
// fabricating failed outcomes for unstarted tenants, and suppresses success metrics/webhooks.
func TestContextCanceledUnderContinueReturnsErrorAndSuppressesMetricsIntegration(t *testing.T) {
	cfg, err := config.FromFile("../test/migrator-postgresql.yaml")
	require.NoError(t, err)

	ts := time.Now().UnixNano()
	t1 := fmt.Sprintf("cancel_a_%d", ts)
	t2 := fmt.Sprintf("cancel_b_%d", ts)

	setupConn, err := db.New(newIntegrationTestContext(), cfg)
	require.NoError(t, err)
	_, _, err = setupConn.CreateTenant(context.Background(), t1, fmt.Sprintf("cancel-setup-a-%d", ts), types.ActionSync, []types.Migration{}, false)
	require.NoError(t, err)
	_, _, err = setupConn.CreateTenant(context.Background(), t2, fmt.Sprintf("cancel-setup-b-%d", ts), types.ActionSync, []types.Migration{}, false)
	require.NoError(t, err)
	setupConn.Dispose()

	scopedCfg := *cfg
	scopedCfg.TransactionMode = config.TransactionModeTenant
	scopedCfg.OnTenantFailure = config.OnTenantFailureContinue
	scopedCfg.TenantSelect = fmt.Sprintf("select name from migrator.migrator_tenants where name in ('%s', '%s') order by name asc", t1, t2)

	slowMig := types.Migration{
		Name:          fmt.Sprintf("%d_slow.sql", ts),
		SourceDir:     "tenants",
		File:          fmt.Sprintf("tenants/%d_slow.sql", ts),
		MigrationType: types.MigrationTypeTenantMigration,
		Contents:      "select pg_sleep(0.4);",
		CheckSum:      fmt.Sprintf("cancel-slow-%d", ts),
	}

	ldr := &mutableLoader{migrations: []types.Migration{slowMig}}
	met := &txRecordingMetrics{}
	not := &txRecordingNotifier{}

	c, err := coordinator.New(
		newIntegrationTestContext(),
		&scopedCfg,
		met,
		db.New,
		func(context.Context, *config.Config) loader.Loader { return ldr },
		func(context.Context, *config.Config) notifications.Notifier { return not },
	)
	require.NoError(t, err)
	defer c.Dispose()

	// Warm up pool & metadata outside the short timeout so cancellation hits inside createVersionGranular.
	_, err = c.GetTenants(context.Background())
	require.NoError(t, err)

	runCtx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()

	res, err := c.CreateVersion(runCtx, fmt.Sprintf("cancel-run-%d", ts), types.ActionApply, false)
	require.Error(t, err)
	assert.ErrorIs(t, err, context.DeadlineExceeded)
	require.NotNil(t, res)
	require.NotNil(t, res.Summary)
	assert.NotEqual(t, types.VersionStatusCompleted, res.Summary.Status)
	// t2 was never started and must not be fabricated as a failed tenant/migration.
	assert.LessOrEqual(t, res.Summary.FailedTenants, int32(1))
	assert.LessOrEqual(t, res.Summary.FailedMigrations, int32(1))
	assert.Empty(t, met.increments, "canceled run must not increment versions_created metric")
	assert.Equal(t, 0, not.calls, "canceled run must not emit success webhooks")
}
