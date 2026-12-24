package db

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/lukaszbudnik/migrator/v2027/config"
	"github.com/lukaszbudnik/migrator/v2027/types"
	"github.com/stretchr/testify/assert"
)

func getSupportedDatabases() []string {
	return []string{"postgresql", "mysql", "mssql"}
}

func TestGetTenants(t *testing.T) {
	supportedDatabases := getSupportedDatabases()

	for _, database := range supportedDatabases {
		t.Run(database, func(t *testing.T) {
			configFile := fmt.Sprintf("../test/migrator-%s.yaml", database)
			config, err := config.FromFile(configFile)
			assert.Nil(t, err)

			connector, err := New(newTestContext(), config)
			assert.Nil(t, err)
			defer connector.Dispose()

			tenants, err := connector.GetTenants(context.Background())
			assert.Nil(t, err)

			assert.True(t, len(tenants) >= 3)
			assert.Contains(t, tenants, types.Tenant{Name: "abc"})
			assert.Contains(t, tenants, types.Tenant{Name: "def"})
			assert.Contains(t, tenants, types.Tenant{Name: "xyz"})
		})
	}
}

func TestCreateVersion(t *testing.T) {
	supportedDatabases := getSupportedDatabases()

	for _, database := range supportedDatabases {
		t.Run(database, func(t *testing.T) {
			configFile := fmt.Sprintf("../test/migrator-%s.yaml", database)
			config, err := config.FromFile(configFile)
			assert.Nil(t, err)

			connector, err := New(newTestContext(), config)
			assert.Nil(t, err)
			defer connector.Dispose()

			tenants, err := connector.GetTenants(context.Background())
			assert.Nil(t, err)
			noOfTenants := len(tenants)

			dbMigrationsBefore, err := connector.GetAppliedMigrations(context.Background())
			assert.Nil(t, err)
			lenBefore := len(dbMigrationsBefore)

			p1 := time.Now().UnixNano()
			p2 := time.Now().UnixNano()
			p3 := time.Now().UnixNano()
			p4 := time.Now().UnixNano()
			p5 := time.Now().UnixNano()
			t1 := time.Now().UnixNano()
			t2 := time.Now().UnixNano()
			t3 := time.Now().UnixNano()
			t4 := time.Now().UnixNano()

			// public migrations
			public1 := types.Migration{Name: fmt.Sprintf("%v.sql", p1), SourceDir: "public", File: fmt.Sprintf("public/%v.sql", p1), MigrationType: types.MigrationTypeSingleMigration, Contents: "drop table if exists modules"}
			public2 := types.Migration{Name: fmt.Sprintf("%v.sql", p2), SourceDir: "public", File: fmt.Sprintf("public/%v.sql", p2), MigrationType: types.MigrationTypeSingleMigration, Contents: "create table modules ( k int, v text )"}
			public3 := types.Migration{Name: fmt.Sprintf("%v.sql", p3), SourceDir: "public", File: fmt.Sprintf("public/%v.sql", p3), MigrationType: types.MigrationTypeSingleMigration, Contents: "insert into modules values ( 123, '123' )"}

			// public scripts
			public4 := types.Migration{Name: fmt.Sprintf("%v.sql", p4), SourceDir: "public", File: fmt.Sprintf("public/%v.sql", p4), MigrationType: types.MigrationTypeSingleScript, Contents: "insert into modules values ( 1234, '1234' )"}
			public5 := types.Migration{Name: fmt.Sprintf("%v.sql", p5), SourceDir: "public", File: fmt.Sprintf("public/%v.sql", p5), MigrationType: types.MigrationTypeSingleScript, Contents: "insert into modules values ( 12345, '12345' )"}

			// tenant migrations
			tenant1 := types.Migration{Name: fmt.Sprintf("%v.sql", t1), SourceDir: "tenants", File: fmt.Sprintf("tenants/%v.sql", t1), MigrationType: types.MigrationTypeTenantMigration, Contents: "drop table if exists {schema}.settings"}
			tenant2 := types.Migration{Name: fmt.Sprintf("%v.sql", t2), SourceDir: "tenants", File: fmt.Sprintf("tenants/%v.sql", t2), MigrationType: types.MigrationTypeTenantMigration, Contents: "create table {schema}.settings (k int, v text)"}
			tenant3 := types.Migration{Name: fmt.Sprintf("%v.sql", t3), SourceDir: "tenants", File: fmt.Sprintf("tenants/%v.sql", t3), MigrationType: types.MigrationTypeTenantMigration, Contents: "insert into {schema}.settings values (456, '456') "}

			// tenant scripts
			tenant4 := types.Migration{Name: fmt.Sprintf("%v.sql", t4), SourceDir: "tenants", File: fmt.Sprintf("tenants/%v.sql", t4), MigrationType: types.MigrationTypeTenantScript, Contents: "insert into {schema}.settings values (456, '456') "}

			migrationsToApply := []types.Migration{public1, public2, public3, tenant1, tenant2, tenant3, public4, public5, tenant4}

			results, version, err := connector.CreateVersion(context.Background(), "commit-sha", types.ActionApply, migrationsToApply, false)
			assert.Nil(t, err)

			assert.NotNil(t, version)
			assert.True(t, version.ID > 0)
			assert.Equal(t, "commit-sha", version.Name)
			assert.Equal(t, results.MigrationsGrandTotal+results.ScriptsGrandTotal, int32(len(version.DBMigrations)))
			assert.Equal(t, int32(noOfTenants), results.Tenants)
			assert.Equal(t, int32(3), results.SingleMigrations)
			assert.Equal(t, int32(2), results.SingleScripts)
			assert.Equal(t, int32(3), results.TenantMigrations)
			assert.Equal(t, int32(1), results.TenantScripts)
			assert.Equal(t, int32(noOfTenants*3), results.TenantMigrationsTotal)
			assert.Equal(t, int32(noOfTenants*1), results.TenantScriptsTotal)
			assert.Equal(t, int32(noOfTenants*3+3), results.MigrationsGrandTotal)
			assert.Equal(t, int32(noOfTenants*1+2), results.ScriptsGrandTotal)
			assert.Greater(t, results.Duration, float64(0))

			dbMigrationsAfter, err := connector.GetAppliedMigrations(context.Background())
			assert.Nil(t, err)
			lenAfter := len(dbMigrationsAfter)

			// 3 tenant migrations * no of tenants + 3 public
			// 1 tenant script * no of tenants + 2 public scripts
			expected := (3*noOfTenants + 3) + (1*noOfTenants + 2)
			assert.Equal(t, expected, lenAfter-lenBefore)
		})
	}
}

