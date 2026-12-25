package loader

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/lukaszbudnik/migrator/v5/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type failingReadCloser struct {
	err error
}

func (f *failingReadCloser) Read([]byte) (int, error) { return 0, f.err }
func (f *failingReadCloser) Close() error             { return nil }

type mockS3Client struct {
	S3APIClient
	listErr    error
	getObjErr  error
	getObjBody io.ReadCloser
}

func (m *mockS3Client) ListObjectsV2(context.Context, *s3.ListObjectsV2Input, ...func(*s3.Options)) (*s3.ListObjectsV2Output, error) {
	if m.listErr != nil {
		return nil, m.listErr
	}
	return &s3.ListObjectsV2Output{}, nil
}

func (m *mockS3Client) GetObject(ctx context.Context, input *s3.GetObjectInput, optFns ...func(*s3.Options)) (*s3.GetObjectOutput, error) {
	if m.getObjErr != nil {
		return nil, m.getObjErr
	}
	if m.getObjBody != nil {
		return &s3.GetObjectOutput{Body: m.getObjBody}, nil
	}
	return &s3.GetObjectOutput{Body: io.NopCloser(bytes.NewReader([]byte(*input.Key)))}, nil
}

type mockS3ClientFactory struct {
	client S3APIClient
	err    error
}

func (f *mockS3ClientFactory) NewClient(ctx context.Context) (S3APIClient, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.client, nil
}

type mockS3PaginatorFactory struct {
	pageErr error
}

func (f *mockS3PaginatorFactory) NewListObjectsV2Paginator(client S3APIClient, input *s3.ListObjectsV2Input) S3ListObjectsV2Paginator {
	return &mockS3Paginator{prefix: *input.Prefix, called: false, err: f.pageErr}
}

type mockS3Paginator struct {
	prefix string
	called bool
	err    error
}

func (m *mockS3Paginator) HasMorePages() bool {
	return !m.called
}

func (m *mockS3Paginator) NextPage(ctx context.Context, optFns ...func(*s3.Options)) (*s3.ListObjectsV2Output, error) {
	m.called = true
	if m.err != nil {
		return nil, m.err
	}

	var contents []types.Object
	switch m.prefix {
	case "migrations/config":
		contents = []types.Object{
			{Key: aws.String("migrations/config/201602160001.sql")},
			{Key: aws.String("migrations/config/201602160002.sql")},
		}
	case "migrations/ref":
		contents = []types.Object{
			{Key: aws.String("migrations/ref/202001100003.sql")},
			{Key: aws.String("migrations/ref/202001100005.sql")},
		}
	case "migrations/tenants":
		contents = []types.Object{
			{Key: aws.String("migrations/tenants/201602160002.sql")},
			{Key: aws.String("migrations/tenants/202001100004.sql")},
			{Key: aws.String("migrations/tenants/202001100007.sql")},
		}
	case "migrations/config-scripts":
		contents = []types.Object{
			{Key: aws.String("migrations/config-scripts/recreate-triggers.sql")},
			{Key: aws.String("migrations/config-scripts/cleanup.sql")},
		}
	case "migrations/tenants-scripts":
		contents = []types.Object{
			{Key: aws.String("migrations/tenants-scripts/recreate-triggers.sql")},
			{Key: aws.String("migrations/tenants-scripts/cleanup.sql")},
			{Key: aws.String("migrations/tenants-scripts/run-reports.sql")},
		}
	case "application-x/prod/migrations/config":
		contents = []types.Object{
			{Key: aws.String("application-x/prod/migrations/config/201602160001.sql")},
			{Key: aws.String("application-x/prod/migrations/config/201602160002.sql")},
		}
	case "application-x/prod/migrations/ref":
		contents = []types.Object{
			{Key: aws.String("application-x/prod/migrations/ref/202001100003.sql")},
			{Key: aws.String("application-x/prod/migrations/ref/202001100005.sql")},
		}
	case "application-x/prod/migrations/tenants":
		contents = []types.Object{
			{Key: aws.String("application-x/prod/migrations/tenants/201602160002.sql")},
			{Key: aws.String("application-x/prod/migrations/tenants/202001100004.sql")},
			{Key: aws.String("application-x/prod/migrations/tenants/202001100007.sql")},
		}
	case "application-x/prod/migrations/config-scripts":
		contents = []types.Object{
			{Key: aws.String("application-x/prod/migrations/config-scripts/recreate-triggers.sql")},
			{Key: aws.String("application-x/prod/migrations/config-scripts/cleanup.sql")},
		}
	case "application-x/prod/migrations/tenants-scripts":
		contents = []types.Object{
			{Key: aws.String("application-x/prod/migrations/tenants-scripts/recreate-triggers.sql")},
			{Key: aws.String("application-x/prod/migrations/tenants-scripts/cleanup.sql")},
			{Key: aws.String("application-x/prod/migrations/tenants-scripts/run-reports.sql")},
		}
	}

	return &s3.ListObjectsV2Output{Contents: contents}, nil
}

