package coordinator

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/graph-gophers/graphql-go"
	"github.com/stretchr/testify/assert"

	"github.com/lukaszbudnik/migrator/v5/config"
	"github.com/lukaszbudnik/migrator/v5/db"
	"github.com/lukaszbudnik/migrator/v5/loader"
	"github.com/lukaszbudnik/migrator/v5/notifications"
	"github.com/lukaszbudnik/migrator/v5/types"
)

func TestComputePlanBasic(t *testing.T) {
	mdef1 := types.Migration{Name: "a", SourceDir: "a", File: "a", MigrationType: types.MigrationTypeSingleMigration}
	mdef2 := types.Migration{Name: "b", SourceDir: "b", File: "b", MigrationType: types.MigrationTypeTenantMigration}
	mdef3 := types.Migration{Name: "c", SourceDir: "c", File: "c", MigrationType: types.MigrationTypeTenantMigration}
	mdef4 := types.Migration{Name: "d", SourceDir: "d", File: "d", MigrationType: types.MigrationTypeSingleMigration}
	mdef5 := types.Migration{Name: "e", SourceDir: "e", File: "e", MigrationType: types.MigrationTypeSingleScript}
	mdef6 := types.Migration{Name: "f", SourceDir: "f", File: "f", MigrationType: types.MigrationTypeSingleScript}
	mdef7 := types.Migration{Name: "g", SourceDir: "g", File: "g", MigrationType: types.MigrationTypeTenantScript}

	diskMigrations := []types.Migration{mdef1, mdef2, mdef3, mdef4, mdef5, mdef6, mdef7}
	dbMigrations := []types.DBMigration{
		{Migration: mdef1, Schema: "a", Created: graphql.Time{Time: time.Now()}},
		{Migration: mdef2, Schema: "abc", Created: graphql.Time{Time: time.Now()}},
		{Migration: mdef2, Schema: "def", Created: graphql.Time{Time: time.Now()}},
		{Migration: mdef5, Schema: "e", Created: graphql.Time{Time: time.Now()}},
		{Migration: mdef6, Schema: "f", Created: graphql.Time{Time: time.Now()}},
		{Migration: mdef7, Schema: "abc", Created: graphql.Time{Time: time.Now()}},
		{Migration: mdef7, Schema: "def", Created: graphql.Time{Time: time.Now()}},
	}
	tenants := []types.Tenant{{Name: "abc"}, {Name: "def"}}

	c := &coordinator{}
	plan := c.computePlan(diskMigrations, dbMigrations, tenants)

	// 2 pending migrations (c for abc/def, d for d) + 3 scripts (e, f, g for abc/def)
	assert.Len(t, plan, 5)
	assert.Equal(t, "c", plan[0].Migration.File)
	assert.Equal(t, []string{"abc", "def"}, plan[0].Schemas)
	assert.Equal(t, "d", plan[1].Migration.File)
	assert.Equal(t, []string{"d"}, plan[1].Schemas)
	assert.Equal(t, "e", plan[2].Migration.File)
	assert.Equal(t, []string{"e"}, plan[2].Schemas)
	assert.Equal(t, "f", plan[3].Migration.File)
	assert.Equal(t, []string{"f"}, plan[3].Schemas)
	assert.Equal(t, "g", plan[4].Migration.File)
	assert.Equal(t, []string{"abc", "def"}, plan[4].Schemas)
}

func TestComputePlanDifferentTimestamps(t *testing.T) {
	// use case:
	// development done in parallel, 2 devs fork from main
	// dev1 adds migrations on Monday
	// dev2 adds migrations on Tuesday
	// dev2 merges and deploys his code on Tuesday
	// dev1 merges and deploys his code on Wednesday
	// migrator should detect dev1 migrations
	// previous implementation relied only on counts and such migration was not applied

	mdef1 := types.Migration{Name: "20181111", SourceDir: "tenants", File: "tenants/20181111", MigrationType: types.MigrationTypeTenantMigration}
	mdef2 := types.Migration{Name: "20181111", SourceDir: "public", File: "public/20181111", MigrationType: types.MigrationTypeSingleMigration}
	mdef3 := types.Migration{Name: "20181112", SourceDir: "public", File: "public/20181112", MigrationType: types.MigrationTypeSingleMigration}

	dev1 := types.Migration{Name: "20181119", SourceDir: "tenants", File: "tenants/20181119", MigrationType: types.MigrationTypeTenantMigration}
	dev1p1 := types.Migration{Name: "201811190", SourceDir: "public", File: "public/201811190", MigrationType: types.MigrationTypeSingleMigration}
	dev1p2 := types.Migration{Name: "20181191", SourceDir: "public", File: "public/20181191", MigrationType: types.MigrationTypeSingleMigration}

	dev2 := types.Migration{Name: "20181120", SourceDir: "tenants", File: "tenants/20181120", MigrationType: types.MigrationTypeTenantMigration}
	dev2p := types.Migration{Name: "20181120", SourceDir: "public", File: "public/20181120", MigrationType: types.MigrationTypeSingleMigration}

	diskMigrations := []types.Migration{mdef1, mdef2, mdef3, dev1, dev1p1, dev1p2, dev2, dev2p}
	dbMigrations := []types.DBMigration{
		{Migration: mdef1, Schema: "abc", Created: graphql.Time{Time: time.Now()}},
		{Migration: mdef1, Schema: "def", Created: graphql.Time{Time: time.Now()}},
		{Migration: mdef2, Schema: "public", Created: graphql.Time{Time: time.Now()}},
		{Migration: mdef3, Schema: "public", Created: graphql.Time{Time: time.Now()}},
		{Migration: dev2, Schema: "abc", Created: graphql.Time{Time: time.Now()}},
		{Migration: dev2, Schema: "def", Created: graphql.Time{Time: time.Now()}},
		{Migration: dev2p, Schema: "public", Created: graphql.Time{Time: time.Now()}},
	}
	tenants := []types.Tenant{{Name: "abc"}, {Name: "def"}}

	c := &coordinator{}
	plan := c.computePlan(diskMigrations, dbMigrations, tenants)

	assert.Len(t, plan, 3)
	assert.Equal(t, dev1.File, plan[0].Migration.File)
	assert.Equal(t, []string{"abc", "def"}, plan[0].Schemas)
	assert.Equal(t, dev1p1.File, plan[1].Migration.File)
	assert.Equal(t, []string{"public"}, plan[1].Schemas)
	assert.Equal(t, dev1p2.File, plan[2].Migration.File)
	assert.Equal(t, []string{"public"}, plan[2].Schemas)
}

func TestComputePlanLaggingAndPartiallyMigratedTenants(t *testing.T) {
	t1 := types.Migration{Name: "001.sql", SourceDir: "tenants", File: "tenants/001.sql", MigrationType: types.MigrationTypeTenantMigration}
	t2 := types.Migration{Name: "002.sql", SourceDir: "tenants", File: "tenants/002.sql", MigrationType: types.MigrationTypeTenantMigration}
	t3 := types.Migration{Name: "003.sql", SourceDir: "tenants", File: "tenants/003.sql", MigrationType: types.MigrationTypeTenantMigration}

	// abc has t1 and t2; def only has t1; xyz was inserted externally and has none
	applied := []types.DBMigration{
		{Migration: t1, Schema: "abc"},
		{Migration: t2, Schema: "abc"},
		{Migration: t1, Schema: "def"},
	}
	tenants := []types.Tenant{{Name: "abc"}, {Name: "def"}, {Name: "xyz"}}

	c := &coordinator{}
	plan := c.computePlan([]types.Migration{t1, t2, t3}, applied, tenants)

	assert.Len(t, plan, 3)
	assert.Equal(t, t1.File, plan[0].Migration.File)
	assert.Equal(t, []string{"xyz"}, plan[0].Schemas)
	assert.Equal(t, t2.File, plan[1].Migration.File)
	assert.Equal(t, []string{"def", "xyz"}, plan[1].Schemas)
	assert.Equal(t, t3.File, plan[2].Migration.File)
	assert.Equal(t, []string{"abc", "def", "xyz"}, plan[2].Schemas)
}

func TestComputePlanZeroTenants(t *testing.T) {
	s1 := types.Migration{Name: "001.sql", SourceDir: "ref", File: "ref/001.sql", MigrationType: types.MigrationTypeSingleMigration}
	t1 := types.Migration{Name: "002.sql", SourceDir: "tenants", File: "tenants/002.sql", MigrationType: types.MigrationTypeTenantMigration}
	ts1 := types.Migration{Name: "003.sql", SourceDir: "tenants-scripts", File: "tenants-scripts/003.sql", MigrationType: types.MigrationTypeTenantScript}

	c := &coordinator{}
	plan := c.computePlan([]types.Migration{s1, t1, ts1}, nil, []types.Tenant{})

	assert.Len(t, plan, 1)
	assert.Equal(t, s1.File, plan[0].Migration.File)
	assert.Equal(t, []string{"ref"}, plan[0].Schemas)
}

