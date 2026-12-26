package loader

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/lukaszbudnik/migrator/v5/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func seedGCSEmulatorObjects(t *testing.T, emulatorURL, bucket, prefix string) map[string]string {
	t.Helper()
	baseURL := strings.TrimRight(emulatorURL, "/")
	if !strings.HasPrefix(baseURL, "http://") && !strings.HasPrefix(baseURL, "https://") {
		baseURL = "http://" + baseURL
	}

	objects := map[string]string{
		"migrations/config/":                          "",
		"migrations/config/201602160001.sql":          "CREATE TABLE config.t1 (id int);",
		"migrations/config/201602160001.undo.sql":     "DROP TABLE config.t1;",
		"migrations/config/201602160002.sql":          "CREATE TABLE config.t2 (id int);",
		"migrations/ref/201602160003.sql":             "CREATE TABLE ref.t3 (id int);",
		"migrations/ref/201602160004.sql":             "CREATE TABLE ref.t4 (id int);",
		"migrations/tenants/201602160002.sql":         "CREATE TABLE {schema}.u2 (id int);",
		"migrations/tenants/201602160002.undo.sql":    "DROP TABLE {schema}.u2;",
		"migrations/tenants/201602160003.sql":         "CREATE TABLE {schema}.u3 (id int);",
		"migrations/tenants/201602160004.sql":         "CREATE TABLE {schema}.u4 (id int);",
		"migrations/tenants/201602160005.sql":         "CREATE TABLE {schema}.u5 (id int);",
		"migrations/config-scripts/200012181227.sql":  "SELECT 1;",
		"migrations/tenants-scripts/200001181228.sql": "SELECT 2;",
		"migrations/tenants-scripts/a.sql":            "SELECT 3;",
		"migrations/tenants-scripts/b.sql":            "SELECT 4;",
	}

	httpClient := &http.Client{Timeout: 5 * time.Second}
	seeded := make(map[string]string, len(objects))
	for rel, body := range objects {
		objName := rel
		if prefix != "" {
			objName = strings.Trim(prefix, "/") + "/" + rel
		}
		endpoint := fmt.Sprintf("%s/upload/storage/v1/b/%s/o?uploadType=media&name=%s",
			baseURL, url.PathEscape(bucket), url.QueryEscape(objName))
		req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewBufferString(body))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "text/plain")
		resp, err := httpClient.Do(req)
		require.NoError(t, err)
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		require.Equal(t, http.StatusOK, resp.StatusCode, "failed uploading %s to emulator", objName)
		seeded[objName] = body
	}
	return seeded
}

func assertGCSStandardForwardOrder(t *testing.T, baseLocation string, wantPrefix string) {
	t.Helper()
	cfg := &config.Config{
		BaseLocation:     baseLocation,
		SingleMigrations: []string{"migrations/config", "migrations/ref"},
		TenantMigrations: []string{"migrations/tenants"},
		SingleScripts:    []string{"migrations/config-scripts"},
		TenantScripts:    []string{"migrations/tenants-scripts"},
	}

	ldr := &gcsLoader{
		baseLoader:    baseLoader{config: cfg},
		clientFactory: &defaultGCSClientFactory{},
	}
	defer func() { _ = ldr.Close() }()

	migrations, err := ldr.GetSourceMigrations(context.Background())
	require.NoError(t, err)
	require.Len(t, migrations, 12)

	expected := []string{
		"migrations/config/201602160001.sql",
		"migrations/config/201602160002.sql",
		"migrations/tenants/201602160002.sql",
		"migrations/ref/201602160003.sql",
		"migrations/tenants/201602160003.sql",
		"migrations/ref/201602160004.sql",
		"migrations/tenants/201602160004.sql",
		"migrations/tenants/201602160005.sql",
		"migrations/config-scripts/200012181227.sql",
		"migrations/tenants-scripts/200001181228.sql",
		"migrations/tenants-scripts/a.sql",
		"migrations/tenants-scripts/b.sql",
	}
	for i, suffix := range expected {
		if wantPrefix != "" {
			suffix = strings.Trim(wantPrefix, "/") + "/" + suffix
		}
		assert.Contains(t, migrations[i].File, suffix)
	}
}

func TestGCSGetSourceMigrationsIntegration(t *testing.T) {
	bucketName := os.Getenv("GCS_BUCKET")
	if len(bucketName) == 0 {
		t.Skip("skipping integration test: GCS_BUCKET not set")
	}
	if emulatorHost := os.Getenv("STORAGE_EMULATOR_HOST"); emulatorHost != "" {
		seedGCSEmulatorObjects(t, emulatorHost, bucketName, "")
	}
	assertGCSStandardForwardOrder(t, fmt.Sprintf("gs://%s", bucketName), "")
}

func TestGCSGetSourceMigrationsWithOptionalPrefixIntegration(t *testing.T) {
	bucketName := os.Getenv("GCS_BUCKET")
	if len(bucketName) == 0 {
		t.Skip("skipping integration test: GCS_BUCKET not set")
	}
	if emulatorHost := os.Getenv("STORAGE_EMULATOR_HOST"); emulatorHost != "" {
		seedGCSEmulatorObjects(t, emulatorHost, bucketName, "prod/artefacts")
	}
	assertGCSStandardForwardOrder(t, fmt.Sprintf("gs://%s/prod/artefacts/", bucketName), "prod/artefacts")
}

func TestGCSHealthCheckIntegration(t *testing.T) {
	bucketName := os.Getenv("GCS_BUCKET")
	if len(bucketName) == 0 {
		t.Skip("skipping integration test: GCS_BUCKET not set")
	}
	cfg := &config.Config{
		BaseLocation:     fmt.Sprintf("gs://%s", bucketName),
		SingleMigrations: []string{"migrations/config", "migrations/ref"},
	}
	ldr := &gcsLoader{
		baseLoader:    baseLoader{config: cfg},
		clientFactory: &defaultGCSClientFactory{},
	}
	defer func() { _ = ldr.Close() }()
	assert.NoError(t, ldr.HealthCheck(context.Background()))
}
