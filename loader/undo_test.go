package loader

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore/runtime"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/blob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/container"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/lukaszbudnik/migrator/v5/config"
	"github.com/lukaszbudnik/migrator/v5/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/api/iterator"
)

func TestUndoFilenameHelpers(t *testing.T) {
	cases := []struct {
		name string
		fwd  string
		ok   bool
	}{
		{"001.undo.sql", "001.sql", true},
		{"001.UNDO.SQL", "001.SQL", true},
		{"001.undo.js", "001.js", true},
		{"2026.01.my_change.undo.sql", "2026.01.my_change.sql", true},
		{"001.sql", "", false},
		{".undo.sql", "", false},
		{"001.undo", "", false},
		{"README.md", "", false},
	}
	for _, tc := range cases {
		fwd, ok := ForwardNameForUndo(tc.name)
		assert.Equal(t, tc.ok, ok, "name=%s", tc.name)
		assert.Equal(t, tc.fwd, fwd, "name=%s", tc.name)
		assert.Equal(t, tc.ok, IsUndoFile(tc.name), "name=%s", tc.name)
	}

	fwdFile, ok := ForwardFileForUndo("/data/ref/001.undo.sql")
	assert.True(t, ok)
	assert.Equal(t, "/data/ref/001.sql", fwdFile)

	assert.Equal(t, "/data/ref/001.undo.sql", UndoFileFor("/data/ref/001.sql"))
	assert.Equal(t, "tenants/002.undo.js", UndoFileFor("tenants/002.js"))
	assert.Equal(t, "ref/noext.undo", UndoFileFor("ref/noext"))
}

func TestDiskAndFSLoadersSeparateForwardAndUndo(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "ref"), 0755))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "tenants"), 0755))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "scripts"), 0755))

	require.NoError(t, os.WriteFile(filepath.Join(dir, "ref", "001.sql"), []byte("CREATE TABLE t(id int)"), 0644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "ref", "001.undo.sql"), []byte("DROP TABLE t"), 0644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "tenants", "002.sql"), []byte("CREATE TABLE {schema}.u(id int)"), 0644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "tenants", "002.undo.sql"), []byte("DROP TABLE {schema}.u"), 0644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "scripts", "s1.sql"), []byte("SELECT 1"), 0644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "scripts", "s1.undo.sql"), []byte("SELECT 2"), 0644))

	cfg := &config.Config{
		BaseLocation:     dir,
		SingleMigrations: []string{"ref"},
		TenantMigrations: []string{"tenants"},
		SingleScripts:    []string{"scripts"},
	}

	disk := New(context.Background(), cfg)
	fwd, err := disk.GetSourceMigrations(context.Background())
	require.NoError(t, err)
	assert.Len(t, fwd, 3)
	for _, m := range fwd {
		assert.False(t, IsUndoFile(m.Name), "forward load must exclude undo file %s", m.Name)
	}

	undos, err := disk.GetUndoMigrations(context.Background())
	require.NoError(t, err)
	assert.Len(t, undos, 2)
	assert.Equal(t, "001.undo.sql", undos[0].Name)
	assert.Equal(t, types.MigrationTypeSingleMigration, undos[0].MigrationType)
	assert.Equal(t, "002.undo.sql", undos[1].Name)
	assert.Equal(t, types.MigrationTypeTenantMigration, undos[1].MigrationType)

	// Same check on fsLoader
	memFS := fstest.MapFS{
		"m/ref/001.sql":          {Data: []byte("CREATE TABLE t(id int)")},
		"m/ref/001.undo.sql":     {Data: []byte("DROP TABLE t")},
		"m/tenants/002.sql":      {Data: []byte("CREATE TABLE {schema}.u(id int)")},
		"m/tenants/002.undo.sql": {Data: []byte("DROP TABLE {schema}.u")},
		"m/scripts/s1.sql":       {Data: []byte("SELECT 1")},
		"m/scripts/s1.undo.sql":  {Data: []byte("SELECT 2")},
	}
	fsCfg := &config.Config{
		BaseLocation:     "m",
		SingleMigrations: []string{"ref"},
		TenantMigrations: []string{"tenants"},
		SingleScripts:    []string{"scripts"},
	}
	fsLdr := NewFromFS(context.Background(), fsCfg, memFS)
	fwdFS, err := fsLdr.GetSourceMigrations(context.Background())
	require.NoError(t, err)
	assert.Len(t, fwdFS, 3)
	undoFS, err := fsLdr.GetUndoMigrations(context.Background())
	require.NoError(t, err)
	assert.Len(t, undoFS, 2)
	assert.Equal(t, "m/ref/001.undo.sql", undoFS[0].File)
	assert.Equal(t, "m/tenants/002.undo.sql", undoFS[1].File)
}