func TestFilterTenantMigrations(t *testing.T) {
	mdef1 := types.Migration{Name: "20181111", SourceDir: "tenants", File: "tenants/20181111", MigrationType: types.MigrationTypeTenantMigration}
	mdef2 := types.Migration{Name: "20181111", SourceDir: "public", File: "public/20181111", MigrationType: types.MigrationTypeSingleMigration}
	mdef3 := types.Migration{Name: "20181112", SourceDir: "public", File: "public/20181112", MigrationType: types.MigrationTypeSingleMigration}

	dev1 := types.Migration{Name: "20181119", SourceDir: "tenants", File: "tenants/20181119", MigrationType: types.MigrationTypeTenantMigration}
	dev1p1 := types.Migration{Name: "201811190", SourceDir: "public", File: "public/201811190", MigrationType: types.MigrationTypeSingleMigration}
	dev1p2 := types.Migration{Name: "20181191", SourceDir: "public", File: "public/20181191", MigrationType: types.MigrationTypeSingleMigration}

	dev2 := types.Migration{Name: "20181120", SourceDir: "tenants", File: "tenants/20181120", MigrationType: types.MigrationTypeTenantMigration}
	dev2p := types.Migration{Name: "20181120", SourceDir: "public", File: "public/20181120", MigrationType: types.MigrationTypeSingleMigration}

	script := types.Migration{Name: "20181120", SourceDir: "tenants-script", File: "tenants/20181120", MigrationType: types.MigrationTypeTenantScript}
	scriptp := types.Migration{Name: "20181120", SourceDir: "public-script", File: "public/20181120", MigrationType: types.MigrationTypeSingleScript}

	diskMigrations := []types.Migration{mdef1, mdef2, mdef3, dev1, dev1p1, dev1p2, dev2, dev2p, script, scriptp}

	conn, err := newMockedConnector(context.TODO(), nil)
	assert.Nil(t, err)
	coordinator := &coordinator{
		connector: conn,
		loader:    newMockedDiskLoader(context.TODO(), nil),
		notifier:  newMockedNotifier(context.TODO(), nil),
	}
	migrations := coordinator.filterTenantMigrations(diskMigrations)

	assert.Len(t, migrations, 4)

	assert.Equal(t, mdef1.File, migrations[0].File)
	assert.Equal(t, types.MigrationTypeTenantMigration, migrations[0].MigrationType)
	assert.Equal(t, dev1.File, migrations[1].File)
	assert.Equal(t, types.MigrationTypeTenantMigration, migrations[1].MigrationType)
	assert.Equal(t, dev2.File, migrations[2].File)
	assert.Equal(t, types.MigrationTypeTenantMigration, migrations[2].MigrationType)
	assert.Equal(t, script.File, migrations[3].File)
	assert.Equal(t, types.MigrationTypeTenantScript, migrations[3].MigrationType)
}

func TestVerifySourceMigrationsCheckSumsOK(t *testing.T) {
	coordinator, err := New(context.TODO(), nil, newNoopMetrics(), newMockedConnector, newMockedDiskLoader, newMockedNotifier)
	assert.Nil(t, err)
	defer coordinator.Dispose()
	verified, offendingMigrations, err := coordinator.VerifySourceMigrationsCheckSums(context.Background())
	assert.Nil(t, err)
	assert.True(t, verified)
	assert.Empty(t, offendingMigrations)
}

func TestVerifySourceMigrationsCheckSumsKO(t *testing.T) {
	coordinator, err := New(context.TODO(), nil, newNoopMetrics(), newMockedConnector, newBrokenCheckSumMockedDiskLoader, newMockedNotifier)
	assert.Nil(t, err)
	defer coordinator.Dispose()
	verified, offendingMigrations, err := coordinator.VerifySourceMigrationsCheckSums(context.Background())
	assert.Nil(t, err)
	assert.False(t, verified)
	source, err := coordinator.GetSourceMigrations(context.Background(), nil)
	assert.Nil(t, err)
	assert.Equal(t, source[0], offendingMigrations[0])
}

func TestVerifySourceMigrationsAndScriptsCheckSumsOK(t *testing.T) {
	coordinator, err := New(context.TODO(), nil, newNoopMetrics(), newDifferentScriptCheckSumMockedConnector, newDifferentScriptCheckSumMockedDiskLoader, newMockedNotifier)
	assert.Nil(t, err)
	defer coordinator.Dispose()
	verified, offendingMigrations, err := coordinator.VerifySourceMigrationsCheckSums(context.Background())
	assert.Nil(t, err)
	assert.True(t, verified)
	assert.Empty(t, offendingMigrations)
}

func TestGetTenants(t *testing.T) {
	coordinator, err := New(context.TODO(), nil, newNoopMetrics(), newMockedConnector, newMockedDiskLoader, newMockedNotifier)
	assert.Nil(t, err)
	defer coordinator.Dispose()
	tenants, err := coordinator.GetTenants(context.Background())
	assert.Nil(t, err)
	a := types.Tenant{Name: "a"}
	b := types.Tenant{Name: "b"}
	c := types.Tenant{Name: "c"}
	assert.Equal(t, []types.Tenant{a, b, c}, tenants)
}

func TestGetVersions(t *testing.T) {
	coordinator, err := New(context.TODO(), nil, newNoopMetrics(), newMockedConnector, newMockedDiskLoader, newMockedNotifier)
	assert.Nil(t, err)
	defer coordinator.Dispose()
	versions, err := coordinator.GetVersions(context.Background())
	assert.Nil(t, err)

	assert.Equal(t, int32(12), versions[0].ID)
	assert.Equal(t, int32(121), versions[1].ID)
	assert.Equal(t, int32(122), versions[2].ID)
}

func TestGetVersionByID(t *testing.T) {
	coordinator, err := New(context.TODO(), nil, newNoopMetrics(), newMockedConnector, newMockedDiskLoader, newMockedNotifier)
	assert.Nil(t, err)
	defer coordinator.Dispose()
	version, _ := coordinator.GetVersionByID(context.Background(), 123)

	assert.Equal(t, int32(123), version.ID)
}

func TestGetVersionsByFile(t *testing.T) {
	coordinator, err := New(context.TODO(), nil, newNoopMetrics(), newMockedConnector, newMockedDiskLoader, newMockedNotifier)
	assert.Nil(t, err)
	defer coordinator.Dispose()
	versions, err := coordinator.GetVersionsByFile(context.Background(), "tenants/abc.sql")
	assert.Nil(t, err)

	assert.Equal(t, int32(12), versions[0].ID)
}

func TestGetMigrationByID(t *testing.T) {
	coordinator, err := New(context.TODO(), nil, newNoopMetrics(), newMockedConnector, newMockedDiskLoader, newMockedNotifier)
	assert.Nil(t, err)
	defer coordinator.Dispose()
	migration, _ := coordinator.GetDBMigrationByID(context.Background(), 456)

	assert.Equal(t, int32(456), migration.ID)
}

func TestGetSourceMigrationByFile(t *testing.T) {
	coordinator, err := New(context.TODO(), nil, newNoopMetrics(), newMockedConnector, newMockedDiskLoader, newErrorMockedNotifier)
	assert.Nil(t, err)
	defer coordinator.Dispose()
	file := "source/201602220001.sql"
	migration, err := coordinator.GetSourceMigrationByFile(context.Background(), file)
	assert.Nil(t, err)
	assert.Equal(t, file, migration.File)
}

func TestGetSourceMigrationByFileNotFound(t *testing.T) {
	coordinator, err := New(context.TODO(), nil, newNoopMetrics(), newMockedConnector, newMockedDiskLoader, newErrorMockedNotifier)
	assert.Nil(t, err)
	defer coordinator.Dispose()
	file := "xyz/201602220001.sql"
	_, err = coordinator.GetSourceMigrationByFile(context.Background(), file)
	assert.ErrorIs(t, err, types.ErrNotFound)
	assert.Contains(t, err.Error(), "xyz/201602220001.sql")
}

func TestGetSourceMigrationsFilterMigrationType(t *testing.T) {
	coordinator, err := New(context.TODO(), nil, newNoopMetrics(), newMockedConnector, newMockedDiskLoader, newErrorMockedNotifier)
	assert.Nil(t, err)
	defer coordinator.Dispose()
	migrationType := types.MigrationTypeSingleMigration
	filters := SourceMigrationFilters{
		MigrationType: &migrationType,
	}
	migrations, err := coordinator.GetSourceMigrations(context.Background(), &filters)
	assert.Nil(t, err)
	assert.True(t, len(migrations) == 4)
}

func TestGetSourceMigrationsFilterMigrationTypeSourceDir(t *testing.T) {
	coordinator, err := New(context.TODO(), nil, newNoopMetrics(), newMockedConnector, newMockedDiskLoader, newErrorMockedNotifier)
	assert.Nil(t, err)
	defer coordinator.Dispose()
	migrationType := types.MigrationTypeSingleMigration
	sourceDir := "source"
	filters := SourceMigrationFilters{
		MigrationType: &migrationType,
		SourceDir:     &sourceDir,
	}
	migrations, err := coordinator.GetSourceMigrations(context.Background(), &filters)
	assert.Nil(t, err)
	assert.True(t, len(migrations) == 3)
}

