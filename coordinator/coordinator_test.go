package coordinator

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/graph-gophers/graphql-go"
	"github.com/stretchr/testify/assert"

	"github.com/lukaszbudnik/migrator/config"
	"github.com/lukaszbudnik/migrator/db"
	"github.com/lukaszbudnik/migrator/loader"
	"github.com/lukaszbudnik/migrator/notifications"
	"github.com/lukaszbudnik/migrator/types"
)

func TestMigrationsFlattenMigrationDBs1(t *testing.T) {
	m1 := types.Migration{Name: "001.sql", SourceDir: "public", File: "public/001.sql", MigrationType: types.MigrationTypeSingleMigration}
	db1 := types.DBMigration{Migration: m1, Schema: "public", Created: graphql.Time{Time: time.Now()}}

	m2 := types.Migration{Name: "002.sql", SourceDir: "tenants", File: "tenants/002.sql", MigrationType: types.MigrationTypeTenantMigration}
	db2 := types.DBMigration{Migration: m2, Schema: "abc", Created: graphql.Time{Time: time.Now()}}

	db3 := types.DBMigration{Migration: m2, Schema: "def", Created: graphql.Time{Time: time.Now()}}

	m4 := types.Migration{Name: "003.sql", SourceDir: "ref", File: "ref/003.sql", MigrationType: types.MigrationTypeSingleMigration}
	db4 := types.DBMigration{Migration: m4, Schema: "ref", Created: graphql.Time{Time: time.Now()}}

	dbs := []types.DBMigration{db1, db2, db3, db4}

	coordinator := &coordinator{
		connector: newMockedConnector(context.TODO(), nil),
		loader:    newMockedDiskLoader(context.TODO(), nil),
		notifier:  newMockedNotifier(context.TODO(), nil),
	}
	migrations := coordinator.flattenAppliedMigrations(dbs)

	assert.Equal(t, []types.Migration{m1, m2, m4}, migrations)
}

func TestMigrationsFlattenMigrationDBs2(t *testing.T) {
	m2 := types.Migration{Name: "002.sql", SourceDir: "tenants", File: "tenants/002.sql", MigrationType: types.MigrationTypeTenantMigration}
	db2 := types.DBMigration{Migration: m2, Schema: "abc", Created: graphql.Time{Time: time.Now()}}

	db3 := types.DBMigration{Migration: m2, Schema: "def", Created: graphql.Time{Time: time.Now()}}

	m4 := types.Migration{Name: "003.sql", SourceDir: "ref", File: "ref/003.sql", MigrationType: types.MigrationTypeSingleMigration}
	db4 := types.DBMigration{Migration: m4, Schema: "ref", Created: graphql.Time{Time: time.Now()}}

	dbs := []types.DBMigration{db2, db3, db4}

	coordinator := &coordinator{}
	migrations := coordinator.flattenAppliedMigrations(dbs)

	assert.Equal(t, []types.Migration{m2, m4}, migrations)
}

func TestMigrationsFlattenMigrationDBs3(t *testing.T) {
	m1 := types.Migration{Name: "001.sql", SourceDir: "public", File: "public/001.sql", MigrationType: types.MigrationTypeSingleMigration}
	db1 := types.DBMigration{Migration: m1, Schema: "public", Created: graphql.Time{Time: time.Now()}}

	m2 := types.Migration{Name: "002.sql", SourceDir: "tenants", File: "tenants/002.sql", MigrationType: types.MigrationTypeTenantMigration}
	db2 := types.DBMigration{Migration: m2, Schema: "abc", Created: graphql.Time{Time: time.Now()}}

	db3 := types.DBMigration{Migration: m2, Schema: "def", Created: graphql.Time{Time: time.Now()}}

	m4 := types.Migration{Name: "003.sql", SourceDir: "ref", File: "ref/003.sql", MigrationType: types.MigrationTypeSingleMigration}
	db4 := types.DBMigration{Migration: m4, Schema: "ref", Created: graphql.Time{Time: time.Now()}}

	m5 := types.Migration{Name: "global-stored-procedure1.sql", SourceDir: "public", File: "public-scripts/global-stored-procedure1.sql", MigrationType: types.MigrationTypeSingleScript}
	db5 := types.DBMigration{Migration: m5, Schema: "public", Created: graphql.Time{Time: time.Now()}}

	m6 := types.Migration{Name: "global-stored-procedure2.sql", SourceDir: "public", File: "public-scripts/global-stored-procedure2sql", MigrationType: types.MigrationTypeSingleScript}
	db6 := types.DBMigration{Migration: m6, Schema: "public", Created: graphql.Time{Time: time.Now()}}

	m7 := types.Migration{Name: "002.sql", SourceDir: "tenants-scripts", File: "tenants/002.sql", MigrationType: types.MigrationTypeTenantMigration}
	db7 := types.DBMigration{Migration: m7, Schema: "abc", Created: graphql.Time{Time: time.Now()}}

	db8 := types.DBMigration{Migration: m7, Schema: "def", Created: graphql.Time{Time: time.Now()}}

	dbs := []types.DBMigration{db1, db2, db3, db4, db5, db6, db7, db8}

	coordinator := &coordinator{}
	migrations := coordinator.flattenAppliedMigrations(dbs)

	assert.Equal(t, []types.Migration{m1, m2, m4, m5, m6, m7}, migrations)
}

