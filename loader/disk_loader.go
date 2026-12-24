package loader

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/lukaszbudnik/migrator/types"
)

// diskLoader is struct used for implementing Loader interface for loading migrations from disk
type diskLoader struct {
	baseLoader
}

// GetSourceMigrations returns all migrations from disk
func (dl *diskLoader) GetSourceMigrations() ([]types.Migration, error) {
	if dl.ctx != nil {
		if err := dl.ctx.Err(); err != nil {
			return nil, err
		}
	}
	migrations := []types.Migration{}

	absBaseDir, err := filepath.Abs(dl.config.BaseLocation)
	if err != nil {
		return nil, fmt.Errorf("could not convert baseLocation to absolute path: %w", err)
	}

	singleMigrationsDirs := dl.getDirs(absBaseDir, dl.config.SingleMigrations)
	tenantMigrationsDirs := dl.getDirs(absBaseDir, dl.config.TenantMigrations)
	singleScriptsDirs := dl.getDirs(absBaseDir, dl.config.SingleScripts)
	tenantScriptsDirs := dl.getDirs(absBaseDir, dl.config.TenantScripts)

	migrationsMap := make(map[string][]types.Migration)
	if err := dl.readFromDirs(migrationsMap, singleMigrationsDirs, types.MigrationTypeSingleMigration); err != nil {
		return nil, err
	}
	if err := dl.readFromDirs(migrationsMap, tenantMigrationsDirs, types.MigrationTypeTenantMigration); err != nil {
		return nil, err
	}
	dl.sortMigrations(migrationsMap, &migrations)

	migrationsMap = make(map[string][]types.Migration)
	if err := dl.readFromDirs(migrationsMap, singleScriptsDirs, types.MigrationTypeSingleScript); err != nil {
		return nil, err
	}
	dl.sortMigrations(migrationsMap, &migrations)

	migrationsMap = make(map[string][]types.Migration)
	if err := dl.readFromDirs(migrationsMap, tenantScriptsDirs, types.MigrationTypeTenantScript); err != nil {
		return nil, err
	}
	dl.sortMigrations(migrationsMap, &migrations)

	return migrations, nil
}

func (dl *diskLoader) HealthCheck() error {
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

func (dl *diskLoader) readFromDirs(migrations map[string][]types.Migration, sourceDirs []string, migrationType types.MigrationType) error {
	for _, sourceDir := range sourceDirs {
		files, err := os.ReadDir(sourceDir)
		if err != nil {
			return fmt.Errorf("could not read source dir %v: %w", sourceDir, err)
		}
		for _, file := range files {
			if !file.IsDir() {
				fullPath := filepath.Join(sourceDir, file.Name())
				contents, err := os.ReadFile(fullPath)
				if err != nil {
					return fmt.Errorf("could not read file %v: %w", fullPath, err)
				}
				hasher := sha256.New()
				hasher.Write(contents)
				name := strings.Replace(file.Name(), dl.config.BaseLocation, "", 1)
				m := types.Migration{Name: name, SourceDir: sourceDir, File: filepath.Join(sourceDir, file.Name()), MigrationType: migrationType, Contents: string(contents), CheckSum: hex.EncodeToString(hasher.Sum(nil))}

				migrations[m.Name] = append(migrations[m.Name], m)
			}
		}
	}
	return nil
}
