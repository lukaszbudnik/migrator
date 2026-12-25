package loader

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore/runtime"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/blob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/container"
	"github.com/lukaszbudnik/migrator/v5/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type mockAzureBlobClient struct {
	blobsByPrefix map[string][]string
	listErr       error
	downloadErr   error
	downloadBody  io.ReadCloser
}

func (m *mockAzureBlobClient) NewListBlobsFlatPager(containerName string, opts *azblob.ListBlobsFlatOptions) *runtime.Pager[azblob.ListBlobsFlatResponse] {
	prefix := ""
	if opts != nil && opts.Prefix != nil {
		prefix = *opts.Prefix
	}
	return runtime.NewPager(runtime.PagingHandler[azblob.ListBlobsFlatResponse]{
		More: func(page azblob.ListBlobsFlatResponse) bool {
			return false
		},
		Fetcher: func(ctx context.Context, _ *azblob.ListBlobsFlatResponse) (azblob.ListBlobsFlatResponse, error) {
			if err := ctx.Err(); err != nil {
				return azblob.ListBlobsFlatResponse{}, err
			}
			if m.listErr != nil {
				return azblob.ListBlobsFlatResponse{}, m.listErr
			}
			names := m.blobsByPrefix[prefix]
			items := make([]*container.BlobItem, 0, len(names))
			for _, name := range names {
				n := name
				items = append(items, &container.BlobItem{Name: &n})
			}
			return azblob.ListBlobsFlatResponse{
				ListBlobsFlatSegmentResponse: container.ListBlobsFlatSegmentResponse{
					Segment: &container.BlobFlatListSegment{
						BlobItems: items,
					},
				},
			}, nil
		},
	})
}

func (m *mockAzureBlobClient) DownloadStream(ctx context.Context, containerName, blobName string, options *azblob.DownloadStreamOptions) (azblob.DownloadStreamResponse, error) {
	if err := ctx.Err(); err != nil {
		return azblob.DownloadStreamResponse{}, err
	}
	if m.downloadErr != nil {
		return azblob.DownloadStreamResponse{}, m.downloadErr
	}
	body := m.downloadBody
	if body == nil {
		body = io.NopCloser(strings.NewReader(blobName))
	}
	return azblob.DownloadStreamResponse{
		DownloadResponse: blob.DownloadResponse{
			Body: body,
		},
	}, nil
}

type mockAzureBlobClientFactory struct {
	client AzureBlobClient
	err    error
}

func (f *mockAzureBlobClientFactory) NewClient(ctx context.Context, serviceURL, containerName string) (AzureBlobClient, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.client, nil
}

