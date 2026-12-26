package coordinator

import (
	"context"
	"testing"

	"github.com/lukaszbudnik/migrator/v5/config"
	"github.com/lukaszbudnik/migrator/v5/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func int32Ptr(v int32) *int32 { return &v }

func sampleUndoFiles() []types.Migration {
	return []types.Migration{
		{Name: "001.undo.sql", SourceDir: "/m/ref", File: "/m/ref/001.undo.sql", MigrationType: types.MigrationTypeSingleMigration, Contents: "DROP TABLE ref.t1", CheckSum: "u1"},
		{Name: "001.undo.sql", SourceDir: "/m/tenants", File: "/m/tenants/001.undo.sql", MigrationType: types.MigrationTypeTenantMigration, Contents: "DROP TABLE {schema}.t1", CheckSum: "ut1"},
		{Name: "002.undo.sql", SourceDir: "/m/ref", File: "/m/ref/002.undo.sql", MigrationType: types.MigrationTypeSingleMigration, Contents: "DROP TABLE ref.t2", CheckSum: "u2"},
		{Name: "002.undo.sql", SourceDir: "/m/tenants", File: "/m/tenants/002.undo.sql", MigrationType: types.MigrationTypeTenantMigration, Contents: "DROP TABLE {schema}.t2", CheckSum: "ut2"},
	}
}

func sampleVersions() []types.Version {
	return []types.Version{
		{
			ID: 12, Name: "v2", Status: types.VersionStatusCompleted,
			DBMigrations: []types.DBMigration{
				{ID: 4, VersionID: 12, Schema: "ref", Status: types.MigrationStatusApplied, Migration: types.Migration{Name: "002.sql", SourceDir: "/m/ref", File: "/m/ref/002.sql", MigrationType: types.MigrationTypeSingleMigration}},
				{ID: 5, VersionID: 12, Schema: "acme", Status: types.MigrationStatusApplied, Migration: types.Migration{Name: "002.sql", SourceDir: "/m/tenants", File: "/m/tenants/002.sql", MigrationType: types.MigrationTypeTenantMigration}},
				{ID: 6, VersionID: 12, Schema: "globex", Status: types.MigrationStatusApplied, Migration: types.Migration{Name: "002.sql", SourceDir: "/m/tenants", File: "/m/tenants/002.sql", MigrationType: types.MigrationTypeTenantMigration}},
			},
		},
		{
			ID: 11, Name: "v1-repair", Status: types.VersionStatusCompleted,
			DBMigrations: []types.DBMigration{
				// Repair row for already-applied 001.sql must NOT hijack active version ownership from version 10.
				{ID: 3, VersionID: 11, Schema: "ref", Status: types.MigrationStatusApplied, Migration: types.Migration{Name: "001.sql", SourceDir: "/m/ref", File: "/m/ref/001.sql", MigrationType: types.MigrationTypeSingleMigration}},
			},
		},
		{
			ID: 10, Name: "v1", Status: types.VersionStatusCompleted,
			DBMigrations: []types.DBMigration{
				{ID: 1, VersionID: 10, Schema: "ref", Status: types.MigrationStatusApplied, Migration: types.Migration{Name: "001.sql", SourceDir: "/m/ref", File: "/m/ref/001.sql", MigrationType: types.MigrationTypeSingleMigration}},
				{ID: 2, VersionID: 10, Schema: "acme", Status: types.MigrationStatusApplied, Migration: types.Migration{Name: "001.sql", SourceDir: "/m/tenants", File: "/m/tenants/001.sql", MigrationType: types.MigrationTypeTenantMigration}},
				// Repeatable script must be ignored by undo.
				{ID: 99, VersionID: 10, Schema: "ref", Status: types.MigrationStatusApplied, Migration: types.Migration{Name: "s.sql", SourceDir: "/m/scripts", File: "/m/scripts/s.sql", MigrationType: types.MigrationTypeSingleScript}},
			},
		},
	}
}

func TestComputeUndoPlanDefaultSingleVersionAndOrder(t *testing.T) {
	plan, err := computeUndoPlan(sampleVersions(), sampleUndoFiles(), VersionOptions{})
	require.NoError(t, err)
	require.Len(t, plan, 2)
	// Tenant migrations MUST precede single migrations for FK safety.
	assert.Equal(t, "/m/tenants/002.sql", plan[0].Migration.File)
	assert.Equal(t, []string{"globex", "acme"}, plan[0].Schemas)
	assert.Equal(t, "DROP TABLE {schema}.t2", plan[0].Migration.Contents)
	assert.Equal(t, "/m/ref/002.sql", plan[1].Migration.File)
	assert.Equal(t, []string{"ref"}, plan[1].Schemas)
}

func TestComputeUndoPlanInclusiveTargetVersionAndZero(t *testing.T) {
	// Inclusive: targetVersion=10 reverts version 12 AND version 10 (skipping repair-only version 11).
	plan, err := computeUndoPlan(sampleVersions(), sampleUndoFiles(), VersionOptions{TargetVersion: int32Ptr(10)})
	require.NoError(t, err)
	require.Len(t, plan, 4)
	assert.Equal(t, "/m/tenants/002.sql", plan[0].Migration.File)
	assert.Equal(t, "/m/ref/002.sql", plan[1].Migration.File)
	assert.Equal(t, "/m/tenants/001.sql", plan[2].Migration.File)
	assert.Equal(t, "/m/ref/001.sql", plan[3].Migration.File)

	// TargetVersion=0 reverts all active versions.
	planZero, err := computeUndoPlan(sampleVersions(), sampleUndoFiles(), VersionOptions{TargetVersion: int32Ptr(0)})
	require.NoError(t, err)
	assert.Equal(t, plan, planZero)

	// Repair-only target version 11 has no unique undoable ownership.
	_, err = computeUndoPlan(sampleVersions(), sampleUndoFiles(), VersionOptions{TargetVersion: int32Ptr(11)})
	assert.ErrorIs(t, err, types.ErrInvalidAction)

	// Missing version returns ErrNotFound.
	_, err = computeUndoPlan(sampleVersions(), sampleUndoFiles(), VersionOptions{TargetVersion: int32Ptr(999)})
	assert.ErrorIs(t, err, types.ErrNotFound)

	// Negative version returns ErrInvalidAction.
	_, err = computeUndoPlan(sampleVersions(), sampleUndoFiles(), VersionOptions{TargetVersion: int32Ptr(-1)})
	assert.ErrorIs(t, err, types.ErrInvalidAction)
}

func TestComputeUndoPlanMissingUndoPreFlightAndFailedGuard(t *testing.T) {
	// Missing tenants/002.undo.sql fails upfront and deduplicates across schemas.
	onlySingleUndo := []types.Migration{
		{Name: "002.undo.sql", SourceDir: "/m/ref", File: "/m/ref/002.undo.sql", MigrationType: types.MigrationTypeSingleMigration, Contents: "DROP TABLE ref.t2"},
	}
	_, err := computeUndoPlan(sampleVersions(), onlySingleUndo, VersionOptions{})
	require.ErrorIs(t, err, types.ErrMissingUndoMigration)
	assert.Contains(t, err.Error(), "/m/tenants/002.undo.sql")

	// Latest failed-only version blocks default undo unless ContinueOnError is true.
	versionsWithFail := append([]types.Version{
		{
			ID: 13, Name: "v3-failed", Status: types.VersionStatusFailed,
			DBMigrations: []types.DBMigration{
				{ID: 10, VersionID: 13, Schema: "acme", Status: types.MigrationStatusFailed, Migration: types.Migration{Name: "003.sql", SourceDir: "/m/tenants", File: "/m/tenants/003.sql", MigrationType: types.MigrationTypeTenantMigration}},
			},
		},
	}, sampleVersions()...)
	undoWith003 := append(sampleUndoFiles(), types.Migration{
		Name: "003.undo.sql", SourceDir: "/m/tenants", File: "/m/tenants/003.undo.sql", MigrationType: types.MigrationTypeTenantMigration, Contents: "DROP TABLE IF EXISTS {schema}.t3",
	})

	_, err = computeUndoPlan(versionsWithFail, undoWith003, VersionOptions{})
	require.ErrorIs(t, err, types.ErrInvalidAction)
	assert.Contains(t, err.Error(), "continue-on-error")

	plan, err := computeUndoPlan(versionsWithFail, undoWith003, VersionOptions{ContinueOnError: true})
	require.NoError(t, err)
	require.Len(t, plan, 1)
	assert.Equal(t, "/m/tenants/003.sql", plan[0].Migration.File)
	assert.Equal(t, []string{"acme"}, plan[0].Schemas)
}

func TestCoordinatorUndoValidationGuards(t *testing.T) {
	c, err := New(context.Background(), &config.Config{}, newNoopMetrics(), newMockedConnector, newMockedDiskLoader, newMockedNotifier)
	require.NoError(t, err)

	// ActionUndo unsupported on CreateTenant
	_, err = c.CreateTenant(context.Background(), "v-undo", types.ActionUndo, false, "acme")
	assert.ErrorIs(t, err, types.ErrInvalidAction)

	// TargetVersion / ContinueOnError rejected on non-Undo action
	_, err = c.CreateVersionWithOptions(context.Background(), "v-apply", types.ActionApply, false, VersionOptions{TargetVersion: int32Ptr(1)})
	assert.ErrorIs(t, err, types.ErrInvalidAction)
	_, err = c.CreateVersionWithOptions(context.Background(), "v-apply", types.ActionApply, false, VersionOptions{ContinueOnError: true})
	assert.ErrorIs(t, err, types.ErrInvalidAction)
}

func TestComputeUndoPlanPortableLookupAndSiblingDirIsolation(t *testing.T) {
	// Applied under /old-base/{a,b}/001.sql, now loaded from /new-base/{a,b}/001.undo.sql.
	versions := []types.Version{
		{
			ID: 1, Name: "v1", Status: types.VersionStatusCompleted,
			DBMigrations: []types.DBMigration{
				{ID: 1, VersionID: 1, Schema: "a", Status: types.MigrationStatusApplied, Migration: types.Migration{Name: "001.sql", SourceDir: "/old-base/a", File: "/old-base/a/001.sql", MigrationType: types.MigrationTypeSingleMigration}},
				{ID: 2, VersionID: 1, Schema: "b", Status: types.MigrationStatusApplied, Migration: types.Migration{Name: "001.sql", SourceDir: "/old-base/b", File: "/old-base/b/001.sql", MigrationType: types.MigrationTypeSingleMigration}},
			},
		},
	}
	undoFiles := []types.Migration{
		{Name: "001.undo.sql", SourceDir: "/new-base/a", File: "/new-base/a/001.undo.sql", MigrationType: types.MigrationTypeSingleMigration, Contents: "DROP TABLE a.t", CheckSum: "ua"},
		{Name: "001.undo.sql", SourceDir: "/new-base/b", File: "/new-base/b/001.undo.sql", MigrationType: types.MigrationTypeSingleMigration, Contents: "DROP TABLE b.t", CheckSum: "ub"},
	}

	plan, err := computeUndoPlan(versions, undoFiles, VersionOptions{})
	require.NoError(t, err)
	require.Len(t, plan, 2)

	bySchema := map[string]string{}
	for _, pm := range plan {
		require.Len(t, pm.Schemas, 1)
		bySchema[pm.Schemas[0]] = pm.Migration.Contents
	}
	assert.Equal(t, "DROP TABLE a.t", bySchema["a"])
	assert.Equal(t, "DROP TABLE b.t", bySchema["b"])

	// Verify sibling dir isolation: if only 'a' has an undo file, 'b' must report ErrMissingUndoMigration
	// rather than colliding onto 'a'.
	_, err = computeUndoPlan(versions, undoFiles[:1], VersionOptions{})
	require.ErrorIs(t, err, types.ErrMissingUndoMigration)
	assert.Contains(t, err.Error(), "/old-base/b/001.undo.sql")
}

func TestComputeUndoPlanConcurrentTenantIDInversion(t *testing.T) {
	// Simulate concurrent forward execution where tenant A finished 001.sql (ID=20)
	// after tenant B finished 001.sql (ID=10) and 002.sql (ID=12).
	versions := []types.Version{
		{
			ID: 5, Name: "v-concurrent", Status: types.VersionStatusCompleted,
			DBMigrations: []types.DBMigration{
				{ID: 10, VersionID: 5, Schema: "tenant_b", Status: types.MigrationStatusApplied, Migration: types.Migration{Name: "001.sql", SourceDir: "/m/tenants", File: "/m/tenants/001.sql", MigrationType: types.MigrationTypeTenantMigration}},
				{ID: 12, VersionID: 5, Schema: "tenant_b", Status: types.MigrationStatusApplied, Migration: types.Migration{Name: "002.sql", SourceDir: "/m/tenants", File: "/m/tenants/002.sql", MigrationType: types.MigrationTypeTenantMigration}},
				{ID: 20, VersionID: 5, Schema: "tenant_a", Status: types.MigrationStatusApplied, Migration: types.Migration{Name: "001.sql", SourceDir: "/m/tenants", File: "/m/tenants/001.sql", MigrationType: types.MigrationTypeTenantMigration}},
			},
		},
	}

	plan, err := computeUndoPlan(versions, sampleUndoFiles(), VersionOptions{})
	require.NoError(t, err)
	require.Len(t, plan, 2)
	// Reverse canonical order: 002.sql MUST precede 001.sql regardless of cross-tenant row IDs.
	assert.Equal(t, "/m/tenants/002.sql", plan[0].Migration.File)
	assert.Equal(t, []string{"tenant_b"}, plan[0].Schemas)
	assert.Equal(t, "/m/tenants/001.sql", plan[1].Migration.File)
	assert.ElementsMatch(t, []string{"tenant_a", "tenant_b"}, plan[1].Schemas)
}

func TestComputeUndoPlanPreservesNonAlphabeticalSingleOrder(t *testing.T) {
	// Single-schema migrations run sequentially: core/001.sql (ID=1) ran before billing/001.sql (ID=2).
	versions := []types.Version{
		{
			ID: 1, Name: "v1", Status: types.VersionStatusCompleted,
			DBMigrations: []types.DBMigration{
				{ID: 1, VersionID: 1, Schema: "core", Status: types.MigrationStatusApplied, Migration: types.Migration{Name: "001.sql", SourceDir: "/m/core", File: "/m/core/001.sql", MigrationType: types.MigrationTypeSingleMigration}},
				{ID: 2, VersionID: 1, Schema: "billing", Status: types.MigrationStatusApplied, Migration: types.Migration{Name: "001.sql", SourceDir: "/m/billing", File: "/m/billing/001.sql", MigrationType: types.MigrationTypeSingleMigration}},
			},
		},
	}
	undoFiles := []types.Migration{
		{Name: "001.undo.sql", SourceDir: "/m/core", File: "/m/core/001.undo.sql", MigrationType: types.MigrationTypeSingleMigration, Contents: "DROP TABLE core.t"},
		{Name: "001.undo.sql", SourceDir: "/m/billing", File: "/m/billing/001.undo.sql", MigrationType: types.MigrationTypeSingleMigration, Contents: "DROP TABLE billing.t"},
	}

	plan, err := computeUndoPlan(versions, undoFiles, VersionOptions{})
	require.NoError(t, err)
	require.Len(t, plan, 2)
	assert.Equal(t, "/m/billing/001.sql", plan[0].Migration.File)
	assert.Equal(t, "/m/core/001.sql", plan[1].Migration.File)
}
