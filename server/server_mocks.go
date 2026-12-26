package server

import (
	"context"
	"fmt"
	"strings"

	"github.com/lukaszbudnik/migrator/v5/config"
	"github.com/lukaszbudnik/migrator/v5/metrics"
	"github.com/lukaszbudnik/migrator/v5/pkg/migrator"
	"github.com/lukaszbudnik/migrator/v5/types"
)

type mockedService struct {
	errorThreshold int
	counter        int
	closed         int
}

func newMockedService(ctx context.Context, config *config.Config, metrics metrics.Metrics) (migrator.Service, error) {
	return newMockedErrorService(-1)(ctx, config, metrics)
}

func newMockedErrorService(errorThreshold int) Factory {
	return func(ctx context.Context, config *config.Config, metrics metrics.Metrics) (migrator.Service, error) {
		return &mockedService{errorThreshold: errorThreshold}, nil
	}
}

func (m *mockedService) Close() error {
	m.closed++
	return nil
}

func (m *mockedService) CreateTenant(context.Context, string, migrator.ApplyOptions) (*types.CreateResults, error) {
	return &types.CreateResults{Summary: &types.Summary{Status: types.VersionStatusCompleted}, Version: &types.Version{Status: types.VersionStatusCompleted}}, nil
}

func (m *mockedService) Apply(context.Context, migrator.ApplyOptions) (*types.CreateResults, error) {
	return &types.CreateResults{Summary: &types.Summary{Status: types.VersionStatusCompleted}, Version: &types.Version{Status: types.VersionStatusCompleted}}, nil
}

func (m *mockedService) Undo(context.Context, migrator.UndoOptions) (*types.CreateResults, error) {
	return &types.CreateResults{Summary: &types.Summary{Status: types.VersionStatusCompleted}, Version: &types.Version{Status: types.VersionStatusCompleted}}, nil
}

func (m *mockedService) SourceMigrations(context.Context, *migrator.SourceMigrationFilters) ([]types.Migration, error) {
	if m.errorThreshold == m.counter {
		return nil, fmt.Errorf("mocked service: threshold %v reached", m.errorThreshold)
	}
	if m.errorThreshold != -1 {
		m.counter++
	}
	m1 := types.Migration{Name: "201602220000.sql", SourceDir: "source", File: "source/201602220000.sql", MigrationType: types.MigrationTypeSingleMigration, Contents: "select abc"}
	m2 := types.Migration{Name: "201602220001.sql", SourceDir: "source", File: "source/201602220001.sql", MigrationType: types.MigrationTypeTenantMigration, Contents: "select def"}
	return []types.Migration{m1, m2}, nil
}

func (m *mockedService) SourceMigrationByFile(_ context.Context, file string) (*types.Migration, error) {
	if m.errorThreshold == m.counter {
		return nil, fmt.Errorf("mocked service: threshold %v reached", m.errorThreshold)
	}
	if m.errorThreshold != -1 {
		m.counter++
	}
	i := strings.Index(file, "/")
	sourceDir := file[:i]
	name := file[i+1:]
	m1 := types.Migration{Name: name, SourceDir: sourceDir, File: file, MigrationType: types.MigrationTypeSingleMigration, Contents: "select abc"}
	return &m1, nil
}

// part of interface but not used in server tests - tested in data package
func (m *mockedService) DBMigrationByID(context.Context, int32) (*types.DBMigration, error) {
	return nil, nil
}

func (m *mockedService) Tenants(context.Context) ([]types.Tenant, error) {
	a := types.Tenant{Name: "a"}
	b := types.Tenant{Name: "b"}
	c := types.Tenant{Name: "c"}
	return []types.Tenant{a, b, c}, nil
}

// part of interface but not used in server tests - tested in data package
func (m *mockedService) Versions(context.Context, *string) ([]types.Version, error) {
	return []types.Version{}, nil
}

// part of interface but not used in server tests - tested in data package
func (m *mockedService) VersionByID(context.Context, int32) (*types.Version, error) {
	return nil, nil
}

func (m *mockedService) Pending(context.Context, *migrator.PendingMigrationFilters) ([]types.PendingMigration, error) {
	return []types.PendingMigration{}, nil
}

func (m *mockedService) Status(context.Context, *string) (types.StatusOverview, error) {
	return types.StatusOverview{ChecksumValid: true, Tenants: []types.TenantStatus{}}, nil
}

func (m *mockedService) Validate(context.Context) (types.ValidationResult, error) {
	if m.errorThreshold == m.counter {
		m1 := types.Migration{Name: "201602220000.sql", SourceDir: "source", File: "source/201602220000.sql", MigrationType: types.MigrationTypeSingleMigration, Contents: "select abc", CheckSum: "123"}
		return types.ValidationResult{Valid: false, OffendingMigrations: []types.Migration{m1}}, nil
	}
	m.counter++
	return types.ValidationResult{Valid: true, OffendingMigrations: []types.Migration{}}, nil
}

func (m *mockedService) HealthCheck(context.Context) types.HealthResponse {
	if m.errorThreshold == m.counter {
		return types.HealthResponse{
			Status: types.HealthStatusDown,
			Checks: []types.HealthChecks{{
				Name:   "Mock",
				Status: types.HealthStatusDown,
				Data:   &types.HealthData{Details: fmt.Sprintf("Mocked Service: threshold %v reached", m.errorThreshold)},
			}},
		}
	}
	if m.errorThreshold != -1 {
		m.counter++
	}
	return types.HealthResponse{Status: types.HealthStatusUp, Checks: []types.HealthChecks{}}
}

type mockedServiceHealthCheckError struct {
	mockedService
}

func (m *mockedServiceHealthCheckError) HealthCheck(context.Context) types.HealthResponse {
	return types.HealthResponse{Status: types.HealthStatusDown, Checks: []types.HealthChecks{}}
}

func newMockedServiceHealthCheckError(context.Context, *config.Config, metrics.Metrics) (migrator.Service, error) {
	return &mockedServiceHealthCheckError{}, nil
}

func newNoopMetrics() metrics.Metrics {
	return &noopMetrics{}
}

type noopMetrics struct {
}

func (m *noopMetrics) SetGaugeValue(name string, labelValues []string, value float64) error {
	return nil
}

func (m *noopMetrics) AddGaugeValue(name string, labelValues []string, value float64) error {
	return nil
}

func (m *noopMetrics) IncrementGaugeValue(name string, labelValues []string) error {
	return nil
}
