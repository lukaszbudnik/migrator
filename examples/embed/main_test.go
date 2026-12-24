package main

import (
	"context"
	"testing"

	"github.com/lukaszbudnik/migrator/config"
	"github.com/lukaszbudnik/migrator/db"
	"github.com/lukaszbudnik/migrator/pkg/migrator"
	"github.com/lukaszbudnik/migrator/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeConnector struct {
	tenants []types.Tenant
	applied []types.DBMigration
	plan    []types.PlannedMigration
}

func (f *fakeConnector) GetTenants() ([]types.Tenant, error) { return f.tenants, nil }
func (f *fakeConnector) GetVersions() ([]types.Version, error) {
	return []types.Version{}, nil
}
func (f *fakeConnector) GetVersionsByFile(string) ([]types.Version, error) {
	return []types.Version{}, nil
}
func (f *fakeConnector) GetVersionByID(int32) (*types.Version, error) {
	return nil, types.ErrNotFound
}
func (f *fakeConnector) GetDBMigrationByID(int32) (*types.DBMigration, error) {
	return nil, types.ErrNotFound
}
func (f *fakeConnector) GetAppliedMigrations() ([]types.DBMigration, error) {
	return f.applied, nil
}
func (f *fakeConnector) CreateVersion(string, types.Action, []types.Migration, bool) (*types.Summary, *types.Version, error) {
	return &types.Summary{}, &types.Version{}, nil
}
func (f *fakeConnector) CreateVersionWithPlan(versionName string, _ types.Action, plan []types.PlannedMigration, totalTenants int32, _ bool) (*types.Summary, *types.Version, error) {
	f.plan = plan
	var total int32
	for _, pm := range plan {
		for _, schema := range pm.Schemas {
			f.applied = append(f.applied, types.DBMigration{Migration: pm.Migration, Schema: schema})
			total++
		}
	}
	return &types.Summary{Status: types.VersionStatusCompleted, Tenants: totalTenants, MigrationsGrandTotal: total}, &types.Version{ID: 1, Name: versionName, Status: types.VersionStatusCompleted}, nil
}
func (f *fakeConnector) CreateTenant(string, string, types.Action, []types.Migration, bool) (*types.Summary, *types.Version, error) {
	return &types.Summary{}, &types.Version{}, nil
}
func (f *fakeConnector) AcquireLock() error { return nil }
func (f *fakeConnector) ReleaseLock() error { return nil }
func (f *fakeConnector) HealthCheck() error { return nil }
func (f *fakeConnector) Dispose()           {}

func TestRunWithEmbeddedFS(t *testing.T) {
	conn := &fakeConnector{tenants: []types.Tenant{{Name: "acme"}, {Name: "globex"}}}
	err := run(context.Background(), "postgres://unused", migrator.WithConnectorFactory(func(context.Context, *config.Config) (db.Connector, error) {
		return conn, nil
	}))
	require.NoError(t, err)
	require.Len(t, conn.plan, 2)
	assert.Equal(t, "migrations/ref/202601010001_create_settings.sql", conn.plan[0].Migration.File)
	assert.Equal(t, "migrations/tenants/202601010002_create_items.sql", conn.plan[1].Migration.File)
	assert.Equal(t, []string{"acme", "globex"}, conn.plan[1].Schemas)
	assert.Len(t, conn.applied, 3)
}
