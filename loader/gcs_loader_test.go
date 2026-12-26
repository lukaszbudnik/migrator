package loader

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/lukaszbudnik/migrator/v5/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/api/iterator"
)

type mockGCSObjectIterator struct {
	names []string
	idx   int
	err   error
}

func (it *mockGCSObjectIterator) Next() (string, error) {
	if it.err != nil {
		return "", it.err
	}
	if it.idx >= len(it.names) {
		return "", iterator.Done
	}
	name := it.names[it.idx]
	it.idx++
	return name, nil
}

type mockGCSClient struct {
	mu              sync.Mutex
	objectsByPrefix map[string][]string
	lastBucket      string
	lastPrefix      string
	lastPageSize    int
	listErr         error
	openErr         error
	openBody        io.ReadCloser
	closed          int
}

func (m *mockGCSClient) ListObjects(_ context.Context, bucket, prefix string, pageSize int) GCSObjectIterator {
	m.mu.Lock()
	m.lastBucket = bucket
	m.lastPrefix = prefix
	m.lastPageSize = pageSize
	m.mu.Unlock()
	if m.listErr != nil {
		return &mockGCSObjectIterator{err: m.listErr}
	}
	return &mockGCSObjectIterator{names: m.objectsByPrefix[prefix]}
}

func (m *mockGCSClient) OpenObject(ctx context.Context, _, name string) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if m.openErr != nil {
		return nil, m.openErr
	}
	if m.openBody != nil {
		return m.openBody, nil
	}
	return io.NopCloser(strings.NewReader(name)), nil
}

func (m *mockGCSClient) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed++
	return nil
}

type mockGCSClientFactory struct {
	client GCSClient
	err    error
}

func (f *mockGCSClientFactory) NewClient(context.Context) (GCSClient, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.client, nil
}

func sampleGCSObjects(optionalPrefix string) map[string][]string {
	base := map[string][]string{
		"migrations/config/":          {"migrations/config/", "migrations/config/201602160001.sql", "migrations/config/201602160002.sql"},
		"migrations/ref/":             {"migrations/ref/201602160003.sql", "migrations/ref/201602160004.sql"},
		"migrations/tenants/":         {"migrations/tenants/201602160002.sql", "migrations/tenants/201602160003.sql", "migrations/tenants/201602160004.sql", "migrations/tenants/201602160005.sql"},
		"migrations/config-scripts/":  {"migrations/config-scripts/200012181227.sql"},
		"migrations/tenants-scripts/": {"migrations/tenants-scripts/200001181228.sql", "migrations/tenants-scripts/a.sql", "migrations/tenants-scripts/b.sql"},
	}
	if optionalPrefix == "" {
		return base
	}
	prefixed := make(map[string][]string, len(base))
	for k, vals := range base {
		newKey := optionalPrefix + "/" + k
		newVals := make([]string, len(vals))
		for i, v := range vals {
			newVals[i] = optionalPrefix + "/" + v
		}
		prefixed[newKey] = newVals
	}
	return prefixed
}