func TestGetSourceMigrationsFilterMigrationTypeName(t *testing.T) {
	coordinator, err := New(context.TODO(), nil, newNoopMetrics(), newMockedConnector, newMockedDiskLoader, newErrorMockedNotifier)
	assert.Nil(t, err)
	defer coordinator.Dispose()
	migrationType := types.MigrationTypeSingleMigration
	name := "201602220001.sql"
	filters := SourceMigrationFilters{
		MigrationType: &migrationType,
		Name:          &name,
	}
	migrations, err := coordinator.GetSourceMigrations(context.Background(), &filters)
	assert.Nil(t, err)
	assert.True(t, len(migrations) == 2)
}

func TestGetSourceMigrationsFilterFile(t *testing.T) {
	coordinator, err := New(context.TODO(), nil, newNoopMetrics(), newMockedConnector, newMockedDiskLoader, newErrorMockedNotifier)
	assert.Nil(t, err)
	defer coordinator.Dispose()
	file := "source/201602220001.sql"
	filters := SourceMigrationFilters{
		File: &file,
	}
	migrations, err := coordinator.GetSourceMigrations(context.Background(), &filters)
	assert.Nil(t, err)
	assert.True(t, len(migrations) == 1)
}

func TestCreateVersion(t *testing.T) {
	coordinator, err := New(context.TODO(), nil, newNoopMetrics(), newMockedConnector, newMockedDiskLoader, newErrorMockedNotifier)
	assert.Nil(t, err)
	defer coordinator.Dispose()
	results, err := coordinator.CreateVersion(context.Background(), "commit-sha", types.ActionApply, false)
	assert.Nil(t, err)
	assert.NotNil(t, results)
	assert.NotNil(t, results.Summary)
	assert.NotNil(t, results.Version)
}

func TestCreateTenant(t *testing.T) {
	coordinator, err := New(context.TODO(), nil, newNoopMetrics(), newMockedConnector, newMockedDiskLoader, newErrorMockedNotifier)
	assert.Nil(t, err)
	defer coordinator.Dispose()
	results, err := coordinator.CreateTenant(context.Background(), "commit-sha", types.ActionSync, true, "NewTenant")
	assert.Nil(t, err)
	assert.NotNil(t, results)
	assert.NotNil(t, results.Summary)
	assert.NotNil(t, results.Version)
}

func TestHealthCheckDBAndLoaderOK(t *testing.T) {
	coordinator, err := New(context.TODO(), nil, newNoopMetrics(), newMockedConnector, newMockedDiskLoader, newErrorMockedNotifier)
	assert.Nil(t, err)
	defer coordinator.Dispose()
	healthResponse := coordinator.HealthCheck(context.Background())
	assert.Equal(t, types.HealthStatusUp, healthResponse.Status)
	assert.Equal(t, "DB", healthResponse.Checks[0].Name)
	assert.Equal(t, types.HealthStatusUp, healthResponse.Checks[0].Status)
	assert.Equal(t, "Loader", healthResponse.Checks[1].Name)
	assert.Equal(t, types.HealthStatusUp, healthResponse.Checks[1].Status)
}

func TestHealthCheckDBKO(t *testing.T) {
	coordinator, err := New(context.TODO(), nil, newNoopMetrics(), newMockedConnectorHealthCheckError, newMockedDiskLoader, newErrorMockedNotifier)
	assert.Nil(t, err)
	defer coordinator.Dispose()
	healthResponse := coordinator.HealthCheck(context.Background())
	assert.Equal(t, types.HealthStatusDown, healthResponse.Status)
	assert.Equal(t, "DB", healthResponse.Checks[0].Name)
	assert.Equal(t, types.HealthStatusDown, healthResponse.Checks[0].Status)
	assert.Equal(t, "Loader", healthResponse.Checks[1].Name)
	assert.Equal(t, types.HealthStatusUp, healthResponse.Checks[1].Status)
}

func TestHealthCheckLoaderKO(t *testing.T) {
	coordinator, err := New(context.TODO(), nil, newNoopMetrics(), newMockedConnector, newMockedDiskLoaderHealthCheckError, newErrorMockedNotifier)
	assert.Nil(t, err)
	defer coordinator.Dispose()
	healthResponse := coordinator.HealthCheck(context.Background())
	assert.Equal(t, types.HealthStatusDown, healthResponse.Status)
	assert.Equal(t, "DB", healthResponse.Checks[0].Name)
	assert.Equal(t, types.HealthStatusUp, healthResponse.Checks[0].Status)
	assert.Equal(t, "Loader", healthResponse.Checks[1].Name)
	assert.Equal(t, types.HealthStatusDown, healthResponse.Checks[1].Status)
}

type closerMockLoader struct {
	mockedDiskLoader
	closed int
}

func (c *closerMockLoader) Close() error {
	c.closed++
	return nil
}

func TestDisposeClosesLoaderWhenCloser(t *testing.T) {
	cl := &closerMockLoader{}
	coord, err := New(context.TODO(), nil, newNoopMetrics(), newMockedConnector, func(context.Context, *config.Config) loader.Loader {
		return cl
	}, newErrorMockedNotifier)
	assert.Nil(t, err)
	coord.Dispose()
	assert.Equal(t, 1, cl.closed)
}

type lockTrackingConnector struct {
	mockedConnector
	mu                  sync.Mutex
	events              *[]string
	acquireErr          error
	releaseErr          error
	panicOnCreateVer    bool
	panicOnCreateTenant bool
}

func (m *lockTrackingConnector) record(event string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	*m.events = append(*m.events, event)
}

func (m *lockTrackingConnector) AcquireLock(context.Context) error {
	m.record("AcquireLock")
	return m.acquireErr
}

func (m *lockTrackingConnector) ReleaseLock(context.Context) error {
	m.record("ReleaseLock")
	return m.releaseErr
}

func (m *lockTrackingConnector) GetAppliedMigrations(context.Context) ([]types.DBMigration, error) {
	m.record("GetAppliedMigrations")
	return m.mockedConnector.GetAppliedMigrations(context.Background())
}

func (m *lockTrackingConnector) CreateVersion(_ context.Context, versionName string, action types.Action, migrations []types.Migration, dryRun bool) (*types.Summary, *types.Version, error) {
	m.record("CreateVersion")
	if m.panicOnCreateVer {
		panic("boom in CreateVersion")
	}
	return m.mockedConnector.CreateVersion(context.Background(), versionName, action, migrations, dryRun)
}

func (m *lockTrackingConnector) CreateVersionWithPlan(_ context.Context, versionName string, action types.Action, plan []types.PlannedMigration, totalTenants int32, dryRun bool) (*types.Summary, *types.Version, error) {
	m.record("CreateVersion")
	if m.panicOnCreateVer {
		panic("boom in CreateVersion")
	}
	return m.mockedConnector.CreateVersionWithPlan(context.Background(), versionName, action, plan, totalTenants, dryRun)
}

func (m *lockTrackingConnector) CreateTenant(_ context.Context, tenant string, versionName string, action types.Action, migrations []types.Migration, dryRun bool) (*types.Summary, *types.Version, error) {
	m.record("CreateTenant")
	if m.panicOnCreateTenant {
		panic("boom in CreateTenant")
	}
	return m.mockedConnector.CreateTenant(context.Background(), tenant, versionName, action, migrations, dryRun)
}

type eventTrackingNotifier struct {
	events *[]string
}

func (n *eventTrackingNotifier) Notify(_ context.Context, summary *types.Summary) (string, error) {
	*n.events = append(*n.events, "Notify")
	return "ok", nil
}

func TestCreateVersionAcquiresLockBeforeDiffAndReleasesBeforeNotify(t *testing.T) {
	var events []string
	conn := &lockTrackingConnector{events: &events}
	notifier := &eventTrackingNotifier{events: &events}

	c, err := New(
		context.TODO(),
		nil,
		newNoopMetrics(),
		func(context.Context, *config.Config) (db.Connector, error) { return conn, nil },
		newMockedDiskLoader,
		func(context.Context, *config.Config) notifications.Notifier { return notifier },
	)
	assert.Nil(t, err)
	defer c.Dispose()

	results, err := c.CreateVersion(context.Background(), "v1", types.ActionApply, false)
	assert.Nil(t, err)
	assert.NotNil(t, results)
	assert.Equal(t, []string{"AcquireLock", "GetAppliedMigrations", "CreateVersion", "ReleaseLock", "Notify"}, events)
}

func TestCreateVersionAcquireLockErrorAbortsOperation(t *testing.T) {
	var events []string
	conn := &lockTrackingConnector{events: &events, acquireErr: errors.New("timed out waiting for lock")}
	notifier := &eventTrackingNotifier{events: &events}

	c, err := New(
		context.TODO(),
		nil,
		newNoopMetrics(),
		func(context.Context, *config.Config) (db.Connector, error) { return conn, nil },
		newMockedDiskLoader,
		func(context.Context, *config.Config) notifications.Notifier { return notifier },
	)
	assert.Nil(t, err)
	defer c.Dispose()

	_, err = c.CreateVersion(context.Background(), "v1", types.ActionApply, false)
	assert.EqualError(t, err, "could not acquire lock: timed out waiting for lock")
	assert.Equal(t, []string{"AcquireLock"}, events)
}

