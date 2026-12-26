package coordinator

import (
	"context"
	"errors"
	"time"

	"github.com/graph-gophers/graphql-go"

	"github.com/lukaszbudnik/migrator/v5/config"
	"github.com/lukaszbudnik/migrator/v5/db"
	"github.com/lukaszbudnik/migrator/v5/loader"
	"github.com/lukaszbudnik/migrator/v5/notifications"
	"github.com/lukaszbudnik/migrator/v5/types"
)

type mockedDiskLoader struct {
}

func (m *mockedDiskLoader) GetSourceMigrations(context.Context) ([]types.Migration, error) {
	// 5 migrations in total
	// 4 migrations with type MigrationTypeSingleMigration
	// 3 migrations with sourceDir source and type MigrationTypeSingleMigration
	// 2 migrations with name 201602220001.sql and type MigrationTypeSingleMigration
	// 1 migration with file config/201602220001.sql

	m1 := types.Migration{Name: "201602220000.sql", SourceDir: "source", File: "source/201602220000.sql", MigrationType: types.MigrationTypeSingleMigration, Contents: "select abc"}
	m2 := types.Migration{Name: "201602220001.sql", SourceDir: "source", File: "source/201602220001.sql", MigrationType: types.MigrationTypeSingleMigration, Contents: "select def"}
	m3 := types.Migration{Name: "201602220001.sql", SourceDir: "config", File: "config/201602220001.sql", MigrationType: types.MigrationTypeSingleMigration, Contents: "select def"}
	m4 := types.Migration{Name: "201602220002.sql", SourceDir: "source", File: "source/201602220002.sql", MigrationType: types.MigrationTypeSingleMigration, Contents: "select def"}
	m5 := types.Migration{Name: "201602220003.sql", SourceDir: "tenant", File: "tenant/201602220003.sql", MigrationType: types.MigrationTypeTenantMigration, Contents: "select def"}
	return []types.Migration{m1, m2, m3, m4, m5}, nil
}

func (m *mockedDiskLoader) GetUndoMigrations(context.Context) ([]types.Migration, error) {
	return []types.Migration{}, nil
}

func (m *mockedDiskLoader) HealthCheck(context.Context) error {
	return nil
}

func newMockedDiskLoader(_ context.Context, _ *config.Config) loader.Loader {
	return &mockedDiskLoader{}
}

type mockedDiskLoaderHealthCheckError struct {
	mockedDiskLoader
}

func (m *mockedDiskLoaderHealthCheckError) HealthCheck(context.Context) error {
	return errors.New("trouble maker")
}

func newMockedDiskLoaderHealthCheckError(_ context.Context, _ *config.Config) loader.Loader {
	return &mockedDiskLoaderHealthCheckError{}
}

type mockedNotifier struct {
	returnError bool
	calls       int
}

func (m *mockedNotifier) Notify(_ context.Context, _ *types.Summary) (string, error) {
	m.calls++
	if m.returnError {
		return "", errors.New("algo salió terriblemente mal")
	}
	return "mock", nil
}

func newMockedNotifier(_ context.Context, _ *config.Config) notifications.Notifier {
	return &mockedNotifier{}
}

func newErrorMockedNotifier(_ context.Context, _ *config.Config) notifications.Notifier {
	return &mockedNotifier{returnError: true}
}

type mockedBrokenCheckSumDiskLoader struct {
}

func (m *mockedBrokenCheckSumDiskLoader) GetSourceMigrations(context.Context) ([]types.Migration, error) {
	m1 := types.Migration{Name: "201602220000.sql", SourceDir: "source", File: "source/201602220000.sql", MigrationType: types.MigrationTypeSingleMigration, Contents: "select abc", CheckSum: "xxx"}
	return []types.Migration{m1}, nil
}

func (m *mockedBrokenCheckSumDiskLoader) GetUndoMigrations(context.Context) ([]types.Migration, error) {
	return []types.Migration{}, nil
}

func (m *mockedBrokenCheckSumDiskLoader) HealthCheck(context.Context) error {
	return nil
}

func newBrokenCheckSumMockedDiskLoader(_ context.Context, _ *config.Config) loader.Loader {
	return new(mockedBrokenCheckSumDiskLoader)
}

type mockedDifferentScriptCheckSumMockedDiskLoader struct {
}

func (m *mockedDifferentScriptCheckSumMockedDiskLoader) GetSourceMigrations(context.Context) ([]types.Migration, error) {
	m1 := types.Migration{Name: "201602220000.sql", SourceDir: "source", File: "source/201602220000.sql", MigrationType: types.MigrationTypeSingleMigration, Contents: "select abc"}
	m2 := types.Migration{Name: "recreate-indexes.sql", SourceDir: "tenants-scripts", File: "tenants-scripts/recreate-indexes.sql", MigrationType: types.MigrationTypeTenantScript, Contents: "select abc", CheckSum: "sha256-1"}
	return []types.Migration{m1, m2}, nil
}

func (m *mockedDifferentScriptCheckSumMockedDiskLoader) GetUndoMigrations(context.Context) ([]types.Migration, error) {
	return []types.Migration{}, nil
}

func (m *mockedDifferentScriptCheckSumMockedDiskLoader) HealthCheck(context.Context) error {
	return nil
}

func newDifferentScriptCheckSumMockedDiskLoader(_ context.Context, _ *config.Config) loader.Loader {
	return new(mockedDifferentScriptCheckSumMockedDiskLoader)
}

type mockedConnector struct {
}

func (m *mockedConnector) Dispose() {
}