type undoS3Client struct {
	objects     map[string][]byte
	listObjects []s3types.Object
	fetchedKeys []string
}

func (c *undoS3Client) ListObjectsV2(context.Context, *s3.ListObjectsV2Input, ...func(*s3.Options)) (*s3.ListObjectsV2Output, error) {
	return &s3.ListObjectsV2Output{Contents: c.listObjects}, nil
}

func (c *undoS3Client) GetObject(_ context.Context, input *s3.GetObjectInput, _ ...func(*s3.Options)) (*s3.GetObjectOutput, error) {
	key := aws.ToString(input.Key)
	c.fetchedKeys = append(c.fetchedKeys, key)
	return &s3.GetObjectOutput{Body: io.NopCloser(bytes.NewReader(c.objects[key]))}, nil
}

type undoS3ClientFactory struct{ client S3APIClient }

func (f *undoS3ClientFactory) NewClient(context.Context) (S3APIClient, error) {
	return f.client, nil
}

type undoS3Paginator struct {
	client S3APIClient
	done   bool
}

func (p *undoS3Paginator) HasMorePages() bool { return !p.done }
func (p *undoS3Paginator) NextPage(ctx context.Context, _ ...func(*s3.Options)) (*s3.ListObjectsV2Output, error) {
	p.done = true
	return p.client.ListObjectsV2(ctx, nil)
}

type undoS3PaginatorFactory struct{}

func (f *undoS3PaginatorFactory) NewListObjectsV2Paginator(client S3APIClient, _ *s3.ListObjectsV2Input) S3ListObjectsV2Paginator {
	return &undoS3Paginator{client: client}
}

func TestS3LoaderExcludesUndoFromForwardAndLoadsUndo(t *testing.T) {
	client := &undoS3Client{
		objects: map[string][]byte{
			"ref/001.sql":      []byte("CREATE TABLE t(id int)"),
			"ref/001.undo.sql": []byte("DROP TABLE t"),
		},
		listObjects: []s3types.Object{
			{Key: aws.String("ref/001.sql")},
			{Key: aws.String("ref/001.undo.sql")},
		},
	}

	ldr := &s3Loader{
		baseLoader: baseLoader{config: &config.Config{
			BaseLocation:     "s3://test-bucket",
			SingleMigrations: []string{"ref"},
		}},
		clientFactory:    &undoS3ClientFactory{client: client},
		paginatorFactory: &undoS3PaginatorFactory{},
	}

	fwd, err := ldr.GetSourceMigrations(context.Background())
	require.NoError(t, err)
	assert.Len(t, fwd, 1)
	assert.Equal(t, "001.sql", fwd[0].Name)
	assert.Equal(t, []string{"ref/001.sql"}, client.fetchedKeys, "S3 forward load must skip fetching undo objects")

	client.fetchedKeys = nil
	undos, err := ldr.GetUndoMigrations(context.Background())
	require.NoError(t, err)
	assert.Len(t, undos, 1)
	assert.Equal(t, "001.undo.sql", undos[0].Name)
	assert.Equal(t, []string{"ref/001.undo.sql"}, client.fetchedKeys, "S3 undo load must fetch only undo objects")
}

type undoAzureBlobClient struct {
	blobsByPrefix   map[string][]string
	contents        map[string]string
	downloadedBlobs []string
}

func (c *undoAzureBlobClient) NewListBlobsFlatPager(_ string, opts *azblob.ListBlobsFlatOptions) *runtime.Pager[azblob.ListBlobsFlatResponse] {
	prefix := ""
	if opts != nil && opts.Prefix != nil {
		prefix = *opts.Prefix
	}
	return runtime.NewPager(runtime.PagingHandler[azblob.ListBlobsFlatResponse]{
		More: func(azblob.ListBlobsFlatResponse) bool { return false },
		Fetcher: func(context.Context, *azblob.ListBlobsFlatResponse) (azblob.ListBlobsFlatResponse, error) {
			names := c.blobsByPrefix[prefix]
			items := make([]*container.BlobItem, 0, len(names))
			for _, name := range names {
				n := name
				items = append(items, &container.BlobItem{Name: &n})
			}
			return azblob.ListBlobsFlatResponse{
				ListBlobsFlatSegmentResponse: container.ListBlobsFlatSegmentResponse{
					Segment: &container.BlobFlatListSegment{BlobItems: items},
				},
			}, nil
		},
	})
}