func TestCreateVersionReleasesLockOnPanic(t *testing.T) {
	var events []string
	conn := &lockTrackingConnector{events: &events, panicOnCreateVer: true}
	notifier := &eventTrackingNotifier{events: &events}

	c, err := New(
		context.TODO(),
		nil,
		newNoopMetrics(),
		func(context.Context, *config.Config) (db.Connector, error) { return conn, nil },
		newMockedDiskLoader,
		func(context.Context, *config.Config) notifications.Notifier { return notifier },
	)
	assert.Nil(t, err)
	defer c.Dispose()

	assert.PanicsWithValue(t, "boom in CreateVersion", func() {
		_, _ = c.CreateVersion(context.Background(), "v1", types.ActionApply, false)
	})
	assert.Equal(t, []string{"AcquireLock", "GetAppliedMigrations", "CreateVersion", "ReleaseLock"}, events)
}

func TestCreateTenantAcquiresAndReleasesLockInOrder(t *testing.T) {
	var events []string
	conn := &lockTrackingConnector{events: &events}
	notifier := &eventTrackingNotifier{events: &events}

	c, err := New(
		context.TODO(),
		nil,
		newNoopMetrics(),
		func(context.Context, *config.Config) (db.Connector, error) { return conn, nil },
		newMockedDiskLoader,
		func(context.Context, *config.Config) notifications.Notifier { return notifier },
	)
	assert.Nil(t, err)
	defer c.Dispose()

	results, err := c.CreateTenant(context.Background(), "v1", types.ActionApply, false, "acme")
	assert.Nil(t, err)
	assert.NotNil(t, results)
	assert.Equal(t, []string{"AcquireLock", "GetAppliedMigrations", "CreateTenant", "ReleaseLock", "Notify"}, events)
}

func TestCreateTenantAcquireLockErrorAbortsOperation(t *testing.T) {
	var events []string
	conn := &lockTrackingConnector{events: &events, acquireErr: errors.New("lock busy")}

	c, err := New(
		context.TODO(),
		nil,
		newNoopMetrics(),
		func(context.Context, *config.Config) (db.Connector, error) { return conn, nil },
		newMockedDiskLoader,
		newMockedNotifier,
	)
	assert.Nil(t, err)
	defer c.Dispose()

	_, err = c.CreateTenant(context.Background(), "v1", types.ActionApply, false, "acme")
	assert.EqualError(t, err, "could not acquire lock: lock busy")
	assert.Equal(t, []string{"AcquireLock"}, events)
}

func TestCreateTenantReleasesLockOnPanic(t *testing.T) {
	var events []string
	conn := &lockTrackingConnector{events: &events, panicOnCreateTenant: true}

	c, err := New(
		context.TODO(),
		nil,
		newNoopMetrics(),
		func(context.Context, *config.Config) (db.Connector, error) { return conn, nil },
		newMockedDiskLoader,
		newMockedNotifier,
	)
	assert.Nil(t, err)
	defer c.Dispose()

	assert.PanicsWithValue(t, "boom in CreateTenant", func() {
		_, _ = c.CreateTenant(context.Background(), "v1", types.ActionApply, false, "acme")
	})
	assert.Equal(t, []string{"AcquireLock", "GetAppliedMigrations", "CreateTenant", "ReleaseLock"}, events)
}

type sharedInMemoryDB struct {
	lock    sync.Mutex
	stateMu sync.Mutex
	applied []types.DBMigration
	nextID  int32
}

type sharedInMemoryConnector struct {
	mockedConnector
	store *sharedInMemoryDB
}

func (c *sharedInMemoryConnector) AcquireLock(context.Context) error {
	c.store.lock.Lock()
	return nil
}

func (c *sharedInMemoryConnector) ReleaseLock(context.Context) error {
	c.store.lock.Unlock()
	return nil
}

func (c *sharedInMemoryConnector) GetAppliedMigrations(context.Context) ([]types.DBMigration, error) {
	c.store.stateMu.Lock()
	defer c.store.stateMu.Unlock()
	out := make([]types.DBMigration, len(c.store.applied))
	copy(out, c.store.applied)
	return out, nil
}

func (c *sharedInMemoryConnector) ExecutePlan(ctx context.Context, versionName string, action types.Action, plan []types.PlannedMigration, totalTenants int32, dryRun bool, _ db.PlanOptions) (*types.Summary, *types.Version, error) {
	return c.CreateVersionWithPlan(ctx, versionName, action, plan, totalTenants, dryRun)
}

func (c *sharedInMemoryConnector) CreateVersionWithPlan(_ context.Context, versionName string, action types.Action, plan []types.PlannedMigration, totalTenants int32, dryRun bool) (*types.Summary, *types.Version, error) {
	if len(plan) == 0 {
		return &types.Summary{Tenants: totalTenants}, nil, nil
	}
	// Simulate work while holding the DB lock so concurrent callers contend on the lock
	time.Sleep(15 * time.Millisecond)

	c.store.stateMu.Lock()
	defer c.store.stateMu.Unlock()
	c.store.nextID++
	total := int32(0)
	for _, pm := range plan {
		for _, schema := range pm.Schemas {
			c.store.applied = append(c.store.applied, types.DBMigration{Migration: pm.Migration, Schema: schema})
			total++
		}
	}
	return &types.Summary{Tenants: totalTenants, MigrationsGrandTotal: total}, &types.Version{ID: c.store.nextID, Name: versionName}, nil
}

func TestConcurrentCreateVersionAppliesEachMigrationOnce(t *testing.T) {
	store := &sharedInMemoryDB{}
	const workers = 10

	var wg sync.WaitGroup
	versionsCreated := int32(0)
	var countMu sync.Mutex

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, err := New(
				context.TODO(),
				nil,
				newNoopMetrics(),
				func(context.Context, *config.Config) (db.Connector, error) {
					return &sharedInMemoryConnector{store: store}, nil
				},
				newMockedDiskLoader,
				newMockedNotifier,
			)
			assert.Nil(t, err)
			defer c.Dispose()

			res, err := c.CreateVersion(context.Background(), "concurrent-sha", types.ActionApply, false)
			assert.Nil(t, err)
			if res.Version != nil {
				countMu.Lock()
				versionsCreated++
				countMu.Unlock()
			}
		}()
	}

	wg.Wait()

	assert.Equal(t, int32(1), versionsCreated)
	// mockedDiskLoader has 4 single migrations + 1 tenant migration * 3 tenants (a, b, c) = 7 applied records total
	assert.Len(t, store.applied, 7)
}

type dynamicLoader struct {
	migrations []types.Migration
}

func (l *dynamicLoader) GetSourceMigrations(context.Context) ([]types.Migration, error) {
	return l.migrations, nil
}

func (l *dynamicLoader) GetUndoMigrations(context.Context) ([]types.Migration, error) {
	return []types.Migration{}, nil
}

func (l *dynamicLoader) HealthCheck(context.Context) error {
	return nil
}

type recordingInMemoryConnector struct {
	mockedConnector
	tenants           []types.Tenant
	applied           []types.DBMigration
	lastAction        types.Action
	lastDryRun        bool
	lastMigrations    []types.Migration
	lastPlan          []types.PlannedMigration
	createVerCalls    int
	createTenantCalls int
	lockAcquired      int
	lockReleased      int
	nextID            int32
}

func (c *recordingInMemoryConnector) GetTenants(context.Context) ([]types.Tenant, error) {
	if c.tenants != nil {
		return c.tenants, nil
	}
	return c.mockedConnector.GetTenants(context.Background())
}

func (c *recordingInMemoryConnector) AcquireLock(context.Context) error {
	c.lockAcquired++
	return nil
}

func (c *recordingInMemoryConnector) ReleaseLock(context.Context) error {
	c.lockReleased++
	return nil
}

func (c *recordingInMemoryConnector) GetAppliedMigrations(context.Context) ([]types.DBMigration, error) {
	out := make([]types.DBMigration, len(c.applied))
	copy(out, c.applied)
	return out, nil
}

func (c *recordingInMemoryConnector) ExecutePlan(ctx context.Context, versionName string, action types.Action, plan []types.PlannedMigration, totalTenants int32, dryRun bool, _ db.PlanOptions) (*types.Summary, *types.Version, error) {
	return c.CreateVersionWithPlan(ctx, versionName, action, plan, totalTenants, dryRun)
}

