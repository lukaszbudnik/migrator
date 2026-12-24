package migrator_test

import (
	"context"
	"testing"
	"testing/fstest"

	"github.com/lukaszbudnik/migrator/config"
	"github.com/lukaszbudnik/migrator/db"
	"github.com/lukaszbudnik/migrator/loader"
	"github.com/lukaszbudnik/migrator/notifications"
	"github.com/lukaszbudnik/migrator/pkg/migrator"
	"github.com/lukaszbudnik/migrator/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type memConnector struct {
	tenants      []types.Tenant
	applied      []types.DBMigration
	versions     []types.Version
	nextVerID    int32
	nextMigID    int32
	disposed     int
	healthErr    error
	lockErr      error
	lastAction   types.Action
	lastDryRun   bool
	lastPlan     []types.PlannedMigration
	createCalled int
}

func (c *memConnector) GetTenants() ([]types.Tenant, error) { return c.tenants, nil }
func (c *memConnector) GetVersions() ([]types.Version, error) {
	return c.versions, nil
}
func (c *memConnector) GetVersionsByFile(file string) ([]types.Version, error) {
	var out []types.Version
	for _, v := range c.versions {
		for _, m := range v.DBMigrations {
			if m.File == file {
				out = append(out, v)
				break
			}
		}
	}
	return out, nil
}
func (c *memConnector) GetVersionByID(id int32) (*types.Version, error) {
	for i := range c.versions {
		if c.versions[i].ID == id {
			return &c.versions[i], nil
		}
	}
	return nil, migrator.ErrNotFound
}
func (c *memConnector) GetDBMigrationByID(id int32) (*types.DBMigration, error) {
	for i := range c.applied {
		if c.applied[i].ID == id {
			return &c.applied[i], nil
		}
	}
	return nil, migrator.ErrNotFound
}
func (c *memConnector) GetAppliedMigrations() ([]types.DBMigration, error) {
	return c.applied, nil
}
func (c *memConnector) CreateVersion(string, types.Action, []types.Migration, bool) (*types.Summary, *types.Version, error) {
	return &types.Summary{}, &types.Version{}, nil
}
func (c *memConnector) CreateVersionWithPlan(versionName string, action types.Action, plan []types.PlannedMigration, totalTenants int32, dryRun bool) (*types.Summary, *types.Version, error) {
	c.createCalled++
	c.lastAction = action
	c.lastDryRun = dryRun
	c.lastPlan = plan
	if len(plan) == 0 {
		return &types.Summary{Status: migrator.VersionStatusCompleted, Tenants: totalTenants}, nil, nil
	}
	c.nextVerID++
	ver := migrator.Version{ID: c.nextVerID, Name: versionName, Status: migrator.VersionStatusCompleted}
	var total int32
	for _, pm := range plan {
		for _, schema := range pm.Schemas {
			c.nextMigID++
			dbm := migrator.DBMigration{
				Migration: pm.Migration,
				ID:        c.nextMigID,
				VersionID: ver.ID,
				Schema:    schema,
				Status:    migrator.MigrationStatusApplied,
			}
			ver.DBMigrations = append(ver.DBMigrations, dbm)
			if !dryRun {
				c.applied = append(c.applied, dbm)
			}
			total++
		}
	}
	if !dryRun {
		c.versions = append([]types.Version{ver}, c.versions...)
	}
	return &types.Summary{
		VersionID:            ver.ID,
		Status:               migrator.VersionStatusCompleted,
		Tenants:              totalTenants,
		MigrationsGrandTotal: total,
	}, &ver, nil
}
func (c *memConnector) CreateTenant(tenant, versionName string, action types.Action, migrations []types.Migration, dryRun bool) (*types.Summary, *types.Version, error) {
	if !dryRun {
		c.tenants = append(c.tenants, types.Tenant{Name: tenant})
	}
	plan := make([]types.PlannedMigration, 0, len(migrations))
	for _, m := range migrations {
		plan = append(plan, types.PlannedMigration{Migration: m, Schemas: []string{tenant}})
	}
	return c.CreateVersionWithPlan(versionName, action, plan, 1, dryRun)
}
func (c *memConnector) AcquireLock() error { return c.lockErr }
func (c *memConnector) ReleaseLock() error { return nil }
func (c *memConnector) HealthCheck() error { return c.healthErr }
func (c *memConnector) Dispose()           { c.disposed++ }

