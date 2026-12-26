package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/lukaszbudnik/migrator/v5/common"
	"github.com/lukaszbudnik/migrator/v5/pkg/migrator"
	"github.com/lukaszbudnik/migrator/v5/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeService struct {
	applyRes      *migrator.CreateResults
	applyErr      error
	createRes     *migrator.CreateResults
	createErr     error
	statusRes     migrator.StatusOverview
	statusErr     error
	pendingRes    []migrator.PendingMigration
	pendingErr    error
	validateRes   migrator.ValidationResult
	validateErr   error
	healthRes     migrator.HealthResponse
	closed        int
	lastOpts      migrator.ApplyOptions
	lastUndoOpts  migrator.UndoOptions
	undoRes       *migrator.CreateResults
	undoErr       error
	lastTenant    string
	lastTenantPtr *string
	lastPendingF  *migrator.PendingMigrationFilters
}

func (f *fakeService) Apply(_ context.Context, opts migrator.ApplyOptions) (*migrator.CreateResults, error) {
	f.lastOpts = opts
	return f.applyRes, f.applyErr
}
func (f *fakeService) Undo(_ context.Context, opts migrator.UndoOptions) (*migrator.CreateResults, error) {
	f.lastUndoOpts = opts
	return f.undoRes, f.undoErr
}
func (f *fakeService) CreateTenant(_ context.Context, tenant string, opts migrator.ApplyOptions) (*migrator.CreateResults, error) {
	f.lastTenant = tenant
	f.lastOpts = opts
	return f.createRes, f.createErr
}
func (f *fakeService) Status(_ context.Context, tenant *string) (migrator.StatusOverview, error) {
	f.lastTenantPtr = tenant
	return f.statusRes, f.statusErr
}
func (f *fakeService) Pending(_ context.Context, filters *migrator.PendingMigrationFilters) ([]migrator.PendingMigration, error) {
	f.lastPendingF = filters
	return f.pendingRes, f.pendingErr
}
func (f *fakeService) Validate(context.Context) (migrator.ValidationResult, error) {
	return f.validateRes, f.validateErr
}
func (f *fakeService) Tenants(context.Context) ([]migrator.Tenant, error) { return nil, nil }
func (f *fakeService) Versions(context.Context, *string) ([]migrator.Version, error) {
	return nil, nil
}
func (f *fakeService) VersionByID(context.Context, int32) (*migrator.Version, error) {
	return nil, nil
}
func (f *fakeService) DBMigrationByID(context.Context, int32) (*migrator.DBMigration, error) {
	return nil, nil
}
func (f *fakeService) SourceMigrations(context.Context, *migrator.SourceMigrationFilters) ([]migrator.Migration, error) {
	return nil, nil
}
func (f *fakeService) SourceMigrationByFile(context.Context, string) (*migrator.Migration, error) {
	return nil, nil
}
func (f *fakeService) HealthCheck(context.Context) migrator.HealthResponse { return f.healthRes }
func (f *fakeService) Close() error                                        { f.closed++; return nil }

func writeTestConfig(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "migrator.yaml")
	content := "baseLocation: /tmp/migrations\ndriver: postgres\ndataSource: postgres://unused\nsingleMigrations:\n  - ref\n"
	require.NoError(t, os.WriteFile(p, []byte(content), 0644))
	return p
}

func decodeJSON(t *testing.T, buf *bytes.Buffer) jsonResult {
	t.Helper()
	var out jsonResult
	require.NoError(t, json.Unmarshal(buf.Bytes(), &out), "invalid JSON on stdout: %q", buf.String())
	return out
}

func TestServeDefaultAndSubcommand(t *testing.T) {
	cfgPath := writeTestConfig(t)
	cases := []struct {
		name string
		args []string
	}{
		{name: "no args with MIGRATOR_YAML", args: nil},
		{name: "legacy -configFile", args: []string{"-configFile", cfgPath}},
		{name: "serve --config-file", args: []string{"serve", "--config-file", cfgPath}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.args == nil {
				t.Setenv("MIGRATOR_YAML", cfgPath)
			}
			var served bool
			var gotCfg *migrator.Config
			var stdout, stderr bytes.Buffer
			code := Run(context.Background(), tc.args, &stdout, &stderr, Dependencies{
				VersionInfo: &types.VersionInfo{Release: "v5.0.0", Sha: "abc123"},
				Serve: func(_ context.Context, _ *types.VersionInfo, cfg *migrator.Config) error {
					served = true
					gotCfg = cfg
					return nil
				},
			})
			assert.Equal(t, ExitOK, code)
			assert.True(t, served)
			require.NotNil(t, gotCfg)
			assert.Equal(t, "postgres", gotCfg.Driver)
		})
	}
}