func (c *recordingInMemoryConnector) CreateVersionWithPlan(_ context.Context, versionName string, action types.Action, plan []types.PlannedMigration, totalTenants int32, dryRun bool) (*types.Summary, *types.Version, error) {
	c.createVerCalls++
	c.lastAction = action
	c.lastDryRun = dryRun
	c.lastPlan = append([]types.PlannedMigration(nil), plan...)
	c.lastMigrations = make([]types.Migration, 0, len(plan))
	for _, pm := range plan {
		c.lastMigrations = append(c.lastMigrations, pm.Migration)
	}
	if len(plan) == 0 {
		return &types.Summary{Tenants: totalTenants}, nil, nil
	}
	c.nextID++
	ver := &types.Version{ID: c.nextID, Name: versionName}
	total := int32(0)
	for _, pm := range plan {
		for _, schema := range pm.Schemas {
			dbm := types.DBMigration{Migration: pm.Migration, Schema: schema}
			ver.DBMigrations = append(ver.DBMigrations, dbm)
			if !dryRun {
				c.applied = append(c.applied, dbm)
			}
			total++
		}
	}
	return &types.Summary{VersionID: ver.ID, Tenants: totalTenants, MigrationsGrandTotal: total}, ver, nil
}

func (c *recordingInMemoryConnector) CreateTenant(_ context.Context, tenant string, versionName string, action types.Action, migrations []types.Migration, dryRun bool) (*types.Summary, *types.Version, error) {
	c.createTenantCalls++
	return &types.Summary{Tenants: 1}, &types.Version{ID: 1, Name: versionName}, nil
}

func TestCreateVersionBlockedOnCheckSumMismatch(t *testing.T) {
	conn := &recordingInMemoryConnector{
		applied: []types.DBMigration{
			{
				Migration: types.Migration{
					Name:          "001.sql",
					SourceDir:     "ref",
					File:          "ref/001.sql",
					MigrationType: types.MigrationTypeSingleMigration,
					Contents:      "create table t (id int)",
					CheckSum:      "applied-sha",
				},
				Schema: "ref",
			},
		},
	}
	ldr := &dynamicLoader{
		migrations: []types.Migration{
			{
				Name:          "001.sql",
				SourceDir:     "ref",
				File:          "ref/001.sql",
				MigrationType: types.MigrationTypeSingleMigration,
				Contents:      "create table t (id int) -- tampered",
				CheckSum:      "source-sha",
			},
		},
	}

	c, err := New(
		context.TODO(),
		&config.Config{},
		newNoopMetrics(),
		func(context.Context, *config.Config) (db.Connector, error) { return conn, nil },
		func(context.Context, *config.Config) loader.Loader { return ldr },
		newMockedNotifier,
	)
	assert.Nil(t, err)
	defer c.Dispose()

	_, err = c.CreateVersion(context.Background(), "v2", types.ActionApply, false)
	assert.ErrorIs(t, err, types.ErrChecksumMismatch)
	msg := err.Error()
	assert.Contains(t, msg, "Checksum validation failed for 1 migration(s)")
	assert.Contains(t, msg, "ref/001.sql (applied: applied-sha, source: source-sha)")
	assert.Contains(t, msg, "action Repair")
	assert.Equal(t, 0, conn.createVerCalls, "connector.CreateVersion must not be called on checksum mismatch")
	assert.Equal(t, 1, conn.lockAcquired)
	assert.Equal(t, 1, conn.lockReleased, "lock must be released when checksum validation fails")
}

func TestCreateVersionBypassCheckSumValidationWhenDisabled(t *testing.T) {
	validateFalse := false
	cfg := &config.Config{ValidateCheckSums: &validateFalse}

	conn := &recordingInMemoryConnector{
		applied: []types.DBMigration{
			{
				Migration: types.Migration{
					Name:          "001.sql",
					SourceDir:     "ref",
					File:          "ref/001.sql",
					MigrationType: types.MigrationTypeSingleMigration,
					CheckSum:      "applied-sha",
				},
				Schema: "ref",
			},
		},
	}
	ldr := &dynamicLoader{
		migrations: []types.Migration{
			{
				Name:          "001.sql",
				SourceDir:     "ref",
				File:          "ref/001.sql",
				MigrationType: types.MigrationTypeSingleMigration,
				CheckSum:      "source-sha",
			},
			{
				Name:          "002.sql",
				SourceDir:     "ref",
				File:          "ref/002.sql",
				MigrationType: types.MigrationTypeSingleMigration,
				CheckSum:      "sha-002",
			},
		},
	}

	c, err := New(
		context.TODO(),
		cfg,
		newNoopMetrics(),
		func(context.Context, *config.Config) (db.Connector, error) { return conn, nil },
		func(context.Context, *config.Config) loader.Loader { return ldr },
		newMockedNotifier,
	)
	assert.Nil(t, err)
	defer c.Dispose()

	res, err := c.CreateVersion(context.Background(), "v2", types.ActionApply, false)
	assert.Nil(t, err)
	assert.NotNil(t, res.Version)
	assert.Equal(t, 1, conn.createVerCalls)
	assert.Len(t, conn.lastMigrations, 1)
	assert.Equal(t, "ref/002.sql", conn.lastMigrations[0].File)
}

func TestCreateVersionAllowsModifiedScripts(t *testing.T) {
	c, err := New(
		context.TODO(),
		&config.Config{},
		newNoopMetrics(),
		newDifferentScriptCheckSumMockedConnector,
		newDifferentScriptCheckSumMockedDiskLoader,
		newMockedNotifier,
	)
	assert.Nil(t, err)
	defer c.Dispose()

	res, err := c.CreateVersion(context.Background(), "v-scripts", types.ActionApply, false)
	assert.Nil(t, err)
	assert.NotNil(t, res)
}

func TestCreateTenantBlockedOnCheckSumMismatch(t *testing.T) {
	conn := &recordingInMemoryConnector{
		applied: []types.DBMigration{
			{
				Migration: types.Migration{
					Name:          "001.sql",
					SourceDir:     "tenants",
					File:          "tenants/001.sql",
					MigrationType: types.MigrationTypeTenantMigration,
					CheckSum:      "applied-sha",
				},
				Schema: "abc",
			},
		},
	}
	ldr := &dynamicLoader{
		migrations: []types.Migration{
			{
				Name:          "001.sql",
				SourceDir:     "tenants",
				File:          "tenants/001.sql",
				MigrationType: types.MigrationTypeTenantMigration,
				CheckSum:      "tampered-sha",
			},
		},
	}

	c, err := New(
		context.TODO(),
		&config.Config{},
		newNoopMetrics(),
		func(context.Context, *config.Config) (db.Connector, error) { return conn, nil },
		func(context.Context, *config.Config) loader.Loader { return ldr },
		newMockedNotifier,
	)
	assert.Nil(t, err)
	defer c.Dispose()

	_, err = c.CreateTenant(context.Background(), "new-tenant-ver", types.ActionApply, false, "acme")
	assert.ErrorIs(t, err, types.ErrChecksumMismatch)
	assert.Equal(t, 0, conn.createTenantCalls)
	assert.Equal(t, 1, conn.lockAcquired)
	assert.Equal(t, 1, conn.lockReleased)
}

func TestCreateTenantRejectsActionRepair(t *testing.T) {
	conn := &recordingInMemoryConnector{}
	c, err := New(
		context.TODO(),
		&config.Config{},
		newNoopMetrics(),
		func(context.Context, *config.Config) (db.Connector, error) { return conn, nil },
		newMockedDiskLoader,
		newMockedNotifier,
	)
	assert.Nil(t, err)
	defer c.Dispose()

	_, err = c.CreateTenant(context.Background(), "repair-tenant", types.ActionRepair, false, "acme")
	assert.ErrorIs(t, err, types.ErrInvalidAction)
	assert.Contains(t, err.Error(), "action Repair is not supported for createTenant")
	assert.Equal(t, 0, conn.lockAcquired)
	assert.Equal(t, 0, conn.createTenantCalls)
}