func (c *undoAzureBlobClient) DownloadStream(_ context.Context, _, blobName string, _ *azblob.DownloadStreamOptions) (azblob.DownloadStreamResponse, error) {
	c.downloadedBlobs = append(c.downloadedBlobs, blobName)
	return azblob.DownloadStreamResponse{
		DownloadResponse: blob.DownloadResponse{
			Body: io.NopCloser(strings.NewReader(c.contents[blobName])),
		},
	}, nil
}

func TestAzureBlobLoaderExcludesUndoFromForwardAndLoadsUndo(t *testing.T) {
	client := &undoAzureBlobClient{
		blobsByPrefix: map[string][]string{
			"ref/": {"ref/001.sql", "ref/001.undo.sql"},
		},
		contents: map[string]string{
			"ref/001.sql":      "CREATE TABLE t(id int)",
			"ref/001.undo.sql": "DROP TABLE t",
		},
	}

	ldr := &azureBlobLoader{
		baseLoader: baseLoader{config: &config.Config{
			BaseLocation:     "https://testaccount.blob.core.windows.net/mycontainer",
			SingleMigrations: []string{"ref"},
		}},
		clientFactory: &mockAzureBlobClientFactory{client: client},
	}

	fwd, err := ldr.GetSourceMigrations(context.Background())
	require.NoError(t, err)
	assert.Len(t, fwd, 1)
	assert.Equal(t, "001.sql", fwd[0].Name)
	assert.Equal(t, []string{"ref/001.sql"}, client.downloadedBlobs, "Azure forward load must skip downloading undo blobs")

	client.downloadedBlobs = nil
	undos, err := ldr.GetUndoMigrations(context.Background())
	require.NoError(t, err)
	assert.Len(t, undos, 1)
	assert.Equal(t, "001.undo.sql", undos[0].Name)
	assert.Equal(t, []string{"ref/001.undo.sql"}, client.downloadedBlobs, "Azure undo load must download only undo blobs")
}

type undoGCSIterator struct {
	names []string
	idx   int
}

func (it *undoGCSIterator) Next() (string, error) {
	if it.idx >= len(it.names) {
		return "", iterator.Done
	}
	name := it.names[it.idx]
	it.idx++
	return name, nil
}

type undoGCSClient struct {
	objectsByPrefix map[string][]string
	contents        map[string]string
	openedObjects   []string
}

func (c *undoGCSClient) ListObjects(_ context.Context, _, prefix string) GCSObjectIterator {
	return &undoGCSIterator{names: c.objectsByPrefix[prefix]}
}

func (c *undoGCSClient) OpenObject(_ context.Context, _, name string) (io.ReadCloser, error) {
	c.openedObjects = append(c.openedObjects, name)
	return io.NopCloser(strings.NewReader(c.contents[name])), nil
}

func (c *undoGCSClient) Close() error { return nil }

type undoGCSClientFactory struct{ client GCSClient }

func (f *undoGCSClientFactory) NewClient(context.Context) (GCSClient, error) {
	return f.client, nil
}

func TestGCSLoaderExcludesUndoFromForwardAndLoadsUndo(t *testing.T) {
	client := &undoGCSClient{
		objectsByPrefix: map[string][]string{
			"ref/": {"ref/001.sql", "ref/001.undo.sql"},
		},
		contents: map[string]string{
			"ref/001.sql":      "CREATE TABLE t(id int)",
			"ref/001.undo.sql": "DROP TABLE t",
		},
	}

	ldr := &gcsLoader{
		baseLoader: baseLoader{config: &config.Config{
			BaseLocation:     "gs://test-bucket",
			SingleMigrations: []string{"ref"},
		}},
		clientFactory: &undoGCSClientFactory{client: client},
	}

	fwd, err := ldr.GetSourceMigrations(context.Background())
	require.NoError(t, err)
	assert.Len(t, fwd, 1)
	assert.Equal(t, "001.sql", fwd[0].Name)
	assert.Equal(t, []string{"ref/001.sql"}, client.openedObjects, "GCS forward load must skip opening undo objects")

	client.openedObjects = nil
	undos, err := ldr.GetUndoMigrations(context.Background())
	require.NoError(t, err)
	assert.Len(t, undos, 1)
	assert.Equal(t, "001.undo.sql", undos[0].Name)
	assert.Equal(t, []string{"ref/001.undo.sql"}, client.openedObjects, "GCS undo load must open only undo objects")
}