func TestHelpAndVersionDoNotLoadConfig(t *testing.T) {
	t.Setenv("MIGRATOR_YAML", "/nonexistent/migrator.yaml")

	var stdout, stderr bytes.Buffer
	assert.Equal(t, ExitOK, Run(context.Background(), []string{"help"}, &stdout, &stderr, Dependencies{}))
	assert.Contains(t, stdout.String(), "migrator apply")

	stdout.Reset()
	assert.Equal(t, ExitOK, Run(context.Background(), []string{"--help"}, &stdout, &stderr, Dependencies{}))
	assert.Contains(t, stdout.String(), "Exit codes:")

	stdout.Reset()
	code := Run(context.Background(), []string{"version", "--output", "json"}, &stdout, &stderr, Dependencies{
		VersionInfo: &types.VersionInfo{Release: "v5.0.0", Sha: "deadbeef", APIVersions: []types.APIVersion{types.APIV2}},
	})
	assert.Equal(t, ExitOK, code)
	res := decodeJSON(t, &stdout)
	assert.True(t, res.OK)
	assert.Equal(t, "version", res.Command)
	require.NotNil(t, res.VersionInfo)
	assert.Equal(t, "v5.0.0", res.VersionInfo.Release)

	stdout.Reset()
	assert.Equal(t, ExitOK, Run(context.Background(), []string{"--version"}, &stdout, &stderr, Dependencies{
		VersionInfo: &types.VersionInfo{Release: "v5.0.0", Sha: "deadbeef"},
	}))
	assert.Contains(t, stdout.String(), "migrator v5.0.0 (deadbeef)")
}

func TestApplySyncRepairAndPartialFailure(t *testing.T) {
	cfgPath := writeTestConfig(t)
	termLog := filepath.Join(t.TempDir(), "termination-log")

	t.Run("apply json success and termination log", func(t *testing.T) {
		svc := &fakeService{
			applyRes: &migrator.CreateResults{
				Summary: &migrator.Summary{VersionID: 12, Status: migrator.VersionStatusCompleted, Tenants: 2, MigrationsGrandTotal: 4},
				Version: &migrator.Version{ID: 12, Name: "sha-123", Status: migrator.VersionStatusCompleted},
			},
		}
		var stdout, stderr bytes.Buffer
		code := Run(context.Background(), []string{"--output", "json", "apply", "-c", cfgPath, "--version-name", "sha-123", "--dry-run", "--termination-log", termLog}, &stdout, &stderr, Dependencies{
			NewService: func(context.Context, *migrator.Config) (migrator.Service, error) { return svc, nil },
		})
		assert.Equal(t, ExitOK, code)
		assert.Equal(t, 1, svc.closed)
		assert.Equal(t, migrator.ActionApply, svc.lastOpts.Action)
		assert.True(t, svc.lastOpts.DryRun)
		res := decodeJSON(t, &stdout)
		assert.True(t, res.OK)
		assert.Equal(t, int32(4), res.Summary.MigrationsGrandTotal)

		rawTerm, err := os.ReadFile(termLog)
		require.NoError(t, err)
		assert.Less(t, len(rawTerm), 4096)
		var term terminationSummary
		require.NoError(t, json.Unmarshal(rawTerm, &term))
		assert.True(t, term.OK)
		assert.Equal(t, ExitOK, term.ExitCode)
		assert.Equal(t, "sha-123", term.VersionName)
		assert.Equal(t, int32(12), *term.VersionID)
	})

	t.Run("sync and repair actions", func(t *testing.T) {
		t.Setenv("MIGRATOR_VERSION_NAME", "env-ver")
		for _, tc := range []struct {
			cmd    string
			action migrator.Action
		}{
			{"sync", migrator.ActionSync},
			{"repair", migrator.ActionRepair},
		} {
			svc := &fakeService{applyRes: &migrator.CreateResults{Summary: &migrator.Summary{Status: migrator.VersionStatusCompleted}}}
			var stdout, stderr bytes.Buffer
			code := Run(context.Background(), []string{tc.cmd, "-c", cfgPath}, &stdout, &stderr, Dependencies{
				NewService: func(context.Context, *migrator.Config) (migrator.Service, error) { return svc, nil },
			})
			assert.Equal(t, ExitOK, code)
			assert.Equal(t, tc.action, svc.lastOpts.Action)
			assert.Equal(t, "env-ver", svc.lastOpts.VersionName)
			assert.Equal(t, 1, svc.closed)
		}
	})

	t.Run("partial failure under continue mode returns exit 1", func(t *testing.T) {
		svc := &fakeService{
			applyRes: &migrator.CreateResults{
				Summary: &migrator.Summary{VersionID: 5, Status: migrator.VersionStatusPartial, FailedTenants: 1, FailedMigrations: 1},
				Version: &migrator.Version{ID: 5, Name: "v-partial", Status: migrator.VersionStatusPartial},
			},
		}
		var stdout, stderr bytes.Buffer
		code := Run(context.Background(), []string{"apply", "-c", cfgPath, "--version-name", "v-partial", "--output", "json"}, &stdout, &stderr, Dependencies{
			NewService: func(context.Context, *migrator.Config) (migrator.Service, error) { return svc, nil },
		})
		assert.Equal(t, ExitFailure, code)
		res := decodeJSON(t, &stdout)
		assert.False(t, res.OK)
		assert.Equal(t, ErrorCodeMigrationFailed, res.ErrorCode)
		assert.Equal(t, int32(1), res.Summary.FailedTenants)
	})

	t.Run("error preserves partial results in json and truncates termination log", func(t *testing.T) {
		longErr := strings.Repeat("x", 2000)
		svc := &fakeService{
			applyRes: &migrator.CreateResults{
				Summary: &migrator.Summary{VersionID: 9, Status: migrator.VersionStatusPartial, MigrationsGrandTotal: 2, FailedTenants: 1},
			},
			applyErr: errors.New(longErr),
		}
		var stdout, stderr bytes.Buffer
		code := Run(context.Background(), []string{"apply", "-c", cfgPath, "--version-name", "v-err", "--output", "json", "--termination-log", termLog}, &stdout, &stderr, Dependencies{
			NewService: func(context.Context, *migrator.Config) (migrator.Service, error) { return svc, nil },
		})
		assert.Equal(t, ExitFailure, code)
		res := decodeJSON(t, &stdout)
		assert.False(t, res.OK)
		require.NotNil(t, res.Summary)
		assert.Equal(t, int32(2), res.Summary.MigrationsGrandTotal)

		rawTerm, err := os.ReadFile(termLog)
		require.NoError(t, err)
		assert.Less(t, len(rawTerm), 4096)
		var term terminationSummary
		require.NoError(t, json.Unmarshal(rawTerm, &term))
		assert.LessOrEqual(t, len(term.Error), maxTermErrLen)
	})
}