func newTestMigrator(t *testing.T, fsys fstest.MapFS, conn *memConnector, extraOpts ...migrator.Option) *migrator.Migrator {
	t.Helper()
	cfg := &migrator.Config{
		Driver:           "postgres",
		DataSource:       "postgres://unused",
		SingleMigrations: []string{"ref"},
		TenantMigrations: []string{"tenants"},
	}
	opts := append([]migrator.Option{
		migrator.WithFS(fsys),
		migrator.WithConnectorFactory(func(context.Context, *config.Config) (db.Connector, error) {
			return conn, nil
		}),
	}, extraOpts...)
	m, err := migrator.New(context.Background(), cfg, opts...)
	require.NoError(t, err)
	return m
}

func TestConfigValidationAndHelpers(t *testing.T) {
	_, err := migrator.New(context.Background(), nil)
	assert.ErrorIs(t, err, migrator.ErrInvalidConfig)

	_, err = migrator.New(context.Background(), &migrator.Config{})
	assert.ErrorIs(t, err, migrator.ErrInvalidConfig)

	_, err = migrator.New(context.Background(), &migrator.Config{
		Driver:           "postgres",
		DataSource:       "postgres://unused",
		SingleMigrations: []string{"ref"},
	}, migrator.WithFS(nil))
	assert.ErrorIs(t, err, migrator.ErrInvalidConfig)

	_, err = migrator.New(context.Background(), &migrator.Config{
		BaseLocation:     ".",
		Driver:           "unknown",
		DataSource:       "dsn",
		SingleMigrations: []string{"ref"},
	})
	assert.ErrorIs(t, err, migrator.ErrUnsupportedDriver)

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = migrator.New(canceled, &migrator.Config{
		BaseLocation:     ".",
		Driver:           "postgres",
		DataSource:       "dsn",
		SingleMigrations: []string{"ref"},
	})
	assert.ErrorIs(t, err, context.Canceled)

	_, err = migrator.LoadConfigBytes([]byte("driver: postgres\n"))
	assert.ErrorIs(t, err, migrator.ErrInvalidConfig)

	_, err = migrator.LoadConfigFile("/nonexistent/migrator.yaml")
	assert.ErrorIs(t, err, migrator.ErrInvalidConfig)

	cfg, err := migrator.LoadConfigBytes([]byte(`
baseLocation: .
driver: postgres
dataSource: postgres://example
singleMigrations:
  - ref
`))
	require.NoError(t, err)
	assert.Equal(t, "postgres", cfg.Driver)
}

func TestMigratorDefensiveConfigCopy(t *testing.T) {
	validateTrue := true
	cfg := &migrator.Config{
		Driver:            "postgres",
		DataSource:        "postgres://unused",
		SingleMigrations:  []string{"ref"},
		ValidateCheckSums: &validateTrue,
	}
	fsys := fstest.MapFS{"ref/001.sql": {Data: []byte("select 1;")}}
	conn := &memConnector{}
	m, err := migrator.New(context.Background(), cfg, migrator.WithFS(fsys), migrator.WithConnectorFactory(func(context.Context, *config.Config) (db.Connector, error) {
		return conn, nil
	}))
	require.NoError(t, err)
	defer func() { _ = m.Close() }()

	// Mutate caller's config after construction
	cfg.SingleMigrations[0] = "mutated"
	validateTrue = false

	src, err := m.SourceMigrations(context.Background(), nil)
	require.NoError(t, err)
	require.Len(t, src, 1)
	assert.Equal(t, "ref/001.sql", src[0].File)
}

