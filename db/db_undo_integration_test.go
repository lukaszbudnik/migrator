package db_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lukaszbudnik/migrator/v5/config"
	"github.com/lukaszbudnik/migrator/v5/pkg/migrator"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setupUndoTestEnv(t *testing.T, database string, multiStatements bool) (string, string, string, *config.Config, string) {
	t.Helper()
	baseCfg, err := config.FromFile(fmt.Sprintf("../test/migrator-%s.yaml", database))
	require.NoError(t, err)

	ts := time.Now().UnixNano()
	tenant := fmt.Sprintf("u_%s_%d", database, ts)
	dir := t.TempDir()
	refDir := filepath.Join(dir, "ref")
	tenantsDir := filepath.Join(dir, "tenants")
	require.NoError(t, os.MkdirAll(refDir, 0755))
	require.NoError(t, os.MkdirAll(tenantsDir, 0755))

	cfg := *baseCfg
	cfg.BaseLocation = dir
	cfg.SingleMigrations = []string{"ref"}
	cfg.TenantMigrations = []string{"tenants"}
	cfg.SingleScripts = nil
	cfg.TenantScripts = nil

	if database == "mongodb" {
		col := fmt.Sprintf("undo_tenants_%d", ts)
		cfg.TenantSelect = col
		cfg.TenantInsert = col
	} else {
		cfg.TenantSelect = fmt.Sprintf("select name from migrator.migrator_tenants where name = '%s'", tenant)
		if database == "mysql" && multiStatements && !strings.Contains(cfg.DataSource, "multiStatements=") {
			cfg.DataSource += "&multiStatements=true"
		}
	}

	return dir, refDir, tenantsDir, &cfg, tenant
}

