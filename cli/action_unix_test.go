//go:build unix

package cli

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func buildTarGzBinary(t *testing.T, script []byte) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	gzw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gzw)

	hdr := &tar.Header{
		Name: "migrator",
		Mode: 0o755,
		Size: int64(len(script)),
	}
	require.NoError(t, tw.WriteHeader(hdr))
	_, err := tw.Write(script)
	require.NoError(t, err)
	require.NoError(t, tw.Close())
	require.NoError(t, gzw.Close())

	data := buf.Bytes()
	sum := sha256.Sum256(data)
	return data, hex.EncodeToString(sum[:])
}

func parseGitHubOutput(t *testing.T, path string) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	lines := strings.Split(string(raw), "\n")
	out := make(map[string]string)
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if line == "" {
			continue
		}
		key, delim, ok := strings.Cut(line, "<<")
		require.True(t, ok, "unexpected GITHUB_OUTPUT line: %q", line)
		var valLines []string
		i++
		for i < len(lines) && lines[i] != delim {
			valLines = append(valLines, lines[i])
			i++
		}
		out[key] = strings.Join(valLines, "\n")
	}
	return out
}

func runActionScript(t *testing.T, envOverrides map[string]string) (int, string, string) {
	t.Helper()
	root := repoRoot(t)
	scriptPath := filepath.Join(root, ".github", "action", "run.sh")
	cmd := exec.Command("bash", scriptPath)
	cmd.Dir = root

	env := make([]string, 0, len(os.Environ())+len(envOverrides))
	for _, entry := range os.Environ() {
		k, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(k, "INPUT_") || strings.HasPrefix(k, "MIGRATOR_ACTION_") ||
			k == "GITHUB_OUTPUT" || k == "GITHUB_STEP_SUMMARY" || k == "RUNNER_TOOL_CACHE" {
			continue
		}
		env = append(env, entry)
	}
	for k, v := range envOverrides {
		env = append(env, k+"="+v)
	}
	cmd.Env = env

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err == nil {
		return 0, stdout.String(), stderr.String()
	}
	var exitErr *exec.ExitError
	require.ErrorAs(t, err, &exitErr)
	return exitErr.ExitCode(), stdout.String(), stderr.String()
}