func TestMigratorServiceLifecycleAndErrors(t *testing.T) {
	ctx := context.Background()
	fsys := fstest.MapFS{
		"ref/001.sql":     {Data: []byte("create table ref.t (id int);")},
		"tenants/002.sql": {Data: []byte("create table {schema}.t (id int);")},
	}
	conn := &memConnector{tenants: []types.Tenant{{Name: "acme"}}}
	m := newTestMigrator(t, fsys, conn)

	// HealthCheck
	hr := m.HealthCheck(ctx)
	assert.Equal(t, migrator.HealthStatusUp, hr.Status)

	// SourceMigrations & SourceMigrationByFile
	srcs, err := m.SourceMigrations(ctx, nil)
	require.NoError(t, err)
	require.Len(t, srcs, 2)

	one, err := m.SourceMigrationByFile(ctx, "ref/001.sql")
	require.NoError(t, err)
	assert.Equal(t, "001.sql", one.Name)

	_, err = m.SourceMigrationByFile(ctx, "ref/missing.sql")
	assert.ErrorIs(t, err, migrator.ErrNotFound)

	// Pending before Apply
	pending, err := m.Pending(ctx, nil)
	require.NoError(t, err)
	assert.Len(t, pending, 2)

	// Apply
	res, err := m.Apply(ctx, migrator.ApplyOptions{VersionName: "v1"})
	require.NoError(t, err)
	require.NotNil(t, res.Version)
	assert.Equal(t, int32(2), res.Summary.MigrationsGrandTotal)

	// Tenants, Versions, VersionByID, DBMigrationByID
	tenants, err := m.Tenants(ctx)
	require.NoError(t, err)
	assert.Equal(t, []migrator.Tenant{{Name: "acme"}}, tenants)

	versions, err := m.Versions(ctx, nil)
	require.NoError(t, err)
	require.Len(t, versions, 1)

	f := "ref/001.sql"
	byFile, err := m.Versions(ctx, &f)
	require.NoError(t, err)
	require.Len(t, byFile, 1)

	ver, err := m.VersionByID(ctx, versions[0].ID)
	require.NoError(t, err)
	assert.Equal(t, "v1", ver.Name)

	_, err = m.VersionByID(ctx, 999)
	assert.ErrorIs(t, err, migrator.ErrNotFound)

	dbm, err := m.DBMigrationByID(ctx, ver.DBMigrations[0].ID)
	require.NoError(t, err)
	assert.Equal(t, "ref/001.sql", dbm.File)

	_, err = m.DBMigrationByID(ctx, 999)
	assert.ErrorIs(t, err, migrator.ErrNotFound)

	// Status & Validate clean
	st, err := m.Status(ctx, nil)
	require.NoError(t, err)
	assert.Equal(t, int32(1), st.TotalTenants)
	assert.Equal(t, int32(1), st.UpToDateTenants)

	val, err := m.Validate(ctx)
	require.NoError(t, err)
	assert.True(t, val.Valid)
	assert.Empty(t, val.OffendingMigrations)

	// Mutate file -> Validate detects mismatch, Apply returns ErrChecksumMismatch, Repair fixes it
	fsys["ref/001.sql"] = &fstest.MapFile{Data: []byte("create table ref.t (id int); -- edited")}
	val, err = m.Validate(ctx)
	require.NoError(t, err)
	assert.False(t, val.Valid)
	assert.Len(t, val.OffendingMigrations, 1)

	_, err = m.Apply(ctx, migrator.ApplyOptions{VersionName: "v2"})
	assert.ErrorIs(t, err, migrator.ErrChecksumMismatch)

	_, err = m.CreateTenant(ctx, "globex", migrator.ApplyOptions{VersionName: "t-err", Action: migrator.ActionRepair})
	assert.ErrorIs(t, err, migrator.ErrInvalidAction)

	_, err = m.Apply(ctx, migrator.ApplyOptions{VersionName: "repair-v1", Action: migrator.ActionRepair})
	require.NoError(t, err)

	val, err = m.Validate(ctx)
	require.NoError(t, err)
	assert.True(t, val.Valid)

	// CreateTenant
	tres, err := m.CreateTenant(ctx, "globex", migrator.ApplyOptions{VersionName: "add-globex"})
	require.NoError(t, err)
	require.NotNil(t, tres.Version)
	assert.Equal(t, int32(1), tres.Summary.MigrationsGrandTotal)

	// Canceled context
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = m.Status(canceled, nil)
	assert.ErrorIs(t, err, context.Canceled)

	// Close is idempotent and subsequent calls return ErrClosed
	require.NoError(t, m.Close())
	require.NoError(t, m.Close())
	assert.Equal(t, 1, conn.disposed)

	_, err = m.Apply(ctx, migrator.ApplyOptions{VersionName: "after-close"})
	assert.ErrorIs(t, err, migrator.ErrClosed)
	_, err = m.CreateTenant(ctx, "late", migrator.ApplyOptions{VersionName: "late"})
	assert.ErrorIs(t, err, migrator.ErrClosed)
	_, err = m.Status(ctx, nil)
	assert.ErrorIs(t, err, migrator.ErrClosed)
	_, err = m.Pending(ctx, nil)
	assert.ErrorIs(t, err, migrator.ErrClosed)
	_, err = m.Validate(ctx)
	assert.ErrorIs(t, err, migrator.ErrClosed)
	_, err = m.Tenants(ctx)
	assert.ErrorIs(t, err, migrator.ErrClosed)
	_, err = m.Versions(ctx, nil)
	assert.ErrorIs(t, err, migrator.ErrClosed)
	_, err = m.VersionByID(ctx, 1)
	assert.ErrorIs(t, err, migrator.ErrClosed)
	_, err = m.DBMigrationByID(ctx, 1)
	assert.ErrorIs(t, err, migrator.ErrClosed)
	_, err = m.SourceMigrations(ctx, nil)
	assert.ErrorIs(t, err, migrator.ErrClosed)
	_, err = m.SourceMigrationByFile(ctx, "ref/001.sql")
	assert.ErrorIs(t, err, migrator.ErrClosed)
	assert.Equal(t, migrator.HealthStatusDown, m.HealthCheck(ctx).Status)
}