func TestCreateTenantFlagOrderingAndErrors(t *testing.T) {
	cfgPath := writeTestConfig(t)
	svc := &fakeService{
		createRes: &migrator.CreateResults{Summary: &migrator.Summary{VersionID: 2, Status: migrator.VersionStatusCompleted, Tenants: 1}},
	}
	var stdout, stderr bytes.Buffer
	code := Run(context.Background(), []string{"create-tenant", "acme", "--sync", "--version-name", "onboard-acme", "-c", cfgPath, "--output", "json"}, &stdout, &stderr, Dependencies{
		NewService: func(context.Context, *migrator.Config) (migrator.Service, error) { return svc, nil },
	})
	assert.Equal(t, ExitOK, code)
	assert.Equal(t, "acme", svc.lastTenant)
	assert.Equal(t, "onboard-acme", svc.lastOpts.VersionName)
	assert.Equal(t, migrator.ActionSync, svc.lastOpts.Action)
	assert.Equal(t, 1, svc.closed)
	assert.True(t, decodeJSON(t, &stdout).OK)

	// Missing tenant name -> exit 2 with valid JSON
	stdout.Reset()
	code = Run(context.Background(), []string{"create-tenant", "-c", cfgPath, "--output", "json"}, &stdout, &stderr, Dependencies{})
	assert.Equal(t, ExitUsageOrConfig, code)
	assert.Equal(t, ErrorCodeUsageOrConfig, decodeJSON(t, &stdout).ErrorCode)

	// Conflicting tenant names -> exit 2
	stdout.Reset()
	code = Run(context.Background(), []string{"create-tenant", "acme", "--tenant", "globex", "-c", cfgPath, "--output", "json"}, &stdout, &stderr, Dependencies{})
	assert.Equal(t, ExitUsageOrConfig, code)
}