func TestUndoLifecycleAllFourDatabasesIntegration(t *testing.T) {
	databases := []string{"postgresql", "mysql", "mssql", "mongodb"}

	for _, database := range databases {
		t.Run(database, func(t *testing.T) {
			ctx := context.Background()
			_, refDir, tenantsDir, cfg, tenant := setupUndoTestEnv(t, database, false)
			tenant2 := tenant + "_b"
			cfg.TransactionMode = config.TransactionModeTenant
			cfg.TenantConcurrency = 2
			if database != "mongodb" {
				cfg.TenantSelect = fmt.Sprintf("select name from migrator.migrator_tenants where name in ('%s', '%s')", tenant, tenant2)
			}
			ts := time.Now().UnixNano()

			// Helper to write forward + optional undo files.
			writePair := func(dir, name, fwd, undo string) (string, string) {
				fwdPath := filepath.Join(dir, name)
				require.NoError(t, os.WriteFile(fwdPath, []byte(fwd), 0644))
				var undoPath string
				if undo != "" {
					ext := filepath.Ext(name)
					undoPath = filepath.Join(dir, strings.TrimSuffix(name, ext)+".undo"+ext)
					require.NoError(t, os.WriteFile(undoPath, []byte(undo), 0644))
				}
				return fwdPath, undoPath
			}

			m, err := migrator.New(ctx, cfg)
			require.NoError(t, err)
			defer func() { _ = m.Close() }()

			// Provision two isolated tenants first (no migrations exist yet).
			_, err = m.CreateTenant(ctx, tenant, migrator.ApplyOptions{VersionName: fmt.Sprintf("init-%s-%d", database, ts)})
			require.NoError(t, err)
			_, err = m.CreateTenant(ctx, tenant2, migrator.ApplyOptions{VersionName: fmt.Sprintf("init-%s-%d-b", database, ts)})
			require.NoError(t, err)

			// V1: single table/collection + tenant table/collection (with FK on SQL DBs).
			if database == "mongodb" {
				writePair(refDir, fmt.Sprintf("%d_v1_ref.js", ts),
					fmt.Sprintf("db.undo_ref_%d.insertOne({code: 'US'})", ts),
					fmt.Sprintf("db.undo_ref_%d.drop()", ts))
				writePair(tenantsDir, fmt.Sprintf("%d_v1_t.js", ts+1),
					fmt.Sprintf("db.undo_orders_%d.insertOne({ref: 'US'})", ts),
					fmt.Sprintf("db.undo_orders_%d.drop()", ts))
			} else {
				singleSchema := "migrator"
				writePair(refDir, fmt.Sprintf("%d_v1_ref.sql", ts),
					fmt.Sprintf("CREATE TABLE %s.undo_ref_%d (id INT PRIMARY KEY)", singleSchema, ts),
					fmt.Sprintf("DROP TABLE %s.undo_ref_%d", singleSchema, ts))
				writePair(tenantsDir, fmt.Sprintf("%d_v1_t.sql", ts+1),
					fmt.Sprintf("CREATE TABLE {schema}.undo_ord_%d (id INT PRIMARY KEY, ref_id INT, FOREIGN KEY (ref_id) REFERENCES %s.undo_ref_%d(id))", ts, singleSchema, ts),
					fmt.Sprintf("DROP TABLE {schema}.undo_ord_%d", ts))
			}
			v1Res, err := m.Apply(ctx, migrator.ApplyOptions{VersionName: "v1"})
			require.NoError(t, err)
			require.NotNil(t, v1Res.Version)
			v1ID := v1Res.Version.ID

			// V2: second migration (on MongoDB: proves deleteOne, deleteMany, and key-spec dropIndex without drop()).
			if database == "mongodb" {
				writePair(tenantsDir, fmt.Sprintf("%d_v2_t.js", ts+2),
					fmt.Sprintf("db.undo_orders_%d.createIndex({uniq_k: 1}, {unique: true}); db.undo_orders_%d.insertOne({uniq_k: 'one'}); db.undo_orders_%d.insertOne({uniq_k: 'm1', grp: 'g'}); db.undo_orders_%d.insertOne({uniq_k: 'm2', grp: 'g'})", ts, ts, ts, ts),
					fmt.Sprintf("db.undo_orders_%d.deleteOne({uniq_k: 'one'}); db.undo_orders_%d.deleteMany({grp: 'g'}); db.undo_orders_%d.dropIndex({uniq_k: 1})", ts, ts, ts))
			} else {
				writePair(tenantsDir, fmt.Sprintf("%d_v2_t.sql", ts+2),
					fmt.Sprintf("INSERT INTO {schema}.undo_ord_%d (id, ref_id) VALUES (1, NULL)", ts),
					fmt.Sprintf("DELETE FROM {schema}.undo_ord_%d WHERE id = 1", ts))
			}
			v2Res, err := m.Apply(ctx, migrator.ApplyOptions{VersionName: "v2"})
			require.NoError(t, err)
			require.NotNil(t, v2Res.Version)
			v2ID := v2Res.Version.ID

			// V3: third migration (on MongoDB: tests named dropIndex('idx_v3_k') and drop()).
			var v3FwdPath, v3UndoPath string
			var v3UndoContent string
			if database == "mongodb" {
				v3UndoContent = fmt.Sprintf("db.undo_v3_%d.dropIndex('idx_v3_k'); db.undo_v3_%d.drop()", ts, ts)
				v3FwdPath, v3UndoPath = writePair(tenantsDir, fmt.Sprintf("%d_v3_t.js", ts+3),
					fmt.Sprintf("db.undo_v3_%d.insertOne({k: 1}); db.undo_v3_%d.createIndex({k: 1}, {name: 'idx_v3_k'})", ts, ts),
					v3UndoContent)
			} else {
				v3UndoContent = fmt.Sprintf("DROP TABLE {schema}.undo_v3_%d", ts)
				v3FwdPath, v3UndoPath = writePair(tenantsDir, fmt.Sprintf("%d_v3_t.sql", ts+3),
					fmt.Sprintf("CREATE TABLE {schema}.undo_v3_%d (id INT PRIMARY KEY)", ts),
					v3UndoContent)
			}
			v3Res, err := m.Apply(ctx, migrator.ApplyOptions{VersionName: "v3"})
			require.NoError(t, err)
			require.NotNil(t, v3Res.Version)

			// 1. Pre-flight ErrMissingUndoMigration when V3 undo file is absent.
			require.NoError(t, os.Remove(v3UndoPath))
			_, err = m.Undo(ctx, migrator.UndoOptions{VersionName: "undo-missing"})
			require.ErrorIs(t, err, migrator.ErrMissingUndoMigration)
			st, err := m.Status(ctx, &tenant)
			require.NoError(t, err)
			assert.Equal(t, int32(0), st.TotalPendingMigrations, "missing undo must not change DB state")

			// Restore V3 undo file.
			require.NoError(t, os.WriteFile(v3UndoPath, []byte(v3UndoContent), 0644))

			// 2. DryRun undo must leave V3 applied (never execute DROP TABLE even on MySQL).
			dryRes, err := m.Undo(ctx, migrator.UndoOptions{VersionName: "undo-dry", DryRun: true})
			require.NoError(t, err)
			require.NotNil(t, dryRes.Version)
			assert.Equal(t, migrator.MigrationStatusUndone, dryRes.Version.DBMigrations[0].Status)
			pending, err := m.Pending(ctx, nil)
			require.NoError(t, err)
			assert.Empty(t, pending, "dry-run undo must not mark migrations undone")

			// 3. Default undo reverts only latest active version (V3).
			u3Res, err := m.Undo(ctx, migrator.UndoOptions{VersionName: "undo-v3"})
			require.NoError(t, err)
			require.NotNil(t, u3Res.Version)
			assert.Equal(t, migrator.MigrationStatusUndone, u3Res.Version.DBMigrations[0].Status)

			pending, err = m.Pending(ctx, nil)
			require.NoError(t, err)
			require.Len(t, pending, 2)

			// 4. Edit V3 forward migration and re-apply cleanly (zero checksum mismatch).
			if database == "mongodb" {
				require.NoError(t, os.WriteFile(v3FwdPath, []byte(fmt.Sprintf("db.undo_v3_%d.insertOne({k: 9}); db.undo_v3_%d.createIndex({k: 1}, {name: 'idx_v3_k'})", ts, ts)), 0644))
			} else {
				require.NoError(t, os.WriteFile(v3FwdPath, []byte(fmt.Sprintf("CREATE TABLE {schema}.undo_v3_%d (id INT PRIMARY KEY, note VARCHAR(50))", ts)), 0644))
			}
			_, err = m.Apply(ctx, migrator.ApplyOptions{VersionName: "v3-fixed"})
			require.NoError(t, err)

			// 5. Inclusive TargetVersion=V2.ID reverts V3-fixed AND V2, leaving V1 intact.
			_, err = m.Undo(ctx, migrator.UndoOptions{VersionName: "undo-to-v2", TargetVersion: &v2ID})
			require.NoError(t, err)
			pending, err = m.Pending(ctx, nil)
			require.NoError(t, err)
			assert.Len(t, pending, 4, "V2 and V3 must both be pending for both tenants after inclusive undo to V2")

			// 6. Inclusive TargetVersion=V1.ID reverts remaining V1 in FK-safe reverse order (both tenant tables then single table).
			u1Res, err := m.Undo(ctx, migrator.UndoOptions{VersionName: "undo-to-v1", TargetVersion: &v1ID})
			require.NoError(t, err)
			require.NotNil(t, u1Res.Version)
			assert.Len(t, u1Res.Version.DBMigrations, 3)
			assert.Equal(t, migrator.MigrationTypeTenantMigration, u1Res.Version.DBMigrations[0].MigrationType)
			assert.Equal(t, migrator.MigrationTypeTenantMigration, u1Res.Version.DBMigrations[1].MigrationType)
			assert.Equal(t, migrator.MigrationTypeSingleMigration, u1Res.Version.DBMigrations[2].MigrationType)
			pending, err = m.Pending(ctx, nil)
			require.NoError(t, err)
			assert.Len(t, pending, 7, "all migrations (V1 single + 2x tenant V1/V2/V3) must be pending")

			// 7. Re-running undo against an already-undone target version fails cleanly with ErrInvalidAction.
			_, err = m.Undo(ctx, migrator.UndoOptions{VersionName: "undo-already", TargetVersion: &v1ID})
			require.ErrorIs(t, err, migrator.ErrInvalidAction)

			// 8. Re-apply and test TargetVersion=0: succeeds on a standalone fresh DB or reports
			// ErrMissingUndoMigration when historical migrations in a shared container lack .undo files.
			v4Res, err := m.Apply(ctx, migrator.ApplyOptions{VersionName: "v4-reapply"})
			require.NoError(t, err)
			require.NotNil(t, v4Res.Version)
			zero := int32(0)
			uZeroRes, err := m.Undo(ctx, migrator.UndoOptions{VersionName: "undo-all", TargetVersion: &zero})
			if err == nil {
				require.NotNil(t, uZeroRes.Version)
				pending, err = m.Pending(ctx, nil)
				require.NoError(t, err)
				assert.Len(t, pending, 7)
			} else {
				require.ErrorIs(t, err, migrator.ErrMissingUndoMigration)
				_, err = m.Undo(ctx, migrator.UndoOptions{VersionName: "undo-cleanup", TargetVersion: &v4Res.Version.ID})
				require.NoError(t, err)
			}
		})
	}
}