func TestComputeMigrationsToApply(t *testing.T) {
	mdef1 := types.Migration{Name: "a", SourceDir: "a", File: "a", MigrationType: types.MigrationTypeSingleMigration}
	mdef2 := types.Migration{Name: "b", SourceDir: "b", File: "b", MigrationType: types.MigrationTypeTenantMigration}
	mdef3 := types.Migration{Name: "c", SourceDir: "c", File: "c", MigrationType: types.MigrationTypeTenantMigration}
	mdef4 := types.Migration{Name: "d", SourceDir: "d", File: "d", MigrationType: types.MigrationTypeSingleMigration}
	mdef5 := types.Migration{Name: "e", SourceDir: "e", File: "e", MigrationType: types.MigrationTypeSingleScript}
	mdef6 := types.Migration{Name: "f", SourceDir: "f", File: "f", MigrationType: types.MigrationTypeSingleScript}
	mdef7 := types.Migration{Name: "g", SourceDir: "g", File: "g", MigrationType: types.MigrationTypeTenantScript}

	diskMigrations := []types.Migration{mdef1, mdef2, mdef3, mdef4, mdef5, mdef6, mdef7}
	dbMigrations := []types.DBMigration{{Migration: mdef1, Schema: "a", Created: graphql.Time{Time: time.Now()}}, {Migration: mdef2, Schema: "abc", Created: graphql.Time{Time: time.Now()}}, {Migration: mdef2, Schema: "def", Created: graphql.Time{Time: time.Now()}}, {Migration: mdef5, Schema: "e", Created: graphql.Time{Time: time.Now()}}, {Migration: mdef6, Schema: "f", Created: graphql.Time{Time: time.Now()}}, {Migration: mdef7, Schema: "abc", Created: graphql.Time{Time: time.Now()}}, {Migration: mdef7, Schema: "def", Created: graphql.Time{Time: time.Now()}}}

	coordinator := &coordinator{
		ctx:       context.TODO(),
		connector: newMockedConnector(context.TODO(), nil),
		loader:    newMockedDiskLoader(context.TODO(), nil),
		notifier:  newMockedNotifier(context.TODO(), nil),
	}
	migrations := coordinator.computeMigrationsToApply(diskMigrations, dbMigrations)

	// that should be 5 now...
	assert.Len(t, migrations, 5)

	// 2 migrations
	assert.Equal(t, "c", migrations[0].File)
	assert.Equal(t, "d", migrations[1].File)
	// 3 scripts
	assert.Equal(t, "e", migrations[2].File)
	assert.Equal(t, "f", migrations[3].File)
	assert.Equal(t, "g", migrations[4].File)
}

func TestComputeMigrationsToApplyDifferentTimestamps(t *testing.T) {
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
	dev1p2 := types.Migration{Name: "20181191", SourceDir: "public", File: "public/201811191", MigrationType: types.MigrationTypeSingleMigration}

	dev2 := types.Migration{Name: "20181120", SourceDir: "tenants", File: "tenants/20181120", MigrationType: types.MigrationTypeTenantMigration}
	dev2p := types.Migration{Name: "20181120", SourceDir: "public", File: "public/20181120", MigrationType: types.MigrationTypeSingleMigration}

	diskMigrations := []types.Migration{mdef1, mdef2, mdef3, dev1, dev1p1, dev1p2, dev2, dev2p}
	dbMigrations := []types.DBMigration{{Migration: mdef1, Schema: "abc", Created: graphql.Time{Time: time.Now()}}, {Migration: mdef1, Schema: "def", Created: graphql.Time{Time: time.Now()}}, {Migration: mdef2, Schema: "public", Created: graphql.Time{Time: time.Now()}}, {Migration: mdef3, Schema: "public", Created: graphql.Time{Time: time.Now()}}, {Migration: dev2, Schema: "abc", Created: graphql.Time{Time: time.Now()}}, {Migration: dev2, Schema: "def", Created: graphql.Time{Time: time.Now()}}, {Migration: dev2p, Schema: "public", Created: graphql.Time{Time: time.Now()}}}

	coordinator := &coordinator{
		ctx:       context.TODO(),
		connector: newMockedConnector(context.TODO(), nil),
		loader:    newMockedDiskLoader(context.TODO(), nil),
		notifier:  newMockedNotifier(context.TODO(), nil),
	}
	migrations := coordinator.computeMigrationsToApply(diskMigrations, dbMigrations)

	assert.Len(t, migrations, 3)

	assert.Equal(t, dev1.File, migrations[0].File)
	assert.Equal(t, dev1p1.File, migrations[1].File)
	assert.Equal(t, dev1p2.File, migrations[2].File)
}

