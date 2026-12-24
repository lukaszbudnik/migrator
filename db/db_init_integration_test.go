package db

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lukaszbudnik/migrator/v2027/config"
	"github.com/stretchr/testify/assert"
)

// TestHealthCheckDoesNotBlockWhileMigrationLockHeldIntegration verifies that once metadata tables exist,
// read-only init() (fast path) succeeds immediately even while another connector holds the exclusive DB lock.
func TestHealthCheckDoesNotBlockWhileMigrationLockHeldIntegration(t *testing.T) {
	databases := []string{"postgresql", "mysql", "mssql", "mongodb"}

	for _, database := range databases {
		t.Run(database, func(t *testing.T) {
			configFile := fmt.Sprintf("../test/migrator-%s.yaml", database)
			cfg, err := config.FromFile(configFile)
			assert.Nil(t, err)

			// Ensure metadata is initialised first
			warmup, err := New(newTestContext(), cfg)
			assert.Nil(t, err)
			assert.Nil(t, warmup.HealthCheck(context.Background()))
			warmup.Dispose()

			// Holder acquires exclusive migration lock
			holder, err := New(newTestContext(), cfg)
			assert.Nil(t, err)
			defer holder.Dispose()
			assert.Nil(t, holder.AcquireLock(context.Background()))

			// Fresh connectors with a very short lockTimeout must still pass HealthCheck immediately via fast path
			fastCfg := *cfg
			fastCfg.LockTimeout = "100ms"

			const workers = 5
			var wg sync.WaitGroup
			errs := make([]error, workers)
			for i := 0; i < workers; i++ {
				wg.Add(1)
				idx := i
				go func() {
					defer wg.Done()
					c, err := New(newTestContext(), &fastCfg)
					if err != nil {
						errs[idx] = err
						return
					}
					defer c.Dispose()
					errs[idx] = c.HealthCheck(context.Background())
				}()
			}
			wg.Wait()

			for i, e := range errs {
				assert.Nil(t, e, "worker %d HealthCheck should not block behind migration lock", i)
			}
			assert.Nil(t, holder.ReleaseLock(context.Background()))
		})
	}
}

// TestParallelFirstStartInitIntegration tests true parallel cold-start initialisation
// on a brand-new empty database (PostgreSQL and MSSQL), serialized DDL init on MySQL,
// and concurrent cold-start collection creation on MongoDB.
func TestParallelFirstStartInitIntegration(t *testing.T) {
	ts := time.Now().UnixNano()
	const workers = 8

	t.Run("postgresql-fresh-db", func(t *testing.T) {
		cfg, err := config.FromFile("../test/migrator-postgresql.yaml")
		assert.Nil(t, err)

		adminDB, err := sql.Open("pgx", cfg.DataSource)
		assert.Nil(t, err)
		defer adminDB.Close()

		freshDB := fmt.Sprintf("migrator_init_%d", ts)
		_, err = adminDB.Exec("create database " + freshDB)
		assert.Nil(t, err)
		defer func() {
			_, _ = adminDB.Exec(fmt.Sprintf("select pg_terminate_backend(pid) from pg_stat_activity where datname = '%s'", freshDB))
			_, _ = adminDB.Exec("drop database if exists " + freshDB)
		}()

		freshCfg := *cfg
		freshCfg.DataSource = strings.Replace(cfg.DataSource, "dbname=migrator", "dbname="+freshDB, 1)

		var wg sync.WaitGroup
		errs := make([]error, workers)
		gate := make(chan struct{})
		for i := 0; i < workers; i++ {
			wg.Add(1)
			idx := i
			go func() {
				defer wg.Done()
				c, err := New(newTestContext(), &freshCfg)
				if err != nil {
					errs[idx] = err
					return
				}
				defer c.Dispose()
				<-gate
				errs[idx] = c.HealthCheck(context.Background())
			}()
		}
		close(gate)
		wg.Wait()

		for i, e := range errs {
			assert.Nil(t, e, "worker %d failed parallel cold-start init on PostgreSQL", i)
		}
	})

	t.Run("mssql-fresh-db", func(t *testing.T) {
		cfg, err := config.FromFile("../test/migrator-mssql.yaml")
		assert.Nil(t, err)

		adminDB, err := sql.Open("sqlserver", cfg.DataSource)
		assert.Nil(t, err)
		defer adminDB.Close()

		freshDB := fmt.Sprintf("migrator_init_%d", ts)
		_, err = adminDB.Exec("CREATE DATABASE " + freshDB)
		assert.Nil(t, err)
		defer func() {
			_, _ = adminDB.Exec(fmt.Sprintf("ALTER DATABASE [%s] SET SINGLE_USER WITH ROLLBACK IMMEDIATE; DROP DATABASE [%s];", freshDB, freshDB))
		}()

		freshCfg := *cfg
		freshCfg.DataSource = strings.Replace(cfg.DataSource, "database=migrator", "database="+freshDB, 1)

		var wg sync.WaitGroup
		errs := make([]error, workers)
		gate := make(chan struct{})
		for i := 0; i < workers; i++ {
			wg.Add(1)
			idx := i
			go func() {
				defer wg.Done()
				c, err := New(newTestContext(), &freshCfg)
				if err != nil {
					errs[idx] = err
					return
				}
				defer c.Dispose()
				<-gate
				errs[idx] = c.HealthCheck(context.Background())
			}()
		}
		close(gate)
		wg.Wait()

		for i, e := range errs {
			assert.Nil(t, e, "worker %d failed parallel cold-start init on MSSQL", i)
		}
	})

	t.Run("mysql-parallel-ddl-init", func(t *testing.T) {
		cfg, err := config.FromFile("../test/migrator-mysql.yaml")
		assert.Nil(t, err)

		// Exercise parallel locked initMetadataInTx on MySQL (including drop/create/call procedure),
		// which races and fails without the DB lock.
		var wg sync.WaitGroup
		errs := make([]error, workers)
		gate := make(chan struct{})
		for i := 0; i < workers; i++ {
			wg.Add(1)
			idx := i
			go func() {
				defer wg.Done()
				rawConn, err := New(newTestContext(), cfg)
				if err != nil {
					errs[idx] = err
					return
				}
				c := rawConn.(*baseConnector)
				defer c.Dispose()
				<-gate
				if err := c.AcquireLock(context.Background()); err != nil {
					errs[idx] = err
					return
				}
				defer func() { _ = c.ReleaseLock(context.Background()) }()
				errs[idx] = c.initMetadataInTx(context.Background(), c.db)
			}()
		}
		close(gate)
		wg.Wait()

		for i, e := range errs {
			assert.Nil(t, e, "worker %d failed parallel DDL init on MySQL", i)
		}
	})

	t.Run("mongodb-parallel-init", func(t *testing.T) {
		cfg, err := config.FromFile("../test/migrator-mongodb.yaml")
		assert.Nil(t, err)

		var wg sync.WaitGroup
		errs := make([]error, workers)
		gate := make(chan struct{})
		for i := 0; i < workers; i++ {
			wg.Add(1)
			idx := i
			go func() {
				defer wg.Done()
				c, err := New(newTestContext(), cfg)
				if err != nil {
					errs[idx] = err
					return
				}
				defer c.Dispose()
				<-gate
				errs[idx] = c.HealthCheck(context.Background())
			}()
		}
		close(gate)
		wg.Wait()

		for i, e := range errs {
			assert.Nil(t, e, "worker %d failed parallel init on MongoDB", i)
		}
	})
}