func TestGCSGetSourceMigrations(t *testing.T) {
	mock := &mockGCSClient{objectsByPrefix: sampleGCSObjects("")}

	cfg := &config.Config{
		BaseLocation:     "gs://your-bucket-migrator",
		SingleMigrations: []string{"migrations/config", "migrations/ref"},
		TenantMigrations: []string{"migrations/tenants"},
		SingleScripts:    []string{"migrations/config-scripts"},
		TenantScripts:    []string{"migrations/tenants-scripts"},
	}

	ldr := &gcsLoader{
		baseLoader:    baseLoader{config: cfg},
		clientFactory: &mockGCSClientFactory{client: mock},
	}

	migrations, err := ldr.GetSourceMigrations(context.Background())
	require.NoError(t, err)
	require.Len(t, migrations, 12)

	sum := sha256.Sum256([]byte("migrations/config/201602160001.sql"))
	assert.Equal(t, hex.EncodeToString(sum[:]), migrations[0].CheckSum)
	assert.Equal(t, "gs://your-bucket-migrator/migrations/config/201602160001.sql", migrations[0].File)
	assert.Equal(t, "gs://your-bucket-migrator/migrations/config", migrations[0].SourceDir)
	assert.Contains(t, migrations[1].File, "migrations/config/201602160002.sql")
	assert.Contains(t, migrations[2].File, "migrations/tenants/201602160002.sql")
	assert.Contains(t, migrations[3].File, "migrations/ref/201602160003.sql")
	assert.Contains(t, migrations[4].File, "migrations/tenants/201602160003.sql")
	assert.Contains(t, migrations[5].File, "migrations/ref/201602160004.sql")
	assert.Contains(t, migrations[6].File, "migrations/tenants/201602160004.sql")
	assert.Contains(t, migrations[7].File, "migrations/tenants/201602160005.sql")
	assert.Contains(t, migrations[8].File, "migrations/config-scripts/200012181227.sql")
	assert.Contains(t, migrations[9].File, "migrations/tenants-scripts/200001181228.sql")
	assert.Contains(t, migrations[10].File, "migrations/tenants-scripts/a.sql")
	assert.Contains(t, migrations[11].File, "migrations/tenants-scripts/b.sql")
}

func TestGCSGetSourceMigrationsWithOptionalPrefix(t *testing.T) {
	mock := &mockGCSClient{objectsByPrefix: sampleGCSObjects("prod/artefacts")}

	cfg := &config.Config{
		BaseLocation:     "gs://your-bucket-migrator/prod/artefacts/",
		SingleMigrations: []string{"migrations/config", "migrations/ref"},
		TenantMigrations: []string{"migrations/tenants"},
		SingleScripts:    []string{"migrations/config-scripts"},
		TenantScripts:    []string{"migrations/tenants-scripts"},
	}

	ldr := &gcsLoader{
		baseLoader:    baseLoader{config: cfg},
		clientFactory: &mockGCSClientFactory{client: mock},
	}

	migrations, err := ldr.GetSourceMigrations(context.Background())
	require.NoError(t, err)
	require.Len(t, migrations, 12)

	assert.Equal(t, "gs://your-bucket-migrator/prod/artefacts/migrations/config/201602160001.sql", migrations[0].File)
	assert.NotContains(t, migrations[0].File, "artefacts//migrations")
	assert.Contains(t, migrations[11].File, "prod/artefacts/migrations/tenants-scripts/b.sql")
}

func TestGCSHealthCheck(t *testing.T) {
	t.Run("non-empty prefix", func(t *testing.T) {
		mock := &mockGCSClient{objectsByPrefix: map[string][]string{
			"prod/artefacts/": {"prod/artefacts/migrations/config/201602160001.sql"},
		}}
		ldr := &gcsLoader{
			baseLoader: baseLoader{config: &config.Config{
				BaseLocation:     "gs://your-bucket-migrator/prod/artefacts/",
				SingleMigrations: []string{"migrations/config"},
			}},
			clientFactory: &mockGCSClientFactory{client: mock},
		}
		assert.NoError(t, ldr.HealthCheck(context.Background()))
		assert.Equal(t, "your-bucket-migrator", mock.lastBucket)
		assert.Equal(t, "prod/artefacts/", mock.lastPrefix)
		assert.Equal(t, 1, mock.lastPageSize)
	})

	t.Run("empty bucket returns nil on iterator.Done", func(t *testing.T) {
		mock := &mockGCSClient{objectsByPrefix: map[string][]string{}}
		ldr := &gcsLoader{
			baseLoader: baseLoader{config: &config.Config{
				BaseLocation:     "gs://empty-bucket",
				SingleMigrations: []string{"migrations/config"},
			}},
			clientFactory: &mockGCSClientFactory{client: mock},
		}
		assert.NoError(t, ldr.HealthCheck(context.Background()))
		assert.Equal(t, "empty-bucket", mock.lastBucket)
		assert.Equal(t, "", mock.lastPrefix)
		assert.Equal(t, 1, mock.lastPageSize)
	})
}

