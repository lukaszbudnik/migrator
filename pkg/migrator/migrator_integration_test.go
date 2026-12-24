package migrator_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/lukaszbudnik/migrator/v2027/pkg/migrator"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMigratorAll4DBsIntegration(t *testing.T) {
	databases := []string{"postgresql", "mysql", "mssql", "mongodb"}

	for _, database := range databases {
		t.Run(database, func(t *testing.T) {
			ctx := context.Background()
			baseCfg, err := migrator.LoadConfigFile(fmt.Sprintf("../../test/migrator-%s.yaml", database))
			require.NoError(t, err)

			ts := time.Now().UnixNano()
			tenantName := fmt.Sprintf("pkg_tenant_%d", ts)

			cfg := *baseCfg
			cfg.BaseLocation = "embedded"
			cfg.SingleMigrations = []string{"public"}
			cfg.TenantMigrations = []string{"tenants"}
			cfg.SingleScripts = nil
			cfg.TenantScripts = nil

			var singleFile, tenantFile, singleContents, tenantContents, editedSingleContents string
			if database == "mongodb" {
				tenantCol := fmt.Sprintf("pkg_tenants_%d", ts)
				cfg.TenantSelect = tenantCol
				cfg.TenantInsert = tenantCol
				singleFile = fmt.Sprintf("embedded/public/%d_ref.js", ts)
				tenantFile = fmt.Sprintf("embedded/tenants/%d_tenant.js", ts)
				singleContents = fmt.Sprintf("db.pkg_ref_items_%d.insertOne({k: 1})", ts)
				tenantContents = fmt.Sprintf("db.pkg_tenant_items_%d.insertOne({k: 1})", ts)
				editedSingleContents = singleContents + " // edited"
			} else {
				cfg.TenantSelect = fmt.Sprintf("select name from migrator.migrator_tenants where name = '%s'", tenantName)
				singleFile = fmt.Sprintf("embedded/public/%d_ref.sql", ts)
				tenantFile = fmt.Sprintf("embedded/tenants/%d_tenant.sql", ts)
				singleContents = fmt.Sprintf("create table pkg_ref_items_%d (id int)", ts)
				tenantContents = fmt.Sprintf("create table {schema}.pkg_tenant_items_%d (id int)", ts)
				editedSingleContents = singleContents + " /* edited */"
			}

			fsys := fstest.MapFS{
				singleFile: {Data: []byte(singleContents)},
				tenantFile: {Data: []byte(tenantContents)},
			}

			m, err := migrator.New(ctx, &cfg, migrator.WithFS(fsys))
			require.NoError(t, err)
			defer func() { _ = m.Close() }()

			// 1. HealthCheck
			hr := m.HealthCheck(ctx)
			assert.Equal(t, migrator.HealthStatusUp, hr.Status)

			// 2. SourceMigrations & SourceMigrationByFile
			srcs, err := m.SourceMigrations(ctx, nil)
			require.NoError(t, err)
			require.Len(t, srcs, 2)

			foundSrc, err := m.SourceMigrationByFile(ctx, singleFile)
			require.NoError(t, err)
			assert.Equal(t, singleFile, foundSrc.File)

			_, err = m.SourceMigrationByFile(ctx, "embedded/public/does-not-exist.sql")
			assert.ErrorIs(t, err, migrator.ErrNotFound)

			// 3. CreateTenant provisions tenant and applies tenant migration
			ctRes, err := m.CreateTenant(ctx, tenantName, migrator.ApplyOptions{
				VersionName: fmt.Sprintf("pkg-create-tenant-%d", ts),
				Action:      migrator.ActionApply,
			})
			require.NoError(t, err)
			require.NotNil(t, ctRes.Version)
			assert.Equal(t, int32(1), ctRes.Summary.Tenants)
			assert.Equal(t, int32(1), ctRes.Summary.TenantMigrationsTotal)

			tenants, err := m.Tenants(ctx)
			require.NoError(t, err)
			assert.Contains(t, tenants, migrator.Tenant{Name: tenantName})

			// 4. Pending shows only single migration left
			pending, err := m.Pending(ctx, nil)
			require.NoError(t, err)
			require.Len(t, pending, 1)
			assert.Equal(t, singleFile, pending[0].File)

			// 5. Dry-run Apply does not persist
			dryRes, err := m.Apply(ctx, migrator.ApplyOptions{
				VersionName: fmt.Sprintf("pkg-dry-%d", ts),
				DryRun:      true,
			})
			require.NoError(t, err)
			require.NotNil(t, dryRes.Version)
			assert.Equal(t, int32(1), dryRes.Summary.SingleMigrations)

			pendingAfterDry, err := m.Pending(ctx, nil)
			require.NoError(t, err)
			require.Len(t, pendingAfterDry, 1)

			// 6. Real Apply executes single migration
			applyRes, err := m.Apply(ctx, migrator.ApplyOptions{
				VersionName: fmt.Sprintf("pkg-apply-%d", ts),
			})
			require.NoError(t, err)
			require.NotNil(t, applyRes.Version)
			assert.Equal(t, int32(1), applyRes.Summary.SingleMigrations)

			// 7. Status is up to date & Validate is clean
			st, err := m.Status(ctx, &tenantName)
			require.NoError(t, err)
			assert.Equal(t, int32(1), st.TotalTenants)
			assert.Equal(t, int32(1), st.UpToDateTenants)
			assert.True(t, st.ChecksumValid)

			val, err := m.Validate(ctx)
			require.NoError(t, err)
			assert.True(t, val.Valid)
			assert.Empty(t, val.OffendingMigrations)

			// 8. Modify applied migration -> Validate fails, Apply returns ErrChecksumMismatch, Repair restores clean state
			fsys[singleFile] = &fstest.MapFile{Data: []byte(editedSingleContents)}

			valBad, err := m.Validate(ctx)
			require.NoError(t, err)
			assert.False(t, valBad.Valid)
			require.Len(t, valBad.OffendingMigrations, 1)
			assert.Equal(t, singleFile, valBad.OffendingMigrations[0].File)

			_, err = m.Apply(ctx, migrator.ApplyOptions{
				VersionName: fmt.Sprintf("pkg-blocked-%d", ts),
			})
			assert.ErrorIs(t, err, migrator.ErrChecksumMismatch)

			repairRes, err := m.Apply(ctx, migrator.ApplyOptions{
				VersionName: fmt.Sprintf("pkg-repair-%d", ts),
				Action:      migrator.ActionRepair,
			})
			require.NoError(t, err)
			require.NotNil(t, repairRes.Version)
			assert.Equal(t, int32(1), repairRes.Summary.SingleMigrations)

			valFixed, err := m.Validate(ctx)
			require.NoError(t, err)
			assert.True(t, valFixed.Valid)

			// 9. Versions / VersionByID / DBMigrationByID / ErrNotFound
			versions, err := m.Versions(ctx, &singleFile)
			require.NoError(t, err)
			assert.Len(t, versions, 2) // apply + repair

			ver, err := m.VersionByID(ctx, applyRes.Version.ID)
			require.NoError(t, err)
			assert.Equal(t, applyRes.Version.ID, ver.ID)

			_, err = m.VersionByID(ctx, -1)
			assert.ErrorIs(t, err, migrator.ErrNotFound)

			dbm, err := m.DBMigrationByID(ctx, ver.DBMigrations[0].ID)
			require.NoError(t, err)
			assert.Equal(t, singleFile, dbm.File)

			_, err = m.DBMigrationByID(ctx, -1)
			assert.ErrorIs(t, err, migrator.ErrNotFound)

			// 10. Close returns nil idempotently and blocks subsequent operations with ErrClosed
			require.NoError(t, m.Close())
			require.NoError(t, m.Close())
			_, err = m.Status(ctx, nil)
			assert.ErrorIs(t, err, migrator.ErrClosed)
		})
	}
}