func TestUndoPartialMigrationContinueOnErrorAllFourDatabasesIntegration(t *testing.T) {
	databases := []string{"postgresql", "mysql", "mssql", "mongodb"}

	for _, database := range databases {
		t.Run(database, func(t *testing.T) {
			ctx := context.Background()
			_, _, tenantsDir, cfg, tenant := setupUndoTestEnv(t, database, true)
			if database == "mysql" || database == "mongodb" {
				cfg.TransactionMode = config.TransactionModeMigration
			}
			ts := time.Now().UnixNano()

			m, err := migrator.New(ctx, cfg)
			require.NoError(t, err)
			defer func() { _ = m.Close() }()

			_, err = m.CreateTenant(ctx, tenant, migrator.ApplyOptions{VersionName: fmt.Sprintf("init-%s-%d", database, ts)})
			require.NoError(t, err)

			var fwdFile, undoFile string
			if database == "mongodb" {
				// 1. insertOne (succeeds) 2. insertOne (succeeds) 3. dropIndex nonexistent (fails!) 4. insertOne (never runs)
				fwdName := fmt.Sprintf("%d_partial.js", ts)
				fwdFile = fmt.Sprintf(
					"db.p_%d.insertOne({k: 1});\ndb.p_%d.insertOne({k: 2});\ndb.p_%d.dropIndex('missing_idx');\ndb.p_%d.insertOne({k: 3});",
					ts, ts, ts, ts,
				)
				// Undo starts with commented failing dropIndex (simulating step 3/4 unapplied), then deletes & drops collection.
				undoFile = fmt.Sprintf(
					"// step 3 cleanup\ndb.p_%d.dropIndex('missing_idx');\n/* step 2 cleanup */\ndb.p_%d.deleteMany({k: 1});\ndb.p_%d.drop();",
					ts, ts, ts,
				)
				require.NoError(t, os.WriteFile(filepath.Join(tenantsDir, fwdName), []byte(fwdFile), 0644))
				require.NoError(t, os.WriteFile(filepath.Join(tenantsDir, fmt.Sprintf("%d_partial.undo.js", ts)), []byte(undoFile), 0644))
			} else {
				// 4-step scenario: 1. CREATE TABLE 2. INSERT 3. failing ALTER/syntax error 4. UPDATE
				fwdName := fmt.Sprintf("%d_partial.sql", ts)
				fwdFile = fmt.Sprintf(
					"CREATE TABLE {schema}.p_%d (id INT PRIMARY KEY, v INT);\nINSERT INTO {schema}.p_%d (id, v) VALUES (1, 10);\nALTER TABLE {schema}.no_such_table_%d ADD bad_col INT;\nUPDATE {schema}.p_%d SET v = 20 WHERE id = 1;",
					ts, ts, ts, ts,
				)
				// Undo starts with failing reverse UPDATE + DROP COLUMN (never applied), then DELETE + DROP TABLE.
				undoFile = fmt.Sprintf(
					"UPDATE {schema}.no_such_table_%d SET bad_col = 0;\nALTER TABLE {schema}.p_%d DROP COLUMN bad_col;\nDELETE FROM {schema}.p_%d WHERE id = 1;\nDROP TABLE IF EXISTS {schema}.p_%d;",
					ts, ts, ts, ts,
				)
				require.NoError(t, os.WriteFile(filepath.Join(tenantsDir, fwdName), []byte(fwdFile), 0644))
				require.NoError(t, os.WriteFile(filepath.Join(tenantsDir, fmt.Sprintf("%d_partial.undo.sql", ts)), []byte(undoFile), 0644))
			}

			// Forward apply must fail on step 3.
			_, applyErr := m.Apply(ctx, migrator.ApplyOptions{VersionName: "partial-v1"})
			require.Error(t, applyErr)

			// Default fail-fast undo must refuse to skip the failed version without ContinueOnError.
			_, undoErr := m.Undo(ctx, migrator.UndoOptions{VersionName: "undo-failfast"})
			require.ErrorIs(t, undoErr, migrator.ErrInvalidAction)
			assert.Contains(t, undoErr.Error(), "continue-on-error")

			// Recovery undo (--continue-on-error) executes every statement past failures, records 'undone' + warnings.
			recRes, err := m.Undo(ctx, migrator.UndoOptions{
				VersionName:     "undo-recovery",
				ContinueOnError: true,
			})
			require.NoError(t, err)
			require.NotNil(t, recRes.Version)
			require.Len(t, recRes.Version.DBMigrations, 1)
			recRow := recRes.Version.DBMigrations[0]
			assert.Equal(t, migrator.MigrationStatusUndone, recRow.Status)
			assert.NotEmpty(t, recRow.Error, "recovery undo should record warnings from failed statements")

			// Failure status clears automatically after recovery undo.
			st, err := m.Status(ctx, &tenant)
			require.NoError(t, err)
			assert.Equal(t, int32(0), st.FailedTenants)

			// Re-apply fixed migration cleanly.
			if database == "mongodb" {
				require.NoError(t, os.WriteFile(filepath.Join(tenantsDir, fmt.Sprintf("%d_partial.js", ts)),
					[]byte(fmt.Sprintf("db.p_%d.insertOne({k: 42})", ts)), 0644))
			} else {
				require.NoError(t, os.WriteFile(filepath.Join(tenantsDir, fmt.Sprintf("%d_partial.sql", ts)),
					[]byte(fmt.Sprintf("CREATE TABLE {schema}.p_%d (id INT PRIMARY KEY, v INT)", ts)), 0644))
			}
			_, err = m.Apply(ctx, migrator.ApplyOptions{VersionName: "partial-fixed"})
			require.NoError(t, err)
			assert.Equal(t, migrator.VersionStatusCompleted, recRes.Summary.Status)
		})
	}
}