func TestS3GetSourceMigrations(t *testing.T) {
	mock := &mockS3Client{}

	cfg := &config.Config{
		BaseLocation:     "s3://your-bucket-migrator",
		SingleMigrations: []string{"migrations/config", "migrations/ref"},
		TenantMigrations: []string{"migrations/tenants"},
		SingleScripts:    []string{"migrations/config-scripts"},
		TenantScripts:    []string{"migrations/tenants-scripts"},
	}

	ldr := &s3Loader{
		baseLoader:       baseLoader{config: cfg},
		clientFactory:    &mockS3ClientFactory{client: mock},
		paginatorFactory: &mockS3PaginatorFactory{},
	}

	migrations, err := ldr.GetSourceMigrations(context.Background())
	require.NoError(t, err)
	require.Len(t, migrations, 12)

	assert.Contains(t, migrations[0].File, "migrations/config/201602160001.sql")
	assert.Contains(t, migrations[1].File, "migrations/config/201602160002.sql")
	assert.Contains(t, migrations[2].File, "migrations/tenants/201602160002.sql")
	assert.Contains(t, migrations[3].File, "migrations/ref/202001100003.sql")
	assert.Contains(t, migrations[4].File, "migrations/tenants/202001100004.sql")
	assert.Contains(t, migrations[5].File, "migrations/ref/202001100005.sql")
	assert.Contains(t, migrations[6].File, "migrations/tenants/202001100007.sql")
	assert.Contains(t, migrations[7].File, "migrations/config-scripts/cleanup.sql")
	assert.Contains(t, migrations[8].File, "migrations/config-scripts/recreate-triggers.sql")
	assert.Contains(t, migrations[9].File, "migrations/tenants-scripts/cleanup.sql")
	assert.Contains(t, migrations[10].File, "migrations/tenants-scripts/recreate-triggers.sql")
	assert.Contains(t, migrations[11].File, "migrations/tenants-scripts/run-reports.sql")
}

func TestS3GetSourceMigrationsBucketWithPrefix(t *testing.T) {
	mock := &mockS3Client{}

	cfg := &config.Config{
		BaseLocation:     "s3://your-bucket-migrator/application-x/prod/",
		SingleMigrations: []string{"migrations/config", "migrations/ref"},
		TenantMigrations: []string{"migrations/tenants"},
		SingleScripts:    []string{"migrations/config-scripts"},
		TenantScripts:    []string{"migrations/tenants-scripts"},
	}

	ldr := &s3Loader{
		baseLoader:       baseLoader{config: cfg},
		clientFactory:    &mockS3ClientFactory{client: mock},
		paginatorFactory: &mockS3PaginatorFactory{},
	}
	migrations, err := ldr.GetSourceMigrations(context.Background())
	require.NoError(t, err)
	require.Len(t, migrations, 12)

	assert.Contains(t, migrations[0].File, "application-x/prod/migrations/config/201602160001.sql")
	assert.Contains(t, migrations[1].File, "application-x/prod/migrations/config/201602160002.sql")
	assert.Contains(t, migrations[2].File, "application-x/prod/migrations/tenants/201602160002.sql")
	assert.Contains(t, migrations[3].File, "application-x/prod/migrations/ref/202001100003.sql")
	assert.Contains(t, migrations[4].File, "application-x/prod/migrations/tenants/202001100004.sql")
	assert.Contains(t, migrations[5].File, "application-x/prod/migrations/ref/202001100005.sql")
	assert.Contains(t, migrations[6].File, "application-x/prod/migrations/tenants/202001100007.sql")
	assert.Contains(t, migrations[7].File, "application-x/prod/migrations/config-scripts/cleanup.sql")
	assert.Contains(t, migrations[8].File, "application-x/prod/migrations/config-scripts/recreate-triggers.sql")
	assert.Contains(t, migrations[9].File, "application-x/prod/migrations/tenants-scripts/cleanup.sql")
	assert.Contains(t, migrations[10].File, "application-x/prod/migrations/tenants-scripts/recreate-triggers.sql")
	assert.Contains(t, migrations[11].File, "application-x/prod/migrations/tenants-scripts/run-reports.sql")
}

