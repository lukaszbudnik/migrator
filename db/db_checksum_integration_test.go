package db_test

import (
	"context"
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
)

type mutableLoader struct {
	migrations []types.Migration
}

func (l *mutableLoader) GetSourceMigrations(context.Context) ([]types.Migration, error) {
	return l.migrations, nil
}

func (l *mutableLoader) GetUndoMigrations(context.Context) ([]types.Migration, error) {
	return nil, nil
}

func (l *mutableLoader) HealthCheck(context.Context) error {
	return nil
}

func TestCheckSumValidationAndRepairIntegration(t *testing.T) {
	databases := []string{"postgresql", "mysql", "mssql", "mongodb"}

	for _, database := range databases {
		t.Run(database, func(t *testing.T) {
			configFile := fmt.Sprintf("../test/migrator-%s.yaml", database)
			cfg, err := config.FromFile(configFile)
			assert.Nil(t, err)

			// Ensure at least one tenant exists
			setupConn, err := db.New(newIntegrationTestContext(), cfg)
			assert.Nil(t, err)
			tenants, err := setupConn.GetTenants(context.Background())
			assert.Nil(t, err)
			if len(tenants) == 0 {
				_, _, err = setupConn.CreateTenant(context.Background(), fmt.Sprintf("chk_tenant_%d", time.Now().UnixNano()), "setup-chk-tenant", types.ActionSync, []types.Migration{}, false)
				assert.Nil(t, err)
				tenants, err = setupConn.GetTenants(context.Background())
				assert.Nil(t, err)
			}
			setupConn.Dispose()
			assert.True(t, len(tenants) >= 1)

			ts := time.Now().UnixNano()
			var m1, t1, m2 types.Migration
			if database == "mongodb" {
				m1 = types.Migration{
					Name:          fmt.Sprintf("%d_chk_s1.js", ts),
					SourceDir:     "ref",
					File:          fmt.Sprintf("ref/%d_chk_s1.js", ts),
					MigrationType: types.MigrationTypeSingleMigration,
					Contents:      fmt.Sprintf("db.chk_test_%d.insertOne({k: 1})", ts),
					CheckSum:      fmt.Sprintf("orig-single-%d", ts),
				}
				t1 = types.Migration{
					Name:          fmt.Sprintf("%d_chk_t1.js", ts),
					SourceDir:     "tenants",
					File:          fmt.Sprintf("tenants/%d_chk_t1.js", ts),
					MigrationType: types.MigrationTypeTenantMigration,
					Contents:      fmt.Sprintf("db.chk_test_t_%d.insertOne({k: 1})", ts),
					CheckSum:      fmt.Sprintf("orig-tenant-%d", ts),
				}
				m2 = types.Migration{
					Name:          fmt.Sprintf("%d_chk_s2.js", ts),
					SourceDir:     "ref",
					File:          fmt.Sprintf("ref/%d_chk_s2.js", ts),
					MigrationType: types.MigrationTypeSingleMigration,
					Contents:      fmt.Sprintf("db.chk_test2_%d.insertOne({k: 2})", ts),
					CheckSum:      fmt.Sprintf("pending-single-%d", ts),
				}
			} else {
				m1 = types.Migration{
					Name:          fmt.Sprintf("%d_chk_s1.sql", ts),
					SourceDir:     "public",
					File:          fmt.Sprintf("public/%d_chk_s1.sql", ts),
					MigrationType: types.MigrationTypeSingleMigration,
					Contents:      fmt.Sprintf("create table chk_test_%d (id int)", ts),
					CheckSum:      fmt.Sprintf("orig-single-%d", ts),
				}
				t1 = types.Migration{
					Name:          fmt.Sprintf("%d_chk_t1.sql", ts),
					SourceDir:     "tenants",
					File:          fmt.Sprintf("tenants/%d_chk_t1.sql", ts),
					MigrationType: types.MigrationTypeTenantMigration,
					Contents:      fmt.Sprintf("create table {schema}.chk_test_t_%d (id int)", ts),
					CheckSum:      fmt.Sprintf("orig-tenant-%d", ts),
				}
				m2 = types.Migration{
					Name:          fmt.Sprintf("%d_chk_s2.sql", ts),
					SourceDir:     "public",
					File:          fmt.Sprintf("public/%d_chk_s2.sql", ts),
					MigrationType: types.MigrationTypeSingleMigration,
					Contents:      fmt.Sprintf("create table chk_test2_%d (id int)", ts),
					CheckSum:      fmt.Sprintf("pending-single-%d", ts),
				}
			}

			ldr := &mutableLoader{migrations: []types.Migration{m1, t1}}
			newCoord := func(c *config.Config) coordinator.Coordinator {
				coord, err := coordinator.New(
					newIntegrationTestContext(),
					c,
					&noopMetrics{},
					db.New,
					func(context.Context, *config.Config) loader.Loader { return ldr },
					func(context.Context, *config.Config) notifications.Notifier { return &noopNotifier{} },
				)
				assert.Nil(t, err)
				return coord
			}

			// 1. Initial apply succeeds and validates cleanly
			c := newCoord(cfg)
			res, err := c.CreateVersion(context.Background(), fmt.Sprintf("chk-v1-%d", ts), types.ActionApply, false)
			assert.Nil(t, err)
			assert.NotNil(t, res.Version)
			valid, offending, err := c.VerifySourceMigrationsCheckSums(context.Background())
			assert.Nil(t, err)
			assert.True(t, valid)
			assert.Empty(t, offending)
			c.Dispose()

			// 2. Edit m1 and t1 in source, plus add pending migration m2
			m1Edited := m1
			m1Edited.Contents += " /* edited */"
			m1Edited.CheckSum = fmt.Sprintf("edited-single-%d", ts)

			t1Edited := t1
			t1Edited.Contents += " /* edited */"
			t1Edited.CheckSum = fmt.Sprintf("edited-tenant-%d", ts)

			ldr.migrations = []types.Migration{m1Edited, t1Edited, m2}

			// 3. Validate reports both modified files
			c = newCoord(cfg)
			valid, offending, err = c.VerifySourceMigrationsCheckSums(context.Background())
			assert.Nil(t, err)
			assert.False(t, valid)
			assert.Len(t, offending, 2)

			// 4. CreateVersion(Apply) is blocked with descriptive error
			_, err = c.CreateVersion(context.Background(), fmt.Sprintf("chk-blocked-%d", ts), types.ActionApply, false)
			assert.ErrorIs(t, err, types.ErrChecksumMismatch)
			errMsg := err.Error()
			assert.Contains(t, errMsg, "Checksum validation failed for 2 migration(s)")
			assert.Contains(t, errMsg, m1Edited.File)
			assert.Contains(t, errMsg, t1Edited.File)

			// 5. CreateTenant(Apply) is also blocked
			_, err = c.CreateTenant(context.Background(), fmt.Sprintf("chk-tenant-blocked-%d", ts), types.ActionApply, false, fmt.Sprintf("blocked_t_%d", ts))
			assert.ErrorIs(t, err, types.ErrChecksumMismatch)

			// 6. Dry-run Repair does not persist changes
			dryRepair, err := c.CreateVersion(context.Background(), fmt.Sprintf("chk-repair-dry-%d", ts), types.ActionRepair, true)
			assert.Nil(t, err)
			assert.Equal(t, int32(1), dryRepair.Summary.SingleMigrations)
			assert.Equal(t, int32(1), dryRepair.Summary.TenantMigrations)
			valid, _, err = c.VerifySourceMigrationsCheckSums(context.Background())
			assert.Nil(t, err)
			assert.False(t, valid, "dry-run repair must not persist repaired checksums")

			// 7. Real Repair records audit version for m1 and t1 without applying m2
			repairVerName := fmt.Sprintf("chk-repair-%d", ts)
			repairRes, err := c.CreateVersion(context.Background(), repairVerName, types.ActionRepair, false)
			assert.Nil(t, err)
			assert.NotNil(t, repairRes.Version)
			assert.Equal(t, repairVerName, repairRes.Version.Name)
			assert.Equal(t, int32(1), repairRes.Summary.SingleMigrations)
			assert.Equal(t, int32(1), repairRes.Summary.TenantMigrations)
			assert.Equal(t, int32(1+len(tenants)), repairRes.Summary.MigrationsGrandTotal)

			// 8. Validate now passes!
			valid, offending, err = c.VerifySourceMigrationsCheckSums(context.Background())
			assert.Nil(t, err)
			assert.True(t, valid)
			assert.Empty(t, offending)

			// 9. Audit trail: versions(file: m1.File) contains both original v1 and repair version
			versionsForM1, err := c.GetVersionsByFile(context.Background(), m1.File)
			assert.Nil(t, err)
			assert.Len(t, versionsForM1, 2)

			// 10. Subsequent CreateVersion(Apply) succeeds and applies ONLY pending m2
			applyRes, err := c.CreateVersion(context.Background(), fmt.Sprintf("chk-v3-%d", ts), types.ActionApply, false)
			assert.Nil(t, err)
			assert.NotNil(t, applyRes.Version)
			assert.Equal(t, int32(1), applyRes.Summary.SingleMigrations)
			assert.Equal(t, int32(0), applyRes.Summary.TenantMigrations)
			assert.Equal(t, int32(1), applyRes.Summary.MigrationsGrandTotal)
			c.Dispose()

			// 11. Editing m2 and disabling validateCheckSums allows Apply to proceed
			m2Edited := m2
			m2Edited.CheckSum = fmt.Sprintf("edited-pending-%d", ts)
			ldr.migrations = []types.Migration{m1Edited, t1Edited, m2Edited}

			validateFalse := false
			cfgDisabled := *cfg
			cfgDisabled.ValidateCheckSums = &validateFalse
			cDisabled := newCoord(&cfgDisabled)
			valid, _, err = cDisabled.VerifySourceMigrationsCheckSums(context.Background())
			assert.Nil(t, err)
			assert.False(t, valid)
			noErrRes, err := cDisabled.CreateVersion(context.Background(), fmt.Sprintf("chk-bypass-%d", ts), types.ActionApply, false)
			assert.Nil(t, err)
			assert.NotNil(t, noErrRes)
			assert.Nil(t, noErrRes.Version) // nothing new to apply
			cDisabled.Dispose()
		})
	}
}
