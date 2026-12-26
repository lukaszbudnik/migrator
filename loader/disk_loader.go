package loader

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/lukaszbudnik/migrator/v5/types"
)

// diskLoader is struct used for implementing Loader interface for loading migrations from disk
type diskLoader struct {
	baseLoader
}

// GetSourceMigrations returns all forward migrations and scripts from disk (excluding *.undo.* files).
func (dl *diskLoader) GetSourceMigrations(ctx context.Context) ([]types.Migration, error) {
	ctx = normalizeCtx(ctx)
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	absBaseDir, err := filepath.Abs(dl.config.BaseLocation)
	if err != nil {
		return nil, fmt.Errorf("could not convert baseLocation to absolute path: %w", err)
	}

	return dl.loadAllPhases(func(dirs []string, migrationType types.MigrationType, target map[string][]types.Migration) error {
		return dl.readFromDirs(ctx, target, dl.getDirs(absBaseDir, dirs), migrationType, false)
	})
}

// GetUndoMigrations returns all {name}.undo.{ext} files from singleMigrations and tenantMigrations directories.
func (dl *diskLoader) GetUndoMigrations(ctx context.Context) ([]types.Migration, error) {
	ctx = normalizeCtx(ctx)
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	absBaseDir, err := filepath.Abs(dl.config.BaseLocation)
	if err != nil {
		return nil, fmt.Errorf("could not convert baseLocation to absolute path: %w", err)
	}

	return dl.loadUndoPhases(func(dirs []string, migrationType types.MigrationType, target map[string][]types.Migration) error {
		return dl.readFromDirs(ctx, target, dl.getDirs(absBaseDir, dirs), migrationType, true)
	})
}

func (dl *diskLoader) HealthCheck(ctx context.Context) error {
	ctx = normalizeCtx(ctx)
	if err := ctx.Err(); err != nil {
		return err
	}
	absBaseDir, err := filepath.Abs(dl.config.BaseLocation)
	if err != nil {
		return err
	}
	_, err = os.ReadDir(absBaseDir)
	return err
}

func (dl *diskLoader) getDirs(baseDir string, migrationsDirs []string) []string {
	var filteredDirs []string
	for _, migrationsDir := range migrationsDirs {
		filteredDirs = append(filteredDirs, filepath.Join(baseDir, migrationsDir))
	}
	return filteredDirs
}

func (dl *diskLoader) readFromDirs(ctx context.Context, migrations map[string][]types.Migration, sourceDirs []string, migrationType types.MigrationType, wantUndo bool) error {
	for _, sourceDir := range sourceDirs {
		if err := ctx.Err(); err != nil {
			return err
		}
		files, err := os.ReadDir(sourceDir)
		if err != nil {
			return fmt.Errorf("could not read source dir %v: %w", sourceDir, err)
		}
		for _, file := range files {
			if err := ctx.Err(); err != nil {
				return err
			}
			if !file.IsDir() {
				if IsUndoFile(file.Name()) != wantUndo {
					continue
				}
				fullPath := filepath.Join(sourceDir, file.Name())
				contents, err := os.ReadFile(fullPath)
				if err != nil {
					return fmt.Errorf("could not read file %v: %w", fullPath, err)
				}
				name := strings.Replace(file.Name(), dl.config.BaseLocation, "", 1)
				m := types.Migration{
					Name:          name,
					SourceDir:     sourceDir,
					File:          filepath.Join(sourceDir, file.Name()),
					MigrationType: migrationType,
					Contents:      string(contents),
					CheckSum:      checksumSHA256(contents),
				}
				migrations[m.Name] = append(migrations[m.Name], m)
			}
		}
	}
	return nil
}