func TestCreateVersionRepairLifecycle(t *testing.T) {
	m1Applied := types.Migration{Name: "001.sql", SourceDir: "ref", File: "ref/001.sql", MigrationType: types.MigrationTypeSingleMigration, Contents: "v1", CheckSum: "sha-1"}
	m2Applied := types.Migration{Name: "002.sql", SourceDir: "ref", File: "ref/002.sql", MigrationType: types.MigrationTypeSingleMigration, Contents: "v2", CheckSum: "sha-2"}

	m1Edited := types.Migration{Name: "001.sql", SourceDir: "ref", File: "ref/001.sql", MigrationType: types.MigrationTypeSingleMigration, Contents: "v1 -- edited", CheckSum: "sha-1-edited"}
	m3Pending := types.Migration{Name: "003.sql", SourceDir: "ref", File: "ref/003.sql", MigrationType: types.MigrationTypeSingleMigration, Contents: "v3", CheckSum: "sha-3"}
	s1Script := types.Migration{Name: "script.sql", SourceDir: "ref-scripts", File: "ref-scripts/script.sql", MigrationType: types.MigrationTypeSingleScript, Contents: "refresh", CheckSum: "sha-script-new"}

	conn := &recordingInMemoryConnector{
		applied: []types.DBMigration{
			{Migration: m1Applied, Schema: "ref"},
			{Migration: m2Applied, Schema: "ref"},
			{Migration: types.Migration{Name: "script.sql", SourceDir: "ref-scripts", File: "ref-scripts/script.sql", MigrationType: types.MigrationTypeSingleScript, CheckSum: "sha-script-old"}, Schema: "ref-scripts"},
		},
	}
	ldr := &dynamicLoader{
		migrations: []types.Migration{m1Edited, m2Applied, m3Pending, s1Script},
	}

	c, err := New(
		context.TODO(),
		&config.Config{},
		newNoopMetrics(),
		func(context.Context, *config.Config) (db.Connector, error) { return conn, nil },
		func(context.Context, *config.Config) loader.Loader { return ldr },
		newMockedNotifier,
	)
	assert.Nil(t, err)
	defer c.Dispose()

	// 1. Dry-run Repair previews offending migration without modifying DB state
	dryRes, err := c.CreateVersion(context.Background(), "repair-dry", types.ActionRepair, true)
	assert.Nil(t, err)
	assert.NotNil(t, dryRes.Version)
	assert.Equal(t, types.ActionRepair, conn.lastAction)
	assert.True(t, conn.lastDryRun)
	assert.Equal(t, []types.Migration{m1Edited}, conn.lastMigrations)

	// Still invalid after dry-run
	valid, offending, err := c.VerifySourceMigrationsCheckSums(context.Background())
	assert.Nil(t, err)
	assert.False(t, valid)
	assert.Equal(t, []types.Migration{m1Edited}, offending)

	// 2. Real Repair records updated checksum ONLY for offending migration (not m2, m3, or script)
	repairRes, err := c.CreateVersion(context.Background(), "repair-1", types.ActionRepair, false)
	assert.Nil(t, err)
	assert.NotNil(t, repairRes.Version)
	assert.Equal(t, "repair-1", repairRes.Version.Name)
	assert.Equal(t, types.ActionRepair, conn.lastAction)
	assert.False(t, conn.lastDryRun)
	assert.Equal(t, []types.Migration{m1Edited}, conn.lastMigrations)

	// 3. Validation now passes!
	valid, offending, err = c.VerifySourceMigrationsCheckSums(context.Background())
	assert.Nil(t, err)
	assert.True(t, valid)
	assert.Empty(t, offending)

	// 4. Subsequent Repair is a no-op (no version created)
	noopRes, err := c.CreateVersion(context.Background(), "repair-noop", types.ActionRepair, false)
	assert.Nil(t, err)
	assert.Nil(t, noopRes.Version)
	assert.Empty(t, conn.lastMigrations)

	// 5. Subsequent Apply now succeeds and applies ONLY pending m3 and script s1
	applyRes, err := c.CreateVersion(context.Background(), "apply-v2", types.ActionApply, false)
	assert.Nil(t, err)
	assert.NotNil(t, applyRes.Version)
	assert.Equal(t, types.ActionApply, conn.lastAction)
	assert.Equal(t, []types.Migration{m3Pending, s1Script}, conn.lastMigrations)

	// 6. Editing m1 a second time is detected again against the repaired checksum
	m1EditedAgain := m1Edited
	m1EditedAgain.CheckSum = "sha-1-edited-twice"
	ldr.migrations[0] = m1EditedAgain
	valid, offending, err = c.VerifySourceMigrationsCheckSums(context.Background())
	assert.Nil(t, err)
	assert.False(t, valid)
	assert.Equal(t, []types.Migration{m1EditedAgain}, offending)
}

func TestCreateVersionLaggingTenantCatchUpAndRepairIsolation(t *testing.T) {
	t1 := types.Migration{Name: "001.sql", SourceDir: "tenants", File: "tenants/001.sql", MigrationType: types.MigrationTypeTenantMigration, Contents: "t1", CheckSum: "sha-t1"}
	t2 := types.Migration{Name: "002.sql", SourceDir: "tenants", File: "tenants/002.sql", MigrationType: types.MigrationTypeTenantMigration, Contents: "t2", CheckSum: "sha-t2"}

	// abc and def already applied t1; xyz was inserted externally and has none
	conn := &recordingInMemoryConnector{
		tenants: []types.Tenant{{Name: "abc"}, {Name: "def"}, {Name: "xyz"}},
		applied: []types.DBMigration{
			{Migration: t1, Schema: "abc"},
			{Migration: t1, Schema: "def"},
		},
	}

	// Edit t1 checksum before xyz catches up
	t1Edited := t1
	t1Edited.Contents = "t1 -- edited"
	t1Edited.CheckSum = "sha-t1-edited"

	ldr := &dynamicLoader{migrations: []types.Migration{t1Edited, t2}}

	c, err := New(
		context.TODO(),
		&config.Config{},
		newNoopMetrics(),
		func(context.Context, *config.Config) (db.Connector, error) { return conn, nil },
		func(context.Context, *config.Config) loader.Loader { return ldr },
		newMockedNotifier,
	)
	assert.Nil(t, err)
	defer c.Dispose()

	// 1. Repair must only repair abc & def (where t1 was actually applied), NOT xyz!
	repairRes, err := c.CreateVersion(context.Background(), "repair-t1", types.ActionRepair, false)
	assert.Nil(t, err)
	assert.NotNil(t, repairRes.Version)
	assert.Len(t, conn.lastPlan, 1)
	assert.Equal(t, t1Edited.File, conn.lastPlan[0].Migration.File)
	assert.Equal(t, []string{"abc", "def"}, conn.lastPlan[0].Schemas)

	// 2. Next Apply applies t1 (edited) ONLY to xyz, and t2 to abc, def, xyz!
	applyRes, err := c.CreateVersion(context.Background(), "catchup-apply", types.ActionApply, false)
	assert.Nil(t, err)
	assert.NotNil(t, applyRes.Version)
	assert.Len(t, conn.lastPlan, 2)
	assert.Equal(t, t1Edited.File, conn.lastPlan[0].Migration.File)
	assert.Equal(t, []string{"xyz"}, conn.lastPlan[0].Schemas)
	assert.Equal(t, t2.File, conn.lastPlan[1].Migration.File)
	assert.Equal(t, []string{"abc", "def", "xyz"}, conn.lastPlan[1].Schemas)

	// 3. Another external pre-populated tenant "legacy" added -> Sync records ONLY missing rows for "legacy"
	conn.tenants = append(conn.tenants, types.Tenant{Name: "legacy"})
	syncRes, err := c.CreateVersion(context.Background(), "sync-legacy", types.ActionSync, false)
	assert.Nil(t, err)
	assert.NotNil(t, syncRes.Version)
	assert.Equal(t, types.ActionSync, conn.lastAction)
	assert.Len(t, conn.lastPlan, 2)
	assert.Equal(t, []string{"legacy"}, conn.lastPlan[0].Schemas)
	assert.Equal(t, []string{"legacy"}, conn.lastPlan[1].Schemas)

	// 4. Subsequent Apply is now a no-op
	noopRes, err := c.CreateVersion(context.Background(), "noop", types.ActionApply, false)
	assert.Nil(t, err)
	assert.Nil(t, noopRes.Version)
}

type recordingMetrics struct {
	mu     sync.Mutex
	gauges map[string]float64
}

func newRecordingMetrics() *recordingMetrics {
	return &recordingMetrics{gauges: make(map[string]float64)}
}

func (m *recordingMetrics) SetGaugeValue(name string, _ []string, value float64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.gauges[name] = value
	return nil
}

func (m *recordingMetrics) AddGaugeValue(name string, _ []string, value float64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.gauges[name] += value
	return nil
}

func (m *recordingMetrics) IncrementGaugeValue(name string, _ []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.gauges[name]++
	return nil
}

type statusInMemoryConnector struct {
	recordingInMemoryConnector
	versions []types.Version
}

func (c *statusInMemoryConnector) GetVersions(context.Context) ([]types.Version, error) {
	return c.versions, nil
}