func TestStatusPendingValidateHealthAndExitCodes(t *testing.T) {
	cfgPath := writeTestConfig(t)

	// status --strict fails on drift
	svc := &fakeService{statusRes: migrator.StatusOverview{TotalTenants: 2, UpToDateTenants: 1, OutOfDateTenants: 1, ChecksumValid: true}}
	var stdout, stderr bytes.Buffer
	code := Run(context.Background(), []string{"status", "--strict", "-c", cfgPath, "--output", "json"}, &stdout, &stderr, Dependencies{
		NewService: func(context.Context, *migrator.Config) (migrator.Service, error) { return svc, nil },
	})
	assert.Equal(t, ExitFailure, code)
	res := decodeJSON(t, &stdout)
	assert.Equal(t, ErrorCodeStatusNotReady, res.ErrorCode)
	assert.NotNil(t, res.Status.Tenants)

	// pending with kebab-case --type filter
	stdout.Reset()
	svc = &fakeService{}
	code = Run(context.Background(), []string{"pending", "--tenant", "acme", "--source-dir", "tenants", "--type", "tenant-migration", "-c", cfgPath, "--output", "json"}, &stdout, &stderr, Dependencies{
		NewService: func(context.Context, *migrator.Config) (migrator.Service, error) { return svc, nil },
	})
	assert.Equal(t, ExitOK, code)
	require.NotNil(t, svc.lastPendingF)
	assert.Equal(t, "acme", *svc.lastPendingF.Tenant)
	assert.Equal(t, "tenants", *svc.lastPendingF.SourceDir)
	assert.Equal(t, migrator.MigrationTypeTenantMigration, *svc.lastPendingF.MigrationType)

	// invalid --type -> exit 2
	stdout.Reset()
	code = Run(context.Background(), []string{"pending", "--type", "bogus", "-c", cfgPath, "--output", "json"}, &stdout, &stderr, Dependencies{})
	assert.Equal(t, ExitUsageOrConfig, code)

	// validate failed -> exit 3
	stdout.Reset()
	svc = &fakeService{validateRes: migrator.ValidationResult{Valid: false, OffendingMigrations: []migrator.Migration{{File: "ref/001.sql", CheckSum: "bad"}}}}
	code = Run(context.Background(), []string{"validate", "-c", cfgPath, "--output", "json"}, &stdout, &stderr, Dependencies{
		NewService: func(context.Context, *migrator.Config) (migrator.Service, error) { return svc, nil },
	})
	assert.Equal(t, ExitValidationFailed, code)
	res = decodeJSON(t, &stdout)
	assert.Equal(t, ErrorCodeChecksumMismatch, res.ErrorCode)

	// health down -> exit 1
	stdout.Reset()
	svc = &fakeService{healthRes: migrator.HealthResponse{Status: migrator.HealthStatusDown}}
	code = Run(context.Background(), []string{"health", "-c", cfgPath, "--output", "json"}, &stdout, &stderr, Dependencies{
		NewService: func(context.Context, *migrator.Config) (migrator.Service, error) { return svc, nil },
	})
	assert.Equal(t, ExitFailure, code)
	assert.Equal(t, ErrorCodeHealthDown, decodeJSON(t, &stdout).ErrorCode)

	// lock timeout -> exit 4
	stdout.Reset()
	svc = &fakeService{applyErr: migrator.ErrLockTimeout}
	code = Run(context.Background(), []string{"apply", "--version-name", "v1", "-c", cfgPath, "--output", "json"}, &stdout, &stderr, Dependencies{
		NewService: func(context.Context, *migrator.Config) (migrator.Service, error) { return svc, nil },
	})
	assert.Equal(t, ExitLockError, code)
	assert.Equal(t, ErrorCodeLockConflict, decodeJSON(t, &stdout).ErrorCode)

	// signal interrupted -> exit 130
	stdout.Reset()
	svc = &fakeService{applyErr: context.Canceled}
	code = Run(context.Background(), []string{"apply", "--version-name", "v1", "-c", cfgPath, "--output", "json"}, &stdout, &stderr, Dependencies{
		NewService: func(context.Context, *migrator.Config) (migrator.Service, error) { return svc, nil },
		SignalErr:  func() error { return context.Canceled },
	})
	assert.Equal(t, ExitInterrupted, code)
	assert.Equal(t, ErrorCodeInterrupted, decodeJSON(t, &stdout).ErrorCode)

	// text output rendering smoke check
	stdout.Reset()
	stderr.Reset()
	svc = &fakeService{
		validateRes: migrator.ValidationResult{Valid: false, OffendingMigrations: []migrator.Migration{{File: "ref/001.sql", CheckSum: "bad"}}},
	}
	code = Run(context.Background(), []string{"validate", "-c", cfgPath}, &stdout, &stderr, Dependencies{
		NewService: func(context.Context, *migrator.Config) (migrator.Service, error) { return svc, nil },
	})
	assert.Equal(t, ExitValidationFailed, code)
	assert.Contains(t, stdout.String(), "ref/001.sql")
	assert.Contains(t, stderr.String(), "ERROR:")
}