func TestGCSErrorPaths(t *testing.T) {
	validCfg := &config.Config{
		BaseLocation:     "gs://your-bucket-migrator",
		SingleMigrations: []string{"migrations/config"},
	}
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	t.Run("canceled context", func(t *testing.T) {
		ldr := &gcsLoader{
			baseLoader:    baseLoader{config: validCfg},
			clientFactory: &mockGCSClientFactory{client: &mockGCSClient{}},
		}
		_, err := ldr.GetSourceMigrations(canceledCtx)
		assert.ErrorIs(t, err, context.Canceled)
		_, err = ldr.GetUndoMigrations(canceledCtx)
		assert.ErrorIs(t, err, context.Canceled)
		assert.ErrorIs(t, ldr.HealthCheck(canceledCtx), context.Canceled)
	})

	t.Run("invalid baseLocation", func(t *testing.T) {
		for _, bad := range []string{"http://bucket", "gs://", "gs:///", "gs:///prefix", "gs://bucket?foo=bar", "gs://bucket#frag"} {
			ldr := &gcsLoader{
				baseLoader:    baseLoader{config: &config.Config{BaseLocation: bad}},
				clientFactory: &mockGCSClientFactory{client: &mockGCSClient{}},
			}
			_, err := ldr.GetSourceMigrations(context.Background())
			require.Error(t, err, bad)
			assert.Contains(t, err.Error(), "invalid GCS baseLocation")
			require.Error(t, ldr.HealthCheck(context.Background()), bad)
		}
	})

	t.Run("NewClient error", func(t *testing.T) {
		want := errors.New("gcs auth boom")
		ldr := &gcsLoader{
			baseLoader:    baseLoader{config: validCfg},
			clientFactory: &mockGCSClientFactory{err: want},
		}
		_, err := ldr.GetSourceMigrations(context.Background())
		assert.ErrorIs(t, err, want)
		assert.ErrorIs(t, ldr.HealthCheck(context.Background()), want)
	})

	t.Run("ListObjects error", func(t *testing.T) {
		want := errors.New("list objects failed")
		ldr := &gcsLoader{
			baseLoader:    baseLoader{config: validCfg},
			clientFactory: &mockGCSClientFactory{client: &mockGCSClient{listErr: want}},
		}
		_, err := ldr.GetSourceMigrations(context.Background())
		assert.ErrorIs(t, err, want)
		assert.Contains(t, err.Error(), "failed to list GCS objects")
		assert.ErrorIs(t, ldr.HealthCheck(context.Background()), want)
	})

	t.Run("OpenObject error", func(t *testing.T) {
		want := errors.New("open failed")
		ldr := &gcsLoader{
			baseLoader: baseLoader{config: validCfg},
			clientFactory: &mockGCSClientFactory{client: &mockGCSClient{
				objectsByPrefix: sampleGCSObjects(""),
				openErr:         want,
			}},
		}
		_, err := ldr.GetSourceMigrations(context.Background())
		assert.ErrorIs(t, err, want)
		assert.Contains(t, err.Error(), "failed to open GCS object")
	})

	t.Run("Body Read error", func(t *testing.T) {
		want := errors.New("read failed")
		ldr := &gcsLoader{
			baseLoader: baseLoader{config: validCfg},
			clientFactory: &mockGCSClientFactory{client: &mockGCSClient{
				objectsByPrefix: sampleGCSObjects(""),
				openBody:        &failingReadCloser{err: want},
			}},
		}
		_, err := ldr.GetSourceMigrations(context.Background())
		assert.ErrorIs(t, err, want)
		assert.Contains(t, err.Error(), "failed to read GCS object")
	})
}

type countingGCSClientFactory struct {
	mu      sync.Mutex
	calls   int
	client  GCSClient
	failOne error
}