func TestFilterTenantMigrations(t *testing.T) {
	mdef1 := types.Migration{Name: "20181111", SourceDir: "tenants", File: "tenants/20181111", MigrationType: types.MigrationTypeTenantMigration}
	mdef2 := types.Migration{Name: "20181111", SourceDir: "public", File: "public/20181111", MigrationType: types.MigrationTypeSingleMigration}
	mdef3 := types.Migration{Name: "20181112", SourceDir: "public", File: "public/20181112", MigrationType: types.MigrationTypeSingleMigration}

	dev1 := types.Migration{Name: "20181119", SourceDir: "tenants", File: "tenants/20181119", MigrationType: types.MigrationTypeTenantMigration}
	dev1p1 := types.Migration{Name: "201811190", SourceDir: "public", File: "public/201811190", MigrationType: types.MigrationTypeSingleMigration}
	dev1p2 := types.Migration{Name: "20181191", SourceDir: "public", File: "public/201811191", MigrationType: types.MigrationTypeSingleMigration}

	dev2 := types.Migration{Name: "20181120", SourceDir: "tenants", File: "tenants/20181120", MigrationType: types.MigrationTypeTenantMigration}
	dev2p := types.Migration{Name: "20181120", SourceDir: "public", File: "public/20181120", MigrationType: types.MigrationTypeSingleMigration}

	script := types.Migration{Name: "20181120", SourceDir: "tenants-script", File: "tenants/20181120", MigrationType: types.MigrationTypeTenantScript}
	scriptp := types.Migration{Name: "20181120", SourceDir: "public-script", File: "public/20181120", MigrationType: types.MigrationTypeSingleScript}

	diskMigrations := []types.Migration{mdef1, mdef2, mdef3, dev1, dev1p1, dev1p2, dev2, dev2p, script, scriptp}

	coordinator := &coordinator{
		ctx:       context.TODO(),
		connector: newMockedConnector(context.TODO(), nil),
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

func TestIntersect(t *testing.T) {
	mdef1 := types.Migration{Name: "20181111", SourceDir: "tenants", File: "tenants/20181111", MigrationType: types.MigrationTypeTenantMigration}
	mdef2 := types.Migration{Name: "20181111", SourceDir: "public", File: "public/20181111", MigrationType: types.MigrationTypeSingleMigration}
	mdef3 := types.Migration{Name: "20181112", SourceDir: "public", File: "public/20181112", MigrationType: types.MigrationTypeSingleMigration}

	dev1 := types.Migration{Name: "20181119", SourceDir: "tenants", File: "tenants/20181119", MigrationType: types.MigrationTypeTenantMigration}
	dev1p1 := types.Migration{Name: "201811190", SourceDir: "public", File: "public/201811190", MigrationType: types.MigrationTypeSingleMigration}
	dev1p2 := types.Migration{Name: "20181191", SourceDir: "public", File: "public/201811191", MigrationType: types.MigrationTypeSingleMigration}

	dev2 := types.Migration{Name: "20181120", SourceDir: "tenants", File: "tenants/20181120", MigrationType: types.MigrationTypeTenantMigration}
	dev2p := types.Migration{Name: "20181120", SourceDir: "public", File: "public/20181120", MigrationType: types.MigrationTypeSingleMigration}

	diskMigrations := []types.Migration{mdef1, mdef2, mdef3, dev1, dev1p1, dev1p2, dev2, dev2p}
	dbMigrations := []types.Migration{mdef1, mdef2, mdef3, dev2, dev2p}

	coordinator := &coordinator{}
	intersect := coordinator.intersect(diskMigrations, dbMigrations)
	assert.Len(t, intersect, 5)
	for i := range intersect {
		assert.Equal(t, intersect[i].source, intersect[i].applied)
		assert.Equal(t, intersect[i].source, dbMigrations[i])
	}
}

func TestVerifySourceMigrationsCheckSumsOK(t *testing.T) {
	coordinator := New(context.TODO(), nil, newNoopMetrics(), newMockedConnector, newMockedDiskLoader, newMockedNotifier)
	defer coordinator.Dispose()
	verified, offendingMigrations := coordinator.VerifySourceMigrationsCheckSums()
	assert.True(t, verified)
	assert.Empty(t, offendingMigrations)
}

func TestVerifySourceMigrationsCheckSumsKO(t *testing.T) {
	coordinator := New(context.TODO(), nil, newNoopMetrics(), newMockedConnector, newBrokenCheckSumMockedDiskLoader, newMockedNotifier)
	defer coordinator.Dispose()
	verified, offendingMigrations := coordinator.VerifySourceMigrationsCheckSums()
	assert.False(t, verified)
	assert.Equal(t, coordinator.GetSourceMigrations(nil)[0], offendingMigrations[0])
}

func TestVerifySourceMigrationsAndScriptsCheckSumsOK(t *testing.T) {
	coordinator := New(context.TODO(), nil, newNoopMetrics(), newDifferentScriptCheckSumMockedConnector, newDifferentScriptCheckSumMockedDiskLoader, newMockedNotifier)
	defer coordinator.Dispose()
	verified, offendingMigrations := coordinator.VerifySourceMigrationsCheckSums()
	assert.True(t, verified)
	assert.Empty(t, offendingMigrations)
}

func TestGetTenants(t *testing.T) {
	coordinator := New(context.TODO(), nil, newNoopMetrics(), newMockedConnector, newMockedDiskLoader, newMockedNotifier)
	defer coordinator.Dispose()
	tenants := coordinator.GetTenants()
	a := types.Tenant{Name: "a"}
	b := types.Tenant{Name: "b"}
	c := types.Tenant{Name: "c"}
	assert.Equal(t, []types.Tenant{a, b, c}, tenants)
}

func TestGetVersions(t *testing.T) {
	coordinator := New(context.TODO(), nil, newNoopMetrics(), newMockedConnector, newMockedDiskLoader, newMockedNotifier)
	defer coordinator.Dispose()
	versions := coordinator.GetVersions()

	assert.Equal(t, int32(12), versions[0].ID)
	assert.Equal(t, int32(121), versions[1].ID)
	assert.Equal(t, int32(122), versions[2].ID)
}

func TestGetVersionByID(t *testing.T) {
	coordinator := New(context.TODO(), nil, newNoopMetrics(), newMockedConnector, newMockedDiskLoader, newMockedNotifier)
	defer coordinator.Dispose()
	version, _ := coordinator.GetVersionByID(123)

	assert.Equal(t, int32(123), version.ID)
}

func TestGetVersionsByFile(t *testing.T) {
	coordinator := New(context.TODO(), nil, newNoopMetrics(), newMockedConnector, newMockedDiskLoader, newMockedNotifier)
	defer coordinator.Dispose()
	versions := coordinator.GetVersionsByFile("tenants/abc.sql")

	assert.Equal(t, int32(12), versions[0].ID)
}

func TestGetMigrationByID(t *testing.T) {
	coordinator := New(context.TODO(), nil, newNoopMetrics(), newMockedConnector, newMockedDiskLoader, newMockedNotifier)
	defer coordinator.Dispose()
	migration, _ := coordinator.GetDBMigrationByID(456)

	assert.Equal(t, int32(456), migration.ID)
}

func TestGetSourceMigrationByFile(t *testing.T) {
	coordinator := New(context.TODO(), nil, newNoopMetrics(), newMockedConnector, newMockedDiskLoader, newErrorMockedNotifier)
	defer coordinator.Dispose()
	file := "source/201602220001.sql"
	migration, err := coordinator.GetSourceMigrationByFile(file)
	assert.Nil(t, err)
	assert.Equal(t, file, migration.File)
}

func TestGetSourceMigrationByFileNotFound(t *testing.T) {
	coordinator := New(context.TODO(), nil, newNoopMetrics(), newMockedConnector, newMockedDiskLoader, newErrorMockedNotifier)
	defer coordinator.Dispose()
	file := "xyz/201602220001.sql"
	_, err := coordinator.GetSourceMigrationByFile(file)
	assert.NotNil(t, err)
	assert.Equal(t, "source migration not found: xyz/201602220001.sql", err.Error())
}

func TestGetSourceMigrationsFilterMigrationType(t *testing.T) {
	coordinator := New(context.TODO(), nil, newNoopMetrics(), newMockedConnector, newMockedDiskLoader, newErrorMockedNotifier)
	defer coordinator.Dispose()
	migrationType := types.MigrationTypeSingleMigration
	filters := SourceMigrationFilters{
		MigrationType: &migrationType,
	}
	migrations := coordinator.GetSourceMigrations(&filters)
	assert.True(t, len(migrations) == 4)
}

func TestGetSourceMigrationsFilterMigrationTypeSourceDir(t *testing.T) {
	coordinator := New(context.TODO(), nil, newNoopMetrics(), newMockedConnector, newMockedDiskLoader, newErrorMockedNotifier)
	defer coordinator.Dispose()
	migrationType := types.MigrationTypeSingleMigration
	sourceDir := "source"
	filters := SourceMigrationFilters{
		MigrationType: &migrationType,
		SourceDir:     &sourceDir,
	}
	migrations := coordinator.GetSourceMigrations(&filters)
	assert.True(t, len(migrations) == 3)
}

func TestGetSourceMigrationsFilterMigrationTypeName(t *testing.T) {
	coordinator := New(context.TODO(), nil, newNoopMetrics(), newMockedConnector, newMockedDiskLoader, newErrorMockedNotifier)
	defer coordinator.Dispose()
	migrationType := types.MigrationTypeSingleMigration
	name := "201602220001.sql"
	filters := SourceMigrationFilters{
		MigrationType: &migrationType,
		Name:          &name,
	}
	migrations := coordinator.GetSourceMigrations(&filters)
	assert.True(t, len(migrations) == 2)
}

func TestGetSourceMigrationsFilterFile(t *testing.T) {
	coordinator := New(context.TODO(), nil, newNoopMetrics(), newMockedConnector, newMockedDiskLoader, newErrorMockedNotifier)
	defer coordinator.Dispose()
	file := "source/201602220001.sql"
	filters := SourceMigrationFilters{
		File: &file,
	}
	migrations := coordinator.GetSourceMigrations(&filters)
	assert.True(t, len(migrations) == 1)
}

func TestCreateVersion(t *testing.T) {
	coordinator := New(context.TODO(), nil, newNoopMetrics(), newMockedConnector, newMockedDiskLoader, newErrorMockedNotifier)
	defer coordinator.Dispose()
	results := coordinator.CreateVersion("commit-sha", types.ActionApply, false)
	assert.NotNil(t, results)
	assert.NotNil(t, results.Summary)
	assert.NotNil(t, results.Version)
}

func TestCreateTenant(t *testing.T) {
	coordinator := New(context.TODO(), nil, newNoopMetrics(), newMockedConnector, newMockedDiskLoader, newErrorMockedNotifier)
	defer coordinator.Dispose()
	results := coordinator.CreateTenant("commit-sha", types.ActionSync, true, "NewTenant")
	assert.NotNil(t, results)
	assert.NotNil(t, results.Summary)
	assert.NotNil(t, results.Version)
}

func TestHealthCheckDBAndLoaderOK(t *testing.T) {
	coordinator := New(context.TODO(), nil, newNoopMetrics(), newMockedConnector, newMockedDiskLoader, newErrorMockedNotifier)
	defer coordinator.Dispose()
	healthResponse := coordinator.HealthCheck()
	assert.Equal(t, types.HealthStatusUp, healthResponse.Status)
	assert.Equal(t, "DB", healthResponse.Checks[0].Name)
	assert.Equal(t, types.HealthStatusUp, healthResponse.Checks[0].Status)
	assert.Equal(t, "Loader", healthResponse.Checks[1].Name)
	assert.Equal(t, types.HealthStatusUp, healthResponse.Checks[1].Status)
}

func TestHealthCheckDBKO(t *testing.T) {
	coordinator := New(context.TODO(), nil, newNoopMetrics(), newMockedConnectorHealthCheckError, newMockedDiskLoader, newErrorMockedNotifier)
	defer coordinator.Dispose()
	healthResponse := coordinator.HealthCheck()
	assert.Equal(t, types.HealthStatusDown, healthResponse.Status)
	assert.Equal(t, "DB", healthResponse.Checks[0].Name)
	assert.Equal(t, types.HealthStatusDown, healthResponse.Checks[0].Status)
	assert.Equal(t, "Loader", healthResponse.Checks[1].Name)
	assert.Equal(t, types.HealthStatusUp, healthResponse.Checks[1].Status)
}

func TestHealthCheckLoaderKO(t *testing.T) {
	coordinator := New(context.TODO(), nil, newNoopMetrics(), newMockedConnector, newMockedDiskLoaderHealthCheckError, newErrorMockedNotifier)
	defer coordinator.Dispose()
	healthResponse := coordinator.HealthCheck()
	assert.Equal(t, types.HealthStatusDown, healthResponse.Status)
	assert.Equal(t, "DB", healthResponse.Checks[0].Name)
	assert.Equal(t, types.HealthStatusUp, healthResponse.Checks[0].Status)
	assert.Equal(t, "Loader", healthResponse.Checks[1].Name)
	assert.Equal(t, types.HealthStatusDown, healthResponse.Checks[1].Status)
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

func (m *lockTrackingConnector) AcquireLock() error {
	m.record("AcquireLock")
	return m.acquireErr
}

func (m *lockTrackingConnector) ReleaseLock() error {
	m.record("ReleaseLock")
	return m.releaseErr
}

func (m *lockTrackingConnector) GetAppliedMigrations() []types.DBMigration {
	m.record("GetAppliedMigrations")
	return m.mockedConnector.GetAppliedMigrations()
}

func (m *lockTrackingConnector) CreateVersion(versionName string, action types.Action, migrations []types.Migration, dryRun bool) (*types.Summary, *types.Version) {
	m.record("CreateVersion")
	if m.panicOnCreateVer {
		panic("boom in CreateVersion")
	}
	return m.mockedConnector.CreateVersion(versionName, action, migrations, dryRun)
}

func (m *lockTrackingConnector) CreateTenant(tenant string, versionName string, action types.Action, migrations []types.Migration, dryRun bool) (*types.Summary, *types.Version) {
	m.record("CreateTenant")
	if m.panicOnCreateTenant {
		panic("boom in CreateTenant")
	}
	return m.mockedConnector.CreateTenant(tenant, versionName, action, migrations, dryRun)
}

type eventTrackingNotifier struct {
	events *[]string
}

func (n *eventTrackingNotifier) Notify(summary *types.Summary) (string, error) {
	*n.events = append(*n.events, "Notify")
	return "ok", nil
}

func TestCreateVersionAcquiresLockBeforeDiffAndReleasesBeforeNotify(t *testing.T) {
	var events []string
	conn := &lockTrackingConnector{events: &events}
	notifier := &eventTrackingNotifier{events: &events}

	c := New(
		context.TODO(),
		nil,
		newNoopMetrics(),
		func(context.Context, *config.Config) db.Connector { return conn },
		newMockedDiskLoader,
		func(context.Context, *config.Config) notifications.Notifier { return notifier },
	)
	defer c.Dispose()

	results := c.CreateVersion("v1", types.ActionApply, false)
	assert.NotNil(t, results)
	assert.Equal(t, []string{"AcquireLock", "GetAppliedMigrations", "CreateVersion", "ReleaseLock", "Notify"}, events)
}

func TestCreateVersionAcquireLockErrorAbortsOperation(t *testing.T) {
	var events []string
	conn := &lockTrackingConnector{events: &events, acquireErr: errors.New("timed out waiting for lock")}
	notifier := &eventTrackingNotifier{events: &events}

	c := New(
		context.TODO(),
		nil,
		newNoopMetrics(),
		func(context.Context, *config.Config) db.Connector { return conn },
		newMockedDiskLoader,
		func(context.Context, *config.Config) notifications.Notifier { return notifier },
	)
	defer c.Dispose()

	assert.PanicsWithValue(t, "Could not acquire lock: timed out waiting for lock", func() {
		c.CreateVersion("v1", types.ActionApply, false)
	})
	assert.Equal(t, []string{"AcquireLock"}, events)
}

func TestCreateVersionReleasesLockOnPanic(t *testing.T) {
	var events []string
	conn := &lockTrackingConnector{events: &events, panicOnCreateVer: true}
	notifier := &eventTrackingNotifier{events: &events}

	c := New(
		context.TODO(),
		nil,
		newNoopMetrics(),
		func(context.Context, *config.Config) db.Connector { return conn },
		newMockedDiskLoader,
		func(context.Context, *config.Config) notifications.Notifier { return notifier },
	)
	defer c.Dispose()

	assert.PanicsWithValue(t, "boom in CreateVersion", func() {
		c.CreateVersion("v1", types.ActionApply, false)
	})
	assert.Equal(t, []string{"AcquireLock", "GetAppliedMigrations", "CreateVersion", "ReleaseLock"}, events)
}

func TestCreateTenantAcquiresAndReleasesLockInOrder(t *testing.T) {
	var events []string
	conn := &lockTrackingConnector{events: &events}
	notifier := &eventTrackingNotifier{events: &events}

	c := New(
		context.TODO(),
		nil,
		newNoopMetrics(),
		func(context.Context, *config.Config) db.Connector { return conn },
		newMockedDiskLoader,
		func(context.Context, *config.Config) notifications.Notifier { return notifier },
	)
	defer c.Dispose()

	results := c.CreateTenant("v1", types.ActionApply, false, "acme")
	assert.NotNil(t, results)
	assert.Equal(t, []string{"AcquireLock", "GetAppliedMigrations", "CreateTenant", "ReleaseLock", "Notify"}, events)
}

func TestCreateTenantAcquireLockErrorAbortsOperation(t *testing.T) {
	var events []string
	conn := &lockTrackingConnector{events: &events, acquireErr: errors.New("lock busy")}

	c := New(
		context.TODO(),
		nil,
		newNoopMetrics(),
		func(context.Context, *config.Config) db.Connector { return conn },
		newMockedDiskLoader,
		newMockedNotifier,
	)
	defer c.Dispose()

	assert.PanicsWithValue(t, "Could not acquire lock: lock busy", func() {
		c.CreateTenant("v1", types.ActionApply, false, "acme")
	})
	assert.Equal(t, []string{"AcquireLock"}, events)
}

func TestCreateTenantReleasesLockOnPanic(t *testing.T) {
	var events []string
	conn := &lockTrackingConnector{events: &events, panicOnCreateTenant: true}

	c := New(
		context.TODO(),
		nil,
		newNoopMetrics(),
		func(context.Context, *config.Config) db.Connector { return conn },
		newMockedDiskLoader,
		newMockedNotifier,
	)
	defer c.Dispose()

	assert.PanicsWithValue(t, "boom in CreateTenant", func() {
		c.CreateTenant("v1", types.ActionApply, false, "acme")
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

func (c *sharedInMemoryConnector) AcquireLock() error {
	c.store.lock.Lock()
	return nil
}

func (c *sharedInMemoryConnector) ReleaseLock() error {
	c.store.lock.Unlock()
	return nil
}

func (c *sharedInMemoryConnector) GetAppliedMigrations() []types.DBMigration {
	c.store.stateMu.Lock()
	defer c.store.stateMu.Unlock()
	out := make([]types.DBMigration, len(c.store.applied))
	copy(out, c.store.applied)
	return out
}

func (c *sharedInMemoryConnector) CreateVersion(versionName string, action types.Action, migrations []types.Migration, dryRun bool) (*types.Summary, *types.Version) {
	if len(migrations) == 0 {
		return &types.Summary{}, nil
	}
	// Simulate work while holding the DB lock so concurrent callers contend on the lock
	time.Sleep(15 * time.Millisecond)

	c.store.stateMu.Lock()
	defer c.store.stateMu.Unlock()
	c.store.nextID++
	for _, m := range migrations {
		c.store.applied = append(c.store.applied, types.DBMigration{Migration: m, Schema: m.SourceDir})
	}
	return &types.Summary{MigrationsGrandTotal: int32(len(migrations))}, &types.Version{ID: c.store.nextID, Name: versionName}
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
			c := New(
				context.TODO(),
				nil,
				newNoopMetrics(),
				func(context.Context, *config.Config) db.Connector {
					return &sharedInMemoryConnector{store: store}
				},
				newMockedDiskLoader,
				newMockedNotifier,
			)
			defer c.Dispose()

			res := c.CreateVersion("concurrent-sha", types.ActionApply, false)
			if res.Version != nil {
				countMu.Lock()
				versionsCreated++
				countMu.Unlock()
			}
		}()
	}

	wg.Wait()

	assert.Equal(t, int32(1), versionsCreated)
	// mockedDiskLoader has 5 migrations; each must be applied exactly once across all 10 concurrent calls
	assert.Len(t, store.applied, 5)
}

type dynamicLoader struct {
	migrations []types.Migration
}

func (l *dynamicLoader) GetSourceMigrations() []types.Migration {
	return l.migrations
}

func (l *dynamicLoader) HealthCheck() error {
	return nil
}

type recordingInMemoryConnector struct {
	mockedConnector
	applied           []types.DBMigration
	lastAction        types.Action
	lastDryRun        bool
	lastMigrations    []types.Migration
	createVerCalls    int
	createTenantCalls int
	lockAcquired      int
	lockReleased      int
	nextID            int32
}

func (c *recordingInMemoryConnector) AcquireLock() error {
	c.lockAcquired++
	return nil
}

func (c *recordingInMemoryConnector) ReleaseLock() error {
	c.lockReleased++
	return nil
}

func (c *recordingInMemoryConnector) GetAppliedMigrations() []types.DBMigration {
	out := make([]types.DBMigration, len(c.applied))
	copy(out, c.applied)
	return out
}

func (c *recordingInMemoryConnector) CreateVersion(versionName string, action types.Action, migrations []types.Migration, dryRun bool) (*types.Summary, *types.Version) {
	c.createVerCalls++
	c.lastAction = action
	c.lastDryRun = dryRun
	c.lastMigrations = append([]types.Migration(nil), migrations...)
	if len(migrations) == 0 {
		return &types.Summary{}, nil
	}
	c.nextID++
	ver := &types.Version{ID: c.nextID, Name: versionName}
	for _, m := range migrations {
		dbm := types.DBMigration{Migration: m, Schema: m.SourceDir}
		ver.DBMigrations = append(ver.DBMigrations, dbm)
		if !dryRun {
			c.applied = append(c.applied, dbm)
		}
	}
	return &types.Summary{VersionID: ver.ID, MigrationsGrandTotal: int32(len(migrations))}, ver
}

func (c *recordingInMemoryConnector) CreateTenant(tenant string, versionName string, action types.Action, migrations []types.Migration, dryRun bool) (*types.Summary, *types.Version) {
	c.createTenantCalls++
	return &types.Summary{Tenants: 1}, &types.Version{ID: 1, Name: versionName}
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

	c := New(
		context.TODO(),
		&config.Config{},
		newNoopMetrics(),
		func(context.Context, *config.Config) db.Connector { return conn },
		func(context.Context, *config.Config) loader.Loader { return ldr },
		newMockedNotifier,
	)
	defer c.Dispose()

	var recovered interface{}
	func() {
		defer func() { recovered = recover() }()
		c.CreateVersion("v2", types.ActionApply, false)
	}()

	assert.NotNil(t, recovered)
	msg, ok := recovered.(string)
	assert.True(t, ok)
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

	c := New(
		context.TODO(),
		cfg,
		newNoopMetrics(),
		func(context.Context, *config.Config) db.Connector { return conn },
		func(context.Context, *config.Config) loader.Loader { return ldr },
		newMockedNotifier,
	)
	defer c.Dispose()

	res := c.CreateVersion("v2", types.ActionApply, false)
	assert.NotNil(t, res.Version)
	assert.Equal(t, 1, conn.createVerCalls)
	assert.Len(t, conn.lastMigrations, 1)
	assert.Equal(t, "ref/002.sql", conn.lastMigrations[0].File)
}

func TestCreateVersionAllowsModifiedScripts(t *testing.T) {
	c := New(
		context.TODO(),
		&config.Config{},
		newNoopMetrics(),
		newDifferentScriptCheckSumMockedConnector,
		newDifferentScriptCheckSumMockedDiskLoader,
		newMockedNotifier,
	)
	defer c.Dispose()

	res := c.CreateVersion("v-scripts", types.ActionApply, false)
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

	c := New(
		context.TODO(),
		&config.Config{},
		newNoopMetrics(),
		func(context.Context, *config.Config) db.Connector { return conn },
		func(context.Context, *config.Config) loader.Loader { return ldr },
		newMockedNotifier,
	)
	defer c.Dispose()

	assert.Panics(t, func() {
		c.CreateTenant("new-tenant-ver", types.ActionApply, false, "acme")
	})
	assert.Equal(t, 0, conn.createTenantCalls)
	assert.Equal(t, 1, conn.lockAcquired)
	assert.Equal(t, 1, conn.lockReleased)
}

func TestCreateTenantRejectsActionRepair(t *testing.T) {
	conn := &recordingInMemoryConnector{}
	c := New(
		context.TODO(),
		&config.Config{},
		newNoopMetrics(),
		func(context.Context, *config.Config) db.Connector { return conn },
		newMockedDiskLoader,
		newMockedNotifier,
	)
	defer c.Dispose()

	assert.PanicsWithValue(t, "Action Repair is not supported for createTenant; use createVersion with action Repair instead", func() {
		c.CreateTenant("repair-tenant", types.ActionRepair, false, "acme")
	})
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

	c := New(
		context.TODO(),
		&config.Config{},
		newNoopMetrics(),
		func(context.Context, *config.Config) db.Connector { return conn },
		func(context.Context, *config.Config) loader.Loader { return ldr },
		newMockedNotifier,
	)
	defer c.Dispose()

	// 1. Dry-run Repair previews offending migration without modifying DB state
	dryRes := c.CreateVersion("repair-dry", types.ActionRepair, true)
	assert.NotNil(t, dryRes.Version)
	assert.Equal(t, types.ActionRepair, conn.lastAction)
	assert.True(t, conn.lastDryRun)
	assert.Equal(t, []types.Migration{m1Edited}, conn.lastMigrations)

	// Still invalid after dry-run
	valid, offending := c.VerifySourceMigrationsCheckSums()
	assert.False(t, valid)
	assert.Equal(t, []types.Migration{m1Edited}, offending)

	// 2. Real Repair records updated checksum ONLY for offending migration (not m2, m3, or script)
	repairRes := c.CreateVersion("repair-1", types.ActionRepair, false)
	assert.NotNil(t, repairRes.Version)
	assert.Equal(t, "repair-1", repairRes.Version.Name)
	assert.Equal(t, types.ActionRepair, conn.lastAction)
	assert.False(t, conn.lastDryRun)
	assert.Equal(t, []types.Migration{m1Edited}, conn.lastMigrations)

	// 3. Validation now passes!
	valid, offending = c.VerifySourceMigrationsCheckSums()
	assert.True(t, valid)
	assert.Empty(t, offending)

	// 4. Subsequent Repair is a no-op (no version created)
	noopRes := c.CreateVersion("repair-noop", types.ActionRepair, false)
	assert.Nil(t, noopRes.Version)
	assert.Empty(t, conn.lastMigrations)

	// 5. Subsequent Apply now succeeds and applies ONLY pending m3 and script s1
	applyRes := c.CreateVersion("apply-v2", types.ActionApply, false)
	assert.NotNil(t, applyRes.Version)
	assert.Equal(t, types.ActionApply, conn.lastAction)
	assert.Equal(t, []types.Migration{m3Pending, s1Script}, conn.lastMigrations)

	// 6. Editing m1 a second time is detected again against the repaired checksum
	m1EditedAgain := m1Edited
	m1EditedAgain.CheckSum = "sha-1-edited-twice"
	ldr.migrations[0] = m1EditedAgain
	valid, offending = c.VerifySourceMigrationsCheckSums()
	assert.False(t, valid)
	assert.Equal(t, []types.Migration{m1EditedAgain}, offending)
}
