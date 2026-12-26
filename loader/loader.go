package loader

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/lukaszbudnik/migrator/v5/common"
	"github.com/lukaszbudnik/migrator/v5/config"
	"github.com/lukaszbudnik/migrator/v5/types"
)

// Loader interface abstracts all loading operations performed by migrator
type Loader interface {
	GetSourceMigrations(ctx context.Context) ([]types.Migration, error)
	GetUndoMigrations(ctx context.Context) ([]types.Migration, error)
	HealthCheck(ctx context.Context) error
}

// ForwardNameForUndo returns the paired forward filename when name follows the {base}.undo.{ext} convention.
func ForwardNameForUndo(name string) (string, bool) {
	ext := path.Ext(name)
	if ext == "" {
		return "", false
	}
	base := strings.TrimSuffix(name, ext)
	if len(base) <= len(".undo") {
		return "", false
	}
	if strings.HasSuffix(strings.ToLower(base), ".undo") {
		return base[:len(base)-len(".undo")] + ext, true
	}
	return "", false
}

// IsUndoFile reports whether name matches the {base}.undo.{ext} sidecar naming convention.
func IsUndoFile(name string) bool {
	_, ok := ForwardNameForUndo(name)
	return ok
}

func splitDirName(file string) (dir, name string) {
	idx := strings.LastIndexAny(file, "/\\")
	if idx >= 0 {
		return file[:idx+1], file[idx+1:]
	}
	return "", file
}

// ForwardFileForUndo maps a full undo migration file path to its paired forward file path.
func ForwardFileForUndo(file string) (string, bool) {
	dir, name := splitDirName(file)
	fwd, ok := ForwardNameForUndo(name)
	if !ok {
		return "", false
	}
	return dir + fwd, true
}

// UndoFileFor returns the expected {base}.undo.{ext} sidecar path for a forward migration file path.
func UndoFileFor(forwardFile string) string {
	dir, name := splitDirName(forwardFile)
	ext := path.Ext(name)
	if ext == "" {
		return dir + name + ".undo"
	}
	return dir + strings.TrimSuffix(name, ext) + ".undo" + ext
}

// Factory is a factory method for creating Loader instance
type Factory func(context.Context, *config.Config) Loader

// New returns new instance of Loader
func New(_ context.Context, config *config.Config) Loader {
	if strings.HasPrefix(config.BaseLocation, "s3://") {
		return &s3Loader{
			baseLoader:       baseLoader{config: config},
			clientFactory:    &defaultS3ClientFactory{},
			paginatorFactory: &defaultS3PaginatorFactory{},
		}
	}
	if strings.HasPrefix(config.BaseLocation, "gs://") {
		return &gcsLoader{
			baseLoader:    baseLoader{config: config},
			clientFactory: &defaultGCSClientFactory{},
		}
	}
	if matched, _ := regexp.Match(`^https://.*\.blob\.core\.windows\.net/.*`, []byte(config.BaseLocation)); matched {
		return &azureBlobLoader{
			baseLoader:    baseLoader{config: config},
			clientFactory: &defaultAzureBlobClientFactory{},
		}
	}
	return &diskLoader{baseLoader{config: config}}
}

// baseLoader is the base struct for implementing Loader interface
type baseLoader struct {
	config *config.Config
}

func normalizeCtx(ctx context.Context) context.Context {
	return common.NormalizeContext(ctx)
}

func checksumSHA256(contents []byte) string {
	sum := sha256.Sum256(contents)
	return hex.EncodeToString(sum[:])
}

func (bl *baseLoader) loadPhases(wantUndo bool, loadFn func(dirs []string, migrationType types.MigrationType, target map[string][]types.Migration) error) ([]types.Migration, error) {
	if wantUndo {
		return bl.loadUndoPhases(loadFn)
	}
	return bl.loadAllPhases(loadFn)
}

func (bl *baseLoader) loadAllPhases(loadFn func(dirs []string, migrationType types.MigrationType, target map[string][]types.Migration) error) ([]types.Migration, error) {
	migrations := []types.Migration{}

	migrationsMap := make(map[string][]types.Migration)
	if err := loadFn(bl.config.SingleMigrations, types.MigrationTypeSingleMigration, migrationsMap); err != nil {
		return nil, err
	}
	if err := loadFn(bl.config.TenantMigrations, types.MigrationTypeTenantMigration, migrationsMap); err != nil {
		return nil, err
	}
	bl.sortMigrations(migrationsMap, &migrations)

	migrationsMap = make(map[string][]types.Migration)
	if err := loadFn(bl.config.SingleScripts, types.MigrationTypeSingleScript, migrationsMap); err != nil {
		return nil, err
	}
	bl.sortMigrations(migrationsMap, &migrations)

	migrationsMap = make(map[string][]types.Migration)
	if err := loadFn(bl.config.TenantScripts, types.MigrationTypeTenantScript, migrationsMap); err != nil {
		return nil, err
	}
	bl.sortMigrations(migrationsMap, &migrations)

	return migrations, nil
}

func (bl *baseLoader) loadUndoPhases(loadFn func(dirs []string, migrationType types.MigrationType, target map[string][]types.Migration) error) ([]types.Migration, error) {
	migrations := []types.Migration{}

	migrationsMap := make(map[string][]types.Migration)
	if err := loadFn(bl.config.SingleMigrations, types.MigrationTypeSingleMigration, migrationsMap); err != nil {
		return nil, err
	}
	bl.sortMigrations(migrationsMap, &migrations)

	migrationsMap = make(map[string][]types.Migration)
	if err := loadFn(bl.config.TenantMigrations, types.MigrationTypeTenantMigration, migrationsMap); err != nil {
		return nil, err
	}
	bl.sortMigrations(migrationsMap, &migrations)

	return migrations, nil
}

func (bl *baseLoader) sortMigrations(migrationsMap map[string][]types.Migration, migrations *[]types.Migration) {
	keys := make([]string, 0, len(migrationsMap))
	for key := range migrationsMap {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	for _, key := range keys {
		*migrations = append(*migrations, migrationsMap[key]...)
	}
}