func (f *countingGCSClientFactory) NewClient(context.Context) (GCSClient, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.failOne != nil {
		err := f.failOne
		f.failOne = nil
		return nil, err
	}
	return f.client, nil
}

func TestGCSLoaderCachesClientRetriesTransientErrorAndCloses(t *testing.T) {
	cfg := &config.Config{
		BaseLocation:     "gs://your-bucket-migrator",
		SingleMigrations: []string{"migrations/config"},
	}

	transientErr := errors.New("transient gcs error")
	mock := &mockGCSClient{objectsByPrefix: sampleGCSObjects("")}
	factory := &countingGCSClientFactory{
		client:  mock,
		failOne: transientErr,
	}
	ldr := &gcsLoader{
		baseLoader:    baseLoader{config: cfg},
		clientFactory: factory,
	}

	// First call fails and must NOT be cached.
	err := ldr.HealthCheck(context.Background())
	require.ErrorIs(t, err, transientErr)
	assert.Equal(t, 1, factory.calls)

	// Concurrent GetSourceMigrations + HealthCheck calls retry once and share the cached client.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			if idx%2 == 0 {
				assert.NoError(t, ldr.HealthCheck(context.Background()))
			} else {
				_, getErr := ldr.GetSourceMigrations(context.Background())
				assert.NoError(t, getErr)
			}
		}(i)
	}
	wg.Wait()
	assert.Equal(t, 2, factory.calls)

	require.NoError(t, ldr.Close())
	require.NoError(t, ldr.Close())
	assert.Equal(t, 1, mock.closed)
}

func TestGCSRealClientWrapperWithHTTPEmulator(t *testing.T) {
	var seenMaxResults string
	objects := map[string]string{
		"ref/001.sql":      "CREATE TABLE ref.t1 (id int);",
		"ref/001.undo.sql": "DROP TABLE ref.t1;",
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/storage/v1/b/test-bucket/o":
			if mr := r.URL.Query().Get("maxResults"); mr != "" {
				seenMaxResults = mr
			}
			prefix := r.URL.Query().Get("prefix")
			type objItem struct {
				Kind string `json:"kind"`
				Name string `json:"name"`
			}
			var items []objItem
			for name := range objects {
				if strings.HasPrefix(name, prefix) {
					items = append(items, objItem{Kind: "storage#object", Name: name})
				}
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"kind": "storage#objects", "items": items})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/storage/v1/b/test-bucket/o/"):
			name := strings.TrimPrefix(r.URL.Path, "/storage/v1/b/test-bucket/o/")
			body, ok := objects[name]
			if !ok {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte(body))
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/test-bucket/"):
			name := strings.TrimPrefix(r.URL.Path, "/test-bucket/")
			body, ok := objects[name]
			if !ok {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte(body))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// Exercise native STORAGE_EMULATOR_HOST handling with http:// scheme (matching Firebase emulator).
	t.Setenv("STORAGE_EMULATOR_HOST", srv.URL)

	ctx := context.Background()
	ldr := New(ctx, &config.Config{
		BaseLocation:     "gs://test-bucket",
		SingleMigrations: []string{"ref"},
	})
	require.IsType(t, &gcsLoader{}, ldr)
	closer, ok := ldr.(io.Closer)
	require.True(t, ok)
	defer func() { assert.NoError(t, closer.Close()) }()

	require.NoError(t, ldr.HealthCheck(ctx))
	assert.Equal(t, "1", seenMaxResults, "HealthCheck must cap GCS ListObjects page size to 1")

	fwd, err := ldr.GetSourceMigrations(ctx)
	require.NoError(t, err)
	require.Len(t, fwd, 1)
	assert.Equal(t, "gs://test-bucket/ref/001.sql", fwd[0].File)
	assert.Equal(t, objects["ref/001.sql"], fwd[0].Contents)

	undos, err := ldr.GetUndoMigrations(ctx)
	require.NoError(t, err)
	require.Len(t, undos, 1)
	assert.Equal(t, "gs://test-bucket/ref/001.undo.sql", undos[0].File)
}