func TestCLIHardeningEdgeCasesAndTextOutput(t *testing.T) {
	cfgPath := writeTestConfig(t)

	// 1. pending --output json with 0 items must still emit "pending":[]
	t.Run("pending empty slice serialized in json", func(t *testing.T) {
		svc := &fakeService{pendingRes: nil}
		var stdout, stderr bytes.Buffer
		code := Run(context.Background(), []string{"pending", "-c", cfgPath, "--output", "json"}, &stdout, &stderr, Dependencies{
			NewService: func(context.Context, *migrator.Config) (migrator.Service, error) { return svc, nil },
		})
		assert.Equal(t, ExitOK, code)
		assert.Contains(t, stdout.String(), `"pending":[]`)
	})

	// 2. Unexpected arguments rejected with ExitUsageOrConfig (2)
	t.Run("unexpected arguments rejected", func(t *testing.T) {
		for _, args := range [][]string{
			{"version", "extra"},
			{"serve", "extra", "-c", cfgPath},
			{"validate", "extra", "-c", cfgPath},
			{"health", "extra", "-c", cfgPath},
			{"status", "extra", "-c", cfgPath},
			{"pending", "extra", "-c", cfgPath},
		} {
			var stdout, stderr bytes.Buffer
			code := Run(context.Background(), append(args, "--output", "json"), &stdout, &stderr, Dependencies{})
			assert.Equal(t, ExitUsageOrConfig, code, "args=%v stdout=%s", args, stdout.String())
			assert.Equal(t, ErrorCodeUsageOrConfig, decodeJSON(t, &stdout).ErrorCode)
		}
	})

	// 3. Global flag error before --output json still emits valid JSON on stdout
	t.Run("global flag error preserves json output", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := Run(context.Background(), []string{"--timeout=bad", "--output", "json"}, &stdout, &stderr, Dependencies{})
		assert.Equal(t, ExitUsageOrConfig, code)
		res := decodeJSON(t, &stdout)
		assert.False(t, res.OK)
		assert.Equal(t, ErrorCodeUsageOrConfig, res.ErrorCode)
		assert.Contains(t, res.Error, "--timeout")
	})

	// 4. UTF-8 safe truncation for termination log errors
	t.Run("truncateString preserves valid utf8", func(t *testing.T) {
		// Repeat 2-byte UTF-8 rune ("é") so byte index maxLen-3 falls mid-rune.
		s := strings.Repeat("é", 600) // 1200 bytes
		got := truncateString(s, 1024)
		assert.True(t, utf8.ValidString(got))
		assert.True(t, strings.HasSuffix(got, "..."))
		assert.LessOrEqual(t, len(got), 1024)
	})

	// 5. Text mode output for apply, status, pending (named MigrationType), and health
	t.Run("text mode rendering", func(t *testing.T) {
		verStatus := migrator.VersionStatusCompleted
		svc := &fakeService{
			applyRes: &migrator.CreateResults{
				Summary: &migrator.Summary{VersionID: 1, Status: verStatus, Duration: 0.123, Tenants: 1, MigrationsGrandTotal: 2},
			},
			statusRes: migrator.StatusOverview{
				TotalTenants: 1, UpToDateTenants: 1, ChecksumValid: true, LastVersionStatus: &verStatus,
				Tenants: []migrator.TenantStatus{{Tenant: "acme", AppliedCount: 2, UpToDate: true}},
			},
			pendingRes: []migrator.PendingMigration{
				{Schema: "acme", MigrationType: migrator.MigrationTypeTenantMigration, File: "tenants/001.sql", CheckSum: "abc"},
			},
			healthRes: migrator.HealthResponse{
				Status: migrator.HealthStatusUp,
				Checks: []migrator.HealthChecks{{Name: "DB", Status: migrator.HealthStatusUp}},
			},
		}
		deps := Dependencies{
			NewService: func(context.Context, *migrator.Config) (migrator.Service, error) { return svc, nil },
		}

		var stdout, stderr bytes.Buffer
		assert.Equal(t, ExitOK, Run(context.Background(), []string{"apply", "--version-name", "v1", "--dry-run", "-c", cfgPath}, &stdout, &stderr, deps))
		assert.Contains(t, stdout.String(), "apply (dry-run): version=v1")

		stdout.Reset()
		assert.Equal(t, ExitOK, Run(context.Background(), []string{"status", "-c", cfgPath}, &stdout, &stderr, deps))
		assert.Contains(t, stdout.String(), "acme")

		stdout.Reset()
		assert.Equal(t, ExitOK, Run(context.Background(), []string{"pending", "-c", cfgPath}, &stdout, &stderr, deps))
		assert.Contains(t, stdout.String(), "TenantMigration")
		assert.NotContains(t, stdout.String(), "\t2\t")

		stdout.Reset()
		assert.Equal(t, ExitOK, Run(context.Background(), []string{"health", "-c", cfgPath}, &stdout, &stderr, deps))
		assert.Contains(t, stdout.String(), "Status: UP")
	})

	// 6. --output json suppresses stderr INFO logs so merged streams (e.g. kubectl logs | jq) stay valid JSON
	t.Run("json output sets log level NONE", func(t *testing.T) {
		cfg := &migrator.Config{LogLevel: "DEBUG"}
		jsonCtx, jsonCancel := withCommandContext(context.Background(), cfg, "apply", outputFormatJSON, 0)
		defer jsonCancel()
		assert.Equal(t, common.LogLevelNone, jsonCtx.Value(common.LogLevelKey{}))
		assert.Equal(t, "", common.LogInfo(jsonCtx, "should be suppressed"))

		textCtx, textCancel := withCommandContext(context.Background(), cfg, "apply", outputFormatText, 0)
		defer textCancel()
		assert.Equal(t, "DEBUG", textCtx.Value(common.LogLevelKey{}))
	})

	// 7. status --strict catches pending singleMigrations (even with 0 tenants) and scopes to --tenant
	t.Run("status strict checks pending single migrations and scopes tenant", func(t *testing.T) {
		// 0 tenants, 1 pending single migration -> must fail
		svc := &fakeService{statusRes: migrator.StatusOverview{
			TotalTenants: 0, UpToDateTenants: 0, OutOfDateTenants: 0, FailedTenants: 0,
			TotalPendingMigrations: 1, ChecksumValid: true,
		}}
		var stdout, stderr bytes.Buffer
		code := Run(context.Background(), []string{"status", "--strict", "-c", cfgPath, "--output", "json"}, &stdout, &stderr, Dependencies{
			NewService: func(context.Context, *migrator.Config) (migrator.Service, error) { return svc, nil },
		})
		assert.Equal(t, ExitFailure, code)
		assert.Equal(t, ErrorCodeStatusNotReady, decodeJSON(t, &stdout).ErrorCode)

		// --tenant healthy passes even when another tenant has out-of-date status or checksum mismatch
		stdout.Reset()
		svc = &fakeService{statusRes: migrator.StatusOverview{
			TotalTenants: 2, UpToDateTenants: 1, OutOfDateTenants: 1, ChecksumValid: false,
			Tenants: []migrator.TenantStatus{{Tenant: "acme", AppliedCount: 1, PendingCount: 0, UpToDate: true, ChecksumMismatches: []string{}}},
		}}
		code = Run(context.Background(), []string{"status", "--tenant", "acme", "--strict", "-c", cfgPath, "--output", "json"}, &stdout, &stderr, Dependencies{
			NewService: func(context.Context, *migrator.Config) (migrator.Service, error) { return svc, nil },
		})
		assert.Equal(t, ExitOK, code)
		assert.True(t, decodeJSON(t, &stdout).OK)

		// --tenant with its own checksum mismatch fails under --strict
		stdout.Reset()
		svc = &fakeService{statusRes: migrator.StatusOverview{
			TotalTenants: 2, UpToDateTenants: 1, OutOfDateTenants: 1, ChecksumValid: false,
			Tenants: []migrator.TenantStatus{{Tenant: "acme", AppliedCount: 1, PendingCount: 0, UpToDate: true, ChecksumMismatches: []string{"tenants/001.sql"}}},
		}}
		code = Run(context.Background(), []string{"status", "--tenant", "acme", "--strict", "-c", cfgPath, "--output", "json"}, &stdout, &stderr, Dependencies{
			NewService: func(context.Context, *migrator.Config) (migrator.Service, error) { return svc, nil },
		})
		assert.Equal(t, ExitFailure, code)
		assert.Equal(t, ErrorCodeStatusNotReady, decodeJSON(t, &stdout).ErrorCode)

		// --tenant missing fails under --strict
		stdout.Reset()
		svc = &fakeService{statusRes: migrator.StatusOverview{TotalTenants: 1, UpToDateTenants: 1, ChecksumValid: true}}
		code = Run(context.Background(), []string{"status", "--tenant", "ghost", "--strict", "-c", cfgPath, "--output", "json"}, &stdout, &stderr, Dependencies{
			NewService: func(context.Context, *migrator.Config) (migrator.Service, error) { return svc, nil },
		})
		assert.Equal(t, ExitFailure, code)
		assert.Equal(t, ErrorCodeStatusNotReady, decodeJSON(t, &stdout).ErrorCode)
	})

	// 8. Additional edge cases: --version extra arg, negative --timeout, invalid flag before config load,
	//    huge termination log cap, --timeout deadline propagation, and ErrChecksumMismatch on apply.
	t.Run("additional cli edge cases", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		assert.Equal(t, ExitUsageOrConfig, Run(context.Background(), []string{"--version", "apply", "--output", "json"}, &stdout, &stderr, Dependencies{}))

		stdout.Reset()
		code := Run(context.Background(), []string{"--timeout=-5s", "--output", "json"}, &stdout, &stderr, Dependencies{})
		assert.Equal(t, ExitUsageOrConfig, code)
		assert.Contains(t, decodeJSON(t, &stdout).Error, "non-negative")

		// Invalid subcommand flag fails with usage error even when config file does not exist
		stdout.Reset()
		code = Run(context.Background(), []string{"apply", "--unknown-flag", "-c", "/nonexistent/cfg.yaml", "--output", "json"}, &stdout, &stderr, Dependencies{})
		assert.Equal(t, ExitUsageOrConfig, code)
		assert.Contains(t, decodeJSON(t, &stdout).Error, "unknown-flag")

		// Huge versionName + HTML-significant chars stay valid JSON <= 4096 bytes without HTML escaping
		termLog := filepath.Join(t.TempDir(), "term-log-big")
		writeTerminationLog(termLog, &stderr, terminationSummary{
			Command:     "apply",
			OK:          false,
			ExitCode:    ExitFailure,
			VersionName: strings.Repeat("v", 5000),
			Error:       "<bad> & " + strings.Repeat("é", 2500),
		})
		raw, err := os.ReadFile(termLog)
		require.NoError(t, err)
		assert.LessOrEqual(t, len(raw), maxTermLogBytes)
		assert.NotContains(t, string(raw), `\u003c`)
		var parsed terminationSummary
		require.NoError(t, json.Unmarshal(raw, &parsed))
		assert.True(t, strings.HasPrefix(parsed.Error, "<bad> & "))

		// --timeout propagates a deadline onto ctx passed to NewService
		var hasDeadline bool
		svc := &fakeService{applyRes: &migrator.CreateResults{Summary: &migrator.Summary{Status: migrator.VersionStatusCompleted}}}
		stdout.Reset()
		code = Run(context.Background(), []string{"apply", "--version-name", "v1", "--timeout", "2s", "-c", cfgPath, "--output", "json"}, &stdout, &stderr, Dependencies{
			NewService: func(ctx context.Context, _ *migrator.Config) (migrator.Service, error) {
				_, hasDeadline = ctx.Deadline()
				return svc, nil
			},
		})
		assert.Equal(t, ExitOK, code)
		assert.True(t, hasDeadline)

		// ErrChecksumMismatch on apply exits 3
		stdout.Reset()
		svc = &fakeService{applyErr: migrator.ErrChecksumMismatch}
		code = Run(context.Background(), []string{"apply", "--version-name", "v1", "-c", cfgPath, "--output", "json"}, &stdout, &stderr, Dependencies{
			NewService: func(context.Context, *migrator.Config) (migrator.Service, error) { return svc, nil },
		})
		assert.Equal(t, ExitValidationFailed, code)
		assert.Equal(t, ErrorCodeChecksumMismatch, decodeJSON(t, &stdout).ErrorCode)

		// MIGRATOR_OUTPUT and MIGRATOR_TERMINATION_LOG env defaults
		envTermLog := filepath.Join(t.TempDir(), "env-term-log")
		t.Setenv("MIGRATOR_OUTPUT", "json")
		t.Setenv("MIGRATOR_TERMINATION_LOG", envTermLog)
		stdout.Reset()
		svc = &fakeService{applyRes: &migrator.CreateResults{Summary: &migrator.Summary{VersionID: 7, Status: migrator.VersionStatusCompleted}}}
		code = Run(context.Background(), []string{"apply", "--version-name", "env-out", "-c", cfgPath}, &stdout, &stderr, Dependencies{
			NewService: func(context.Context, *migrator.Config) (migrator.Service, error) { return svc, nil },
		})
		assert.Equal(t, ExitOK, code)
		assert.True(t, decodeJSON(t, &stdout).OK)
		envRaw, err := os.ReadFile(envTermLog)
		require.NoError(t, err)
		var envTerm terminationSummary
		require.NoError(t, json.Unmarshal(envRaw, &envTerm))
		assert.Equal(t, "env-out", envTerm.VersionName)

		// Missing config file, unknown subcommand, and missing --version-name exit 2
		for _, args := range [][]string{
			{"validate", "-c", "/nonexistent/cfg.yaml"},
			{"bogus"},
			{"apply", "-c", cfgPath},
		} {
			stdout.Reset()
			code = Run(context.Background(), args, &stdout, &stderr, Dependencies{})
			assert.Equal(t, ExitUsageOrConfig, code, "args=%v stdout=%s", args, stdout.String())
			assert.Equal(t, ErrorCodeUsageOrConfig, decodeJSON(t, &stdout).ErrorCode)
		}

		// create-tenant without --version-name defaults to "create-tenant-<name>"
		stdout.Reset()
		svc = &fakeService{createRes: &migrator.CreateResults{Summary: &migrator.Summary{Status: migrator.VersionStatusCompleted}}}
		code = Run(context.Background(), []string{"create-tenant", "acme", "-c", cfgPath}, &stdout, &stderr, Dependencies{
			NewService: func(context.Context, *migrator.Config) (migrator.Service, error) { return svc, nil },
		})
		assert.Equal(t, ExitOK, code)
		assert.Equal(t, "acme", svc.lastTenant)
		assert.Equal(t, "create-tenant-acme", svc.lastOpts.VersionName)

		// -- preserves end-of-options semantics for positional args starting with '-'
		stdout.Reset()
		svc = &fakeService{createRes: &migrator.CreateResults{Summary: &migrator.Summary{Status: migrator.VersionStatusCompleted}}}
		code = Run(context.Background(), []string{"create-tenant", "-c", cfgPath, "--", "-dash-tenant"}, &stdout, &stderr, Dependencies{
			NewService: func(context.Context, *migrator.Config) (migrator.Service, error) { return svc, nil },
		})
		assert.Equal(t, ExitOK, code)
		assert.Equal(t, "-dash-tenant", svc.lastTenant)
		assert.Equal(t, "create-tenant--dash-tenant", svc.lastOpts.VersionName)
	})
}

