package loader

import (
	"context"
	"testing"

	"github.com/lukaszbudnik/migrator/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDiskReadDiskMigrationsNonExistingBaseLocationError(t *testing.T) {
	var cfg config.Config
	cfg.BaseLocation = "xyzabc"
	cfg.SingleMigrations = []string{"migrations/config"}

	ldr := New(context.TODO(), &cfg)

	migrations, err := ldr.GetSourceMigrations()
	assert.Nil(t, migrations)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "xyzabc/migrations/config: no such file or directory")
}

func TestDiskReadDiskMigrationsNonExistingMigrationsDirError(t *testing.T) {
	var cfg config.Config
	cfg.BaseLocation = "../test"
	cfg.SingleMigrations = []string{"migrations/abcdef"}

	ldr := New(context.TODO(), &cfg)

	migrations, err := ldr.GetSourceMigrations()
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

	ldr := New(context.TODO(), &cfg)
	migrations, err := ldr.GetSourceMigrations()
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

func TestDiskHealthCheck(t *testing.T) {
	cfg := &config.Config{
		BaseLocation: "/path/to/baseDir",
	}
	ldr := New(context.TODO(), cfg)
	err := ldr.HealthCheck()
	assert.NotNil(t, err)
}
