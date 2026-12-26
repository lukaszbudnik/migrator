package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/lukaszbudnik/migrator/v5/cli"
	"github.com/lukaszbudnik/migrator/v5/config"
	"github.com/lukaszbudnik/migrator/v5/db"
	"github.com/lukaszbudnik/migrator/v5/pkg/migrator"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestCLIAllFourDatabasesIntegration(t *testing.T) {
	databases := []string{"postgresql", "mysql", "mssql", "mongodb"}

	for _, database := range databases {
		t.Run(database, func(t *testing.T) {
			ctx := context.Background()
			baseCfg, err := migrator.LoadConfigFile(fmt.Sprintf("../test/migrator-%s.yaml", database))
			require.NoError(t, err)

			ts := time.Now().UnixNano()
			tenant := fmt.Sprintf("cli_%s_%d", database, ts)
			dir := t.TempDir()
			migDir := filepath.Join(dir, "migrations")
			publicDir := filepath.Join(migDir, "public")
			tenantsDir := filepath.Join(migDir, "tenants")
			require.NoError(t, os.MkdirAll(publicDir, 0755))
			require.NoError(t, os.MkdirAll(tenantsDir, 0755))

			cfg := *baseCfg
			cfg.BaseLocation = migDir
			cfg.SingleMigrations = []string{"public"}
			cfg.TenantMigrations = []string{"tenants"}
			cfg.SingleScripts = nil
			cfg.TenantScripts = nil

			var singlePath, tenantPath, singleContents, tenantContents, editedSingleContents string
			if database == "mongodb" {
				tenantCol := fmt.Sprintf("cli_tenants_%d", ts)
				cfg.TenantSelect = tenantCol
				cfg.TenantInsert = tenantCol
				singlePath = filepath.Join(publicDir, fmt.Sprintf("%d_ref.js", ts))
				tenantPath = filepath.Join(tenantsDir, fmt.Sprintf("%d_tenant.js", ts))
				singleContents = fmt.Sprintf("db.cli_ref_%d.insertOne({k: 1})", ts)
				tenantContents = fmt.Sprintf("db.cli_tenant_%d.insertOne({k: 1})", ts)
				editedSingleContents = singleContents + " // edited"
			} else {
				cfg.TenantSelect = fmt.Sprintf("select name from migrator.migrator_tenants where name = '%s'", tenant)
				singlePath = filepath.Join(publicDir, fmt.Sprintf("%d_ref.sql", ts))
				tenantPath = filepath.Join(tenantsDir, fmt.Sprintf("%d_tenant.sql", ts))
				singleContents = fmt.Sprintf("create table cli_ref_%d (id int)", ts)
				tenantContents = fmt.Sprintf("create table {schema}.cli_tenant_%d (id int)", ts)
				editedSingleContents = singleContents + " /* edited */"
			}

			require.NoError(t, os.WriteFile(singlePath, []byte(singleContents), 0644))
			require.NoError(t, os.WriteFile(tenantPath, []byte(tenantContents), 0644))

			rawYAML, err := yaml.Marshal(&cfg)
			require.NoError(t, err)
			cfgFile := filepath.Join(dir, "migrator.yaml")
			require.NoError(t, os.WriteFile(cfgFile, rawYAML, 0644))

			termLog := filepath.Join(dir, "termination-log")

			runJSON := func(args ...string) (int, map[string]any) {
				var stdout, stderr bytes.Buffer
				fullArgs := append([]string{"-c", cfgFile, "--output", "json", "--termination-log", termLog}, args...)
				code := cli.Run(ctx, fullArgs, &stdout, &stderr, cli.Dependencies{})
				assert.Empty(t, stderr.String(), "stderr must remain empty under --output json for %v", args)
				var parsed map[string]any
				require.NoError(t, json.Unmarshal(stdout.Bytes(), &parsed), "stdout not valid JSON for %v: %q", args, stdout.String())
				return code, parsed
			}

			// 1. health
			code, out := runJSON("health")
			assert.Equal(t, cli.ExitOK, code, "health output: %v", out)
			assert.Equal(t, true, out["ok"])

			// 2. status --strict fails before migrations are applied (pending single migration, 0 tenants)
			code, out = runJSON("status", "--strict")
			assert.Equal(t, cli.ExitFailure, code, "status --strict must fail when singleMigrations are pending: %v", out)
			assert.Equal(t, cli.ErrorCodeStatusNotReady, out["errorCode"])

			// 3. pending before apply reports the unapplied single migration
			code, out = runJSON("pending")
			assert.Equal(t, cli.ExitOK, code, "pending output: %v", out)
			assert.Equal(t, true, out["ok"])
			pendingList, ok := out["pending"].([]any)
			require.True(t, ok)
			assert.Len(t, pendingList, 1)

			// 4. apply --dry-run must report planned work without persisting it
			code, out = runJSON("apply", "--version-name", fmt.Sprintf("cli-dry-%d", ts), "--dry-run")
			assert.Equal(t, cli.ExitOK, code, "apply --dry-run output: %v", out)
			assert.Equal(t, true, out["ok"])
			code, out = runJSON("pending")
			assert.Equal(t, cli.ExitOK, code)
			assert.Len(t, out["pending"], 1, "dry-run must not apply pending migrations")

			// 5. create-tenant (provisions tenant + applies tenant migration)
			code, out = runJSON("create-tenant", tenant, "--version-name", fmt.Sprintf("cli-tenant-%d", ts))
			assert.Equal(t, cli.ExitOK, code, "create-tenant output: %v", out)
			assert.Equal(t, true, out["ok"])
			ctSummary, ok := out["summary"].(map[string]any)
			require.True(t, ok)
			assert.Equal(t, float64(1), ctSummary["migrationsGrandTotal"])

			// 6. apply (applies single migration)
			code, out = runJSON("apply", "--version-name", fmt.Sprintf("cli-apply-%d", ts))
			assert.Equal(t, cli.ExitOK, code, "apply output: %v", out)
			assert.Equal(t, true, out["ok"])
			applySummary, ok := out["summary"].(map[string]any)
			require.True(t, ok)
			assert.Equal(t, float64(1), applySummary["migrationsGrandTotal"])

			rawTerm, err := os.ReadFile(termLog)
			require.NoError(t, err)
			assert.LessOrEqual(t, len(rawTerm), 4096)
			var termMap map[string]any
			require.NoError(t, json.Unmarshal(rawTerm, &termMap))
			assert.Equal(t, true, termMap["ok"])
			assert.Equal(t, float64(0), termMap["exitCode"])
			assert.Equal(t, float64(1), termMap["migrationsApplied"])

			// 7. status --strict (clean, up-to-date) both fleet-wide and tenant-scoped
			code, out = runJSON("status", "--strict")
			assert.Equal(t, cli.ExitOK, code, "fleet status output: %v", out)
			assert.Equal(t, true, out["ok"])

			code, out = runJSON("status", "--tenant", tenant, "--strict")
			assert.Equal(t, cli.ExitOK, code, "tenant status output: %v", out)
			assert.Equal(t, true, out["ok"])

			// 7b. pending single migration in a multi-tenant setup fails status --strict until synced
			var syncPath, syncContents string
			if database == "mongodb" {
				syncPath = filepath.Join(publicDir, fmt.Sprintf("%d_sync.js", ts+1))
				syncContents = fmt.Sprintf("db.cli_sync_%d.insertOne({k: 1})", ts)
			} else {
				syncPath = filepath.Join(publicDir, fmt.Sprintf("%d_sync.sql", ts+1))
				syncContents = fmt.Sprintf("create table cli_sync_%d (id int)", ts)
			}
			require.NoError(t, os.WriteFile(syncPath, []byte(syncContents), 0644))

			code, out = runJSON("status", "--strict")
			assert.Equal(t, cli.ExitFailure, code, "status --strict must fail when singleMigration is pending even if tenants are up-to-date: %v", out)
			assert.Equal(t, cli.ErrorCodeStatusNotReady, out["errorCode"])

			code, out = runJSON("sync", "--version-name", fmt.Sprintf("cli-sync-%d", ts))
			assert.Equal(t, cli.ExitOK, code, "sync output: %v", out)
			assert.Equal(t, true, out["ok"])
			syncSummary, ok := out["summary"].(map[string]any)
			require.True(t, ok)
			assert.Equal(t, float64(1), syncSummary["migrationsGrandTotal"])

			code, out = runJSON("status", "--strict")
			assert.Equal(t, cli.ExitOK, code, "status --strict after sync output: %v", out)
			assert.Equal(t, true, out["ok"])

			// 7c. real lock contention returns exit code 4 (lock_conflict)
			func() {
				lockCfg := cfg
				lockCfg.LockTimeout = "150ms"
				lockYAML, err := yaml.Marshal(&lockCfg)
				require.NoError(t, err)
				lockCfgFile := filepath.Join(dir, "migrator-lock.yaml")
				require.NoError(t, os.WriteFile(lockCfgFile, lockYAML, 0644))

				rawLockCfg, err := config.FromFile(lockCfgFile)
				require.NoError(t, err)
				holder, err := db.New(ctx, rawLockCfg)
				require.NoError(t, err)
				defer holder.Dispose()
				require.NoError(t, holder.AcquireLock(ctx))
				defer func() { _ = holder.ReleaseLock(ctx) }()

				var stdout, stderr bytes.Buffer
				code := cli.Run(ctx, []string{"-c", lockCfgFile, "--output", "json", "apply", "--version-name", fmt.Sprintf("cli-locked-%d", ts)}, &stdout, &stderr, cli.Dependencies{})
				assert.Equal(t, cli.ExitLockError, code, "expected lock error stdout=%q stderr=%q", stdout.String(), stderr.String())
				assert.Empty(t, stderr.String(), "stderr must remain empty under --output json during lock conflict")
				var parsed map[string]any
				require.NoError(t, json.Unmarshal(stdout.Bytes(), &parsed), "stdout not valid JSON: %q", stdout.String())
				assert.Equal(t, cli.ErrorCodeLockConflict, parsed["errorCode"])
			}()

			// 8. tamper applied file -> validate returns exit 3
			require.NoError(t, os.WriteFile(singlePath, []byte(editedSingleContents), 0644))
			code, out = runJSON("validate")
			assert.Equal(t, cli.ExitValidationFailed, code, "validate output: %v", out)
			assert.Equal(t, false, out["ok"])
			assert.Equal(t, cli.ErrorCodeChecksumMismatch, out["errorCode"])

			// 9. repair -> validate returns exit 0
			code, out = runJSON("repair", "--version-name", fmt.Sprintf("cli-repair-%d", ts))
			assert.Equal(t, cli.ExitOK, code, "repair output: %v", out)
			assert.Equal(t, true, out["ok"])

			code, out = runJSON("validate")
			assert.Equal(t, cli.ExitOK, code, "validate after repair output: %v", out)
			assert.Equal(t, true, out["ok"])

			// 10. undo lifecycle: missing .undo fails upfront, dry-run is non-destructive, undo makes migration pending again
			var undoablePath, undoableContents, undoPath, undoContents string
			if database == "mongodb" {
				undoablePath = filepath.Join(publicDir, fmt.Sprintf("%d_undoable.js", ts+2))
				undoableContents = fmt.Sprintf("db.cli_undo_%d.insertOne({k: 1})", ts)
				undoPath = filepath.Join(publicDir, fmt.Sprintf("%d_undoable.undo.js", ts+2))
				undoContents = fmt.Sprintf("db.cli_undo_%d.drop()", ts)
			} else {
				undoablePath = filepath.Join(publicDir, fmt.Sprintf("%d_undoable.sql", ts+2))
				undoableContents = fmt.Sprintf("create table cli_undo_%d (id int)", ts)
				undoPath = filepath.Join(publicDir, fmt.Sprintf("%d_undoable.undo.sql", ts+2))
				undoContents = fmt.Sprintf("drop table cli_undo_%d", ts)
			}
			require.NoError(t, os.WriteFile(undoablePath, []byte(undoableContents), 0644))

			code, out = runJSON("apply", "--version-name", fmt.Sprintf("cli-pre-undo-%d", ts))
			assert.Equal(t, cli.ExitOK, code, "pre-undo apply output: %v", out)
			assert.Equal(t, true, out["ok"])

			code, out = runJSON("undo", "--version-name", fmt.Sprintf("cli-undo-missing-%d", ts))
			assert.Equal(t, cli.ExitFailure, code, "undo without .undo file must fail: %v", out)
			assert.Equal(t, cli.ErrorCodeMissingUndo, out["errorCode"])

			require.NoError(t, os.WriteFile(undoPath, []byte(undoContents), 0644))

			code, out = runJSON("undo", "--version-name", fmt.Sprintf("cli-undo-dry-%d", ts), "--dry-run")
			assert.Equal(t, cli.ExitOK, code, "undo --dry-run output: %v", out)
			assert.Equal(t, true, out["ok"])
			code, out = runJSON("pending")
			assert.Equal(t, cli.ExitOK, code)
			assert.Empty(t, out["pending"], "undo --dry-run must not revert applied migration")

			code, out = runJSON("undo", "--version-name", fmt.Sprintf("cli-undo-%d", ts))
			assert.Equal(t, cli.ExitOK, code, "undo output: %v", out)
			assert.Equal(t, true, out["ok"])
			code, out = runJSON("pending")
			assert.Equal(t, cli.ExitOK, code)
			assert.Len(t, out["pending"], 1, "undone migration must become pending again")
		})
	}
}