func TestCreateVersionEmptyMigrationArray(t *testing.T) {
	supportedDatabases := getSupportedDatabases()

	for _, database := range supportedDatabases {
		t.Run(database, func(t *testing.T) {
			configFile := fmt.Sprintf("../test/migrator-%s.yaml", database)
			config, err := config.FromFile(configFile)
			assert.Nil(t, err)

			connector, err := New(newTestContext(), config)
			assert.Nil(t, err)
			defer connector.Dispose()

			migrationsToApply := []types.Migration{}

			results, version, err := connector.CreateVersion(context.Background(), "commit-sha", types.ActionApply, migrationsToApply, false)
			assert.Nil(t, err)
			// empty migrations slice - no version created
			assert.Nil(t, version)
			assert.Equal(t, int32(0), results.MigrationsGrandTotal)
			assert.Equal(t, int32(0), results.ScriptsGrandTotal)
		})
	}
}

func TestGetTenantsSQLDefault(t *testing.T) {
	supportedDatabases := getSupportedDatabases()

	for _, database := range supportedDatabases {
		t.Run(database, func(t *testing.T) {
			configFile := fmt.Sprintf("../test/migrator-%s.yaml", database)
			config, err := config.FromFile(configFile)
			assert.Nil(t, err)

			dialect, err := newDialect(config)
			assert.Nil(t, err)
			connector := baseConnector{config: config, dialect: dialect, db: nil, initialised: false}
			defer connector.Dispose()

			tenantSelectSQL := connector.getTenantSelectSQL(context.Background())

			assert.Equal(t, "select name from migrator.migrator_tenants", tenantSelectSQL)
		})
	}
}

