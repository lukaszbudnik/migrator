package loader

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"strings"
	"sync"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore/runtime"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob"

	"github.com/lukaszbudnik/migrator/v5/types"
)

// AzureBlobClient interface for Azure Blob operations
type AzureBlobClient interface {
	NewListBlobsFlatPager(containerName string, options *azblob.ListBlobsFlatOptions) *runtime.Pager[azblob.ListBlobsFlatResponse]
	DownloadStream(ctx context.Context, containerName, blobName string, options *azblob.DownloadStreamOptions) (azblob.DownloadStreamResponse, error)
}

// AzureBlobClientFactory creates Azure Blob clients
type AzureBlobClientFactory interface {
	NewClient(ctx context.Context, serviceURL, containerName string) (AzureBlobClient, error)
}

// azureBlobLoader is struct used for implementing Loader interface for loading migrations from Azure Blob
type azureBlobLoader struct {
	baseLoader
	clientFactory   AzureBlobClientFactory
	clientMu        sync.Mutex
	cachedClient    AzureBlobClient
	cachedClientKey string
}

// defaultAzureBlobClientFactory implements AzureBlobClientFactory
type defaultAzureBlobClientFactory struct{}

func (f *defaultAzureBlobClientFactory) NewClient(ctx context.Context, serviceURL, containerName string) (AzureBlobClient, error) {
	// use the recommended Microsoft Entra ID
	credential, err := azidentity.NewDefaultAzureCredential(nil)
	if err != nil {
		return nil, err
	}
	client, err := azblob.NewClient(serviceURL, credential, nil)
	if err != nil {
		return nil, err
	}

	return &azureBlobClientWrapper{client: client, containerName: containerName}, nil
}

// azureBlobClientWrapper wraps the Azure Blob client to implement our interface
type azureBlobClientWrapper struct {
	client        *azblob.Client
	containerName string
}

func (w *azureBlobClientWrapper) NewListBlobsFlatPager(containerName string, options *azblob.ListBlobsFlatOptions) *runtime.Pager[azblob.ListBlobsFlatResponse] {
	return w.client.NewListBlobsFlatPager(containerName, options)
}

func (w *azureBlobClientWrapper) DownloadStream(ctx context.Context, containerName, blobName string, options *azblob.DownloadStreamOptions) (azblob.DownloadStreamResponse, error) {
	return w.client.DownloadStream(ctx, containerName, blobName, options)
}

func (abl *azureBlobLoader) getClientFactory() AzureBlobClientFactory {
	if abl.clientFactory != nil {
		return abl.clientFactory
	}
	return &defaultAzureBlobClientFactory{}
}

func (abl *azureBlobLoader) getOrCreateClient(ctx context.Context, serviceURL, containerName string) (AzureBlobClient, error) {
	key := serviceURL + "|" + containerName
	abl.clientMu.Lock()
	defer abl.clientMu.Unlock()
	if abl.cachedClient != nil && abl.cachedClientKey == key {
		return abl.cachedClient, nil
	}
	client, err := abl.getClientFactory().NewClient(ctx, serviceURL, containerName)
	if err != nil {
		return nil, err
	}
	abl.cachedClient = client
	abl.cachedClientKey = key
	return client, nil
}

// GetSourceMigrations returns all forward migrations and scripts from Azure Blob (excluding *.undo.* files).
func (abl *azureBlobLoader) GetSourceMigrations(ctx context.Context) ([]types.Migration, error) {
	ctx = normalizeCtx(ctx)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// migrator expects that container as a part of the service url
	// the URL can contain optional prefixes like prod/artefacts
	// for example:
	// https://lukaszbudniktest.blob.core.windows.net/mycontainer/
	// https://lukaszbudniktest.blob.core.windows.net/mycontainer/prod/artefacts/

	serviceURL, containerName, optionalPrefixes, err := abl.parseBaseLocation()
	if err != nil {
		return nil, err
	}

	client, err := abl.getOrCreateClient(ctx, serviceURL, containerName)
	if err != nil {
		return nil, err
	}

	return abl.doGetSourceMigrations(ctx, client, containerName, optionalPrefixes, false)
}

// GetUndoMigrations returns all {name}.undo.{ext} files from singleMigrations and tenantMigrations in Azure Blob.
func (abl *azureBlobLoader) GetUndoMigrations(ctx context.Context) ([]types.Migration, error) {
	ctx = normalizeCtx(ctx)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	serviceURL, containerName, optionalPrefixes, err := abl.parseBaseLocation()
	if err != nil {
		return nil, err
	}

	client, err := abl.getOrCreateClient(ctx, serviceURL, containerName)
	if err != nil {
		return nil, err
	}

	return abl.doGetSourceMigrations(ctx, client, containerName, optionalPrefixes, true)
}

