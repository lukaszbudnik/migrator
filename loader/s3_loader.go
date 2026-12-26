package loader

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/lukaszbudnik/migrator/v5/types"
)

// S3APIClient interface for S3 operations
type S3APIClient interface {
	GetObject(context.Context, *s3.GetObjectInput, ...func(*s3.Options)) (*s3.GetObjectOutput, error)
	ListObjectsV2(context.Context, *s3.ListObjectsV2Input, ...func(*s3.Options)) (*s3.ListObjectsV2Output, error)
}

// S3ListObjectsV2Paginator interface for pagination
type S3ListObjectsV2Paginator interface {
	HasMorePages() bool
	NextPage(context.Context, ...func(*s3.Options)) (*s3.ListObjectsV2Output, error)
}

// S3ClientFactory creates S3 clients
type S3ClientFactory interface {
	NewClient(ctx context.Context) (S3APIClient, error)
}

// S3PaginatorFactory creates paginators
type S3PaginatorFactory interface {
	NewListObjectsV2Paginator(client S3APIClient, input *s3.ListObjectsV2Input) S3ListObjectsV2Paginator
}

// s3Loader is struct used for implementing Loader interface for loading migrations from AWS S3
type s3Loader struct {
	baseLoader
	clientFactory    S3ClientFactory
	paginatorFactory S3PaginatorFactory
	clientMu         sync.Mutex
	cachedClient     S3APIClient
}

// defaultS3ClientFactory implements S3ClientFactory
type defaultS3ClientFactory struct{}

func (f *defaultS3ClientFactory) NewClient(ctx context.Context) (S3APIClient, error) {
	cfg, err := config.LoadDefaultConfig(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to load AWS config: %w", err)
	}
	return s3.NewFromConfig(cfg), nil
}

// defaultS3PaginatorFactory implements S3PaginatorFactory
type defaultS3PaginatorFactory struct{}

func (f *defaultS3PaginatorFactory) NewListObjectsV2Paginator(client S3APIClient, input *s3.ListObjectsV2Input) S3ListObjectsV2Paginator {
	return s3.NewListObjectsV2Paginator(client, input)
}

func (s3l *s3Loader) getPaginatorFactory() S3PaginatorFactory {
	if s3l.paginatorFactory != nil {
		return s3l.paginatorFactory
	}
	return &defaultS3PaginatorFactory{}
}

func (s3l *s3Loader) getClientFactory() S3ClientFactory {
	if s3l.clientFactory != nil {
		return s3l.clientFactory
	}
	return &defaultS3ClientFactory{}
}

func (s3l *s3Loader) getOrCreateClient(ctx context.Context) (S3APIClient, error) {
	s3l.clientMu.Lock()
	defer s3l.clientMu.Unlock()
	if s3l.cachedClient != nil {
		return s3l.cachedClient, nil
	}
	client, err := s3l.getClientFactory().NewClient(ctx)
	if err != nil {
		return nil, err
	}
	s3l.cachedClient = client
	return client, nil
}

// GetSourceMigrations returns all forward migrations and scripts from AWS S3 (excluding *.undo.* files).
func (s3l *s3Loader) GetSourceMigrations(ctx context.Context) ([]types.Migration, error) {
	ctx = normalizeCtx(ctx)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	client, err := s3l.getOrCreateClient(ctx)
	if err != nil {
		return nil, err
	}
	return s3l.doGetSourceMigrations(ctx, client, false)
}

// GetUndoMigrations returns all {name}.undo.{ext} files from singleMigrations and tenantMigrations in AWS S3.
func (s3l *s3Loader) GetUndoMigrations(ctx context.Context) ([]types.Migration, error) {
	ctx = normalizeCtx(ctx)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	client, err := s3l.getOrCreateClient(ctx)
	if err != nil {
		return nil, err
	}
	return s3l.doGetSourceMigrations(ctx, client, true)
}

func (s3l *s3Loader) HealthCheck(ctx context.Context) error {
	ctx = normalizeCtx(ctx)
	if err := ctx.Err(); err != nil {
		return err
	}
	client, err := s3l.getOrCreateClient(ctx)
	if err != nil {
		return err
	}
	return s3l.doHealthCheck(ctx, client)
}