func TestGetPendingMigrationsAndFilters(t *testing.T) {
	s1 := types.Migration{Name: "001.sql", SourceDir: "ref", File: "ref/001.sql", MigrationType: types.MigrationTypeSingleMigration, Contents: "secret sql", CheckSum: "chk-s1"}
	s2 := types.Migration{Name: "002.sql", SourceDir: "ref", File: "ref/002.sql", MigrationType: types.MigrationTypeSingleMigration, Contents: "secret sql", CheckSum: "chk-s2"}
	t1 := types.Migration{Name: "001.sql", SourceDir: "tenants", File: "tenants/001.sql", MigrationType: types.MigrationTypeTenantMigration, Contents: "secret sql", CheckSum: "chk-t1"}
	t2 := types.Migration{Name: "002.sql", SourceDir: "tenants", File: "tenants/002.sql", MigrationType: types.MigrationTypeTenantMigration, Contents: "secret sql", CheckSum: "chk-t2"}
	ts := types.Migration{Name: "refresh.sql", SourceDir: "tenants-scripts", File: "tenants-scripts/refresh.sql", MigrationType: types.MigrationTypeTenantScript, Contents: "script", CheckSum: "chk-ts"}

	conn := &statusInMemoryConnector{
		recordingInMemoryConnector: recordingInMemoryConnector{
			tenants: []types.Tenant{{Name: "acme"}, {Name: "beta"}},
			applied: []types.DBMigration{
				{Migration: s1, Schema: "ref", Status: types.MigrationStatusApplied},
				{Migration: t1, Schema: "acme", Status: types.MigrationStatusApplied},
				{Migration: t2, Schema: "acme", Status: types.MigrationStatusApplied},
				{Migration: t1, Schema: "beta", Status: types.MigrationStatusApplied},
			},
		},
	}
	ldr := &dynamicLoader{migrations: []types.Migration{s1, s2, t1, t2, ts}}
	met := newRecordingMetrics()

	c, err := New(
		context.TODO(),
		&config.Config{},
		met,
		func(context.Context, *config.Config) (db.Connector, error) { return conn, nil },
		func(context.Context, *config.Config) loader.Loader { return ldr },
		newMockedNotifier,
	)
	assert.Nil(t, err)
	defer c.Dispose()

	// Unfiltered: s2 (ref), t2 (beta), ts (acme, beta) = 4 pending items; non-script pending gauge = 2
	all, err := c.GetPendingMigrations(context.Background(), nil)
	assert.Nil(t, err)
	assert.Len(t, all, 4)
	assert.Equal(t, 0, conn.lockAcquired, "pending query must be read-only and never acquire DB lock")
	assert.Equal(t, float64(2), met.gauges["pending_migrations"])

	// Filter by tenant
	beta := "beta"
	betaPending, err := c.GetPendingMigrations(context.Background(), &PendingMigrationFilters{Tenant: &beta})
	assert.Nil(t, err)
	assert.Len(t, betaPending, 2)
	assert.Equal(t, "tenants/002.sql", betaPending[0].File)
	assert.Equal(t, "beta", betaPending[0].Schema)
	assert.Equal(t, "tenants-scripts/refresh.sql", betaPending[1].File)

	// Filter by tenant + migrationType
	tm := types.MigrationTypeTenantMigration
	betaMigs, err := c.GetPendingMigrations(context.Background(), &PendingMigrationFilters{Tenant: &beta, MigrationType: &tm})
	assert.Nil(t, err)
	assert.Len(t, betaMigs, 1)
	assert.Equal(t, "tenants/002.sql", betaMigs[0].File)

	// Filter by sourceDir
	refDir := "ref"
	refPending, err := c.GetPendingMigrations(context.Background(), &PendingMigrationFilters{SourceDir: &refDir})
	assert.Nil(t, err)
	assert.Len(t, refPending, 1)
	assert.Equal(t, "ref/002.sql", refPending[0].File)
	assert.Equal(t, "ref", refPending[0].Schema)
}

func TestGetStatusOverviewFailuresResolutionAndMetrics(t *testing.T) {
	now := time.Now().UTC()
	s1 := types.Migration{Name: "001.sql", SourceDir: "ref", File: "ref/001.sql", MigrationType: types.MigrationTypeSingleMigration, CheckSum: "chk-s1"}
	t1 := types.Migration{Name: "001.sql", SourceDir: "tenants", File: "tenants/001.sql", MigrationType: types.MigrationTypeTenantMigration, CheckSum: "chk-t1"}
	t2 := types.Migration{Name: "002.sql", SourceDir: "tenants", File: "tenants/002.sql", MigrationType: types.MigrationTypeTenantMigration, CheckSum: "chk-t2"}
	// Script must NOT mark an otherwise caught-up tenant as out of date
	ts := types.Migration{Name: "script.sql", SourceDir: "tenants-scripts", File: "tenants-scripts/script.sql", MigrationType: types.MigrationTypeTenantScript, CheckSum: "chk-ts"}

	t1Mismatch := t1
	t1Mismatch.CheckSum = "old-tampered-checksum"

	conn := &statusInMemoryConnector{
		recordingInMemoryConnector: recordingInMemoryConnector{
			tenants: []types.Tenant{
				{Name: "acme"},    // up-to-date
				{Name: "beta"},    // lagging on t2
				{Name: "gamma"},   // checksum mismatch on t1
				{Name: "delta"},   // active unresolved failure on t2
				{Name: "epsilon"}, // failed on t2 in v2, then recovered in v3 -> up-to-date!
			},
			applied: []types.DBMigration{
				{ID: 1, VersionID: 1, Migration: s1, Schema: "ref", Status: types.MigrationStatusApplied},
				{ID: 2, VersionID: 1, Migration: t1, Schema: "acme", Status: types.MigrationStatusApplied},
				{ID: 3, VersionID: 2, Migration: t2, Schema: "acme", Status: types.MigrationStatusApplied},
				{ID: 4, VersionID: 1, Migration: t1, Schema: "beta", Status: types.MigrationStatusApplied},
				{ID: 5, VersionID: 1, Migration: t1Mismatch, Schema: "gamma", Status: types.MigrationStatusApplied},
				{ID: 6, VersionID: 2, Migration: t2, Schema: "gamma", Status: types.MigrationStatusApplied},
				{ID: 7, VersionID: 1, Migration: t1, Schema: "delta", Status: types.MigrationStatusApplied},
				{ID: 8, VersionID: 1, Migration: t1, Schema: "epsilon", Status: types.MigrationStatusApplied},
				{ID: 11, VersionID: 3, Migration: t2, Schema: "epsilon", Status: types.MigrationStatusApplied},
			},
		},
		versions: []types.Version{
			{
				ID:     3,
				Name:   "v3-recovery",
				Status: types.VersionStatusCompleted,
				DBMigrations: []types.DBMigration{
					{ID: 11, VersionID: 3, Migration: t2, Schema: "epsilon", Status: types.MigrationStatusApplied, Created: graphql.Time{Time: now}},
				},
			},
			{
				ID:     2,
				Name:   "v2-partial",
				Status: types.VersionStatusPartial,
				DBMigrations: []types.DBMigration{
					{ID: 3, VersionID: 2, Migration: t2, Schema: "acme", Status: types.MigrationStatusApplied, Created: graphql.Time{Time: now.Add(-time.Minute)}},
					{ID: 6, VersionID: 2, Migration: t2, Schema: "gamma", Status: types.MigrationStatusApplied, Created: graphql.Time{Time: now.Add(-time.Minute)}},
					{ID: 9, VersionID: 2, Migration: t2, Schema: "delta", Status: types.MigrationStatusFailed, Error: "ERROR: duplicate key value violates unique constraint", Created: graphql.Time{Time: now.Add(-time.Minute)}},
					{ID: 10, VersionID: 2, Migration: t2, Schema: "epsilon", Status: types.MigrationStatusFailed, Error: "transient timeout", Created: graphql.Time{Time: now.Add(-time.Minute)}},
				},
			},
			{
				ID:     1,
				Name:   "v1-init",
				Status: types.VersionStatusCompleted,
				DBMigrations: []types.DBMigration{
					{ID: 1, VersionID: 1, Migration: s1, Schema: "ref", Status: types.MigrationStatusApplied},
					{ID: 2, VersionID: 1, Migration: t1, Schema: "acme", Status: types.MigrationStatusApplied},
					{ID: 4, VersionID: 1, Migration: t1, Schema: "beta", Status: types.MigrationStatusApplied},
					{ID: 5, VersionID: 1, Migration: t1Mismatch, Schema: "gamma", Status: types.MigrationStatusApplied},
					{ID: 7, VersionID: 1, Migration: t1, Schema: "delta", Status: types.MigrationStatusApplied},
					{ID: 8, VersionID: 1, Migration: t1, Schema: "epsilon", Status: types.MigrationStatusApplied},
				},
			},
		},
	}

	ldr := &dynamicLoader{migrations: []types.Migration{s1, t1, t2, ts}}
	met := newRecordingMetrics()

	c, err := New(
		context.TODO(),
		&config.Config{},
		met,
		func(context.Context, *config.Config) (db.Connector, error) { return conn, nil },
		func(context.Context, *config.Config) loader.Loader { return ldr },
		newMockedNotifier,
	)
	assert.Nil(t, err)
	defer c.Dispose()

	status, err := c.GetStatus(context.Background(), nil)
	assert.Nil(t, err)
	assert.Equal(t, int32(5), status.TotalTenants)
	assert.Equal(t, int32(2), status.UpToDateTenants)  // acme + epsilon
	assert.Equal(t, int32(3), status.OutOfDateTenants) // beta + gamma + delta
	assert.Equal(t, int32(1), status.FailedTenants)    // delta only (epsilon recovered!)
	assert.Equal(t, int32(2), status.TotalPendingMigrations)
	assert.False(t, status.ChecksumValid)
	assert.NotNil(t, status.LastVersionID)
	assert.Equal(t, int32(3), *status.LastVersionID)
	assert.Equal(t, "v3-recovery", *status.LastVersionName)
	assert.Equal(t, types.VersionStatusCompleted, *status.LastVersionStatus)
	assert.Len(t, status.Tenants, 5)

	// acme: up to date
	assert.True(t, status.Tenants[0].UpToDate)
	assert.Equal(t, int32(2), status.Tenants[0].AppliedCount)
	assert.Equal(t, int32(0), status.Tenants[0].PendingCount)
	assert.Equal(t, int32(2), *status.Tenants[0].LastVersionID)
	assert.Nil(t, status.Tenants[0].LastFailure)

	// beta: lagging
	assert.False(t, status.Tenants[1].UpToDate)
	assert.Equal(t, int32(1), status.Tenants[1].AppliedCount)
	assert.Equal(t, int32(1), status.Tenants[1].PendingCount)
	assert.Nil(t, status.Tenants[1].LastFailure)

	// gamma: checksum mismatch
	assert.False(t, status.Tenants[2].UpToDate)
	assert.Equal(t, []string{"tenants/001.sql"}, status.Tenants[2].ChecksumMismatches)
	assert.Nil(t, status.Tenants[2].LastFailure)

	// delta: unresolved failure with exact DB error
	assert.False(t, status.Tenants[3].UpToDate)
	assert.Equal(t, int32(1), status.Tenants[3].PendingCount)
	assert.NotNil(t, status.Tenants[3].LastFailure)
	assert.Equal(t, int32(2), status.Tenants[3].LastFailure.VersionID)
	assert.Equal(t, "v2-partial", status.Tenants[3].LastFailure.VersionName)
	assert.Equal(t, "tenants/002.sql", status.Tenants[3].LastFailure.File)
	assert.Contains(t, status.Tenants[3].LastFailure.Error, "duplicate key")

	// epsilon: recovered in v3 -> lastFailure cleared!
	assert.True(t, status.Tenants[4].UpToDate)
	assert.Equal(t, int32(2), status.Tenants[4].AppliedCount)
	assert.Equal(t, int32(0), status.Tenants[4].PendingCount)
	assert.Equal(t, int32(3), *status.Tenants[4].LastVersionID)
	assert.Nil(t, status.Tenants[4].LastFailure)

	// Prometheus gauges updated accurately
	assert.Equal(t, float64(2), met.gauges["pending_migrations"])
	assert.Equal(t, float64(3), met.gauges["tenants_out_of_date"])
	assert.Equal(t, float64(1), met.gauges["tenants_failed"])

	// Tenant filter narrows Tenants list while preserving fleet overview & gauges
	delta := "delta"
	filtered, err := c.GetStatus(context.Background(), &delta)
	assert.Nil(t, err)
	assert.Equal(t, int32(5), filtered.TotalTenants)
	assert.Equal(t, int32(1), filtered.FailedTenants)
	assert.Len(t, filtered.Tenants, 1)
	assert.Equal(t, "delta", filtered.Tenants[0].Tenant)
	assert.Equal(t, float64(2), met.gauges["pending_migrations"])
	assert.Equal(t, float64(3), met.gauges["tenants_out_of_date"])
	assert.Equal(t, float64(1), met.gauges["tenants_failed"])
}