func TestCreateTenant(t *testing.T) {
	supportedDatabases := getSupportedDatabases()

	for _, database := range supportedDatabases {
		t.Run(database, func(t *testing.T) {
			configFile := fmt.Sprintf("../test/migrator-%s.yaml", database)
			config, err := config.FromFile(configFile)
			assert.Nil(t, err)

			connector, err := New(newTestContext(), config)
			assert.Nil(t, err)
			defer connector.Dispose()

			t1 := time.Now().UnixNano()
			t2 := time.Now().UnixNano()
			t3 := time.Now().UnixNano()

			tenant1 := types.Migration{Name: fmt.Sprintf("%v.sql", t1), SourceDir: "tenants", File: fmt.Sprintf("tenants/%v.sql", t1), MigrationType: types.MigrationTypeTenantMigration, Contents: "drop table if exists {schema}.settings"}
			tenant2 := types.Migration{Name: fmt.Sprintf("%v.sql", t2), SourceDir: "tenants", File: fmt.Sprintf("tenants/%v.sql", t2), MigrationType: types.MigrationTypeTenantMigration, Contents: "create table {schema}.settings (k int, v text)"}
			tenant3 := types.Migration{Name: fmt.Sprintf("%v.sql", t3), SourceDir: "tenants", File: fmt.Sprintf("tenants/%v.sql", t3), MigrationType: types.MigrationTypeTenantMigration, Contents: "insert into {schema}.settings values (456, '456')"}

			migrationsToApply := []types.Migration{tenant1, tenant2, tenant3}

			uniqueTenant := fmt.Sprintf("new_test_tenant_%v", time.Now().UnixNano())

			results, version, err := connector.CreateTenant(context.Background(), uniqueTenant, "commit-sha", types.ActionApply, migrationsToApply, false)
			assert.Nil(t, err)

			assert.NotNil(t, version)
			assert.True(t, version.ID > 0)
			assert.Equal(t, "commit-sha", version.Name)
			assert.Equal(t, results.MigrationsGrandTotal+results.ScriptsGrandTotal, int32(len(version.DBMigrations)))

			// applied only for one tenant - the newly added one
			assert.Equal(t, int32(1), results.Tenants)
			// just one tenant so total number of tenant migrations is equal to tenant migrations
			assert.Equal(t, int32(3), results.TenantMigrations)
			assert.Equal(t, int32(3), results.TenantMigrationsTotal)
			assert.Greater(t, results.Duration, float64(0))
		})
	}
}

func TestGetVersions(t *testing.T) {
	supportedDatabases := getSupportedDatabases()

	for _, database := range supportedDatabases {
		t.Run(database, func(t *testing.T) {
			configFile := fmt.Sprintf("../test/migrator-%s.yaml", database)
			config, err := config.FromFile(configFile)
			assert.Nil(t, err)

			connector, err := New(newTestContext(), config)
			assert.Nil(t, err)
			defer connector.Dispose()

			versions, err := connector.GetVersions(context.Background())
			assert.Nil(t, err)

			assert.True(t, len(versions) >= 2)
			// versions are sorted from newest (highest ID) to oldest (lowest ID)
			assert.True(t, versions[0].ID > versions[1].ID)
		})
	}
}

func TestGetVersionsByFile(t *testing.T) {
	supportedDatabases := getSupportedDatabases()

	for _, database := range supportedDatabases {
		t.Run(database, func(t *testing.T) {
			configFile := fmt.Sprintf("../test/migrator-%s.yaml", database)
			config, err := config.FromFile(configFile)
			assert.Nil(t, err)

			connector, err := New(newTestContext(), config)
			assert.Nil(t, err)
			defer connector.Dispose()

			versions, err := connector.GetVersions(context.Background())
			assert.Nil(t, err)
			existingVersion := versions[0]

			versions, err = connector.GetVersionsByFile(context.Background(), versions[0].DBMigrations[0].File)
			assert.Nil(t, err)
			version := versions[0]
			assert.Equal(t, existingVersion.ID, version.ID)
			assert.Equal(t, existingVersion.DBMigrations[0].File, version.DBMigrations[0].File)
			assert.True(t, len(version.DBMigrations) > 0)
		})
	}
}

