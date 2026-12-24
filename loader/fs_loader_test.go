package loader

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"testing"
	"testing/fstest"

	"github.com/lukaszbudnik/migrator/v2027/config"
	"github.com/lukaszbudnik/migrator/v2027/types"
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

	ctx := context.Background()
	ldr := NewFromFS(ctx, cfg, fsys)
	require.NoError(t, ldr.HealthCheck(ctx))

	migrations, err := ldr.GetSourceMigrations(ctx)
	require.NoError(t, err)
	require.Len(t, migrations, 12)

	assert.Equal(t, "migrations/config/201602160001.sql", migrations[0].File)
	assert.Equal(t, "migrations/config", migrations[0].SourceDir)
	assert.Equal(t, "201602160001.sql", migrations[0].Name)
	assert.Equal(t, types.MigrationTypeSingleMigration, migrations[0].MigrationType)

	sum := sha256.Sum256([]byte("create table c1 (id int);"))
	assert.Equal(t, hex.EncodeToString(sum[:]), migrations[0].CheckSum)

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

func TestFSLoaderPreservesYAMLOrderForMatchingFilenames(t *testing.T) {
	fsys := fstest.MapFS{
		"ref/202601010001.sql":    {Data: []byte("select 'ref';")},
		"config/202601010001.sql": {Data: []byte("select 'config';")},
		"alpha/202601010001.sql":  {Data: []byte("select 'alpha';")},
	}
	cfg := &config.Config{
		BaseLocation:     ".",
		SingleMigrations: []string{"ref", "config"},
		TenantMigrations: []string{"alpha"},
	}

	ctx := context.Background()
	ldr := NewFromFS(ctx, cfg, fsys)
	migrations, err := ldr.GetSourceMigrations(ctx)
	require.NoError(t, err)
	require.Len(t, migrations, 3)

	assert.Equal(t, "ref/202601010001.sql", migrations[0].File)
	assert.Equal(t, "config/202601010001.sql", migrations[1].File)
	assert.Equal(t, "alpha/202601010001.sql", migrations[2].File)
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
	ctx := context.Background()
	ldr := NewFromFS(ctx, cfg, fsys)
	require.NoError(t, ldr.HealthCheck(ctx))

	migrations, err := ldr.GetSourceMigrations(ctx)
	require.NoError(t, err)
	require.Len(t, migrations, 1)
	assert.Equal(t, "ref/001.sql", migrations[0].File)
	assert.Equal(t, "ref", migrations[0].SourceDir)

	// Missing directory fails HealthCheck and GetSourceMigrations
	missingCfg := &config.Config{
		BaseLocation:     ".",
		SingleMigrations: []string{"missing"},
	}
	missingLdr := NewFromFS(ctx, missingCfg, fsys)
	assert.Error(t, missingLdr.HealthCheck(ctx))
	_, err = missingLdr.GetSourceMigrations(ctx)
	assert.Error(t, err)

	// BaseLocation pointing to a file fails HealthCheck
	fileCfg := &config.Config{
		BaseLocation:     "file.txt",
		SingleMigrations: []string{"ref"},
	}
	assert.Error(t, NewFromFS(ctx, fileCfg, fsys).HealthCheck(ctx))

	// Nil fs.FS returns ErrInvalidConfig
	nilLdr := NewFromFS(ctx, cfg, nil)
	assert.ErrorIs(t, nilLdr.HealthCheck(ctx), types.ErrInvalidConfig)
	_, err = nilLdr.GetSourceMigrations(ctx)
	assert.ErrorIs(t, err, types.ErrInvalidConfig)

	// Canceled constructor ctx must NOT poison future calls; canceled per-call ctx returns context.Canceled
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	fromCanceledInit := NewFromFS(canceledCtx, cfg, fsys)
	require.NoError(t, fromCanceledInit.HealthCheck(context.Background()))
	_, err = fromCanceledInit.GetSourceMigrations(context.Background())
	require.NoError(t, err)

	assert.ErrorIs(t, fromCanceledInit.HealthCheck(canceledCtx), context.Canceled)
	_, err = fromCanceledInit.GetSourceMigrations(canceledCtx)
	assert.ErrorIs(t, err, context.Canceled)
}
