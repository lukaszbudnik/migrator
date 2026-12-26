package loader

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"

	"cloud.google.com/go/storage"
	"github.com/lukaszbudnik/migrator/v5/types"
	"google.golang.org/api/iterator"
	"google.golang.org/api/option"
)

// GCSObjectIterator iterates over object names returned by a GCS prefix query.
// Next returns iterator.Done when no more objects remain.
type GCSObjectIterator interface {
	Next() (string, error)
}

// GCSClient abstracts Google Cloud Storage operations for listing and reading migration objects.
type GCSClient interface {
	ListObjects(ctx context.Context, bucket, prefix string) GCSObjectIterator
	OpenObject(ctx context.Context, bucket, name string) (io.ReadCloser, error)
	Close() error
}

// GCSClientFactory creates GCSClient instances.
type GCSClientFactory interface {
	NewClient(ctx context.Context) (GCSClient, error)
}

// gcsLoader implements Loader backed by Google Cloud Storage (gs://).
type gcsLoader struct {
	baseLoader
	clientFactory GCSClientFactory
	clientMu      sync.Mutex
	cachedClient  GCSClient
}

type defaultGCSClientFactory struct{}

func (f *defaultGCSClientFactory) NewClient(ctx context.Context) (GCSClient, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var opts []option.ClientOption
	if emulatorHost := strings.TrimSpace(os.Getenv("STORAGE_EMULATOR_HOST")); emulatorHost != "" {
		// Firebase Storage emulator exports STORAGE_EMULATOR_HOST with an http:// scheme,
		// whereas cloud.google.com/go/storage expects host:port or an explicit endpoint.
		if !strings.HasPrefix(emulatorHost, "http://") && !strings.HasPrefix(emulatorHost, "https://") {
			emulatorHost = "http://" + emulatorHost
		}
		endpoint := strings.TrimRight(emulatorHost, "/") + "/storage/v1/"
		opts = append(opts, option.WithEndpoint(endpoint), option.WithoutAuthentication())
	}
	// Use WithoutCancel so a short deadline on the first call never poisons cached token refreshes.
	client, err := storage.NewClient(context.WithoutCancel(ctx), opts...)
	if err != nil {
		return nil, fmt.Errorf("failed to create GCS client: %w", err)
	}
	return &gcsClientWrapper{client: client}, nil
}

type gcsClientWrapper struct {
	client *storage.Client
}

func (w *gcsClientWrapper) ListObjects(ctx context.Context, bucket, prefix string) GCSObjectIterator {
	q := &storage.Query{Prefix: prefix}
	_ = q.SetAttrSelection([]string{"Name"})
	return &gcsObjectIteratorWrapper{it: w.client.Bucket(bucket).Objects(ctx, q)}
}

func (w *gcsClientWrapper) OpenObject(ctx context.Context, bucket, name string) (io.ReadCloser, error) {
	return w.client.Bucket(bucket).Object(name).NewReader(ctx)
}

func (w *gcsClientWrapper) Close() error {
	return w.client.Close()
}

type gcsObjectIteratorWrapper struct {
	it *storage.ObjectIterator
}

func (w *gcsObjectIteratorWrapper) Next() (string, error) {
	for {
		attrs, err := w.it.Next()
		if err != nil {
			return "", err
		}
		if attrs == nil {
			continue
		}
		return attrs.Name, nil
	}
}

func (gl *gcsLoader) getClientFactory() GCSClientFactory {
	if gl.clientFactory != nil {
		return gl.clientFactory
	}
	return &defaultGCSClientFactory{}
}

func (gl *gcsLoader) getOrCreateClient(ctx context.Context) (GCSClient, error) {
	gl.clientMu.Lock()
	defer gl.clientMu.Unlock()
	if gl.cachedClient != nil {
		return gl.cachedClient, nil
	}
	client, err := gl.getClientFactory().NewClient(ctx)
	if err != nil {
		return nil, err
	}
	gl.cachedClient = client
	return client, nil
}

// Close releases the cached GCS client if one was initialized.
func (gl *gcsLoader) Close() error {
	gl.clientMu.Lock()
	defer gl.clientMu.Unlock()
	if gl.cachedClient == nil {
		return nil
	}
	err := gl.cachedClient.Close()
	gl.cachedClient = nil
	return err
}

// GetSourceMigrations returns all forward migrations and scripts from GCS (excluding *.undo.* files).
func (gl *gcsLoader) GetSourceMigrations(ctx context.Context) ([]types.Migration, error) {
	return gl.getMigrations(ctx, false)
}

// GetUndoMigrations returns all {name}.undo.{ext} files from singleMigrations and tenantMigrations in GCS.
func (gl *gcsLoader) GetUndoMigrations(ctx context.Context) ([]types.Migration, error) {
	return gl.getMigrations(ctx, true)
}

func (gl *gcsLoader) getMigrations(ctx context.Context, wantUndo bool) ([]types.Migration, error) {
	ctx = normalizeCtx(ctx)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	bucket, optionalPrefixes, err := gl.parseBaseLocation()
	if err != nil {
		return nil, err
	}
	client, err := gl.getOrCreateClient(ctx)
	if err != nil {
		return nil, err
	}
	return gl.doGetMigrations(ctx, client, bucket, optionalPrefixes, wantUndo)
}