func TestS3HealthCheck(t *testing.T) {
	mock := &mockS3Client{}

	cfg := &config.Config{
		BaseLocation:     "s3://your-bucket-migrator",
		SingleMigrations: []string{"migrations/config", "migrations/ref"},
		TenantMigrations: []string{"migrations/tenants"},
		SingleScripts:    []string{"migrations/config-scripts"},
		TenantScripts:    []string{"migrations/tenants-scripts"},
	}

	ldr := &s3Loader{
		baseLoader:       baseLoader{config: cfg},
		clientFactory:    &mockS3ClientFactory{client: mock},
		paginatorFactory: &mockS3PaginatorFactory{},
	}
	assert.NoError(t, ldr.HealthCheck(context.Background()))
}

func TestS3ErrorPaths(t *testing.T) {
	cfg := &config.Config{
		BaseLocation:     "s3://your-bucket-migrator",
		SingleMigrations: []string{"migrations/config"},
	}
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	t.Run("canceled context", func(t *testing.T) {
		ldr := &s3Loader{
			baseLoader:       baseLoader{config: cfg},
			clientFactory:    &mockS3ClientFactory{client: &mockS3Client{}},
			paginatorFactory: &mockS3PaginatorFactory{},
		}
		_, err := ldr.GetSourceMigrations(canceledCtx)
		assert.ErrorIs(t, err, context.Canceled)
		assert.ErrorIs(t, ldr.HealthCheck(canceledCtx), context.Canceled)
	})

	t.Run("NewClient error", func(t *testing.T) {
		want := errors.New("aws config boom")
		ldr := &s3Loader{
			baseLoader:       baseLoader{config: cfg},
			clientFactory:    &mockS3ClientFactory{err: want},
			paginatorFactory: &mockS3PaginatorFactory{},
		}
		_, err := ldr.GetSourceMigrations(context.Background())
		assert.ErrorIs(t, err, want)
		assert.ErrorIs(t, ldr.HealthCheck(context.Background()), want)
	})

	t.Run("paginator NextPage error", func(t *testing.T) {
		want := errors.New("list failed")
		ldr := &s3Loader{
			baseLoader:       baseLoader{config: cfg},
			clientFactory:    &mockS3ClientFactory{client: &mockS3Client{}},
			paginatorFactory: &mockS3PaginatorFactory{pageErr: want},
		}
		_, err := ldr.GetSourceMigrations(context.Background())
		assert.ErrorIs(t, err, want)
		assert.Contains(t, err.Error(), "failed to list S3 objects")
	})

	t.Run("GetObject error", func(t *testing.T) {
		want := errors.New("get object failed")
		ldr := &s3Loader{
			baseLoader:       baseLoader{config: cfg},
			clientFactory:    &mockS3ClientFactory{client: &mockS3Client{getObjErr: want}},
			paginatorFactory: &mockS3PaginatorFactory{},
		}
		_, err := ldr.GetSourceMigrations(context.Background())
		assert.ErrorIs(t, err, want)
		assert.Contains(t, err.Error(), "failed to get S3 object")
	})

	t.Run("Body Read error", func(t *testing.T) {
		want := errors.New("stream read failed")
		ldr := &s3Loader{
			baseLoader:       baseLoader{config: cfg},
			clientFactory:    &mockS3ClientFactory{client: &mockS3Client{getObjBody: &failingReadCloser{err: want}}},
			paginatorFactory: &mockS3PaginatorFactory{},
		}
		_, err := ldr.GetSourceMigrations(context.Background())
		assert.ErrorIs(t, err, want)
		assert.Contains(t, err.Error(), "failed to read S3 object")
	})

	t.Run("HealthCheck ListObjectsV2 error", func(t *testing.T) {
		want := errors.New("access denied")
		ldr := &s3Loader{
			baseLoader:       baseLoader{config: cfg},
			clientFactory:    &mockS3ClientFactory{client: &mockS3Client{listErr: want}},
			paginatorFactory: &mockS3PaginatorFactory{},
		}
		assert.ErrorIs(t, ldr.HealthCheck(context.Background()), want)
	})
}

type countingS3ClientFactory struct {
	mu      sync.Mutex
	calls   int
	client  S3APIClient
	failOne error
}

func (f *countingS3ClientFactory) NewClient(context.Context) (S3APIClient, error) {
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

func TestS3LoaderCachesClientAndRetriesTransientError(t *testing.T) {
	cfg := &config.Config{
		BaseLocation:     "s3://mybucket/migrations",
		SingleMigrations: []string{"config"},
	}

	transientErr := errors.New("transient aws error")
	factory := &countingS3ClientFactory{
		client:  &mockS3Client{},
		failOne: transientErr,
	}
	ldr := &s3Loader{
		baseLoader:       baseLoader{config: cfg},
		clientFactory:    factory,
		paginatorFactory: &mockS3PaginatorFactory{},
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
