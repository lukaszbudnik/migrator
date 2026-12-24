package loader

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"path"
	"strings"

	"github.com/lukaszbudnik/migrator/config"
	"github.com/lukaszbudnik/migrator/types"
)

// fsLoader implements Loader backed by any io/fs.FS (e.g. embed.FS or fstest.MapFS).
type fsLoader struct {
	baseLoader
	fsys fs.FS
}

// NewFromFS returns a Loader that reads migrations from the provided fs.FS using POSIX paths.
func NewFromFS(ctx context.Context, cfg *config.Config, fsys fs.FS) Loader {
	return &fsLoader{
		baseLoader: baseLoader{ctx: ctx, config: cfg},
		fsys:       fsys,
	}
}

func (fl *fsLoader) normalizeBaseLocation() string {
	base := strings.TrimSpace(fl.config.BaseLocation)
	base = strings.ReplaceAll(base, "\\", "/")
	base = strings.Trim(base, "/")
	if base == "" || base == "." {
		return "."
	}
	cleaned := path.Clean(base)
	cleaned = strings.TrimPrefix(cleaned, "/")
	if cleaned == "" {
		return "."
	}
	return cleaned
}

func (fl *fsLoader) getDirs(baseDir string, dirs []string) []string {
	resolved := make([]string, 0, len(dirs))
	for _, d := range dirs {
		d = strings.ReplaceAll(strings.TrimSpace(d), "\\", "/")
		d = strings.Trim(d, "/")
		var joined string
		if baseDir == "." {
			joined = path.Clean(d)
		} else {
			joined = path.Clean(path.Join(baseDir, d))
		}
		joined = strings.TrimPrefix(joined, "/")
		if joined == "" {
			joined = "."
		}
		resolved = append(resolved, joined)
	}
	return resolved
}

// GetSourceMigrations returns all migrations from the configured fs.FS.
func (fl *fsLoader) GetSourceMigrations() ([]types.Migration, error) {
	if fl.ctx != nil {
		if err := fl.ctx.Err(); err != nil {
			return nil, err
		}
	}
	if fl.fsys == nil {
		return nil, fmt.Errorf("%w: migration fs.FS must not be nil", types.ErrInvalidConfig)
	}
	if fl.config == nil {
		return nil, fmt.Errorf("%w: config must not be nil", types.ErrInvalidConfig)
	}

	baseDir := fl.normalizeBaseLocation()
	migrations := []types.Migration{}

	singleMigrationsDirs := fl.getDirs(baseDir, fl.config.SingleMigrations)
	tenantMigrationsDirs := fl.getDirs(baseDir, fl.config.TenantMigrations)
	singleScriptsDirs := fl.getDirs(baseDir, fl.config.SingleScripts)
	tenantScriptsDirs := fl.getDirs(baseDir, fl.config.TenantScripts)

	migrationsMap := make(map[string][]types.Migration)
	if err := fl.readFromDirs(migrationsMap, singleMigrationsDirs, types.MigrationTypeSingleMigration); err != nil {
		return nil, err
	}
	if err := fl.readFromDirs(migrationsMap, tenantMigrationsDirs, types.MigrationTypeTenantMigration); err != nil {
		return nil, err
	}
	fl.sortMigrations(migrationsMap, &migrations)

	migrationsMap = make(map[string][]types.Migration)
	if err := fl.readFromDirs(migrationsMap, singleScriptsDirs, types.MigrationTypeSingleScript); err != nil {
		return nil, err
	}
	fl.sortMigrations(migrationsMap, &migrations)

	migrationsMap = make(map[string][]types.Migration)
	if err := fl.readFromDirs(migrationsMap, tenantScriptsDirs, types.MigrationTypeTenantScript); err != nil {
		return nil, err
	}
	fl.sortMigrations(migrationsMap, &migrations)

	return migrations, nil
}

// HealthCheck verifies that the root baseLocation and all configured migration directories exist in the fs.FS.
func (fl *fsLoader) HealthCheck() error {
	if fl.ctx != nil {
		if err := fl.ctx.Err(); err != nil {
			return err
		}
	}
	if fl.fsys == nil {
		return fmt.Errorf("%w: migration fs.FS must not be nil", types.ErrInvalidConfig)
	}
	if fl.config == nil {
		return fmt.Errorf("%w: config must not be nil", types.ErrInvalidConfig)
	}

	baseDir := fl.normalizeBaseLocation()
	info, err := fs.Stat(fl.fsys, baseDir)
	if err != nil {
		return fmt.Errorf("could not stat baseLocation %q in fs.FS: %w", baseDir, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("baseLocation %q in fs.FS is not a directory", baseDir)
	}

	allDirs := make([]string, 0, len(fl.config.SingleMigrations)+len(fl.config.TenantMigrations)+len(fl.config.SingleScripts)+len(fl.config.TenantScripts))
	allDirs = append(allDirs, fl.getDirs(baseDir, fl.config.SingleMigrations)...)
	allDirs = append(allDirs, fl.getDirs(baseDir, fl.config.TenantMigrations)...)
	allDirs = append(allDirs, fl.getDirs(baseDir, fl.config.SingleScripts)...)
	allDirs = append(allDirs, fl.getDirs(baseDir, fl.config.TenantScripts)...)

	for _, dir := range allDirs {
		dInfo, err := fs.Stat(fl.fsys, dir)
		if err != nil {
			return fmt.Errorf("could not stat migration directory %q in fs.FS: %w", dir, err)
		}
		if !dInfo.IsDir() {
			return fmt.Errorf("migration directory %q in fs.FS is not a directory", dir)
		}
	}
	return nil
}

func (fl *fsLoader) readFromDirs(migrations map[string][]types.Migration, sourceDirs []string, migrationType types.MigrationType) error {
	for _, sourceDir := range sourceDirs {
		entries, err := fs.ReadDir(fl.fsys, sourceDir)
		if err != nil {
			return fmt.Errorf("could not read source dir %v: %w", sourceDir, err)
		}
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			fullPath := path.Join(sourceDir, entry.Name())
			contents, err := fs.ReadFile(fl.fsys, fullPath)
			if err != nil {
				return fmt.Errorf("could not read file %v: %w", fullPath, err)
			}
			hasher := sha256.New()
			hasher.Write(contents)
			m := types.Migration{
				Name:          entry.Name(),
				SourceDir:     sourceDir,
				File:          fullPath,
				MigrationType: migrationType,
				Contents:      string(contents),
				CheckSum:      hex.EncodeToString(hasher.Sum(nil)),
			}
			migrations[m.Name] = append(migrations[m.Name], m)
		}
	}
	return nil
}