func TestMigratorConcurrentLazyInitIntegration(t *testing.T) {
	for _, database := range []string{"postgresql", "mongodb"} {
		t.Run(database, func(t *testing.T) {
			initCtx, initCancel := context.WithCancel(context.Background())
			baseCfg, err := migrator.LoadConfigFile(fmt.Sprintf("../../test/migrator-%s.yaml", database))
			require.NoError(t, err)

			ts := time.Now().UnixNano()
			cfg := *baseCfg
			cfg.BaseLocation = "embedded"
			cfg.SingleMigrations = []string{"public"}
			cfg.TenantMigrations = nil
			cfg.SingleScripts = nil
			cfg.TenantScripts = nil

			var file, contents string
			if database == "mongodb" {
				file = fmt.Sprintf("embedded/public/%d_conc.js", ts)
				contents = fmt.Sprintf("db.pkg_conc_%d.insertOne({k: 1})", ts)
			} else {
				file = fmt.Sprintf("embedded/public/%d_conc.sql", ts)
				contents = fmt.Sprintf("create table pkg_conc_%d (id int)", ts)
			}
			fsys := fstest.MapFS{file: {Data: []byte(contents)}}

			m, err := migrator.New(initCtx, &cfg, migrator.WithFS(fsys))
			require.NoError(t, err)
			defer func() { _ = m.Close() }()

			// Cancel constructor context immediately; concurrent calls must succeed using per-call ctx
			initCancel()

			var wg sync.WaitGroup
			errCh := make(chan error, 40)
			for i := 0; i < 8; i++ {
				wg.Add(1)
				go func(id int) {
					defer wg.Done()
					ctx := context.Background()
					if _, err := m.Tenants(ctx); err != nil {
						errCh <- err
					}
					if _, err := m.Pending(ctx, nil); err != nil {
						errCh <- err
					}
					if _, err := m.Status(ctx, nil); err != nil {
						errCh <- err
					}
					if hr := m.HealthCheck(ctx); hr.Status != migrator.HealthStatusUp {
						errCh <- fmt.Errorf("health check down: %+v", hr)
					}
					if _, err := m.Apply(ctx, migrator.ApplyOptions{VersionName: fmt.Sprintf("conc-%d-%d", ts, id), DryRun: true}); err != nil {
						errCh <- err
					}
				}(i)
			}
			wg.Wait()
			close(errCh)
			for err := range errCh {
				assert.NoError(t, err)
			}
		})
	}
}
