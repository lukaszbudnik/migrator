package db_test

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/lukaszbudnik/migrator/v2027/config"
	"github.com/lukaszbudnik/migrator/v2027/coordinator"
	"github.com/lukaszbudnik/migrator/v2027/db"
	"github.com/lukaszbudnik/migrator/v2027/loader"
	"github.com/lukaszbudnik/migrator/v2027/notifications"
	"github.com/lukaszbudnik/migrator/v2027/types"
	"github.com/stretchr/testify/assert"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// insertExternalTenant simulates an external provisioning system inserting a tenant row
// directly into the tenants table/collection (plus creating its empty schema on SQL DBs)
// without calling migrator's createTenant mutation.
func insertExternalTenant(t *testing.T, database string, cfg *config.Config, tenantName string) {
	t.Helper()

	if database == "mongodb" {
		ctx := context.Background()
		client, err := mongo.Connect(ctx, options.Client().ApplyURI(cfg.DataSource))
		assert.Nil(t, err)
		defer client.Disconnect(ctx)
		_, err = client.Database("migrator").Collection("migrator_tenants").InsertOne(ctx, bson.M{
			"name":    tenantName,
			"created": time.Now(),
		})
		assert.Nil(t, err)
		return
	}

	driver := cfg.Driver
	if driver == "postgres" {
		driver = "pgx"
	}
	sqlDB, err := sql.Open(driver, cfg.DataSource)
	assert.Nil(t, err)
	defer sqlDB.Close()

	switch database {
	case "postgresql", "mysql":
		_, err = sqlDB.Exec(fmt.Sprintf("create schema if not exists %s", tenantName))
		assert.Nil(t, err)
	case "mssql":
		_, err = sqlDB.Exec(fmt.Sprintf("IF NOT EXISTS (select * from information_schema.schemata where schema_name = '%s') BEGIN EXEC sp_executesql N'create schema %s'; END", tenantName, tenantName))
		assert.Nil(t, err)
	}

	switch database {
	case "postgresql":
		_, err = sqlDB.Exec("insert into migrator.migrator_tenants (name) values ($1)", tenantName)
	case "mysql":
		_, err = sqlDB.Exec("insert into migrator.migrator_tenants (name) values (?)", tenantName)
	case "mssql":
		_, err = sqlDB.Exec("insert into migrator.migrator_tenants (name) values (@p1)", tenantName)
	}
	assert.Nil(t, err)
}

