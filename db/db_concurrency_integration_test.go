package db_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/lukaszbudnik/migrator/v5/common"
	"github.com/lukaszbudnik/migrator/v5/config"
	"github.com/lukaszbudnik/migrator/v5/coordinator"
	"github.com/lukaszbudnik/migrator/v5/db"
	"github.com/lukaszbudnik/migrator/v5/loader"
	"github.com/lukaszbudnik/migrator/v5/notifications"
	"github.com/lukaszbudnik/migrator/v5/types"
	"github.com/stretchr/testify/assert"
)

type staticLoader struct {
	migrations []types.Migration
}

func (l *staticLoader) GetSourceMigrations(context.Context) ([]types.Migration, error) {
	return l.migrations, nil
}

func (l *staticLoader) GetUndoMigrations(context.Context) ([]types.Migration, error) {
	return nil, nil
}

func (l *staticLoader) HealthCheck(context.Context) error {
	return nil
}

type panickingLoader struct{}

func (l *panickingLoader) GetSourceMigrations(context.Context) ([]types.Migration, error) {
	panic("simulated loader panic while holding lock")
}

func (l *panickingLoader) GetUndoMigrations(context.Context) ([]types.Migration, error) {
	panic("simulated loader panic while holding lock")
}

func (l *panickingLoader) HealthCheck(context.Context) error {
	return nil
}

type noopMetrics struct{}

func (m *noopMetrics) SetGaugeValue(string, []string, float64) error { return nil }
func (m *noopMetrics) AddGaugeValue(string, []string, float64) error { return nil }
func (m *noopMetrics) IncrementGaugeValue(string, []string) error    { return nil }

type noopNotifier struct{}

func (n *noopNotifier) Notify(context.Context, *types.Summary) (string, error) { return "ok", nil }

func newIntegrationTestContext() context.Context {
	return context.WithValue(context.Background(), common.RequestIDKey{}, time.Now().UnixNano())
}