type partialErrorConnector struct {
	mockedConnector
	summary *types.Summary
	version *types.Version
	err     error
}

func (c *partialErrorConnector) ExecutePlan(context.Context, string, types.Action, []types.PlannedMigration, int32, bool, db.PlanOptions) (*types.Summary, *types.Version, error) {
	return c.summary, c.version, c.err
}

func (c *partialErrorConnector) CreateVersionWithPlan(context.Context, string, types.Action, []types.PlannedMigration, int32, bool) (*types.Summary, *types.Version, error) {
	return c.summary, c.version, c.err
}

func (c *partialErrorConnector) CreateTenant(context.Context, string, string, types.Action, []types.Migration, bool) (*types.Summary, *types.Version, error) {
	return c.summary, c.version, c.err
}

type readErrorLoader struct {
	mockedDiskLoader
	err error
}

func (l *readErrorLoader) GetSourceMigrations(context.Context) ([]types.Migration, error) {
	return nil, l.err
}

type readErrorConnector struct {
	mockedConnector
	err error
}

func (c *readErrorConnector) GetTenants(context.Context) ([]types.Tenant, error) {
	return nil, c.err
}

func (c *readErrorConnector) GetAppliedMigrations(context.Context) ([]types.DBMigration, error) {
	return nil, c.err
}

func (c *readErrorConnector) GetVersions(context.Context) ([]types.Version, error) {
	return nil, c.err
}

func TestCreateVersionPartialResultsOnErrorSuppressesMetricsAndWebhook(t *testing.T) {
	wantErr := errors.New("tenant migration failed")
	partialSummary := &types.Summary{VersionID: 7, Status: types.VersionStatusPartial, FailedTenants: 1, FailedMigrations: 1, MigrationsGrandTotal: 2}
	partialVersion := &types.Version{ID: 7, Name: "v-partial", Status: types.VersionStatusPartial}
	met := newRecordingMetrics()
	notifier := &mockedNotifier{}

	c, err := New(
		context.Background(),
		&config.Config{},
		met,
		func(context.Context, *config.Config) (db.Connector, error) {
			return &partialErrorConnector{summary: partialSummary, version: partialVersion, err: wantErr}, nil
		},
		newMockedDiskLoader,
		func(context.Context, *config.Config) notifications.Notifier { return notifier },
	)
	assert.Nil(t, err)

	res, err := c.CreateVersion(context.Background(), "v-partial", types.ActionApply, false)
	assert.ErrorIs(t, err, wantErr)
	assert.NotNil(t, res)
	assert.Equal(t, partialSummary, res.Summary)
	assert.Equal(t, partialVersion, res.Version)
	assert.Equal(t, float64(0), met.gauges["versions_created"])
	_, hasPending := met.gauges["pending_migrations"]
	_, hasOOD := met.gauges["tenants_out_of_date"]
	_, hasFailed := met.gauges["tenants_failed"]
	assert.False(t, hasPending)
	assert.False(t, hasOOD)
	assert.False(t, hasFailed)
	assert.Equal(t, 0, notifier.calls)
}

func TestCreateTenantPartialResultsOnErrorSuppressesMetricsAndWebhook(t *testing.T) {
	wantErr := errors.New("tenant setup failed")
	partialSummary := &types.Summary{VersionID: 9, Status: types.VersionStatusFailed, FailedTenants: 1, FailedMigrations: 1}
	partialVersion := &types.Version{ID: 9, Name: "t-fail", Status: types.VersionStatusFailed}
	met := newRecordingMetrics()
	notifier := &mockedNotifier{}

	c, err := New(
		context.Background(),
		&config.Config{},
		met,
		func(context.Context, *config.Config) (db.Connector, error) {
			return &partialErrorConnector{summary: partialSummary, version: partialVersion, err: wantErr}, nil
		},
		newMockedDiskLoader,
		func(context.Context, *config.Config) notifications.Notifier { return notifier },
	)
	assert.Nil(t, err)

	res, err := c.CreateTenant(context.Background(), "t-fail", types.ActionApply, false, "newtenant")
	assert.ErrorIs(t, err, wantErr)
	assert.NotNil(t, res)
	assert.Equal(t, partialSummary, res.Summary)
	assert.Equal(t, partialVersion, res.Version)
	assert.Equal(t, float64(0), met.gauges["tenants_created"])
	assert.Equal(t, float64(0), met.gauges["versions_created"])
	assert.Equal(t, 0, notifier.calls)
}

func TestCoordinatorReadErrorPropagationAndUnknownAction(t *testing.T) {
	ldrErr := errors.New("loader boom")
	connErr := errors.New("connector boom")

	cLdrErr, err := New(
		context.Background(),
		&config.Config{},
		newNoopMetrics(),
		newMockedConnector,
		func(context.Context, *config.Config) loader.Loader { return &readErrorLoader{err: ldrErr} },
		newMockedNotifier,
	)
	assert.Nil(t, err)

	_, err = cLdrErr.GetSourceMigrations(context.Background(), nil)
	assert.ErrorIs(t, err, ldrErr)
	_, err = cLdrErr.GetPendingMigrations(context.Background(), nil)
	assert.ErrorIs(t, err, ldrErr)
	_, err = cLdrErr.GetStatus(context.Background(), nil)
	assert.ErrorIs(t, err, ldrErr)
	_, _, err = cLdrErr.VerifySourceMigrationsCheckSums(context.Background())
	assert.ErrorIs(t, err, ldrErr)
	_, err = cLdrErr.CreateVersion(context.Background(), "v-unknown", types.Action(99), false)
	assert.ErrorIs(t, err, types.ErrInvalidAction)

	cConnErr, err := New(
		context.Background(),
		&config.Config{},
		newNoopMetrics(),
		func(context.Context, *config.Config) (db.Connector, error) {
			return &readErrorConnector{err: connErr}, nil
		},
		newMockedDiskLoader,
		newMockedNotifier,
	)
	assert.Nil(t, err)

	_, err = cConnErr.GetPendingMigrations(context.Background(), nil)
	assert.ErrorIs(t, err, connErr)
	_, err = cConnErr.GetStatus(context.Background(), nil)
	assert.ErrorIs(t, err, connErr)
	_, _, err = cConnErr.VerifySourceMigrationsCheckSums(context.Background())
	assert.ErrorIs(t, err, connErr)
}