type noopMetrics struct{ calls int }

func (n *noopMetrics) SetGaugeValue(string, []string, float64) error { n.calls++; return nil }
func (n *noopMetrics) AddGaugeValue(string, []string, float64) error { n.calls++; return nil }
func (n *noopMetrics) IncrementGaugeValue(string, []string) error    { n.calls++; return nil }

type staticTestLoader struct{ migrations []migrator.Migration }

func (l *staticTestLoader) GetSourceMigrations() ([]migrator.Migration, error) {
	return l.migrations, nil
}
func (l *staticTestLoader) HealthCheck() error { return nil }

type recordingNotifier struct{ count int }

func (n *recordingNotifier) Notify(*migrator.Summary) (string, error) { n.count++; return "ok", nil }

func TestMigratorOptionsAndLockErrors(t *testing.T) {
	ctx := context.Background()
	cfg := &migrator.Config{
		BaseLocation:     ".",
		Driver:           "postgres",
		DataSource:       "postgres://unused",
		SingleMigrations: []string{"ref"},
	}

	met := &noopMetrics{}
	notifier := &recordingNotifier{}
	ldr := &staticTestLoader{
		migrations: []migrator.Migration{{
			Name:          "001.sql",
			SourceDir:     "ref",
			File:          "ref/001.sql",
			MigrationType: migrator.MigrationTypeSingleMigration,
			Contents:      "select 1;",
			CheckSum:      "chk1",
		}},
	}
	conn := &memConnector{}

	m, err := migrator.New(ctx, cfg,
		migrator.WithMetrics(met),
		migrator.WithLoaderFactory(func(context.Context, *config.Config) loader.Loader { return ldr }),
		migrator.WithNotifierFactory(func(context.Context, *config.Config) notifications.Notifier { return notifier }),
		migrator.WithConnectorFactory(func(context.Context, *config.Config) (db.Connector, error) { return conn, nil }),
	)
	require.NoError(t, err)
	defer func() { _ = m.Close() }()

	_, err = m.Apply(ctx, migrator.ApplyOptions{VersionName: "v-opts"})
	require.NoError(t, err)
	assert.Equal(t, 1, notifier.count)
	assert.Greater(t, met.calls, 0)

	conn.lockErr = migrator.ErrLockTimeout
	_, err = m.Apply(ctx, migrator.ApplyOptions{VersionName: "v-timeout"})
	assert.ErrorIs(t, err, migrator.ErrLockTimeout)

	conn.lockErr = migrator.ErrLockAlreadyHeld
	_, err = m.Apply(ctx, migrator.ApplyOptions{VersionName: "v-held"})
	assert.ErrorIs(t, err, migrator.ErrLockAlreadyHeld)
}
