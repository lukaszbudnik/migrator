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
				var parsed map[string]any
				require.NoError(t, json.Unmarshal(stdout.Bytes(), &parsed), "stdout not valid JSON for %v: %q (stderr: %q)", args, stdout.String(), stderr.String())
				return code, parsed
			}

			// 1. health
			code, out := runJSON("health")
			assert.Equal(t, cli.ExitOK, code, "health output: %v", out)
			assert.Equal(t, true, out["ok"])

			// 2. pending before apply
			code, out = runJSON("pending")
			assert.Equal(t, cli.ExitOK, code, "pending output: %v", out)
			assert.Equal(t, true, out["ok"])

			// 3. apply --dry-run
			code, out = runJSON("apply", "--version-name", fmt.Sprintf("cli-dry-%d", ts), "--dry-run")
			assert.Equal(t, cli.ExitOK, code, "apply --dry-run output: %v", out)
			assert.Equal(t, true, out["ok"])

			// 4. create-tenant (provisions tenant + applies tenant migration)
			code, out = runJSON("create-tenant", tenant, "--version-name", fmt.Sprintf("cli-tenant-%d", ts))
			assert.Equal(t, cli.ExitOK, code, "create-tenant output: %v", out)
			assert.Equal(t, true, out["ok"])

			// 5. apply (applies single migration)
			code, out = runJSON("apply", "--version-name", fmt.Sprintf("cli-apply-%d", ts))
			assert.Equal(t, cli.ExitOK, code, "apply output: %v", out)
			assert.Equal(t, true, out["ok"])

			rawTerm, err := os.ReadFile(termLog)
			require.NoError(t, err)
			assert.Less(t, len(rawTerm), 4096)

			// 6. status --strict (clean, up-to-date)
			code, out = runJSON("status", "--tenant", tenant, "--strict")
			assert.Equal(t, cli.ExitOK, code, "status output: %v", out)
			assert.Equal(t, true, out["ok"])

			// 7. tamper applied file -> validate returns exit 3
			require.NoError(t, os.WriteFile(singlePath, []byte(editedSingleContents), 0644))
			code, out = runJSON("validate")
			assert.Equal(t, cli.ExitValidationFailed, code, "validate output: %v", out)
			assert.Equal(t, false, out["ok"])
			assert.Equal(t, cli.ErrorCodeChecksumMismatch, out["errorCode"])

			// 8. repair -> validate returns exit 0
			code, out = runJSON("repair", "--version-name", fmt.Sprintf("cli-repair-%d", ts))
			assert.Equal(t, cli.ExitOK, code, "repair output: %v", out)
			assert.Equal(t, true, out["ok"])

			code, out = runJSON("validate")
			assert.Equal(t, cli.ExitOK, code, "validate after repair output: %v", out)
			assert.Equal(t, true, out["ok"])
		})
	}
}
