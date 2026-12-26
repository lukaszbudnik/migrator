package loader

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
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
		resp, err := http.DefaultClient.Do(req)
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

func allocateFreePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = ln.Close() }()
	return ln.Addr().(*net.TCPAddr).Port
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestGCSFirebaseEmulatorIntegration(t *testing.T) {
	_, firebaseErr := exec.LookPath("firebase")
	_, javaErr := exec.LookPath("java")
	home, _ := os.UserHomeDir()
	jars, _ := filepath.Glob(filepath.Join(home, ".cache", "firebase", "emulators", "cloud-storage-rules-runtime-*.jar"))
	if firebaseErr != nil || javaErr != nil || (len(jars) == 0 && os.Getenv("FIREBASE_EMULATOR_IT") != "1") {
		t.Skip("skipping Firebase Storage emulator integration test: firebase CLI, java, or cached storage rules JAR not available")
	}

	storagePort := allocateFreePort(t)
	hubPort := allocateFreePort(t)
	tmpDir := t.TempDir()

	rules := `rules_version = '2';
service firebase.storage {
  match /b/{bucket}/o {
    match /{allPaths=**} {
      allow read, write: if true;
    }
  }
}
`
	firebaseJSON := fmt.Sprintf(`{
  "storage": { "rules": "storage.rules" },
  "emulators": {
    "hub": { "host": "127.0.0.1", "port": %d },
    "storage": { "host": "127.0.0.1", "port": %d }
  }
}
`, hubPort, storagePort)

	require.NoError(t, os.WriteFile(filepath.Join(tmpDir, "storage.rules"), []byte(rules), 0644))
	require.NoError(t, os.WriteFile(filepath.Join(tmpDir, "firebase.json"), []byte(firebaseJSON), 0644))

	const bucket = "demo-migrator.appspot.com"
	cmd := exec.Command("firebase", "emulators:start", "--only", "storage", "--project", "demo-migrator")
	cmd.Dir = tmpDir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var outBuf syncBuffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &outBuf
	require.NoError(t, cmd.Start())

	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
			done := make(chan struct{})
			go func() {
				_ = cmd.Wait()
				close(done)
			}()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
				<-done
			}
		}
	})

	readyURL := fmt.Sprintf("http://127.0.0.1:%d/storage/v1/b/%s/o", storagePort, bucket)
	deadline := time.Now().Add(20 * time.Second)
	ready := false
	for time.Now().Before(deadline) {
		resp, err := http.Get(readyURL)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				ready = true
				break
			}
		}
		time.Sleep(250 * time.Millisecond)
	}
	if !ready {
		t.Fatalf("Firebase Storage emulator did not become ready in time:\n%s", outBuf.String())
	}

	// Seed bucket root and prefixed fixtures via emulator JSON upload endpoint.
	emulatorURL := fmt.Sprintf("http://127.0.0.1:%d", storagePort)
	seeded := seedGCSEmulatorObjects(t, emulatorURL, bucket, "")
	seedGCSEmulatorObjects(t, emulatorURL, bucket, "prod/artefacts")

	// Test with http:// scheme (matching what `firebase emulators:exec` exports).
	t.Setenv("STORAGE_EMULATOR_HOST", emulatorURL)

	ctx := context.Background()
	cfg := &config.Config{
		BaseLocation:     fmt.Sprintf("gs://%s", bucket),
		SingleMigrations: []string{"migrations/config", "migrations/ref"},
		TenantMigrations: []string{"migrations/tenants"},
		SingleScripts:    []string{"migrations/config-scripts"},
		TenantScripts:    []string{"migrations/tenants-scripts"},
	}

	ldr := New(ctx, cfg)
	require.IsType(t, &gcsLoader{}, ldr)
	closer, ok := ldr.(io.Closer)
	require.True(t, ok)
	defer func() { assert.NoError(t, closer.Close()) }()

	require.NoError(t, ldr.HealthCheck(ctx))

	fwd, err := ldr.GetSourceMigrations(ctx)
	require.NoError(t, err)
	require.Len(t, fwd, 12)
	wantSum := sha256.Sum256([]byte(seeded["migrations/config/201602160001.sql"]))
	assert.Equal(t, hex.EncodeToString(wantSum[:]), fwd[0].CheckSum)
	assert.Equal(t, fmt.Sprintf("gs://%s/migrations/config/201602160001.sql", bucket), fwd[0].File)

	undos, err := ldr.GetUndoMigrations(ctx)
	require.NoError(t, err)
	require.Len(t, undos, 2)
	assert.Equal(t, "201602160001.undo.sql", undos[0].Name)
	assert.Equal(t, "201602160002.undo.sql", undos[1].Name)

	// Verify host:port format (without http:// scheme) also works for prefixed locations.
	t.Setenv("STORAGE_EMULATOR_HOST", fmt.Sprintf("127.0.0.1:%d", storagePort))
	assertGCSStandardForwardOrder(t, fmt.Sprintf("gs://%s/prod/artefacts/", bucket), "prod/artefacts")
}