func (m *mockedConnector) AcquireLock(context.Context) error {
	return nil
}

func (m *mockedConnector) ReleaseLock(context.Context) error {
	return nil
}

func (m *mockedConnector) CreateTenant(context.Context, string, string, types.Action, []types.Migration, bool) (*types.Summary, *types.Version, error) {
	return &types.Summary{}, &types.Version{}, nil
}

func (m *mockedConnector) CreateVersion(context.Context, string, types.Action, []types.Migration, bool) (*types.Summary, *types.Version, error) {
	return &types.Summary{}, &types.Version{}, nil
}

func (m *mockedConnector) CreateVersionWithPlan(context.Context, string, types.Action, []types.PlannedMigration, int32, bool) (*types.Summary, *types.Version, error) {
	return &types.Summary{}, &types.Version{}, nil
}

func (m *mockedConnector) ExecutePlan(ctx context.Context, versionName string, action types.Action, plan []types.PlannedMigration, totalTenants int32, dryRun bool, _ db.PlanOptions) (*types.Summary, *types.Version, error) {
	return m.CreateVersionWithPlan(ctx, versionName, action, plan, totalTenants, dryRun)
}

func (m *mockedConnector) GetTenants(context.Context) ([]types.Tenant, error) {
	a := types.Tenant{Name: "a"}
	b := types.Tenant{Name: "b"}
	c := types.Tenant{Name: "c"}
	return []types.Tenant{a, b, c}, nil
}

func (m *mockedConnector) GetVersions(context.Context) ([]types.Version, error) {
	a := types.Version{ID: 12, Name: "a", Created: graphql.Time{Time: time.Now().AddDate(0, 0, -2)}}
	b := types.Version{ID: 121, Name: "bb", Created: graphql.Time{Time: time.Now().AddDate(0, 0, -1)}}
	c := types.Version{ID: 122, Name: "ccc", Created: graphql.Time{Time: time.Now()}}
	return []types.Version{a, b, c}, nil
}

func (m *mockedConnector) GetVersionsByFile(context.Context, string) ([]types.Version, error) {
	a := types.Version{ID: 12, Name: "a", Created: graphql.Time{Time: time.Now().AddDate(0, 0, -2)}}
	return []types.Version{a}, nil
}

func (m *mockedConnector) GetVersionByID(_ context.Context, ID int32) (*types.Version, error) {
	a := types.Version{ID: ID, Name: "a", Created: graphql.Time{Time: time.Now().AddDate(0, 0, -2)}}
	return &a, nil
}

func (m *mockedConnector) GetAppliedMigrations(context.Context) ([]types.DBMigration, error) {
	m1 := types.Migration{Name: "201602220000.sql", SourceDir: "source", File: "source/201602220000.sql", MigrationType: types.MigrationTypeSingleMigration, Contents: "select abc"}
	d1 := time.Date(2016, 02, 22, 16, 41, 1, 123, time.UTC)
	ms := []types.DBMigration{{Migration: m1, Schema: "source", Created: graphql.Time{Time: d1}}}
	return ms, nil
}

func (m *mockedConnector) GetDBMigrationByID(_ context.Context, ID int32) (*types.DBMigration, error) {
	mdef := types.Migration{Name: "201602220000.sql", SourceDir: "source", File: "source/201602220000.sql", MigrationType: types.MigrationTypeSingleMigration, Contents: "select abc"}
	date := time.Date(2016, 02, 22, 16, 41, 1, 123, time.UTC)
	db := types.DBMigration{Migration: mdef, ID: ID, Schema: "source", Created: graphql.Time{Time: date}}
	return &db, nil
}

func (m *mockedConnector) HealthCheck(context.Context) error {
	return nil
}

func newMockedConnector(context.Context, *config.Config) (db.Connector, error) {
	return &mockedConnector{}, nil
}

type mockedConnectorHealthCheckError struct {
	mockedConnector
}

func (m *mockedConnectorHealthCheckError) HealthCheck(context.Context) error {
	return errors.New("trouble maker")
}

func newMockedConnectorHealthCheckError(context.Context, *config.Config) (db.Connector, error) {
	return &mockedConnectorHealthCheckError{}, nil
}

type mockedDifferentScriptCheckSumMockedConnector struct {
	mockedConnector
}

func (m *mockedDifferentScriptCheckSumMockedConnector) GetAppliedMigrations(context.Context) ([]types.DBMigration, error) {
	m1 := types.Migration{Name: "201602220000.sql", SourceDir: "source", File: "source/201602220000.sql", MigrationType: types.MigrationTypeSingleMigration, Contents: "select abc"}
	d1 := time.Date(2016, 02, 22, 16, 41, 1, 123, time.UTC)
	m2 := types.Migration{Name: "recreate-indexes.sql", SourceDir: "tenants-scripts", File: "tenants-scripts/recreate-indexes.sql", MigrationType: types.MigrationTypeTenantScript, Contents: "select abc", CheckSum: "sha256-2"}
	d2 := time.Date(2016, 02, 22, 16, 41, 1, 456, time.UTC)
	ms := []types.DBMigration{{Migration: m1, Schema: "source", Created: graphql.Time{Time: d1}}, {Migration: m2, Schema: "customer1", Created: graphql.Time{Time: d2}}}
	return ms, nil
}

func newDifferentScriptCheckSumMockedConnector(context.Context, *config.Config) (db.Connector, error) {
	return &mockedDifferentScriptCheckSumMockedConnector{mockedConnector{}}, nil
}

func newNoopMetrics() types.Metrics {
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
