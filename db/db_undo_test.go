package db

import (
	"context"
	"errors"
	"testing"

	"github.com/lukaszbudnik/migrator/v5/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSplitSQLStatements(t *testing.T) {
	script := `
-- header comment; ignored
/* block comment;
   still ignored */
INSERT INTO t VALUES ('a;b', 'it''s;ok');
CREATE TABLE "my;table" (id int);
CREATE TABLE ` + "`semi;col`" + ` (id int);
CREATE TABLE [dbo].[brack;et] (id int);
DO $$
BEGIN
  PERFORM 'inside;dollar';
END $$;
-- trailing comment only;
`
	stmts := splitSQLStatements(script)
	require.Len(t, stmts, 5)
	assert.Contains(t, stmts[0], "INSERT INTO t VALUES ('a;b', 'it''s;ok')")
	assert.Equal(t, `CREATE TABLE "my;table" (id int)`, stmts[1])
	assert.Equal(t, "CREATE TABLE `semi;col` (id int)", stmts[2])
	assert.Equal(t, "CREATE TABLE [dbo].[brack;et] (id int)", stmts[3])
	assert.Contains(t, stmts[4], "PERFORM 'inside;dollar';")
}

func TestSplitMongoCommands(t *testing.T) {
	script := `
// comment; ignored
db.users.insertOne({ note: "hello;world" });
/* multi-line;
   comment */
db.users.deleteMany({ role: 'temp' });
db.users.dropIndex("idx_email");
db.users.drop();
`
	cmds := splitMongoCommands(script)
	require.Len(t, cmds, 4)
	assert.Contains(t, cmds[0], `insertOne({ note: "hello;world" })`)
	assert.Contains(t, cmds[1], `db.users.deleteMany({ role: 'temp' })`)
	assert.Equal(t, `db.users.dropIndex("idx_email")`, cmds[2])
	assert.Equal(t, `db.users.drop()`, cmds[3])
}

func TestCollapseActiveAppliedMigrations(t *testing.T) {
	rows := []types.DBMigration{
		{ID: 1, Schema: "ref", Status: types.MigrationStatusApplied, Migration: types.Migration{File: "ref/001.sql", MigrationType: types.MigrationTypeSingleMigration}},
		{ID: 2, Schema: "acme", Status: types.MigrationStatusApplied, Migration: types.Migration{File: "tenants/001.sql", MigrationType: types.MigrationTypeTenantMigration}},
		{ID: 3, Schema: "acme", Status: types.MigrationStatusUndone, Migration: types.Migration{File: "tenants/001.sql", MigrationType: types.MigrationTypeTenantMigration}},
		{ID: 4, Schema: "ref", Status: types.MigrationStatusApplied, Migration: types.Migration{File: "scripts/s.sql", MigrationType: types.MigrationTypeSingleScript}},
		{ID: 5, Schema: "acme", Status: types.MigrationStatusApplied, Migration: types.Migration{File: "tenants/001.sql", MigrationType: types.MigrationTypeTenantMigration}},
		{ID: 6, Schema: "globex", Status: types.MigrationStatusApplied, Migration: types.Migration{File: "tenants/001.sql", MigrationType: types.MigrationTypeTenantMigration}},
		{ID: 7, Schema: "globex", Status: types.MigrationStatusUndone, Migration: types.Migration{File: "tenants/001.sql", MigrationType: types.MigrationTypeTenantMigration}},
	}
	active := collapseActiveAppliedMigrations(rows)
	var ids []int32
	for _, r := range active {
		ids = append(ids, r.ID)
	}
	assert.Equal(t, []int32{1, 4, 5}, ids)
}

func TestSplitPlanIntoPhaseGroupsPreservesOrderAndPlanIdx(t *testing.T) {
	plan := []types.PlannedMigration{
		{Migration: types.Migration{File: "t/v2.sql", MigrationType: types.MigrationTypeTenantMigration}, Schemas: []string{"acme", "globex"}},
		{Migration: types.Migration{File: "r/v2.sql", MigrationType: types.MigrationTypeSingleMigration}, Schemas: []string{"ref"}},
		{Migration: types.Migration{File: "t/v1.sql", MigrationType: types.MigrationTypeTenantMigration}, Schemas: []string{"acme"}},
		{Migration: types.Migration{File: "r/v1.sql", MigrationType: types.MigrationTypeSingleMigration}, Schemas: []string{"ref"}},
	}
	groups := splitPlanIntoPhaseGroups(plan)
	require.Len(t, groups, 4)
	assert.True(t, groups[0].isTenant)
	assert.Equal(t, 0, groups[0].tasks[0].items[0].planIdx)
	assert.False(t, groups[1].isTenant)
	assert.Equal(t, 1, groups[1].tasks[0].items[0].planIdx)
	assert.True(t, groups[2].isTenant)
	assert.Equal(t, 2, groups[2].tasks[0].items[0].planIdx)
	assert.False(t, groups[3].isTenant)
	assert.Equal(t, 3, groups[3].tasks[0].items[0].planIdx)
}

func TestRunPhaseGroupsHaltsNextPhaseWhenTenantFailsEvenUnderContinue(t *testing.T) {
	groups := []phaseGroup{
		{
			isTenant: true,
			tasks: []schemaTask{
				{schema: "acme", items: []plannedItem{{planIdx: 0, migration: types.Migration{File: "t/v2.undo.sql"}}}},
				{schema: "globex", items: []plannedItem{{planIdx: 0, migration: types.Migration{File: "t/v2.undo.sql"}}}},
			},
		},
		{
			isTenant: false,
			tasks: []schemaTask{
				{schema: "ref", items: []plannedItem{{planIdx: 1, migration: types.Migration{File: "r/v2.undo.sql"}}}},
			},
		},
	}

	var executed []string
	outcomes, singleFailed, ctxErr := runPhaseGroups(context.Background(), groups, false, 1, func(task schemaTask, isTenant bool) schemaRunOutcome {
		executed = append(executed, task.schema)
		if task.schema == "acme" {
			m := task.items[0].migration
			return schemaRunOutcome{schema: task.schema, isTenant: isTenant, failedMig: &m, failedErr: errors.New("boom")}
		}
		return schemaRunOutcome{schema: task.schema, isTenant: isTenant, applied: task.items}
	})

	assert.NoError(t, ctxErr)
	assert.False(t, singleFailed)
	assert.Equal(t, []string{"acme", "globex"}, executed, "both tenants in Phase 1 should run under continue, but Phase 2 must not execute")
	assert.Len(t, outcomes, 2)
}