func TestUndoSubcommandFlagsAndErrors(t *testing.T) {
	cfgPath := writeTestConfig(t)

	t.Run("undo defaults to nil targetVersion", func(t *testing.T) {
		svc := &fakeService{undoRes: &migrator.CreateResults{Summary: &migrator.Summary{VersionID: 5, Status: migrator.VersionStatusCompleted, MigrationsGrandTotal: 2}}}
		var stdout, stderr bytes.Buffer
		code := Run(context.Background(), []string{"undo", "--version-name", "rb-1", "-c", cfgPath, "--output", "json"}, &stdout, &stderr, Dependencies{
			NewService: func(context.Context, *migrator.Config) (migrator.Service, error) { return svc, nil },
		})
		assert.Equal(t, ExitOK, code)
		assert.Equal(t, "rb-1", svc.lastUndoOpts.VersionName)
		assert.Nil(t, svc.lastUndoOpts.TargetVersion)
		assert.False(t, svc.lastUndoOpts.ContinueOnError)
		assert.False(t, svc.lastUndoOpts.DryRun)
		assert.True(t, decodeJSON(t, &stdout).OK)
	})

	t.Run("undo target-version 0 and continue-on-error and dry-run", func(t *testing.T) {
		svc := &fakeService{undoRes: &migrator.CreateResults{Summary: &migrator.Summary{Status: migrator.VersionStatusCompleted}}}
		var stdout, stderr bytes.Buffer
		code := Run(context.Background(), []string{"undo", "--version-name", "rb-all", "--target-version", "0", "--continue-on-error", "--dry-run", "-c", cfgPath, "--output", "json"}, &stdout, &stderr, Dependencies{
			NewService: func(context.Context, *migrator.Config) (migrator.Service, error) { return svc, nil },
		})
		assert.Equal(t, ExitOK, code)
		require.NotNil(t, svc.lastUndoOpts.TargetVersion)
		assert.Equal(t, int32(0), *svc.lastUndoOpts.TargetVersion)
		assert.True(t, svc.lastUndoOpts.ContinueOnError)
		assert.True(t, svc.lastUndoOpts.DryRun)
	})

	t.Run("undo invalid target-version and missing version-name return exit 2", func(t *testing.T) {
		for _, args := range [][]string{
			{"undo", "-c", cfgPath, "--output", "json"},
			{"undo", "--version-name", "rb", "--target-version", "-1", "-c", cfgPath, "--output", "json"},
			{"undo", "--version-name", "rb", "--target-version", "abc", "-c", cfgPath, "--output", "json"},
		} {
			var stdout, stderr bytes.Buffer
			code := Run(context.Background(), args, &stdout, &stderr, Dependencies{})
			assert.Equal(t, ExitUsageOrConfig, code, "args=%v stdout=%s", args, stdout.String())
			assert.Equal(t, ErrorCodeUsageOrConfig, decodeJSON(t, &stdout).ErrorCode)
		}
	})

	t.Run("undo maps ErrMissingUndoMigration and ErrNotFound", func(t *testing.T) {
		for _, tc := range []struct {
			err     error
			errCode string
		}{
			{migrator.ErrMissingUndoMigration, ErrorCodeMissingUndo},
			{migrator.ErrNotFound, ErrorCodeNotFound},
		} {
			svc := &fakeService{undoErr: tc.err}
			var stdout, stderr bytes.Buffer
			code := Run(context.Background(), []string{"undo", "--version-name", "rb", "-c", cfgPath, "--output", "json"}, &stdout, &stderr, Dependencies{
				NewService: func(context.Context, *migrator.Config) (migrator.Service, error) { return svc, nil },
			})
			assert.Equal(t, ExitFailure, code)
			assert.Equal(t, tc.errCode, decodeJSON(t, &stdout).ErrorCode)
		}
	})
}
