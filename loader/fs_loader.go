package loader

import (
	"context"
	"fmt"
	"io/fs"
	"path"
	"strings"

	"github.com/lukaszbudnik/migrator/v5/config"
	"github.com/lukaszbudnik/migrator/v5/types"
)

// fsLoader implements Loader backed by any io/fs.FS (e.g. embed.FS or fstest.MapFS).
type fsLoader struct {
	baseLoader
	fsys fs.FS
}

// NewFromFS returns a Loader that reads migrations from the provided fs.FS using POSIX paths.
func NewFromFS(_ context.Context, cfg *config.Config, fsys fs.FS) Loader {
	return &fsLoader{
		baseLoader: baseLoader{config: cfg},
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
		joined := strings.TrimPrefix(path.Join(baseDir, d), "/")
		if joined == "" {
			joined = "."
		}
		resolved = append(resolved, joined)
	}
	return resolved
}

// GetSourceMigrations returns all forward migrations and scripts from the configured fs.FS (excluding *.undo.* files).
func (fl *fsLoader) GetSourceMigrations(ctx context.Context) ([]types.Migration, error) {
	ctx = normalizeCtx(ctx)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if fl.fsys == nil {
		return nil, fmt.Errorf("%w: migration fs.FS must not be nil", types.ErrInvalidConfig)
	}
	if fl.config == nil {
		return nil, fmt.Errorf("%w: config must not be nil", types.ErrInvalidConfig)
	}

	baseDir := fl.normalizeBaseLocation()
	return fl.loadAllPhases(func(dirs []string, migrationType types.MigrationType, target map[string][]types.Migration) error {
		return fl.readFromDirs(ctx, target, fl.getDirs(baseDir, dirs), migrationType, false)
	})
}

// GetUndoMigrations returns all {name}.undo.{ext} files from singleMigrations and tenantMigrations directories in fs.FS.
func (fl *fsLoader) GetUndoMigrations(ctx context.Context) ([]types.Migration, error) {
	ctx = normalizeCtx(ctx)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if fl.fsys == nil {
		return nil, fmt.Errorf("%w: migration fs.FS must not be nil", types.ErrInvalidConfig)
	}
	if fl.config == nil {
		return nil, fmt.Errorf("%w: config must not be nil", types.ErrInvalidConfig)
	}

	baseDir := fl.normalizeBaseLocation()
	return fl.loadUndoPhases(func(dirs []string, migrationType types.MigrationType, target map[string][]types.Migration) error {
		return fl.readFromDirs(ctx, target, fl.getDirs(baseDir, dirs), migrationType, true)
	})
}

// HealthCheck verifies that the root baseLocation and all configured migration directories exist in the fs.FS.
func (fl *fsLoader) HealthCheck(ctx context.Context) error {
	ctx = normalizeCtx(ctx)
	if err := ctx.Err(); err != nil {
		return err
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
		if err := ctx.Err(); err != nil {
			return err
		}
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

func (fl *fsLoader) readFromDirs(ctx context.Context, migrations map[string][]types.Migration, sourceDirs []string, migrationType types.MigrationType, wantUndo bool) error {
	for _, sourceDir := range sourceDirs {
		if err := ctx.Err(); err != nil {
			return err
		}
		entries, err := fs.ReadDir(fl.fsys, sourceDir)
		if err != nil {
			return fmt.Errorf("could not read source dir %v: %w", sourceDir, err)
		}
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return err
			}
			if entry.IsDir() || IsUndoFile(entry.Name()) != wantUndo {
				continue
			}
			fullPath := path.Join(sourceDir, entry.Name())
			contents, err := fs.ReadFile(fl.fsys, fullPath)
			if err != nil {
				return fmt.Errorf("could not read file %v: %w", fullPath, err)
			}
			m := types.Migration{
				Name:          entry.Name(),
				SourceDir:     sourceDir,
				File:          fullPath,
				MigrationType: migrationType,
				Contents:      string(contents),
				CheckSum:      checksumSHA256(contents),
			}
			migrations[m.Name] = append(migrations[m.Name], m)
		}
	}
	return nil
}