func sampleAzureBlobs(optionalPrefix string) map[string][]string {
	base := map[string][]string{
		"migrations/config/":          {"migrations/config/201602160001.sql", "migrations/config/201602160002.sql"},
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

func TestAzureGetSourceMigrations(t *testing.T) {
	mock := &mockAzureBlobClient{blobsByPrefix: sampleAzureBlobs("")}

	cfg := &config.Config{
		BaseLocation:     "https://testaccount.blob.core.windows.net/mycontainer",
		SingleMigrations: []string{"migrations/config", "migrations/ref"},
		TenantMigrations: []string{"migrations/tenants"},
		SingleScripts:    []string{"migrations/config-scripts"},
		TenantScripts:    []string{"migrations/tenants-scripts"},
	}

	ldr := &azureBlobLoader{
		baseLoader:    baseLoader{config: cfg},
		clientFactory: &mockAzureBlobClientFactory{client: mock},
	}

	migrations, err := ldr.GetSourceMigrations(context.Background())
	require.NoError(t, err)
	require.Len(t, migrations, 12)

	sum := sha256.Sum256([]byte("migrations/config/201602160001.sql"))
	assert.Equal(t, hex.EncodeToString(sum[:]), migrations[0].CheckSum)
	assert.Contains(t, migrations[0].File, "migrations/config/201602160001.sql")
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

func TestAzureGetSourceMigrationsWithOptionalPrefix(t *testing.T) {
	mock := &mockAzureBlobClient{blobsByPrefix: sampleAzureBlobs("prod/artefacts")}

	cfg := &config.Config{
		BaseLocation:     "https://testaccount.blob.core.windows.net/myothercontainer/prod/artefacts/",
		SingleMigrations: []string{"migrations/config", "migrations/ref"},
		TenantMigrations: []string{"migrations/tenants"},
		SingleScripts:    []string{"migrations/config-scripts"},
		TenantScripts:    []string{"migrations/tenants-scripts"},
	}

	ldr := &azureBlobLoader{
		baseLoader:    baseLoader{config: cfg},
		clientFactory: &mockAzureBlobClientFactory{client: mock},
	}

	migrations, err := ldr.GetSourceMigrations(context.Background())
	require.NoError(t, err)
	require.Len(t, migrations, 12)

	assert.Contains(t, migrations[0].File, "prod/artefacts/migrations/config/201602160001.sql")
	assert.Contains(t, migrations[1].File, "prod/artefacts/migrations/config/201602160002.sql")
	assert.Contains(t, migrations[2].File, "prod/artefacts/migrations/tenants/201602160002.sql")
	assert.Contains(t, migrations[3].File, "prod/artefacts/migrations/ref/201602160003.sql")
	assert.Contains(t, migrations[4].File, "prod/artefacts/migrations/tenants/201602160003.sql")
	assert.Contains(t, migrations[5].File, "prod/artefacts/migrations/ref/201602160004.sql")
	assert.Contains(t, migrations[6].File, "prod/artefacts/migrations/tenants/201602160004.sql")
	assert.Contains(t, migrations[7].File, "prod/artefacts/migrations/tenants/201602160005.sql")
	assert.Contains(t, migrations[8].File, "prod/artefacts/migrations/config-scripts/200012181227.sql")
	assert.Contains(t, migrations[9].File, "prod/artefacts/migrations/tenants-scripts/200001181228.sql")
	assert.Contains(t, migrations[10].File, "prod/artefacts/migrations/tenants-scripts/a.sql")
	assert.Contains(t, migrations[11].File, "prod/artefacts/migrations/tenants-scripts/b.sql")
}

func TestAzureHealthCheck(t *testing.T) {
	mock := &mockAzureBlobClient{blobsByPrefix: sampleAzureBlobs("prod/artefacts")}

	cfg := &config.Config{
		BaseLocation:     "https://testaccount.blob.core.windows.net/myothercontainer/prod/artefacts/",
		SingleMigrations: []string{"migrations/config", "migrations/ref"},
	}

	ldr := &azureBlobLoader{
		baseLoader:    baseLoader{config: cfg},
		clientFactory: &mockAzureBlobClientFactory{client: mock},
	}

	assert.NoError(t, ldr.HealthCheck(context.Background()))
}

func TestAzureErrorPaths(t *testing.T) {
	validCfg := &config.Config{
		BaseLocation:     "https://testaccount.blob.core.windows.net/mycontainer",
		SingleMigrations: []string{"migrations/config"},
	}
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	t.Run("canceled context", func(t *testing.T) {
		ldr := &azureBlobLoader{
			baseLoader:    baseLoader{config: validCfg},
			clientFactory: &mockAzureBlobClientFactory{client: &mockAzureBlobClient{}},
		}
		_, err := ldr.GetSourceMigrations(canceledCtx)
		assert.ErrorIs(t, err, context.Canceled)
		assert.ErrorIs(t, ldr.HealthCheck(canceledCtx), context.Canceled)
	})

	t.Run("invalid baseLocation URL", func(t *testing.T) {
		for _, bad := range []string{"://bad", "https://", "https://testaccount.blob.core.windows.net/"} {
			ldr := &azureBlobLoader{
				baseLoader:    baseLoader{config: &config.Config{BaseLocation: bad}},
				clientFactory: &mockAzureBlobClientFactory{client: &mockAzureBlobClient{}},
			}
			_, err := ldr.GetSourceMigrations(context.Background())
			require.Error(t, err, bad)
			assert.Contains(t, err.Error(), "invalid Azure Blob baseLocation")
			require.Error(t, ldr.HealthCheck(context.Background()), bad)
		}
	})

	t.Run("NewClient error", func(t *testing.T) {
		want := errors.New("azure auth boom")
		ldr := &azureBlobLoader{
			baseLoader:    baseLoader{config: validCfg},
			clientFactory: &mockAzureBlobClientFactory{err: want},
		}
		_, err := ldr.GetSourceMigrations(context.Background())
		assert.ErrorIs(t, err, want)
		assert.ErrorIs(t, ldr.HealthCheck(context.Background()), want)
	})

	t.Run("list pager NextPage error", func(t *testing.T) {
		want := errors.New("list blobs failed")
		ldr := &azureBlobLoader{
			baseLoader:    baseLoader{config: validCfg},
			clientFactory: &mockAzureBlobClientFactory{client: &mockAzureBlobClient{listErr: want}},
		}
		_, err := ldr.GetSourceMigrations(context.Background())
		assert.ErrorIs(t, err, want)
		assert.Contains(t, err.Error(), "failed to list Azure blobs")
		assert.ErrorIs(t, ldr.HealthCheck(context.Background()), want)
	})

	t.Run("DownloadStream error", func(t *testing.T) {
		want := errors.New("download failed")
		ldr := &azureBlobLoader{
			baseLoader: baseLoader{config: validCfg},
			clientFactory: &mockAzureBlobClientFactory{client: &mockAzureBlobClient{
				blobsByPrefix: sampleAzureBlobs(""),
				downloadErr:   want,
			}},
		}
		_, err := ldr.GetSourceMigrations(context.Background())
		assert.ErrorIs(t, err, want)
		assert.Contains(t, err.Error(), "failed to download Azure blob")
	})

	t.Run("Body Read error", func(t *testing.T) {
		want := errors.New("read failed")
		ldr := &azureBlobLoader{
			baseLoader: baseLoader{config: validCfg},
			clientFactory: &mockAzureBlobClientFactory{client: &mockAzureBlobClient{
				blobsByPrefix: sampleAzureBlobs(""),
				downloadBody:  &failingReadCloser{err: want},
			}},
		}
		_, err := ldr.GetSourceMigrations(context.Background())
		assert.ErrorIs(t, err, want)
		assert.Contains(t, err.Error(), "failed to read Azure blob")
	})
}

type countingAzureClientFactory struct {
	mu      sync.Mutex
	calls   int
	client  AzureBlobClient
	failOne error
}

func (f *countingAzureClientFactory) NewClient(context.Context, string, string) (AzureBlobClient, error) {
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

func TestAzureBlobLoaderCachesClientAndRetriesTransientError(t *testing.T) {
	cfg := &config.Config{
		BaseLocation:     "https://acct.blob.core.windows.net/mycontainer",
		SingleMigrations: []string{"config"},
	}

	transientErr := errors.New("transient azure error")
	factory := &countingAzureClientFactory{
		client:  &mockAzureBlobClient{blobsByPrefix: sampleAzureBlobs("")},
		failOne: transientErr,
	}
	ldr := &azureBlobLoader{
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
}