func TestGitHubActionReleaseDownloadChecksumCacheAndTamper(t *testing.T) {
	const tag = "v5.0.0"
	goos := runtime.GOOS
	goarch := runtime.GOARCH
	archiveName := fmt.Sprintf("migrator_%s_%s_%s.tar.gz", tag, goos, goarch)

	fakeBin := []byte(`#!/usr/bin/env bash
set -euo pipefail
cat <<'EOF'
{"ok":true,"command":"apply","exitCode":0,"summary":{"versionId":42,"status":"completed","migrationsGrandTotal":3,"scriptsGrandTotal":1,"failedTenants":0,"failedMigrations":0}}
EOF
`)
	archiveBytes, validSHA := buildTarGzBinary(t, fakeBin)

	var failRequests atomic.Bool
	var tamperedChecksum atomic.Bool
	var missingChecksumsAsset atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failRequests.Load() {
			http.Error(w, "unexpected download after cache hit", http.StatusInternalServerError)
			return
		}
		switch r.URL.Path {
		case "/repos/org/repo/releases/latest":
			assets := []map[string]string{{"name": archiveName}}
			if !missingChecksumsAsset.Load() {
				assets = append(assets, map[string]string{"name": "checksums.txt"})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name": tag,
				"assets":   assets,
			})
		case "/org/repo/releases/download/" + tag + "/" + archiveName:
			_, _ = w.Write(archiveBytes)
		case "/org/repo/releases/download/" + tag + "/checksums.txt":
			sha := validSHA
			if tamperedChecksum.Load() {
				sha = strings.Repeat("0", 64)
			}
			_, _ = fmt.Fprintf(w, "%s  %s\n", sha, archiveName)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cacheDir := t.TempDir()
	ghOutput := filepath.Join(t.TempDir(), "github-output.txt")
	ghSummary := filepath.Join(t.TempDir(), "github-summary.md")

	baseEnv := map[string]string{
		"MIGRATOR_ACTION_REPO":         "org/repo",
		"MIGRATOR_ACTION_API_URL":      srv.URL,
		"MIGRATOR_ACTION_DOWNLOAD_URL": srv.URL,
		"RUNNER_TOOL_CACHE":            cacheDir,
		"GITHUB_OUTPUT":                ghOutput,
		"GITHUB_STEP_SUMMARY":          ghSummary,
		"GITHUB_SHA":                   "deadbeef",
		"INPUT_COMMAND":                "apply",
		"INPUT_OUTPUT":                 "json",
		"INPUT_SUMMARY":                "true",
		"INPUT_VERSION":                "latest",
	}

	// 1. First run resolves latest release, verifies SHA-256 checksum, caches binary, and emits outputs + summary.
	code, stdout, stderr := runActionScript(t, baseEnv)
	require.Equal(t, 0, code, "stdout=%s stderr=%s", stdout, stderr)

	outputs := parseGitHubOutput(t, ghOutput)
	assert.Equal(t, "true", outputs["ok"])
	assert.Equal(t, "0", outputs["exit-code"])
	assert.Equal(t, "42", outputs["version-id"])
	assert.Equal(t, "completed", outputs["version-status"])
	assert.Equal(t, "3", outputs["migrations-applied"])
	assert.Equal(t, "1", outputs["scripts-applied"])
	assert.Equal(t, "0", outputs["failed-tenants"])
	assert.Equal(t, "0", outputs["failed-migrations"])
	assert.Contains(t, outputs["json"], `"versionId":42`)

	summaryRaw, err := os.ReadFile(ghSummary)
	require.NoError(t, err)
	assert.Contains(t, string(summaryRaw), "migrator `apply`")
	assert.Contains(t, string(summaryRaw), "`42`")
	assert.Contains(t, string(summaryRaw), "`completed`")

	cachedBin := filepath.Join(cacheDir, "migrator", tag, goos+"-"+goarch, "migrator")
	_, err = os.Stat(cachedBin)
	require.NoError(t, err, "binary should be cached in RUNNER_TOOL_CACHE")

	// 2. Second run with pinned tag hits RUNNER_TOOL_CACHE even if release server returns 500.
	failRequests.Store(true)
	ghOutput2 := filepath.Join(t.TempDir(), "github-output-2.txt")
	env2 := map[string]string{}
	for k, v := range baseEnv {
		env2[k] = v
	}
	env2["INPUT_VERSION"] = tag
	env2["GITHUB_OUTPUT"] = ghOutput2
	code, stdout, stderr = runActionScript(t, env2)
	require.Equal(t, 0, code, "stdout=%s stderr=%s", stdout, stderr)
	assert.Equal(t, "42", parseGitHubOutput(t, ghOutput2)["version-id"])

	// 3. Tampered checksum with empty cache fails loudly.
	failRequests.Store(false)
	tamperedChecksum.Store(true)
	env3 := map[string]string{}
	for k, v := range baseEnv {
		env3[k] = v
	}
	env3["RUNNER_TOOL_CACHE"] = t.TempDir()
	env3["INPUT_VERSION"] = tag
	code, stdout, stderr = runActionScript(t, env3)
	assert.NotEqual(t, 0, code)
	assert.Contains(t, stdout+stderr, "Checksum mismatch")

	// 4. Legacy pre-v5 latest release without checksums.txt fails cleanly when Docker fallback is unavailable.
	tamperedChecksum.Store(false)
	missingChecksumsAsset.Store(true)
	env4 := map[string]string{}
	for k, v := range baseEnv {
		env4[k] = v
	}
	env4["RUNNER_TOOL_CACHE"] = t.TempDir()
	env4["INPUT_VERSION"] = "latest"
	if runtime.GOOS == "linux" {
		// Force fallback unavailability check cleanly by hiding docker from PATH.
		env4["PATH"] = "/usr/bin:/bin"
		if _, err := exec.LookPath("docker"); err == nil {
			t.Log("docker present in standard PATH on linux; skipping missing-docker assertion")
			return
		}
	}
	code, stdout, stderr = runActionScript(t, env4)
	assert.NotEqual(t, 0, code)
	assert.Contains(t, stdout+stderr, "checksums.txt")
}