func (gl *gcsLoader) doGetMigrations(ctx context.Context, client GCSClient, bucket, optionalPrefixes string, wantUndo bool) ([]types.Migration, error) {
	return gl.loadPhases(wantUndo, func(dirs []string, migrationType types.MigrationType, target map[string][]types.Migration) error {
		objects, err := gl.getObjectList(ctx, client, bucket, optionalPrefixes, dirs)
		if err != nil {
			return err
		}
		return gl.getObjects(ctx, client, bucket, target, objects, migrationType, wantUndo)
	})
}

func (gl *gcsLoader) getObjectList(ctx context.Context, client GCSClient, bucket, optionalPrefixes string, dirs []string) ([]string, error) {
	objects := []string{}

	for _, dir := range dirs {
		trimmedDir := strings.Trim(dir, "/")
		var fullPrefix string
		switch {
		case optionalPrefixes != "" && trimmedDir != "":
			fullPrefix = optionalPrefixes + "/" + trimmedDir + "/"
		case optionalPrefixes != "":
			fullPrefix = optionalPrefixes + "/"
		case trimmedDir != "":
			fullPrefix = trimmedDir + "/"
		}

		it := client.ListObjects(ctx, bucket, fullPrefix)
		for {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			name, err := it.Next()
			if errors.Is(err, iterator.Done) {
				break
			}
			if err != nil {
				return nil, fmt.Errorf("failed to list GCS objects for prefix %q: %w", fullPrefix, err)
			}
			objects = append(objects, name)
		}
	}

	return objects, nil
}

func (gl *gcsLoader) readObject(ctx context.Context, client GCSClient, bucket, name string) ([]byte, error) {
	rc, err := client.OpenObject(ctx, bucket, name)
	if err != nil {
		return nil, fmt.Errorf("failed to open GCS object %q: %w", name, err)
	}
	defer rc.Close()

	contents, err := io.ReadAll(rc)
	if err != nil {
		return nil, fmt.Errorf("failed to read GCS object %q: %w", name, err)
	}
	return contents, nil
}

func (gl *gcsLoader) getObjects(ctx context.Context, client GCSClient, bucket string, migrationsMap map[string][]types.Migration, objects []string, migrationType types.MigrationType, wantUndo bool) error {
	for _, objName := range objects {
		if err := ctx.Err(); err != nil {
			return err
		}
		if objName == "" || strings.HasSuffix(objName, "/") {
			continue
		}
		file := fmt.Sprintf("gs://%s/%s", bucket, strings.TrimLeft(objName, "/"))
		from := strings.LastIndex(file, "/")
		sourceDir := file[:from]
		name := file[from+1:]
		if IsUndoFile(name) != wantUndo {
			continue
		}
		contents, err := gl.readObject(ctx, client, bucket, objName)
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

// HealthCheck verifies bucket/prefix read access by listing at most one object.
// Using prefix listing instead of BucketHandle.Attrs ensures compatibility with
// least-privilege roles/storage.objectViewer IAM and the Firebase Storage emulator.
func (gl *gcsLoader) HealthCheck(ctx context.Context) error {
	ctx = normalizeCtx(ctx)
	if err := ctx.Err(); err != nil {
		return err
	}
	bucket, optionalPrefixes, err := gl.parseBaseLocation()
	if err != nil {
		return err
	}
	client, err := gl.getOrCreateClient(ctx)
	if err != nil {
		return err
	}
	prefix := ""
	if optionalPrefixes != "" {
		prefix = optionalPrefixes + "/"
	}
	it := client.ListObjects(ctx, bucket, prefix)
	_, err = it.Next()
	if errors.Is(err, iterator.Done) {
		return nil
	}
	return err
}

func (gl *gcsLoader) parseBaseLocation() (string, string, error) {
	baseLocation := strings.TrimSpace(gl.config.BaseLocation)
	if !strings.HasPrefix(baseLocation, "gs://") {
		return "", "", fmt.Errorf("invalid GCS baseLocation %q: must start with gs://", baseLocation)
	}
	if strings.ContainsAny(baseLocation, "?#") {
		return "", "", fmt.Errorf("invalid GCS baseLocation %q: query strings and fragments are not supported", baseLocation)
	}
	withoutScheme := strings.TrimPrefix(baseLocation, "gs://")
	if withoutScheme == "" || strings.HasPrefix(withoutScheme, "/") {
		return "", "", fmt.Errorf("invalid GCS baseLocation %q: bucket name is required", baseLocation)
	}
	rest := strings.Trim(withoutScheme, "/")
	if rest == "" {
		return "", "", fmt.Errorf("invalid GCS baseLocation %q: bucket name is required", baseLocation)
	}
	parts := strings.Split(rest, "/")
	bucket := parts[0]
	if bucket == "" {
		return "", "", fmt.Errorf("invalid GCS baseLocation %q: bucket name is required", baseLocation)
	}
	var prefixParts []string
	for _, p := range parts[1:] {
		if p != "" {
			prefixParts = append(prefixParts, p)
		}
	}
	return bucket, strings.Join(prefixParts, "/"), nil
}
