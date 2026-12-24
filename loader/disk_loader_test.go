package loader

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/lukaszbudnik/migrator/v2027/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDiskReadDiskMigrationsNonExistingBaseLocationError(t *testing.T) {
	var cfg config.Config
	cfg.BaseLocation = "xyzabc"
	cfg.SingleMigrations = []string{"migrations/config"}

	ctx := context.Background()
	ldr := New(ctx, &cfg)

	migrations, err := ldr.GetSourceMigrations(ctx)
	assert.Nil(t, migrations)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "xyzabc/migrations/config: no such file or directory")
}

func TestDiskReadDiskMigrationsNonExistingMigrationsDirError(t *testing.T) {
	var cfg config.Config
	cfg.BaseLocation = "../test"
	cfg.SingleMigrations = []string{"migrations/abcdef"}

	ctx := context.Background()
	ldr := New(ctx, &cfg)

	migrations, err := ldr.GetSourceMigrations(ctx)
	assert.Nil(t, migrations)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "test/migrations/abcdef: no such file or directory")
}

func TestDiskGetDiskMigrations(t *testing.T) {
	var cfg config.Config
	cfg.BaseLocation = "../test"
	cfg.SingleMigrations = []string{"migrations/config", "migrations/ref"}
	cfg.TenantMigrations = []string{"migrations/tenants"}
	cfg.SingleScripts = []string{"migrations/config-scripts"}
	cfg.TenantScripts = []string{"migrations/tenants-scripts"}

	ctx := context.Background()
	ldr := New(ctx, &cfg)
	migrations, err := ldr.GetSourceMigrations(ctx)
	require.NoError(t, err)

	assert.Len(t, migrations, 12)

	assert.Contains(t, migrations[0].File, "test/migrations/config/201602160001.sql")
	assert.Contains(t, migrations[1].File, "test/migrations/config/201602160002.sql")
	assert.Contains(t, migrations[2].File, "test/migrations/tenants/201602160002.sql")
	assert.Contains(t, migrations[3].File, "test/migrations/ref/201602160003.sql")
	assert.Contains(t, migrations[4].File, "test/migrations/tenants/201602160003.sql")
	assert.Contains(t, migrations[5].File, "test/migrations/ref/201602160004.sql")
	assert.Contains(t, migrations[6].File, "test/migrations/tenants/201602160004.sql")
	assert.Contains(t, migrations[7].File, "test/migrations/tenants/201602160005.sql")
	// SingleScripts are second to last
	assert.Contains(t, migrations[8].File, "test/migrations/config-scripts/200012181227.sql")
	// TenantScripts are last
	assert.Contains(t, migrations[9].File, "test/migrations/tenants-scripts/200001181228.sql")
	assert.Contains(t, migrations[10].File, "test/migrations/tenants-scripts/a.sql")
	assert.Contains(t, migrations[11].File, "test/migrations/tenants-scripts/b.sql")
}

func TestDiskPreservesYAMLOrderForMatchingFilenames(t *testing.T) {
	base := t.TempDir()
	for _, dir := range []string{"ref", "config", "alpha"} {
		fullDir := filepath.Join(base, dir)
		require.NoError(t, os.MkdirAll(fullDir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(fullDir, "202601010001.sql"), []byte("select '"+dir+"';"), 0o644))
	}

	cfg := &config.Config{
		BaseLocation:     base,
		SingleMigrations: []string{"ref", "config"},
		TenantMigrations: []string{"alpha"},
	}

	ctx := context.Background()
	ldr := New(ctx, cfg)
	migrations, err := ldr.GetSourceMigrations(ctx)
	require.NoError(t, err)
	require.Len(t, migrations, 3)

	assert.Equal(t, filepath.Join(base, "ref", "202601010001.sql"), migrations[0].File)
	assert.Equal(t, filepath.Join(base, "config", "202601010001.sql"), migrations[1].File)
	assert.Equal(t, filepath.Join(base, "alpha", "202601010001.sql"), migrations[2].File)
}

func TestDiskHealthCheck(t *testing.T) {
	cfg := &config.Config{
		BaseLocation: "/path/to/baseDir",
	}
	ldr := New(context.Background(), cfg)
	err := ldr.HealthCheck(context.Background())
	assert.NotNil(t, err)
}

func TestDiskCanceledContext(t *testing.T) {
	cfg := &config.Config{
		BaseLocation:     "../test",
		SingleMigrations: []string{"migrations/config"},
	}
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	// Constructor ctx must not poison future calls with active ctx
	ldr := New(canceledCtx, cfg)
	assert.NoError(t, ldr.HealthCheck(context.Background()))
	_, err := ldr.GetSourceMigrations(context.Background())
	assert.NoError(t, err)

	// Per-call canceled ctx aborts both HealthCheck and GetSourceMigrations
	assert.ErrorIs(t, ldr.HealthCheck(canceledCtx), context.Canceled)
	_, err = ldr.GetSourceMigrations(canceledCtx)
	assert.ErrorIs(t, err, context.Canceled)
}