func (s3l *s3Loader) doHealthCheck(ctx context.Context, client S3APIClient) error {
	bucketWithPrefixes := strings.Split(strings.Replace(strings.TrimRight(s3l.config.BaseLocation, "/"), "s3://", "", 1), "/")

	bucket := bucketWithPrefixes[0]
	prefix := "/"
	if len(bucketWithPrefixes) > 1 {
		prefix = strings.Join(bucketWithPrefixes[1:], "/")
	}

	input := &s3.ListObjectsV2Input{
		Bucket:  aws.String(bucket),
		Prefix:  aws.String(prefix),
		MaxKeys: aws.Int32(1),
	}

	_, err := client.ListObjectsV2(ctx, input)
	return err
}

func (s3l *s3Loader) doGetSourceMigrations(ctx context.Context, client S3APIClient, wantUndo bool) ([]types.Migration, error) {
	bucketWithPrefixes := strings.Split(strings.Replace(strings.TrimRight(s3l.config.BaseLocation, "/"), "s3://", "", 1), "/")

	bucket := bucketWithPrefixes[0]
	optionalPrefixes := ""
	if len(bucketWithPrefixes) > 1 {
		optionalPrefixes = strings.Join(bucketWithPrefixes[1:], "/")
	}

	loaderFn := func(dirs []string, migrationType types.MigrationType, target map[string][]types.Migration) error {
		objects, err := s3l.getObjectList(ctx, client, bucket, optionalPrefixes, dirs)
		if err != nil {
			return err
		}
		return s3l.getObjects(ctx, client, bucket, target, objects, migrationType, wantUndo)
	}
	if wantUndo {
		return s3l.loadUndoPhases(loaderFn)
	}
	return s3l.loadAllPhases(loaderFn)
}

func (s3l *s3Loader) getObjectList(ctx context.Context, client S3APIClient, bucket, optionalPrefixes string, prefixes []string) ([]*string, error) {
	objects := []*string{}

	for _, prefix := range prefixes {
		var fullPrefix string
		if optionalPrefixes != "" {
			fullPrefix = optionalPrefixes + "/" + prefix
		} else {
			fullPrefix = prefix
		}

		input := &s3.ListObjectsV2Input{
			Bucket:  aws.String(bucket),
			Prefix:  aws.String(fullPrefix),
			MaxKeys: aws.Int32(100),
		}

		paginator := s3l.getPaginatorFactory().NewListObjectsV2Paginator(client, input)
		for paginator.HasMorePages() {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			page, err := paginator.NextPage(ctx)
			if err != nil {
				return nil, fmt.Errorf("failed to list S3 objects for prefix %q: %w", fullPrefix, err)
			}
			for _, obj := range page.Contents {
				objects = append(objects, obj.Key)
			}
		}
	}

	return objects, nil
}

func (s3l *s3Loader) readObject(ctx context.Context, client S3APIClient, bucket, key string) ([]byte, error) {
	input := &s3.GetObjectInput{
		Bucket: aws.String(bucket),
		Key:    aws.String(key),
	}
	object, err := client.GetObject(ctx, input)
	if err != nil {
		return nil, fmt.Errorf("failed to get S3 object %q: %w", key, err)
	}
	defer object.Body.Close()

	contents, err := io.ReadAll(object.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read S3 object %q: %w", key, err)
	}
	return contents, nil
}

func (s3l *s3Loader) getObjects(ctx context.Context, client S3APIClient, bucket string, migrationsMap map[string][]types.Migration, objects []*string, migrationType types.MigrationType, wantUndo bool) error {
	for _, o := range objects {
		if o == nil {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		file := fmt.Sprintf("%s/%s", s3l.config.BaseLocation, *o)
		from := strings.LastIndex(file, "/")
		sourceDir := file[0:from]
		name := file[from+1:]
		if IsUndoFile(name) != wantUndo {
			continue
		}
		contents, err := s3l.readObject(ctx, client, bucket, *o)
		if err != nil {
			return err
		}

		m := types.Migration{
			Name:          name,
			SourceDir:     sourceDir,
			File:          file,
			MigrationType: migrationType,
			Contents:      string(contents),
			CheckSum:      checksumSHA256(contents),
		}

		migrationsMap[m.Name] = append(migrationsMap[m.Name], m)
	}
	return nil
}
