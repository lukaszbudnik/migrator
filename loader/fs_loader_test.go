package loader

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"testing"
	"testing/fstest"

	"github.com/lukaszbudnik/migrator/config"
	"github.com/lukaszbudnik/migrator/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFSLoaderGetSourceMigrationsParityAndOrdering(t *testing.T) {
	fsys := fstest.MapFS{
		"migrations/config/201602160001.sql":          {Data: []byte("create table c1 (id int);")},
		"migrations/config/201602160002.sql":          {Data: []byte("create table c2 (id int);")},
		"migrations/tenants/201602160002.sql":         {Data: []byte("create table {schema}.t2 (id int);")},
		"migrations/ref/201602160003.sql":             {Data: []byte("create table r3 (id int);")},
		"migrations/tenants/201602160003.sql":         {Data: []byte("create table {schema}.t3 (id int);")},
		"migrations/ref/201602160004.sql":             {Data: []byte("create table r4 (id int);")},
		"migrations/tenants/201602160004.sql":         {Data: []byte("create table {schema}.t4 (id int);")},
		"migrations/tenants/201602160005.sql":         {Data: []byte("create table {schema}.t5 (id int);")},
		"migrations/config-scripts/200012181227.sql":  {Data: []byte("select 1;")},
		"migrations/tenants-scripts/200001181228.sql": {Data: []byte("select 2;")},
		"migrations/tenants-scripts/a.sql":            {Data: []byte("select 'a';")},
		"migrations/tenants-scripts/b.sql":            {Data: []byte("select 'b';")},
		"migrations/config/nested/ignore.sql":         {Data: []byte("ignore nested")},
	}

	cfg := &config.Config{
		BaseLocation:     "migrations",
		SingleMigrations: []string{"config", "ref"},
		TenantMigrations: []string{"tenants"},
		SingleScripts:    []string{"config-scripts"},
		TenantScripts:    []string{"tenants-scripts"},
	}

	ldr := NewFromFS(context.Background(), cfg, fsys)
	require.NoError(t, ldr.HealthCheck())

	migrations, err := ldr.GetSourceMigrations()
	require.NoError(t, err)
	require.Len(t, migrations, 12)

	// Deterministic POSIX paths and stable ordering matching diskLoader
	assert.Equal(t, "migrations/config/201602160001.sql", migrations[0].File)
	assert.Equal(t, "migrations/config", migrations[0].SourceDir)
	assert.Equal(t, "201602160001.sql", migrations[0].Name)
	assert.Equal(t, types.MigrationTypeSingleMigration, migrations[0].MigrationType)

	sum := sha256.Sum256([]byte("create table c1 (id int);"))
	assert.Equal(t, hex.EncodeToString(sum[:]), migrations[0].CheckSum)

	// Same filename 201602160002.sql tie-breaks by File path (config < tenants)
	assert.Equal(t, "migrations/config/201602160002.sql", migrations[1].File)
	assert.Equal(t, "migrations/tenants/201602160002.sql", migrations[2].File)
	assert.Equal(t, "migrations/ref/201602160003.sql", migrations[3].File)
	assert.Equal(t, "migrations/tenants/201602160003.sql", migrations[4].File)
	assert.Equal(t, "migrations/ref/201602160004.sql", migrations[5].File)
	assert.Equal(t, "migrations/tenants/201602160004.sql", migrations[6].File)
	assert.Equal(t, "migrations/tenants/201602160005.sql", migrations[7].File)
	assert.Equal(t, "migrations/config-scripts/200012181227.sql", migrations[8].File)
	assert.Equal(t, types.MigrationTypeSingleScript, migrations[8].MigrationType)
	assert.Equal(t, "migrations/tenants-scripts/200001181228.sql", migrations[9].File)
	assert.Equal(t, types.MigrationTypeTenantScript, migrations[9].MigrationType)
	assert.Equal(t, "migrations/tenants-scripts/a.sql", migrations[10].File)
	assert.Equal(t, "migrations/tenants-scripts/b.sql", migrations[11].File)
}

func TestFSLoaderBaseLocationDotAndErrors(t *testing.T) {
	fsys := fstest.MapFS{
		"ref/001.sql": {Data: []byte("select 1;")},
		"file.txt":    {Data: []byte("not a dir")},
	}
	cfg := &config.Config{
		BaseLocation:     ".",
		SingleMigrations: []string{"ref"},
	}
	ldr := NewFromFS(context.Background(), cfg, fsys)
	require.NoError(t, ldr.HealthCheck())

	migrations, err := ldr.GetSourceMigrations()
	require.NoError(t, err)
	require.Len(t, migrations, 1)
	assert.Equal(t, "ref/001.sql", migrations[0].File)
	assert.Equal(t, "ref", migrations[0].SourceDir)

	// Missing directory fails HealthCheck and GetSourceMigrations
	missingCfg := &config.Config{
		BaseLocation:     ".",
		SingleMigrations: []string{"missing"},
	}
	missingLdr := NewFromFS(context.Background(), missingCfg, fsys)
	assert.Error(t, missingLdr.HealthCheck())
	_, err = missingLdr.GetSourceMigrations()
	assert.Error(t, err)

	// BaseLocation pointing to a file fails HealthCheck
	fileCfg := &config.Config{
		BaseLocation:     "file.txt",
		SingleMigrations: []string{"ref"},
	}
	assert.Error(t, NewFromFS(context.Background(), fileCfg, fsys).HealthCheck())

	// Nil fs.FS returns ErrInvalidConfig
	nilLdr := NewFromFS(context.Background(), cfg, nil)
	assert.ErrorIs(t, nilLdr.HealthCheck(), types.ErrInvalidConfig)
	_, err = nilLdr.GetSourceMigrations()
	assert.ErrorIs(t, err, types.ErrInvalidConfig)

	// Canceled context returns context.Canceled
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	canceledLdr := NewFromFS(ctx, cfg, fsys)
	assert.ErrorIs(t, canceledLdr.HealthCheck(), context.Canceled)
	_, err = canceledLdr.GetSourceMigrations()
	assert.ErrorIs(t, err, context.Canceled)
}