func TestConcurrentCreateVersionIntegration(t *testing.T) {
	databases := []string{"postgresql", "mysql", "mssql", "mongodb"}

	for _, database := range databases {
		t.Run(database, func(t *testing.T) {
			configFile := fmt.Sprintf("../test/migrator-%s.yaml", database)
			cfg, err := config.FromFile(configFile)
			assert.Nil(t, err)

			// Ensure at least one tenant exists before the concurrent run
			setupConn, err := db.New(newIntegrationTestContext(), cfg)
			assert.Nil(t, err)
			tenants, err := setupConn.GetTenants(context.Background())
			assert.Nil(t, err)
			if len(tenants) == 0 {
				_, _, err = setupConn.CreateTenant(context.Background(), fmt.Sprintf("lock_tenant_%d", time.Now().UnixNano()), "setup-tenant", types.ActionSync, []types.Migration{}, false)
				assert.Nil(t, err)
				tenants, err = setupConn.GetTenants(context.Background())
				assert.Nil(t, err)
			}
			setupConn.Dispose()
			assert.True(t, len(tenants) >= 1)

			ts := time.Now().UnixNano()
			var migrations []types.Migration
			if database == "mongodb" {
				migrations = []types.Migration{
					{
						Name:          fmt.Sprintf("%d_single.js", ts),
						SourceDir:     "ref",
						File:          fmt.Sprintf("ref/%d_single.js", ts),
						MigrationType: types.MigrationTypeSingleMigration,
						Contents:      fmt.Sprintf("db.lock_test_%d.insertOne({k: 1})", ts),
						CheckSum:      fmt.Sprintf("chk-single-%d", ts),
					},
					{
						Name:          fmt.Sprintf("%d_tenant.js", ts),
						SourceDir:     "tenants",
						File:          fmt.Sprintf("tenants/%d_tenant.js", ts),
						MigrationType: types.MigrationTypeTenantMigration,
						Contents:      fmt.Sprintf("db.lock_test_t_%d.insertOne({k: 1})", ts),
						CheckSum:      fmt.Sprintf("chk-tenant-%d", ts),
					},
				}
			} else {
				migrations = []types.Migration{
					{
						Name:          fmt.Sprintf("%d_single.sql", ts),
						SourceDir:     "public",
						File:          fmt.Sprintf("public/%d_single.sql", ts),
						MigrationType: types.MigrationTypeSingleMigration,
						Contents:      fmt.Sprintf("create table lock_test_%d (id int)", ts),
						CheckSum:      fmt.Sprintf("chk-single-%d", ts),
					},
					{
						Name:          fmt.Sprintf("%d_tenant.sql", ts),
						SourceDir:     "tenants",
						File:          fmt.Sprintf("tenants/%d_tenant.sql", ts),
						MigrationType: types.MigrationTypeTenantMigration,
						Contents:      fmt.Sprintf("create table {schema}.lock_test_t_%d (id int)", ts),
						CheckSum:      fmt.Sprintf("chk-tenant-%d", ts),
					},
				}
			}

			const workers = 5
			var wg sync.WaitGroup
			var mu sync.Mutex
			versionsCreated := 0
			var errs []error
			var panics []interface{}

			loaderFactory := func(context.Context, *config.Config) loader.Loader {
				return &staticLoader{migrations: migrations}
			}
			notifierFactory := func(context.Context, *config.Config) notifications.Notifier {
				return &noopNotifier{}
			}
			m := &noopMetrics{}

			// Start N parallel CreateVersion calls sharing the same config
			startGate := make(chan struct{})
			for i := 0; i < workers; i++ {
				wg.Add(1)
				workerIdx := i
				go func() {
					defer wg.Done()
					defer func() {
						if r := recover(); r != nil {
							mu.Lock()
							panics = append(panics, r)
							mu.Unlock()
						}
					}()

					c, err := coordinator.New(newIntegrationTestContext(), cfg, m, db.New, loaderFactory, notifierFactory)
					if err != nil {
						mu.Lock()
						errs = append(errs, err)
						mu.Unlock()
						return
					}
					defer c.Dispose()

					<-startGate
					res, err := c.CreateVersion(context.Background(), fmt.Sprintf("concurrent-%s-%d-%d", database, ts, workerIdx), types.ActionApply, false)
					if err != nil {
						mu.Lock()
						errs = append(errs, err)
						mu.Unlock()
						return
					}
					if res != nil && res.Version != nil {
						mu.Lock()
						versionsCreated++
						mu.Unlock()
					}
				}()
			}
			close(startGate)
			wg.Wait()

			assert.Empty(t, panics, "no concurrent CreateVersion call should panic")
			assert.Empty(t, errs, "no concurrent CreateVersion call should return an error")
			assert.Equal(t, 1, versionsCreated, "exactly one concurrent caller should create a version and apply migrations")

			// Verify each migration was recorded exactly once per target schema in DB
			verifyConn, err := db.New(newIntegrationTestContext(), cfg)
			assert.Nil(t, err)
			defer verifyConn.Dispose()
			applied, err := verifyConn.GetAppliedMigrations(context.Background())
			assert.Nil(t, err)

			singleCount := 0
			tenantCount := 0
			for _, am := range applied {
				if am.File == migrations[0].File {
					singleCount++
				}
				if am.File == migrations[1].File {
					tenantCount++
				}
			}
			assert.Equal(t, 1, singleCount, "single migration must be applied exactly once")
			assert.Equal(t, len(tenants), tenantCount, "tenant migration must be applied exactly once per tenant")
		})
	}
}

func TestLockReleasedOnPanicIntegration(t *testing.T) {
	databases := []string{"postgresql", "mysql", "mssql", "mongodb"}

	for _, database := range databases {
		t.Run(database, func(t *testing.T) {
			configFile := fmt.Sprintf("../test/migrator-%s.yaml", database)
			cfg, err := config.FromFile(configFile)
			assert.Nil(t, err)
			cfg.LockTimeout = "2s"

			c, err := coordinator.New(
				newIntegrationTestContext(),
				cfg,
				&noopMetrics{},
				db.New,
				func(context.Context, *config.Config) loader.Loader { return &panickingLoader{} },
				func(context.Context, *config.Config) notifications.Notifier { return &noopNotifier{} },
			)
			assert.Nil(t, err)
			defer c.Dispose()

			assert.PanicsWithValue(t, "simulated loader panic while holding lock", func() {
				_, _ = c.CreateVersion(context.Background(), "panic-version", types.ActionApply, false)
			})

			// A fresh connector must immediately be able to acquire the lock, proving release on panic
			conn, err := db.New(newIntegrationTestContext(), cfg)
			assert.Nil(t, err)
			defer conn.Dispose()
			assert.Nil(t, conn.AcquireLock(context.Background()))
			assert.Nil(t, conn.ReleaseLock(context.Background()))
		})
	}
}