func (abl *azureBlobLoader) doGetSourceMigrations(ctx context.Context, client AzureBlobClient, containerName, optionalPrefixes string, wantUndo bool) ([]types.Migration, error) {
	loaderFn := func(dirs []string, migrationType types.MigrationType, target map[string][]types.Migration) error {
		objects, err := abl.getObjectList(ctx, client, containerName, optionalPrefixes, dirs)
		if err != nil {
			return err
		}
		return abl.getObjects(ctx, client, containerName, target, objects, migrationType, wantUndo)
	}
	if wantUndo {
		return abl.loadUndoPhases(loaderFn)
	}
	return abl.loadAllPhases(loaderFn)
}

func (abl *azureBlobLoader) getObjectList(ctx context.Context, client AzureBlobClient, containerName, optionalPrefixes string, prefixes []string) ([]string, error) {
	objects := []string{}

	for _, prefix := range prefixes {
		var fullPrefix string
		if optionalPrefixes != "" {
			fullPrefix = optionalPrefixes + "/" + prefix + "/"
		} else {
			fullPrefix = prefix + "/"
		}

		pager := client.NewListBlobsFlatPager(containerName, &azblob.ListBlobsFlatOptions{
			Prefix: &fullPrefix,
		})

		for pager.More() {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			page, err := pager.NextPage(ctx)
			if err != nil {
				return nil, fmt.Errorf("failed to list Azure blobs for prefix %q: %w", fullPrefix, err)
			}

			for _, blob := range page.Segment.BlobItems {
				if blob.Name != nil {
					objects = append(objects, *blob.Name)
				}
			}
		}
	}

	return objects, nil
}

func (abl *azureBlobLoader) readBlob(ctx context.Context, client AzureBlobClient, containerName, blobName string) ([]byte, error) {
	response, err := client.DownloadStream(ctx, containerName, blobName, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to download Azure blob %q: %w", blobName, err)
	}
	defer response.Body.Close()

	contents, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read Azure blob %q: %w", blobName, err)
	}
	return contents, nil
}

func (abl *azureBlobLoader) getObjects(ctx context.Context, client AzureBlobClient, containerName string, migrationsMap map[string][]types.Migration, objects []string, migrationType types.MigrationType, wantUndo bool) error {
	for _, o := range objects {
		if err := ctx.Err(); err != nil {
			return err
		}
		file := fmt.Sprintf("%s/%s", abl.config.BaseLocation, o)
		from := strings.LastIndex(file, "/")
		sourceDir := file[0:from]
		name := file[from+1:]
		if IsUndoFile(name) != wantUndo {
			continue
		}
		contents, err := abl.readBlob(ctx, client, containerName, o)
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

func (abl *azureBlobLoader) HealthCheck(ctx context.Context) error {
	ctx = normalizeCtx(ctx)
	if err := ctx.Err(); err != nil {
		return err
	}
	serviceURL, containerName, prefix, err := abl.parseBaseLocation()
	if err != nil {
		return err
	}

	client, err := abl.getOrCreateClient(ctx, serviceURL, containerName)
	if err != nil {
		return err
	}

	pager := client.NewListBlobsFlatPager(containerName, &azblob.ListBlobsFlatOptions{
		Prefix: &prefix,
	})

	if pager.More() {
		_, err = pager.NextPage(ctx)
		return err
	}

	return nil
}

func (abl *azureBlobLoader) parseBaseLocation() (string, string, string, error) {
	baseLocation := strings.TrimSpace(abl.config.BaseLocation)
	u, err := url.Parse(baseLocation)
	if err != nil {
		return "", "", "", fmt.Errorf("invalid Azure Blob baseLocation %q: %w", baseLocation, err)
	}
	if u.Scheme == "" || u.Host == "" {
		return "", "", "", fmt.Errorf("invalid Azure Blob baseLocation %q: scheme and host are required", baseLocation)
	}

	serviceURL := fmt.Sprintf("%s://%s", u.Scheme, u.Host)

	var containerName string
	var optionalPrefixes string

	trimmedPath := strings.Trim(u.Path, "/")
	if trimmedPath == "" {
		return "", "", "", fmt.Errorf("invalid Azure Blob baseLocation %q: container name is required", baseLocation)
	}
	pathComponents := strings.Split(trimmedPath, "/")
	containerName = pathComponents[0]
	if containerName == "" {
		return "", "", "", fmt.Errorf("invalid Azure Blob baseLocation %q: container name is required", baseLocation)
	}

	if len(pathComponents) > 1 {
		optionalPrefixes = strings.Join(pathComponents[1:], "/")
	}

	return serviceURL, containerName, optionalPrefixes, nil
}
