package main

import (
	"context"
	"database/sql"
	"os"
	"testing"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/lukaszbudnik/migrator/v2027/pkg/migrator"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEmbeddedMigrationsLoaded(t *testing.T) {
	ctx := context.Background()
	cfg := &migrator.Config{
		BaseLocation:     "migrations",
		Driver:           "postgres",
		DataSource:       "postgres://unused",
		SingleMigrations: []string{"ref"},
		TenantMigrations: []string{"tenants"},
	}

	m, err := migrator.New(ctx, cfg, migrator.WithFS(migrationsFS))
	require.NoError(t, err)
	defer func() { _ = m.Close() }()

	srcs, err := m.SourceMigrations(ctx, nil)
	require.NoError(t, err)
	require.Len(t, srcs, 2)
	assert.Equal(t, "migrations/ref/202601010001_create_settings.sql", srcs[0].File)
	assert.Contains(t, srcs[0].Contents, "create schema if not exists ref;")
	assert.Equal(t, "migrations/tenants/202601010002_create_items.sql", srcs[1].File)
}

func TestRunAgainstPostgres(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Postgres integration test in -short mode")
	}
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = "user=postgres password=supersecret dbname=migrator host=127.0.0.1 port=5432 sslmode=disable"
	}

	sqlDB, err := sql.Open("pgx", dsn)
	require.NoError(t, err)
	defer sqlDB.Close()
	if err := sqlDB.Ping(); err != nil {
		t.Skipf("skipping Postgres integration test: %v", err)
	}

	ctx := context.Background()
	// Run twice to confirm idempotency against a real PostgreSQL instance
	require.NoError(t, run(ctx, dsn))
	require.NoError(t, run(ctx, dsn))

	var refExists bool
	require.NoError(t, sqlDB.QueryRowContext(ctx, `select exists(select 1 from information_schema.tables where table_schema='ref' and table_name='settings')`).Scan(&refExists))
	assert.True(t, refExists, "ref.settings table should exist")
}