func TestGetVersionByID(t *testing.T) {
	supportedDatabases := getSupportedDatabases()

	for _, database := range supportedDatabases {
		t.Run(database, func(t *testing.T) {
			configFile := fmt.Sprintf("../test/migrator-%s.yaml", database)
			config, err := config.FromFile(configFile)
			assert.Nil(t, err)

			connector, err := New(newTestContext(), config)
			assert.Nil(t, err)
			defer connector.Dispose()

			versions, err := connector.GetVersions(context.Background())
			assert.Nil(t, err)
			existingVersion := versions[0]

			version, err := connector.GetVersionByID(context.Background(), existingVersion.ID)
			assert.Nil(t, err)
			assert.Equal(t, existingVersion.ID, version.ID)
			assert.True(t, len(version.DBMigrations) > 0)
		})
	}
}

func TestGetVersionByIDNotFound(t *testing.T) {
	supportedDatabases := getSupportedDatabases()

	for _, database := range supportedDatabases {
		t.Run(database, func(t *testing.T) {
			configFile := fmt.Sprintf("../test/migrator-%s.yaml", database)
			config, err := config.FromFile(configFile)
			assert.Nil(t, err)

			connector, err := New(newTestContext(), config)
			assert.Nil(t, err)
			defer connector.Dispose()

			version, err := connector.GetVersionByID(context.Background(), -1)
			assert.Nil(t, version)
			assert.ErrorIs(t, err, types.ErrNotFound)
		})
	}
}

func TestGetDBMigrationByID(t *testing.T) {
	supportedDatabases := getSupportedDatabases()

	for _, database := range supportedDatabases {
		t.Run(database, func(t *testing.T) {
			configFile := fmt.Sprintf("../test/migrator-%s.yaml", database)
			config, err := config.FromFile(configFile)
			assert.Nil(t, err)

			connector, err := New(newTestContext(), config)
			assert.Nil(t, err)
			defer connector.Dispose()

			versions, err := connector.GetVersions(context.Background())
			assert.Nil(t, err)
			existingVersion := versions[0]
			existingDBMigration := existingVersion.DBMigrations[0]

			dbMigration, err := connector.GetDBMigrationByID(context.Background(), existingDBMigration.ID)
			assert.Nil(t, err)
			assert.Equal(t, existingDBMigration.ID, dbMigration.ID)
		})
	}
}

func TestGetDBMigrationByIDNotFound(t *testing.T) {
	supportedDatabases := getSupportedDatabases()

	for _, database := range supportedDatabases {
		t.Run(database, func(t *testing.T) {
			configFile := fmt.Sprintf("../test/migrator-%s.yaml", database)
			config, err := config.FromFile(configFile)
			assert.Nil(t, err)

			connector, err := New(newTestContext(), config)
			assert.Nil(t, err)
			defer connector.Dispose()

			dbMigration, err := connector.GetDBMigrationByID(context.Background(), -1)
			assert.Nil(t, dbMigration)
			assert.ErrorIs(t, err, types.ErrNotFound)
		})
	}
}

func TestAcquireAndReleaseLockIntegration(t *testing.T) {
	supportedDatabases := getSupportedDatabases()

	for _, database := range supportedDatabases {
		t.Run(database, func(t *testing.T) {
			configFile := fmt.Sprintf("../test/migrator-%s.yaml", database)
			cfg1, err := config.FromFile(configFile)
			assert.Nil(t, err)
			cfg2, err := config.FromFile(configFile)
			assert.Nil(t, err)
			cfg2.LockTimeout = "200ms"

			c1, err := New(newTestContext(), cfg1)
			assert.Nil(t, err)
			defer c1.Dispose()
			c2, err := New(newTestContext(), cfg2)
			assert.Nil(t, err)
			defer c2.Dispose()

			// c1 acquires the lock
			assert.Nil(t, c1.AcquireLock(context.Background()))

			// c2 cannot acquire while c1 holds the lock and times out
			err = c2.AcquireLock(context.Background())
			assert.NotNil(t, err)
			assert.ErrorIs(t, err, types.ErrLockTimeout)
			assert.Contains(t, err.Error(), "timed out")

			// once c1 releases the lock, c2 acquires it immediately
			assert.Nil(t, c1.ReleaseLock(context.Background()))
			assert.Nil(t, c2.AcquireLock(context.Background()))
			assert.Nil(t, c2.ReleaseLock(context.Background()))
		})
	}
}
