//go:build unix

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
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/lukaszbudnik/migrator/v5/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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

func allocateFreePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = ln.Close() }()
	return ln.Addr().(*net.TCPAddr).Port
}

func TestGCSFirebaseEmulatorIntegration(t *testing.T) {
	if os.Getenv("FIREBASE_EMULATOR_IT") != "1" {
		t.Skip("skipping Firebase Storage emulator integration test: FIREBASE_EMULATOR_IT not set to 1")
	}
	_, firebaseErr := exec.LookPath("firebase")
	_, javaErr := exec.LookPath("java")
	if firebaseErr != nil || javaErr != nil {
		t.Skip("skipping Firebase Storage emulator integration test: firebase CLI or java not available")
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

	httpClient := &http.Client{Timeout: 2 * time.Second}
	readyURL := fmt.Sprintf("http://127.0.0.1:%d/storage/v1/b/%s/o", storagePort, bucket)
	deadline := time.Now().Add(20 * time.Second)
	ready := false
	for time.Now().Before(deadline) {
		resp, err := httpClient.Get(readyURL)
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
