package data

import (
	"context"
	"strings"
	"time"

	"github.com/graph-gophers/graphql-go"
	"github.com/lukaszbudnik/migrator/v5/pkg/migrator"
	"github.com/lukaszbudnik/migrator/v5/types"
)

type mockedService struct {
	lastAction          types.Action
	lastApplyOpts       migrator.ApplyOptions
	lastUndoOpts        migrator.UndoOptions
	validateValid       bool
	validateConfigured  bool
	offendingMigrations []types.Migration
	pendingMigrations   []types.PendingMigration
	pendingConfigured   bool
	lastPendingFilters  *migrator.PendingMigrationFilters
	statusOverview      types.StatusOverview
	statusConfigured    bool
	lastStatusTenant    *string
}

func (m *mockedService) safeString(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func (m *mockedService) CreateTenant(ctx context.Context, _ string, _ migrator.ApplyOptions) (*types.CreateResults, error) {
	version, _ := m.VersionByID(ctx, 0)
	return &types.CreateResults{Summary: &types.Summary{Status: types.VersionStatusCompleted}, Version: version}, nil
}

func (m *mockedService) Apply(ctx context.Context, opts migrator.ApplyOptions) (*types.CreateResults, error) {
	m.lastAction = opts.Action
	m.lastApplyOpts = opts
	// re-use mocked version from VersionByID...
	version, _ := m.VersionByID(ctx, 0)
	if opts.Action == types.ActionUndo {
		for i := range version.DBMigrations {
			version.DBMigrations[i].Status = types.MigrationStatusUndone
		}
	}
	return &types.CreateResults{Summary: &types.Summary{Status: types.VersionStatusCompleted}, Version: version}, nil
}

func (m *mockedService) Undo(ctx context.Context, opts migrator.UndoOptions) (*types.CreateResults, error) {
	m.lastAction = types.ActionUndo
	m.lastUndoOpts = opts
	version, _ := m.VersionByID(ctx, 0)
	for i := range version.DBMigrations {
		version.DBMigrations[i].Status = types.MigrationStatusUndone
	}
	return &types.CreateResults{Summary: &types.Summary{Status: types.VersionStatusCompleted}, Version: version}, nil
}

func (m *mockedService) SourceMigrations(_ context.Context, filters *migrator.SourceMigrationFilters) ([]types.Migration, error) {
	if filters == nil {
		m1 := types.Migration{Name: "201602220000.sql", SourceDir: "source", File: "source/201602220000.sql", MigrationType: types.MigrationTypeSingleMigration, Contents: "select abc"}
		m2 := types.Migration{Name: "201602220001.sql", SourceDir: "source", File: "source/201602220001.sql", MigrationType: types.MigrationTypeSingleMigration, Contents: "select def"}
		m3 := types.Migration{Name: "201602220001.sql", SourceDir: "config", File: "config/201602220001.sql", MigrationType: types.MigrationTypeSingleMigration, Contents: "select def"}
		m4 := types.Migration{Name: "201602220002.sql", SourceDir: "source", File: "source/201602220002.sql", MigrationType: types.MigrationTypeSingleMigration, Contents: "select def"}
		m5 := types.Migration{Name: "201602220003.sql", SourceDir: "tenant", File: "tenant/201602220003.sql", MigrationType: types.MigrationTypeTenantMigration, Contents: "select def"}
		return []types.Migration{m1, m2, m3, m4, m5}, nil
	}

	m1 := types.Migration{Name: m.safeString(filters.Name), SourceDir: m.safeString(filters.SourceDir), File: m.safeString(filters.File), MigrationType: types.MigrationTypeSingleMigration, Contents: "select abc"}
	return []types.Migration{m1}, nil
}

func (m *mockedService) SourceMigrationByFile(_ context.Context, file string) (*types.Migration, error) {
	i := strings.Index(file, "/")
	sourceDir := file[:i]
	name := file[i+1:]
	m1 := types.Migration{Name: name, SourceDir: sourceDir, File: file, MigrationType: types.MigrationTypeSingleMigration, Contents: "select abc"}
	return &m1, nil
}

func (m *mockedService) Close() error {
	return nil
}

func (m *mockedService) Tenants(_ context.Context) ([]types.Tenant, error) {
	a := types.Tenant{Name: "a"}
	b := types.Tenant{Name: "b"}
	c := types.Tenant{Name: "c"}
	return []types.Tenant{a, b, c}, nil
}

func (m *mockedService) Versions(_ context.Context, file *string) ([]types.Version, error) {
	if file != nil {
		a := types.Version{ID: 12, Name: "a", Status: types.VersionStatusCompleted, Created: graphql.Time{Time: time.Now().AddDate(0, 0, -2)}}
		return []types.Version{a}, nil
	}
	a := types.Version{ID: 12, Name: "a", Status: types.VersionStatusCompleted, Created: graphql.Time{Time: time.Now().AddDate(0, 0, -2)}}
	b := types.Version{ID: 121, Name: "bb", Status: types.VersionStatusCompleted, Created: graphql.Time{Time: time.Now().AddDate(0, 0, -1)}}
	c := types.Version{ID: 122, Name: "ccc", Status: types.VersionStatusCompleted, Created: graphql.Time{Time: time.Now()}}
	return []types.Version{a, b, c}, nil
}

func (m *mockedService) VersionByID(_ context.Context, ID int32) (*types.Version, error) {
	m1 := types.Migration{Name: "201602220000.sql", SourceDir: "source", File: "source/201602220000.sql", MigrationType: types.MigrationTypeSingleMigration, Contents: "select abc"}
	d1 := time.Date(2016, 02, 22, 16, 41, 1, 123, time.UTC)
	db1 := types.DBMigration{Migration: m1, Schema: "source", Status: types.MigrationStatusApplied, Created: graphql.Time{Time: d1}}

	m2 := types.Migration{Name: "202002180000.sql", SourceDir: "config", File: "config/202002180000.sql", MigrationType: types.MigrationTypeSingleMigration, Contents: "select abc"}
	d2 := time.Date(2020, 02, 18, 16, 41, 1, 123, time.UTC)
	db2 := types.DBMigration{Migration: m2, Schema: "source", Status: types.MigrationStatusApplied, Created: graphql.Time{Time: d2}}

	m3 := types.Migration{Name: "202002180000.sql", SourceDir: "tenants", File: "tenants/202002180000.sql", MigrationType: types.MigrationTypeTenantMigration, Contents: "select abc"}
	d3 := time.Date(2020, 02, 18, 16, 41, 1, 123, time.UTC)
	db3 := types.DBMigration{Migration: m3, Schema: "abc", Status: types.MigrationStatusApplied, Created: graphql.Time{Time: d3}}
	db4 := types.DBMigration{Migration: m3, Schema: "def", Status: types.MigrationStatusApplied, Created: graphql.Time{Time: d3}}
	db5 := types.DBMigration{Migration: m3, Schema: "xyz", Status: types.MigrationStatusApplied, Created: graphql.Time{Time: d3}}

	a := types.Version{ID: ID, Name: "a", Status: types.VersionStatusCompleted, Created: graphql.Time{Time: time.Now().AddDate(0, 0, -2)}, DBMigrations: []types.DBMigration{db1, db2, db3, db4, db5}}

	return &a, nil
}

func (m *mockedService) DBMigrationByID(_ context.Context, ID int32) (*types.DBMigration, error) {
	migration := types.Migration{Name: "201602220000.sql", SourceDir: "source", File: "source/201602220000.sql", MigrationType: types.MigrationTypeSingleMigration, Contents: "select abc"}
	d := time.Date(2016, 02, 22, 16, 41, 1, 123, time.UTC)
	db := types.DBMigration{Migration: migration, ID: ID, Schema: "source", Status: types.MigrationStatusApplied, Created: graphql.Time{Time: d}}
	return &db, nil
}

func (m *mockedService) Pending(_ context.Context, filters *migrator.PendingMigrationFilters) ([]types.PendingMigration, error) {
	m.lastPendingFilters = filters
	if m.pendingConfigured {
		return m.pendingMigrations, nil
	}
	return []types.PendingMigration{}, nil
}

func (m *mockedService) Status(_ context.Context, tenant *string) (types.StatusOverview, error) {
	m.lastStatusTenant = tenant
	if m.statusConfigured {
		return m.statusOverview, nil
	}
	return types.StatusOverview{
		ChecksumValid: true,
		Tenants:       []types.TenantStatus{},
	}, nil
}

func (m *mockedService) Validate(_ context.Context) (types.ValidationResult, error) {
	if m.validateConfigured {
		offending := m.offendingMigrations
		if offending == nil {
			offending = []types.Migration{}
		}
		return types.ValidationResult{
			Valid:               m.validateValid,
			OffendingMigrations: offending,
		}, nil
	}
	return types.ValidationResult{Valid: true, OffendingMigrations: []types.Migration{}}, nil
}

func (m *mockedService) HealthCheck(_ context.Context) types.HealthResponse {
	return types.HealthResponse{Status: types.HealthStatusUp, Checks: []types.HealthChecks{}}
}
