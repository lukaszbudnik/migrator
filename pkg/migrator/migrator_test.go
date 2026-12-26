package migrator_test

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/lukaszbudnik/migrator/v5/common"
	"github.com/lukaszbudnik/migrator/v5/config"
	"github.com/lukaszbudnik/migrator/v5/db"
	"github.com/lukaszbudnik/migrator/v5/loader"
	"github.com/lukaszbudnik/migrator/v5/notifications"
	"github.com/lukaszbudnik/migrator/v5/pkg/migrator"
	"github.com/lukaszbudnik/migrator/v5/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type ctxKey string

type memConnector struct {
	mu           sync.Mutex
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
	lastPlanOpts db.PlanOptions
	createCalled int
	lastCtxVal   any
	onApply      func(context.Context)
	onGetTenants func(context.Context)
}

func (c *memConnector) GetTenants(ctx context.Context) ([]types.Tenant, error) {
	c.mu.Lock()
	c.lastCtxVal = ctx.Value(ctxKey("req"))
	fn := c.onGetTenants
	out := append([]types.Tenant(nil), c.tenants...)
	c.mu.Unlock()
	if fn != nil {
		fn(ctx)
	}
	return out, nil
}
func (c *memConnector) GetVersions(ctx context.Context) ([]types.Version, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lastCtxVal = ctx.Value(ctxKey("req"))
	return append([]types.Version(nil), c.versions...), nil
}
func (c *memConnector) GetVersionsByFile(ctx context.Context, file string) ([]types.Version, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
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
func (c *memConnector) GetVersionByID(ctx context.Context, id int32) (*types.Version, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := range c.versions {
		if c.versions[i].ID == id {
			v := c.versions[i]
			return &v, nil
		}
	}
	return nil, migrator.ErrNotFound
}
func (c *memConnector) GetDBMigrationByID(ctx context.Context, id int32) (*types.DBMigration, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := range c.applied {
		if c.applied[i].ID == id {
			m := c.applied[i]
			return &m, nil
		}
	}
	return nil, migrator.ErrNotFound
}
func (c *memConnector) GetAppliedMigrations(ctx context.Context) ([]types.DBMigration, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	type key struct{ file, schema string }
	lastUndoneID := make(map[key]int32)
	for _, m := range c.applied {
		if m.MigrationType == types.MigrationTypeSingleScript || m.MigrationType == types.MigrationTypeTenantScript {
			continue
		}
		if m.Status == migrator.MigrationStatusUndone {
			k := key{file: m.File, schema: m.Schema}
			if m.ID > lastUndoneID[k] {
				lastUndoneID[k] = m.ID
			}
		}
	}
	var out []types.DBMigration
	for _, m := range c.applied {
		if m.MigrationType == types.MigrationTypeSingleScript || m.MigrationType == types.MigrationTypeTenantScript {
			out = append(out, m)
			continue
		}
		k := key{file: m.File, schema: m.Schema}
		if m.Status == migrator.MigrationStatusApplied && m.ID > lastUndoneID[k] {
			out = append(out, m)
		}
	}
	return out, nil
}
func (c *memConnector) CreateVersion(context.Context, string, types.Action, []types.Migration, bool) (*types.Summary, *types.Version, error) {
	return &types.Summary{}, &types.Version{}, nil
}
func (c *memConnector) ExecutePlan(ctx context.Context, versionName string, action types.Action, plan []types.PlannedMigration, totalTenants int32, dryRun bool, opts db.PlanOptions) (*types.Summary, *types.Version, error) {
	c.mu.Lock()
	c.lastPlanOpts = opts
	c.mu.Unlock()
	return c.CreateVersionWithPlan(ctx, versionName, action, plan, totalTenants, dryRun)
}
func (c *memConnector) CreateVersionWithPlan(ctx context.Context, versionName string, action types.Action, plan []types.PlannedMigration, totalTenants int32, dryRun bool) (*types.Summary, *types.Version, error) {
	c.mu.Lock()
	fn := c.onApply
	c.lastCtxVal = ctx.Value(ctxKey("req"))
	c.mu.Unlock()
	if fn != nil {
		fn(ctx)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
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
			status := migrator.MigrationStatusApplied
			if action == migrator.ActionUndo {
				status = migrator.MigrationStatusUndone
			}
			dbm := migrator.DBMigration{
				Migration: pm.Migration,
				ID:        c.nextMigID,
				VersionID: ver.ID,
				Schema:    schema,
				Status:    status,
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
func (c *memConnector) CreateTenant(ctx context.Context, tenant, versionName string, action types.Action, migrations []types.Migration, dryRun bool) (*types.Summary, *types.Version, error) {
	c.mu.Lock()
	if !dryRun {
		c.tenants = append(c.tenants, types.Tenant{Name: tenant})
	}
	c.mu.Unlock()
	plan := make([]types.PlannedMigration, 0, len(migrations))
	for _, m := range migrations {
		plan = append(plan, types.PlannedMigration{Migration: m, Schemas: []string{tenant}})
	}
	return c.CreateVersionWithPlan(ctx, versionName, action, plan, 1, dryRun)
}
func (c *memConnector) AcquireLock(context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lockErr
}
func (c *memConnector) ReleaseLock(context.Context) error { return nil }
func (c *memConnector) HealthCheck(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lastCtxVal = ctx.Value(ctxKey("req"))
	return c.healthErr
}
func (c *memConnector) Dispose() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.disposed++
}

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
		migrator.WithConnectorFactoryForTest(func(context.Context, *config.Config) (db.Connector, error) {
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

	cases := []struct {
		name string
		cfg  migrator.Config
		want string
	}{
		{name: "missing baseLocation", cfg: migrator.Config{Driver: "postgres", DataSource: "dsn", SingleMigrations: []string{"ref"}}, want: "baseLocation"},
		{name: "missing driver", cfg: migrator.Config{BaseLocation: ".", DataSource: "dsn", SingleMigrations: []string{"ref"}}, want: "driver"},
		{name: "missing dataSource", cfg: migrator.Config{BaseLocation: ".", Driver: "postgres", SingleMigrations: []string{"ref"}}, want: "dataSource"},
		{name: "missing singleMigrations", cfg: migrator.Config{BaseLocation: ".", Driver: "postgres", DataSource: "dsn"}, want: "singleMigrations"},
		{name: "invalid logLevel", cfg: migrator.Config{BaseLocation: ".", Driver: "postgres", DataSource: "dsn", SingleMigrations: []string{"ref"}, LogLevel: "TRACE"}, want: "logLevel"},
		{name: "invalid lockTimeout", cfg: migrator.Config{BaseLocation: ".", Driver: "postgres", DataSource: "dsn", SingleMigrations: []string{"ref"}, LockTimeout: "-5s"}, want: "lockTimeout"},
		{name: "invalid transactionMode", cfg: migrator.Config{BaseLocation: ".", Driver: "postgres", DataSource: "dsn", SingleMigrations: []string{"ref"}, TransactionMode: "bogus"}, want: "transactionMode"},
		{name: "invalid onTenantFailure", cfg: migrator.Config{BaseLocation: ".", Driver: "postgres", DataSource: "dsn", SingleMigrations: []string{"ref"}, OnTenantFailure: "ignore"}, want: "onTenantFailure"},
		{name: "negative tenantConcurrency", cfg: migrator.Config{BaseLocation: ".", Driver: "postgres", DataSource: "dsn", SingleMigrations: []string{"ref"}, TenantConcurrency: -1}, want: "tenantConcurrency"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfgCopy := tc.cfg
			_, err := migrator.New(context.Background(), &cfgCopy)
			require.ErrorIs(t, err, migrator.ErrInvalidConfig)
			assert.Contains(t, err.Error(), tc.want)
		})
	}

	_, err = migrator.New(context.Background(), &migrator.Config{
		Driver:           "postgres",
		DataSource:       "postgres://unused",
		SingleMigrations: []string{"ref"},
	}, migrator.WithFS(nil))
	assert.ErrorIs(t, err, migrator.ErrInvalidConfig)

	// WithFS and custom loader factory cannot both be set
	_, err = migrator.New(context.Background(), &migrator.Config{
		Driver:           "postgres",
		DataSource:       "postgres://unused",
		SingleMigrations: []string{"ref"},
	}, migrator.WithFS(fstest.MapFS{}), migrator.WithLoaderFactoryForTest(func(context.Context, *config.Config) loader.Loader {
		return &staticTestLoader{}
	}))
	assert.ErrorIs(t, err, migrator.ErrInvalidConfig)

	// Custom loader factory does NOT require BaseLocation
	m, err := migrator.New(context.Background(), &migrator.Config{
		Driver:           "postgres",
		DataSource:       "postgres://unused",
		SingleMigrations: []string{"ref"},
	},
		migrator.WithLoaderFactoryForTest(func(context.Context, *config.Config) loader.Loader { return &staticTestLoader{} }),
		migrator.WithConnectorFactoryForTest(func(context.Context, *config.Config) (db.Connector, error) { return &memConnector{}, nil }),
	)
	require.NoError(t, err)
	require.NoError(t, m.Close())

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
	m, err := migrator.New(context.Background(), cfg, migrator.WithFS(fsys), migrator.WithConnectorFactoryForTest(func(context.Context, *config.Config) (db.Connector, error) {
		return conn, nil
	}))
	require.NoError(t, err)
	defer func() { _ = m.Close() }()

	_, err = m.Apply(context.Background(), migrator.ApplyOptions{VersionName: "v1"})
	require.NoError(t, err)

	// Mutate caller's config after construction (both slice AND ValidateCheckSums pointer)
	cfg.SingleMigrations[0] = "mutated"
	validateTrue = false
	fsys["ref/001.sql"] = &fstest.MapFile{Data: []byte("select 2;")}

	src, err := m.SourceMigrations(context.Background(), nil)
	require.NoError(t, err)
	require.Len(t, src, 1)
	assert.Equal(t, "ref/001.sql", src[0].File)

	// Checksum validation MUST still be enabled despite mutating caller's validateTrue=false
	_, err = m.Apply(context.Background(), migrator.ApplyOptions{VersionName: "v2"})
	assert.ErrorIs(t, err, migrator.ErrChecksumMismatch)
}

func TestMigratorPerCallContextPropagationAndConstructorCtxIndependence(t *testing.T) {
	initCtx, initCancel := context.WithCancel(context.Background())
	fsys := fstest.MapFS{"ref/001.sql": {Data: []byte("select 1;")}}
	conn := &memConnector{}
	cfg := &migrator.Config{
		Driver:           "postgres",
		DataSource:       "postgres://unused",
		SingleMigrations: []string{"ref"},
	}
	m, err := migrator.New(initCtx, cfg, migrator.WithFS(fsys), migrator.WithConnectorFactoryForTest(func(context.Context, *config.Config) (db.Connector, error) {
		return conn, nil
	}))
	require.NoError(t, err)
	defer func() { _ = m.Close() }()

	// Cancel constructor context immediately; future calls must still succeed with their own ctx
	initCancel()

	reqCtx := context.WithValue(context.Background(), ctxKey("req"), "call-42")
	_, err = m.Tenants(reqCtx)
	require.NoError(t, err)
	assert.Equal(t, "call-42", conn.lastCtxVal)

	applyCtx := context.WithValue(context.Background(), ctxKey("req"), "apply-99")
	_, err = m.Apply(applyCtx, migrator.ApplyOptions{VersionName: "v-ctx"})
	require.NoError(t, err)
	assert.Equal(t, "apply-99", conn.lastCtxVal)

	hcCtx := context.WithValue(context.Background(), ctxKey("req"), "hc-7")
	assert.Equal(t, migrator.HealthStatusUp, m.HealthCheck(hcCtx).Status)
	assert.Equal(t, "hc-7", conn.lastCtxVal)
}

func TestMigratorConcurrentWritesSerializeAndRespectTimeout(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	conn := &memConnector{
		onApply: func(context.Context) {
			select {
			case <-entered:
			default:
				close(entered)
			}
			<-release
		},
	}
	cfg := &migrator.Config{
		Driver:           "postgres",
		DataSource:       "postgres://unused",
		SingleMigrations: []string{"ref"},
		LockTimeout:      "60ms",
	}
	fsys := fstest.MapFS{"ref/001.sql": {Data: []byte("select 1;")}}
	m, err := migrator.New(context.Background(), cfg, migrator.WithFS(fsys), migrator.WithConnectorFactoryForTest(func(context.Context, *config.Config) (db.Connector, error) {
		return conn, nil
	}))
	require.NoError(t, err)
	defer func() { _ = m.Close() }()

	firstDone := make(chan error, 1)
	go func() {
		_, err := m.Apply(context.Background(), migrator.ApplyOptions{VersionName: "w1"})
		firstDone <- err
	}()
	<-entered

	// Second writer times out with ErrLockTimeout (not ErrLockAlreadyHeld)
	_, err = m.Apply(context.Background(), migrator.ApplyOptions{VersionName: "w2-timeout"})
	assert.ErrorIs(t, err, migrator.ErrLockTimeout)

	// Third writer aborts promptly when its per-call ctx is canceled
	waitCtx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(15 * time.Millisecond)
		cancel()
	}()
	_, err = m.Apply(waitCtx, migrator.ApplyOptions{VersionName: "w3-cancel"})
	assert.ErrorIs(t, err, context.Canceled)

	// Unblock writer 1 and confirm writer 4 succeeds
	close(release)
	require.NoError(t, <-firstDone)
	_, err = m.Apply(context.Background(), migrator.ApplyOptions{VersionName: "w4-ok"})
	require.NoError(t, err)
}

func TestMigratorConcurrentCallsAndClose(t *testing.T) {
	conn := &memConnector{tenants: []types.Tenant{{Name: "acme"}}}
	fsys := fstest.MapFS{
		"ref/001.sql":     {Data: []byte("select 1;")},
		"tenants/002.sql": {Data: []byte("select 2;")},
	}
	m := newTestMigrator(t, fsys, conn)

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			ctx := context.Background()
			_, _ = m.Tenants(ctx)
			_, _ = m.Status(ctx, nil)
			_, _ = m.Pending(ctx, nil)
			_ = m.HealthCheck(ctx)
			_, _ = m.Apply(ctx, migrator.ApplyOptions{VersionName: fmt.Sprintf("v-%d", id), DryRun: true})
		}(i)
	}
	time.Sleep(5 * time.Millisecond)
	require.NoError(t, m.Close())
	wg.Wait()
	require.NoError(t, m.Close())
	assert.Equal(t, 1, conn.disposed)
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

	// Apply & ActionSync & unknown Action
	_, err = m.Apply(ctx, migrator.ApplyOptions{VersionName: "bad-action", Action: migrator.Action(99)})
	assert.ErrorIs(t, err, migrator.ErrInvalidAction)

	res, err := m.Apply(ctx, migrator.ApplyOptions{VersionName: "v1"})
	require.NoError(t, err)
	require.NotNil(t, res.Version)
	assert.Equal(t, int32(2), res.Summary.MigrationsGrandTotal)

	syncRes, err := m.Apply(ctx, migrator.ApplyOptions{VersionName: "v-sync", Action: migrator.ActionSync})
	require.NoError(t, err)
	assert.Equal(t, migrator.VersionStatusCompleted, syncRes.Summary.Status)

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
	_, err = m.Undo(ctx, migrator.UndoOptions{VersionName: "after-close"})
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

func (l *staticTestLoader) GetSourceMigrations(context.Context) ([]migrator.Migration, error) {
	return l.migrations, nil
}
func (l *staticTestLoader) GetUndoMigrations(context.Context) ([]migrator.Migration, error) {
	return nil, nil
}
func (l *staticTestLoader) HealthCheck(context.Context) error { return nil }

type recordingNotifier struct{ count int }

func (n *recordingNotifier) Notify(context.Context, *migrator.Summary) (string, error) {
	n.count++
	return "ok", nil
}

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
		migrator.WithLoaderFactoryForTest(func(context.Context, *config.Config) loader.Loader { return ldr }),
		migrator.WithNotifierFactoryForTest(func(context.Context, *config.Config) notifications.Notifier { return notifier }),
		migrator.WithConnectorFactoryForTest(func(context.Context, *config.Config) (db.Connector, error) { return conn, nil }),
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

func TestMigratorCloseWakesQueuedWritersImmediately(t *testing.T) {
	ctx := context.Background()
	cfg := &migrator.Config{
		BaseLocation:     ".",
		Driver:           "postgres",
		DataSource:       "postgres://unused",
		SingleMigrations: []string{"ref"},
		LockTimeout:      "30s",
	}

	started := make(chan struct{})
	release := make(chan struct{})
	var deadlineCaptured time.Time

	conn := &memConnector{
		onApply: func(applyCtx context.Context) {
			if d, ok := applyCtx.Value(common.LockDeadlineKey{}).(time.Time); ok {
				deadlineCaptured = d
			}
			close(started)
			<-release
		},
	}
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

	m, err := migrator.New(ctx, cfg,
		migrator.WithLoaderFactoryForTest(func(context.Context, *config.Config) loader.Loader { return ldr }),
		migrator.WithConnectorFactoryForTest(func(context.Context, *config.Config) (db.Connector, error) { return conn, nil }),
	)
	require.NoError(t, err)

	// Writer 1 enters Apply and holds writeMu + mu.RLock until release is closed.
	firstDone := make(chan error, 1)
	go func() {
		_, applyErr := m.Apply(ctx, migrator.ApplyOptions{VersionName: "w1"})
		firstDone <- applyErr
	}()
	<-started

	// Writer 2 (Apply) and Writer 3 (CreateTenant) block in acquireWriteSlot waiting on writeMu.
	w2Err := make(chan error, 1)
	w3Err := make(chan error, 1)
	go func() {
		_, err := m.Apply(ctx, migrator.ApplyOptions{VersionName: "w2"})
		w2Err <- err
	}()
	go func() {
		_, err := m.CreateTenant(ctx, "late-tenant", migrator.ApplyOptions{VersionName: "w3"})
		w3Err <- err
	}()
	time.Sleep(25 * time.Millisecond)

	// Calling Close() must wake both queued writers immediately with ErrClosed without waiting for LockTimeout or Writer 1.
	closeDone := make(chan error, 1)
	go func() {
		closeDone <- m.Close()
	}()

	select {
	case err := <-w2Err:
		assert.ErrorIs(t, err, migrator.ErrClosed)
	case <-time.After(1 * time.Second):
		t.Fatal("queued Apply writer did not wake promptly on Close()")
	}
	select {
	case err := <-w3Err:
		assert.ErrorIs(t, err, migrator.ErrClosed)
	case <-time.After(1 * time.Second):
		t.Fatal("queued CreateTenant writer did not wake promptly on Close()")
	}

	// Unblock Writer 1; Close() completes and disposes connector exactly once.
	close(release)
	require.NoError(t, <-firstDone)
	require.NoError(t, <-closeDone)

	conn.mu.Lock()
	assert.Equal(t, 1, conn.disposed)
	assert.Equal(t, 1, conn.createCalled, "queued writers must never execute after Close() begins")
	conn.mu.Unlock()
	assert.False(t, deadlineCaptured.IsZero(), "beginWrite must attach shared LockDeadlineKey to ctx")
}

func TestPkgMigratorDependencyGraphExcludesGin(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", "github.com/lukaszbudnik/migrator/v5/pkg/migrator").CombinedOutput()
	require.NoError(t, err, "go list failed: %s", string(out))
	deps := string(out)
	assert.False(t, strings.Contains(deps, "github.com/gin-gonic/gin"), "pkg/migrator must not transitively depend on gin")
	assert.False(t, strings.Contains(deps, "github.com/Depado/ginprom"), "pkg/migrator must not transitively depend on ginprom")
}

func TestMigratorUndoLifecycle(t *testing.T) {
	ctx := context.Background()
	fsys := fstest.MapFS{
		"ref/001.sql": {Data: []byte("create table ref.t (id int);")},
	}
	conn := &memConnector{}
	m, err := migrator.New(ctx, &migrator.Config{
		Driver:           "postgres",
		DataSource:       "postgres://unused",
		SingleMigrations: []string{"ref"},
	},
		migrator.WithFS(fsys),
		migrator.WithConnectorFactoryForTest(func(context.Context, *config.Config) (db.Connector, error) {
			return conn, nil
		}),
	)
	require.NoError(t, err)
	defer func() { _ = m.Close() }()

	_, err = m.Apply(ctx, migrator.ApplyOptions{VersionName: "v1"})
	require.NoError(t, err)

	// Missing .undo.sql returns ErrMissingUndoMigration
	_, err = m.Undo(ctx, migrator.UndoOptions{VersionName: "undo-missing"})
	assert.ErrorIs(t, err, migrator.ErrMissingUndoMigration)

	// Add .undo.sql and verify Undo delegates ActionUndo + ContinueOnError and makes migration pending again
	fsys["ref/001.undo.sql"] = &fstest.MapFile{Data: []byte("drop table if exists ref.t;")}
	res, err := m.Undo(ctx, migrator.UndoOptions{VersionName: "undo-v1", ContinueOnError: true})
	require.NoError(t, err)
	require.NotNil(t, res.Version)
	assert.Equal(t, migrator.ActionUndo, conn.lastAction)
	assert.True(t, conn.lastPlanOpts.ContinueOnError)
	require.Len(t, res.Version.DBMigrations, 1)
	assert.Equal(t, migrator.MigrationStatusUndone, res.Version.DBMigrations[0].Status)

	pending, err := m.Pending(ctx, nil)
	require.NoError(t, err)
	require.Len(t, pending, 1)
	assert.Equal(t, "ref/001.sql", pending[0].File)

	// Canceled context returns context.Canceled
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = m.Undo(canceled, migrator.UndoOptions{VersionName: "undo-canceled"})
	assert.ErrorIs(t, err, context.Canceled)
}