func TestPerTenantLaggingTenantCatchUpIntegration(t *testing.T) {
	databases := []string{"postgresql", "mysql", "mssql", "mongodb"}

	for _, database := range databases {
		t.Run(database, func(t *testing.T) {
			configFile := fmt.Sprintf("../test/migrator-%s.yaml", database)
			cfg, err := config.FromFile(configFile)
			assert.Nil(t, err)

			// Ensure at least one initial tenant exists
			setupConn, err := db.New(newIntegrationTestContext(), cfg)
			assert.Nil(t, err)
			initialTenants, err := setupConn.GetTenants(context.Background())
			assert.Nil(t, err)
			if len(initialTenants) == 0 {
				_, _, err = setupConn.CreateTenant(context.Background(), fmt.Sprintf("pt_init_%d", time.Now().UnixNano()), "pt-init-tenant", types.ActionSync, []types.Migration{}, false)
				assert.Nil(t, err)
				initialTenants, err = setupConn.GetTenants(context.Background())
				assert.Nil(t, err)
			}
			setupConn.Dispose()
			assert.True(t, len(initialTenants) >= 1)

			ts := time.Now().UnixNano()
			var mSingle, t1, t2, t3 types.Migration
			if database == "mongodb" {
				mSingle = types.Migration{
					Name:          fmt.Sprintf("%d_pt_s1.js", ts),
					SourceDir:     "ref",
					File:          fmt.Sprintf("ref/%d_pt_s1.js", ts),
					MigrationType: types.MigrationTypeSingleMigration,
					Contents:      fmt.Sprintf("db.pt_s1_%d.insertOne({k: 1})", ts),
					CheckSum:      fmt.Sprintf("pt-s1-%d", ts),
				}
				t1 = types.Migration{
					Name:          fmt.Sprintf("%d_pt_t1.js", ts),
					SourceDir:     "tenants",
					File:          fmt.Sprintf("tenants/%d_pt_t1.js", ts),
					MigrationType: types.MigrationTypeTenantMigration,
					Contents:      fmt.Sprintf("db.pt_t1_%d.insertOne({k: 1})", ts),
					CheckSum:      fmt.Sprintf("pt-t1-%d", ts),
				}
				t2 = types.Migration{
					Name:          fmt.Sprintf("%d_pt_t2.js", ts),
					SourceDir:     "tenants",
					File:          fmt.Sprintf("tenants/%d_pt_t2.js", ts),
					MigrationType: types.MigrationTypeTenantMigration,
					Contents:      fmt.Sprintf("db.pt_t2_%d.insertOne({k: 2})", ts),
					CheckSum:      fmt.Sprintf("pt-t2-%d", ts),
				}
				t3 = types.Migration{
					Name:          fmt.Sprintf("%d_pt_t3.js", ts),
					SourceDir:     "tenants",
					File:          fmt.Sprintf("tenants/%d_pt_t3.js", ts),
					MigrationType: types.MigrationTypeTenantMigration,
					Contents:      fmt.Sprintf("db.pt_t3_%d.insertOne({k: 3})", ts),
					CheckSum:      fmt.Sprintf("pt-t3-%d", ts),
				}
			} else {
				// Deliberately NO "if not exists": re-applying to an existing tenant would immediately fail!
				mSingle = types.Migration{
					Name:          fmt.Sprintf("%d_pt_s1.sql", ts),
					SourceDir:     "public",
					File:          fmt.Sprintf("public/%d_pt_s1.sql", ts),
					MigrationType: types.MigrationTypeSingleMigration,
					Contents:      fmt.Sprintf("create table pt_s1_%d (id int)", ts),
					CheckSum:      fmt.Sprintf("pt-s1-%d", ts),
				}
				t1 = types.Migration{
					Name:          fmt.Sprintf("%d_pt_t1.sql", ts),
					SourceDir:     "tenants",
					File:          fmt.Sprintf("tenants/%d_pt_t1.sql", ts),
					MigrationType: types.MigrationTypeTenantMigration,
					Contents:      fmt.Sprintf("create table {schema}.pt_t1_%d (id int)", ts),
					CheckSum:      fmt.Sprintf("pt-t1-%d", ts),
				}
				t2 = types.Migration{
					Name:          fmt.Sprintf("%d_pt_t2.sql", ts),
					SourceDir:     "tenants",
					File:          fmt.Sprintf("tenants/%d_pt_t2.sql", ts),
					MigrationType: types.MigrationTypeTenantMigration,
					Contents:      fmt.Sprintf("create table {schema}.pt_t2_%d (id int)", ts),
					CheckSum:      fmt.Sprintf("pt-t2-%d", ts),
				}
				t3 = types.Migration{
					Name:          fmt.Sprintf("%d_pt_t3.sql", ts),
					SourceDir:     "tenants",
					File:          fmt.Sprintf("tenants/%d_pt_t3.sql", ts),
					MigrationType: types.MigrationTypeTenantMigration,
					Contents:      fmt.Sprintf("create table {schema}.pt_t3_%d (id int)", ts),
					CheckSum:      fmt.Sprintf("pt-t3-%d", ts),
				}
			}

			ldr := &mutableLoader{migrations: []types.Migration{mSingle, t1, t2}}
			newCoord := func() coordinator.Coordinator {
				coord, err := coordinator.New(
					newIntegrationTestContext(),
					cfg,
					&noopMetrics{},
					db.New,
					func(context.Context, *config.Config) loader.Loader { return ldr },
					func(context.Context, *config.Config) notifications.Notifier { return &noopNotifier{} },
				)
				assert.Nil(t, err)
				return coord
			}

			// 1. Apply initial migrations to existing tenants
			c := newCoord()
			v1Res, err := c.CreateVersion(context.Background(), fmt.Sprintf("pt-v1-%d", ts), types.ActionApply, false)
			assert.Nil(t, err)
			assert.NotNil(t, v1Res.Version)
			assert.Equal(t, int32(1), v1Res.Summary.SingleMigrations)
			assert.Equal(t, int32(2), v1Res.Summary.TenantMigrations)
			assert.Equal(t, int32(2*len(initialTenants)), v1Res.Summary.TenantMigrationsTotal)
			c.Dispose()

			// 2. Insert a new tenant directly into the DB (outside createTenant) + add new migration t3
			extTenant := fmt.Sprintf("pt_ext_%d", ts)
			insertExternalTenant(t, database, cfg, extTenant)
			tenantsAfterExt := len(initialTenants) + 1
			ldr.migrations = []types.Migration{mSingle, t1, t2, t3}

			// 3. Next CreateVersion applies t1 & t2 ONLY to extTenant, and t3 to ALL tenants (without re-running mSingle, or t1/t2 on existing tenants!)
			c = newCoord()
			v2Res, err := c.CreateVersion(context.Background(), fmt.Sprintf("pt-v2-%d", ts), types.ActionApply, false)
			assert.Nil(t, err)
			assert.NotNil(t, v2Res.Version)
			assert.Equal(t, int32(tenantsAfterExt), v2Res.Summary.Tenants)
			assert.Equal(t, int32(0), v2Res.Summary.SingleMigrations)
			assert.Equal(t, int32(3), v2Res.Summary.TenantMigrations)
			assert.Equal(t, int32(1+1+tenantsAfterExt), v2Res.Summary.TenantMigrationsTotal)
			assert.Equal(t, int32(1+1+tenantsAfterExt), v2Res.Summary.MigrationsGrandTotal)

			// Verify extTenant received t1, t2, t3 in v2
			extFiles := map[string]bool{}
			for _, dbm := range v2Res.Version.DBMigrations {
				if dbm.Schema == extTenant {
					extFiles[dbm.File] = true
				}
			}
			assert.True(t, extFiles[t1.File])
			assert.True(t, extFiles[t2.File])
			assert.True(t, extFiles[t3.File])

			// 4. Insert a second external tenant simulating a pre-built legacy tenant; Sync marks ONLY its 3 missing rows
			legacyTenant := fmt.Sprintf("pt_legacy_%d", ts)
			insertExternalTenant(t, database, cfg, legacyTenant)
			syncRes, err := c.CreateVersion(context.Background(), fmt.Sprintf("pt-sync-%d", ts), types.ActionSync, false)
			assert.Nil(t, err)
			assert.NotNil(t, syncRes.Version)
			assert.Equal(t, int32(0), syncRes.Summary.SingleMigrations)
			assert.Equal(t, int32(3), syncRes.Summary.TenantMigrations)
			assert.Equal(t, int32(3), syncRes.Summary.TenantMigrationsTotal)
			for _, dbm := range syncRes.Version.DBMigrations {
				assert.Equal(t, legacyTenant, dbm.Schema)
			}

			// 5. Subsequent Apply is a complete no-op
			noopRes, err := c.CreateVersion(context.Background(), fmt.Sprintf("pt-noop-%d", ts), types.ActionApply, false)
			assert.Nil(t, err)
			assert.Nil(t, noopRes.Version)

			// 6. Edit t1 checksum, insert a third lagging tenant, run Repair -> only already-applied tenants are repaired, NOT the lagging tenant!
			t1Edited := t1
			t1Edited.Contents += " /* repaired */"
			t1Edited.CheckSum = fmt.Sprintf("pt-t1-repaired-%d", ts)
			ldr.migrations = []types.Migration{mSingle, t1Edited, t2, t3}

			laggingTenant := fmt.Sprintf("pt_lag_%d", ts)
			insertExternalTenant(t, database, cfg, laggingTenant)

			repairRes, err := c.CreateVersion(context.Background(), fmt.Sprintf("pt-repair-%d", ts), types.ActionRepair, false)
			assert.Nil(t, err)
			assert.NotNil(t, repairRes.Version)
			assert.Equal(t, int32(1), repairRes.Summary.TenantMigrations)
			assert.Equal(t, int32(tenantsAfterExt+1), repairRes.Summary.TenantMigrationsTotal) // all prior tenants, NOT laggingTenant
			for _, dbm := range repairRes.Version.DBMigrations {
				assert.NotEqual(t, laggingTenant, dbm.Schema, "Repair must not mark a never-migrated lagging tenant as applied")
			}

			// 7. Subsequent Apply executes t1 (edited), t2, t3 on laggingTenant only!
			lagApplyRes, err := c.CreateVersion(context.Background(), fmt.Sprintf("pt-lag-apply-%d", ts), types.ActionApply, false)
			assert.Nil(t, err)
			assert.NotNil(t, lagApplyRes.Version)
			assert.Equal(t, int32(3), lagApplyRes.Summary.TenantMigrationsTotal)
			for _, dbm := range lagApplyRes.Version.DBMigrations {
				assert.Equal(t, laggingTenant, dbm.Schema)
			}

			c.Dispose()
		})
	}
}