func TestGitHubActionInputValidation(t *testing.T) {
	tests := []struct {
		name      string
		env       map[string]string
		wantError string
	}{
		{
			name:      "rejects serve command",
			env:       map[string]string{"INPUT_COMMAND": "serve"},
			wantError: "serve",
		},
		{
			name:      "rejects unknown command",
			env:       map[string]string{"INPUT_COMMAND": "explode"},
			wantError: "Unsupported command",
		},
		{
			name:      "rejects invalid boolean",
			env:       map[string]string{"INPUT_COMMAND": "status", "INPUT_STRICT": "maybe"},
			wantError: "Invalid boolean",
		},
		{
			name:      "rejects invalid output format",
			env:       map[string]string{"INPUT_COMMAND": "version", "INPUT_OUTPUT": "xml"},
			wantError: "Invalid output format",
		},
		{
			name:      "rejects invalid version spec",
			env:       map[string]string{"INPUT_COMMAND": "version", "INPUT_VERSION": "main"},
			wantError: "Invalid version",
		},
		{
			name:      "requires binary-path for local version",
			env:       map[string]string{"INPUT_COMMAND": "version", "INPUT_VERSION": "local"},
			wantError: "binary-path",
		},
		{
			name:      "requires tenant for create-tenant",
			env:       map[string]string{"INPUT_COMMAND": "create-tenant", "INPUT_VERSION": "local", "INPUT_BINARY_PATH": "/bin/echo"},
			wantError: "tenant",
		},
		{
			name:      "rejects negative target-version",
			env:       map[string]string{"INPUT_COMMAND": "undo", "INPUT_TARGET_VERSION": "-1"},
			wantError: "target-version",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			code, stdout, stderr := runActionScript(t, tc.env)
			assert.Equal(t, 2, code, "stdout=%s stderr=%s", stdout, stderr)
			assert.Contains(t, stdout+stderr, tc.wantError)
		})
	}
}

func TestGitHubActionEndToEndPostgresIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping PostgreSQL GitHub Action integration test in short mode")
	}

	adminDSN := "user=postgres password=supersecret dbname=postgres host=127.0.0.1 port=5432 sslmode=disable connect_timeout=2"
	adminDB, err := sql.Open("pgx", adminDSN)
	require.NoError(t, err)
	defer adminDB.Close()

	if err := adminDB.Ping(); err != nil {
		t.Skipf("PostgreSQL integration container not reachable: %v", err)
	}

	dbName := fmt.Sprintf("migrator_action_it_%d", time.Now().UnixNano())
	_, err = adminDB.Exec("CREATE DATABASE " + dbName)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = adminDB.Exec("SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()", dbName)
		_, _ = adminDB.Exec("DROP DATABASE IF EXISTS " + dbName)
	})

	root := repoRoot(t)
	tmpDir := t.TempDir()
	binPath := filepath.Join(tmpDir, "migrator")
	buildCmd := exec.Command("go", "build", "-ldflags", "-X main.GitRef=v5.0.0-test -X main.GitSha=abc1234", "-o", binPath, ".")
	buildCmd.Dir = root
	buildOut, err := buildCmd.CombinedOutput()
	require.NoError(t, err, "go build failed: %s", string(buildOut))

	migRoot := filepath.Join(tmpDir, "migrations")
	require.NoError(t, os.MkdirAll(filepath.Join(migRoot, "ref"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(migRoot, "tenants"), 0o755))
	require.NoError(t, os.WriteFile(
		filepath.Join(migRoot, "ref", "001_init.sql"),
		[]byte("CREATE SCHEMA IF NOT EXISTS {schema};\nCREATE TABLE {schema}.items (id int PRIMARY KEY);\n"),
		0o644,
	))
	require.NoError(t, os.WriteFile(
		filepath.Join(migRoot, "tenants", "001_orders.sql"),
		[]byte("CREATE TABLE {schema}.orders (id int PRIMARY KEY);\n"),
		0o644,
	))

	cfgPath := filepath.Join(tmpDir, "migrator.yaml")
	cfgYAML := fmt.Sprintf(`baseLocation: %s
driver: postgres
dataSource: "user=postgres password=supersecret dbname=%s host=127.0.0.1 port=5432 sslmode=disable connect_timeout=2"
singleMigrations:
  - ref
tenantMigrations:
  - tenants
`, migRoot, dbName)
	require.NoError(t, os.WriteFile(cfgPath, []byte(cfgYAML), 0o644))

	// 1. version command works without migrator.yaml
	verOut := filepath.Join(tmpDir, "ver.out")
	code, stdout, stderr := runActionScript(t, map[string]string{
		"INPUT_COMMAND":     "version",
		"INPUT_CONFIG":      filepath.Join(tmpDir, "does-not-exist.yaml"),
		"INPUT_VERSION":     "local",
		"INPUT_BINARY_PATH": binPath,
		"INPUT_OUTPUT":      "json",
		"GITHUB_OUTPUT":     verOut,
	})
	require.Equal(t, 0, code, "stdout=%s stderr=%s", stdout, stderr)
	assert.Equal(t, "true", parseGitHubOutput(t, verOut)["ok"])

	// 2. apply command applies ref migration and populates GitHub outputs + step summary
	applyOut := filepath.Join(tmpDir, "apply.out")
	applySum := filepath.Join(tmpDir, "apply.md")
	code, stdout, stderr = runActionScript(t, map[string]string{
		"INPUT_COMMAND":       "apply",
		"INPUT_CONFIG":        cfgPath,
		"INPUT_VERSION":       "local",
		"INPUT_BINARY_PATH":   binPath,
		"INPUT_VERSION_NAME":  "ci-run-1",
		"INPUT_OUTPUT":        "json",
		"INPUT_SUMMARY":       "true",
		"GITHUB_OUTPUT":       applyOut,
		"GITHUB_STEP_SUMMARY": applySum,
	})
	require.Equal(t, 0, code, "stdout=%s stderr=%s", stdout, stderr)
	outMap := parseGitHubOutput(t, applyOut)
	assert.Equal(t, "true", outMap["ok"])
	assert.Equal(t, "0", outMap["exit-code"])
	assert.Equal(t, "1", outMap["version-id"])
	assert.Equal(t, "completed", outMap["version-status"])
	assert.Equal(t, "1", outMap["migrations-applied"])
	assert.Equal(t, "0", outMap["failed-tenants"])

	sumData, err := os.ReadFile(applySum)
	require.NoError(t, err)
	assert.Contains(t, string(sumData), "ci-run-1")
	assert.Contains(t, string(sumData), "completed")

	// 3. status --strict succeeds when database is clean
	statusOut := filepath.Join(tmpDir, "status.out")
	code, stdout, stderr = runActionScript(t, map[string]string{
		"INPUT_COMMAND":     "status",
		"INPUT_CONFIG":      cfgPath,
		"INPUT_STRICT":      "true",
		"INPUT_VERSION":     "local",
		"INPUT_BINARY_PATH": binPath,
		"INPUT_OUTPUT":      "json",
		"GITHUB_OUTPUT":     statusOut,
	})
	require.Equal(t, 0, code, "stdout=%s stderr=%s", stdout, stderr)
	assert.Equal(t, "true", parseGitHubOutput(t, statusOut)["ok"])
	assert.Equal(t, "completed", parseGitHubOutput(t, statusOut)["version-status"])

	// 4. Add a pending migration and verify status --strict exits 1 with ::error:: annotation
	require.NoError(t, os.WriteFile(
		filepath.Join(migRoot, "ref", "002_extra.sql"),
		[]byte("CREATE TABLE {schema}.extra (id int PRIMARY KEY);\n"),
		0o644,
	))
	driftOut := filepath.Join(tmpDir, "drift.out")
	code, stdout, stderr = runActionScript(t, map[string]string{
		"INPUT_COMMAND":     "status",
		"INPUT_CONFIG":      cfgPath,
		"INPUT_STRICT":      "true",
		"INPUT_VERSION":     "local",
		"INPUT_BINARY_PATH": binPath,
		"INPUT_OUTPUT":      "json",
		"GITHUB_OUTPUT":     driftOut,
	})
	assert.Equal(t, 1, code, "stdout=%s stderr=%s", stdout, stderr)
	assert.Equal(t, "false", parseGitHubOutput(t, driftOut)["ok"])
	assert.Equal(t, "1", parseGitHubOutput(t, driftOut)["exit-code"])
	assert.Contains(t, stdout, "::error title=migrator status failed (exit 1)::")
}
