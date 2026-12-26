package db

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/lukaszbudnik/migrator/v5/common"
	"github.com/lukaszbudnik/migrator/v5/types"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
)

// PlanOptions configures execution options for ExecutePlan.
type PlanOptions struct {
	// ContinueOnError applies only to ActionUndo. When true, each undo file is split into
	// individual statements and executed one-by-one so failures on unapplied statements do
	// not block subsequent cleanup statements.
	ContinueOnError bool
}

func recordedStatusForAction(action types.Action) types.MigrationStatus {
	if action == types.ActionUndo {
		return types.MigrationStatusUndone
	}
	return types.MigrationStatusApplied
}

type migrationSchemaKey struct {
	file   string
	schema string
}

// collapseActiveAppliedMigrations filters a list of applied/undone rows so that any
// non-script (file, schema) pair whose latest row by ID is 'undone' is treated as unapplied.
// Repeatable scripts are preserved unchanged. Rows with no 'undone' history keep their exact order.
func collapseActiveAppliedMigrations(rows []types.DBMigration) []types.DBMigration {
	lastUndoneID := make(map[migrationSchemaKey]int32)
	for _, r := range rows {
		if r.MigrationType == types.MigrationTypeSingleScript || r.MigrationType == types.MigrationTypeTenantScript {
			continue
		}
		if r.Status == types.MigrationStatusUndone {
			k := migrationSchemaKey{file: r.File, schema: r.Schema}
			if r.ID > lastUndoneID[k] {
				lastUndoneID[k] = r.ID
			}
		}
	}
	if len(lastUndoneID) == 0 {
		return rows
	}
	active := make([]types.DBMigration, 0, len(rows))
	for _, r := range rows {
		if r.MigrationType == types.MigrationTypeSingleScript || r.MigrationType == types.MigrationTypeTenantScript {
			active = append(active, r)
			continue
		}
		k := migrationSchemaKey{file: r.File, schema: r.Schema}
		if r.Status == types.MigrationStatusApplied && r.ID > lastUndoneID[k] {
			active = append(active, r)
		}
	}
	return active
}

type phaseGroup struct {
	isTenant     bool
	singleSchema string
	tasks        []schemaTask
}

// splitPlanIntoPhaseGroups partitions plan items into contiguous tenant or single-schema groups
// while preserving the caller's exact reverse dependency order (e.g., for undo: V_n tenants,
// V_n singles, V_{n-1} tenants, ...). Non-adjacent single-schema tasks across different schemas
// are never coalesced or reordered. Original planIdx values are retained so summary counters
// stay accurate across groups.
func splitPlanIntoPhaseGroups(plan []types.PlannedMigration) []phaseGroup {
	var groups []phaseGroup
	var cur *phaseGroup
	var idxBySchema map[string]int

	for pIdx, pm := range plan {
		if len(pm.Schemas) == 0 {
			continue
		}
		m := pm.Migration
		isTenant := m.MigrationType == types.MigrationTypeTenantMigration || m.MigrationType == types.MigrationTypeTenantScript
		singleSchema := ""
		if !isTenant && len(pm.Schemas) == 1 {
			singleSchema = pm.Schemas[0]
		}
		newGroup := cur == nil || cur.isTenant != isTenant || (!isTenant && (cur.singleSchema == "" || cur.singleSchema != singleSchema))
		if newGroup {
			groups = append(groups, phaseGroup{isTenant: isTenant, singleSchema: singleSchema})
			cur = &groups[len(groups)-1]
			idxBySchema = make(map[string]int)
		}
		item := plannedItem{planIdx: pIdx, migration: m}
		for _, s := range pm.Schemas {
			pos, ok := idxBySchema[s]
			if !ok {
				pos = len(cur.tasks)
				idxBySchema[s] = pos
				cur.tasks = append(cur.tasks, schemaTask{schema: s})
			}
			cur.tasks[pos].items = append(cur.tasks[pos].items, item)
		}
	}
	return groups
}

func dispatchPlanExecution(
	ctx context.Context,
	action types.Action,
	plan []types.PlannedMigration,
	stopOnFailure bool,
	concurrency int,
	execTask func(task schemaTask, isTenant bool) schemaRunOutcome,
) ([]schemaRunOutcome, bool, error) {
	if action == types.ActionUndo {
		groups := splitPlanIntoPhaseGroups(plan)
		return runPhaseGroups(ctx, groups, stopOnFailure, concurrency, execTask)
	}
	singleTasks, tenantTasks := splitPlanIntoSchemaTasks(plan)
	return runSchemaTasks(ctx, singleTasks, tenantTasks, stopOnFailure, concurrency, execTask)
}

func runPhaseGroups(
	ctx context.Context,
	groups []phaseGroup,
	stopOnFailure bool,
	concurrency int,
	execFn func(task schemaTask, isTenant bool) schemaRunOutcome,
) (allOutcomes []schemaRunOutcome, singleFailed bool, ctxErr error) {
	for _, g := range groups {
		var outcomes []schemaRunOutcome
		var sFailed bool
		if g.isTenant {
			outcomes, sFailed, ctxErr = runSchemaTasks(ctx, nil, g.tasks, stopOnFailure, concurrency, execFn)
		} else {
			outcomes, sFailed, ctxErr = runSchemaTasks(ctx, g.tasks, nil, stopOnFailure, 1, execFn)
		}
		allOutcomes = append(allOutcomes, outcomes...)
		if sFailed {
			return allOutcomes, true, ctxErr
		}
		if ctxErr != nil {
			return allOutcomes, false, ctxErr
		}
		for _, o := range outcomes {
			if o.failedMig != nil {
				return allOutcomes, false, ctxErr
			}
		}
	}
	return allOutcomes, false, ctxErr
}

// matchDollarQuote checks whether s[pos:] begins a PostgreSQL dollar-quote delimiter ($tag$ or $$).
func matchDollarQuote(s string, pos int) (string, bool) {
	if s[pos] != '$' {
		return "", false
	}
	for j := pos + 1; j < len(s); j++ {
		c := s[j]
		if c == '$' {
			return s[pos : j+1], true
		}
		isAlpha := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
		isDigit := c >= '0' && c <= '9'
		if j == pos+1 && !isAlpha {
			return "", false
		}
		if !isAlpha && !isDigit {
			return "", false
		}
	}
	return "", false
}

func hasExecutableCode(src string, lineCommentPrefix string) bool {
	i := 0
	n := len(src)
	lp := len(lineCommentPrefix)
	for i < n {
		c := src[i]
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
			i++
			continue
		}
		if lp > 0 && i+lp <= n && src[i:i+lp] == lineCommentPrefix {
			i += lp
			for i < n && src[i] != '\n' {
				i++
			}
			continue
		}
		if c == '/' && i+1 < n && src[i+1] == '*' {
			i += 2
			for i+1 < n && !(src[i] == '*' && src[i+1] == '/') {
				i++
			}
			i += 2
			continue
		}
		return true
	}
	return false
}

// splitSQLStatements splits a SQL script on top-level semicolons while respecting strings,
// double-quoted/backtick/bracket identifiers, line/block comments, and PostgreSQL dollar quotes.
// Backslash escapes inside single-quoted literals are disabled by default (ANSI SQL / PostgreSQL / MSSQL).
func splitSQLStatements(contents string) []string {
	return splitSQLStatementsForDialect(contents, false, true)
}

func splitSQLStatementsForDialect(contents string, allowBackslashEscape, allowBracketIdent bool) []string {
	var stmts []string
	var buf strings.Builder
	n := len(contents)

	flush := func() {
		s := strings.TrimSpace(buf.String())
		buf.Reset()
		if s != "" && hasExecutableCode(s, "--") {
			stmts = append(stmts, s)
		}
	}

	i := 0
	for i < n {
		c := contents[i]
		switch {
		case c == '-' && i+1 < n && contents[i+1] == '-':
			buf.WriteByte(c)
			buf.WriteByte(contents[i+1])
			i += 2
			for i < n && contents[i] != '\n' {
				buf.WriteByte(contents[i])
				i++
			}
		case c == '/' && i+1 < n && contents[i+1] == '*':
			buf.WriteByte(c)
			buf.WriteByte(contents[i+1])
			i += 2
			for i < n {
				buf.WriteByte(contents[i])
				if i+1 < n && contents[i] == '*' && contents[i+1] == '/' {
					buf.WriteByte(contents[i+1])
					i += 2
					break
				}
				i++
			}
		case c == '\'':
			buf.WriteByte(c)
			i++
			for i < n {
				ch := contents[i]
				buf.WriteByte(ch)
				i++
				if allowBackslashEscape && ch == '\\' && i < n {
					buf.WriteByte(contents[i])
					i++
					continue
				}
				if ch == '\'' {
					if i < n && contents[i] == '\'' {
						buf.WriteByte(contents[i])
						i++
						continue
					}
					break
				}
			}
		case c == '"', c == '`':
			quote := c
			buf.WriteByte(c)
			i++
			for i < n {
				ch := contents[i]
				buf.WriteByte(ch)
				i++
				if ch == quote {
					if i < n && contents[i] == quote {
						buf.WriteByte(contents[i])
						i++
						continue
					}
					break
				}
			}
		case c == '[' && allowBracketIdent:
			buf.WriteByte(c)
			i++
			for i < n {
				ch := contents[i]
				buf.WriteByte(ch)
				i++
				if ch == ']' {
					if i < n && contents[i] == ']' {
						buf.WriteByte(contents[i])
						i++
						continue
					}
					break
				}
			}
		case c == '$':
			if tag, ok := matchDollarQuote(contents, i); ok {
				buf.WriteString(tag)
				i += len(tag)
				end := strings.Index(contents[i:], tag)
				if end == -1 {
					buf.WriteString(contents[i:])
					i = n
				} else {
					buf.WriteString(contents[i : i+end+len(tag)])
					i += end + len(tag)
				}
			} else {
				buf.WriteByte(c)
				i++
			}
		case c == ';':
			flush()
			i++
		default:
			buf.WriteByte(c)
			i++
		}
	}
	flush()
	return stmts
}

// splitMongoCommands splits a MongoDB migration script on top-level semicolons outside
// quotes, brackets/braces/parens, and JS line/block comments. JS comments outside strings
// are stripped so executeMongoDBCommand never silently skips a commented db.* statement.
func splitMongoCommands(contents string) []string {
	var cmds []string
	var buf strings.Builder
	n := len(contents)
	depth := 0

	flush := func() {
		s := strings.TrimSpace(buf.String())
		buf.Reset()
		if s != "" && hasExecutableCode(s, "//") {
			cmds = append(cmds, s)
		}
	}

	i := 0
	for i < n {
		c := contents[i]
		switch {
		case c == '/' && i+1 < n && contents[i+1] == '/':
			i += 2
			for i < n && contents[i] != '\n' {
				i++
			}
			if buf.Len() > 0 {
				buf.WriteByte(' ')
			}
		case c == '/' && i+1 < n && contents[i+1] == '*':
			i += 2
			for i < n {
				if i+1 < n && contents[i] == '*' && contents[i+1] == '/' {
					i += 2
					break
				}
				i++
			}
			if buf.Len() > 0 {
				buf.WriteByte(' ')
			}
		case c == '\'', c == '"':
			quote := c
			buf.WriteByte(c)
			i++
			for i < n {
				ch := contents[i]
				buf.WriteByte(ch)
				i++
				if ch == '\\' && i < n {
					buf.WriteByte(contents[i])
					i++
					continue
				}
				if ch == quote {
					break
				}
			}
		case c == '(', c == '{', c == '[':
			depth++
			buf.WriteByte(c)
			i++
		case c == ')', c == '}', c == ']':
			if depth > 0 {
				depth--
			}
			buf.WriteByte(c)
			i++
		case c == ';' && depth == 0:
			flush()
			i++
		default:
			buf.WriteByte(c)
			i++
		}
	}
	flush()
	return cmds
}

func (bc *baseConnector) insertMigrationStandaloneWithStatus(ctx context.Context, sqlDB *sql.DB, versionID int32, m types.Migration, schema string, status types.MigrationStatus, errMsg string) error {
	insertSQL := bc.dialect.GetMigrationInsertSQL()
	_, err := sqlDB.ExecContext(ctx, insertSQL, m.Name, m.SourceDir, m.File, m.MigrationType, schema, m.Contents, m.CheckSum, versionID, string(status), errMsg)
	return err
}

func (bc *baseConnector) executeUndoSchemaTaskContinueOnError(ctx context.Context, sqlDB *sql.DB, versionID int32, task schemaTask, isTenant bool) schemaRunOutcome {
	outcome := schemaRunOutcome{schema: task.schema, isTenant: isTenant}
	schemaPlaceHolder := bc.getSchemaPlaceHolder()
	driverLower := ""
	if bc.dialect != nil {
		driverLower = strings.ToLower(bc.dialect.GetDriverName())
	}
	allowBackslashEscape := strings.Contains(driverLower, "mysql")
	allowBracketIdent := strings.Contains(driverLower, "mssql") || strings.Contains(driverLower, "sqlserver")

	for _, item := range task.items {
		if ctx.Err() != nil {
			return outcome
		}
		m := item.migration
		rendered := strings.ReplaceAll(m.Contents, schemaPlaceHolder, task.schema)
		stmts := splitSQLStatementsForDialect(rendered, allowBackslashEscape, allowBracketIdent)
		var warnings []string

		for idx, stmt := range stmts {
			if err := ctx.Err(); err != nil {
				mCopy := m
				outcome.failedMig = &mCopy
				outcome.failedErr = err
				bc.insertFailedMigrationStandalone(ctx, sqlDB, versionID, mCopy, task.schema, err.Error())
				return outcome
			}
			if _, err := sqlDB.ExecContext(ctx, stmt); err != nil {
				if ctx.Err() != nil {
					mCopy := m
					outcome.failedMig = &mCopy
					outcome.failedErr = err
					bc.insertFailedMigrationStandalone(ctx, sqlDB, versionID, mCopy, task.schema, err.Error())
					return outcome
				}
				msg := fmt.Sprintf("statement %d failed: %v", idx+1, err)
				warnings = append(warnings, msg)
				common.LogWarn(ctx, "Undo continue-on-error warning for %s on schema %s: %s", m.File, task.schema, msg)
			}
		}

		errSummary := strings.Join(warnings, "; ")
		if err := bc.insertMigrationStandaloneWithStatus(ctx, sqlDB, versionID, m, task.schema, types.MigrationStatusUndone, errSummary); err != nil {
			mCopy := m
			outcome.failedMig = &mCopy
			outcome.failedErr = fmt.Errorf("failed to record undone migration metadata: %w", err)
			return outcome
		}
		outcome.applied = append(outcome.applied, item)
	}
	return outcome
}

func (bc *baseConnector) createVersionUndoContinueOnError(ctx context.Context, sqlDB *sql.DB, versionName string, plan []types.PlannedMigration, totalTenants int32) (*types.Summary, *types.Version, error) {
	startedAt := time.Now()
	versionID, err := bc.insertVersionStandalone(ctx, sqlDB, versionName, types.VersionStatusInProgress)
	if err != nil {
		return nil, nil, err
	}

	groups := splitPlanIntoPhaseGroups(plan)
	allOutcomes, _, ctxErr := runPhaseGroups(ctx, groups, false, bc.config.GetTenantConcurrency(), func(task schemaTask, isTenant bool) schemaRunOutcome {
		return bc.executeUndoSchemaTaskContinueOnError(ctx, sqlDB, versionID, task, isTenant)
	})
	if ctxErr == nil {
		ctxErr = ctx.Err()
	}

	return finalizeGranularVersion(ctx, granularFinalizerConfig{
		versionID:     versionID,
		versionName:   versionName,
		startedAt:     startedAt,
		totalTenants:  totalTenants,
		outcomes:      allOutcomes,
		ctxErr:        ctxErr,
		returnFailErr: true,
		driverLabel:   "SQL",
		targetLabel:   "schema",
		updateStatus:  func(status types.VersionStatus) { bc.updateVersionStatusStandalone(ctx, sqlDB, versionID, status) },
		loadVersion:   bc.GetVersionByID,
	})
}

func (mc *mongoDBConnector) executeMongoUndoSchemaTaskContinueOnError(ctx context.Context, client *mongo.Client, mdb *mongo.Database, versionID int32, task schemaTask, isTenant bool) schemaRunOutcome {
	outcome := schemaRunOutcome{schema: task.schema, isTenant: isTenant}
	schemaPlaceHolder := mc.config.SchemaPlaceHolder
	if schemaPlaceHolder == "" {
		schemaPlaceHolder = defaultSchemaPlaceHolder
	}

	for _, item := range task.items {
		if ctx.Err() != nil {
			return outcome
		}
		m := item.migration
		rendered := strings.ReplaceAll(m.Contents, schemaPlaceHolder, task.schema)
		cmds := splitMongoCommands(rendered)
		targetDB := client.Database(task.schema)
		var warnings []string

		for idx, cmd := range cmds {
			if err := ctx.Err(); err != nil {
				mCopy := m
				outcome.failedMig = &mCopy
				outcome.failedErr = err
				auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultLockReleaseTimeout)
				_ = mc.recordMigration(auditCtx, mdb, versionID, mCopy, task.schema, types.MigrationStatusFailed, err.Error())
				cancel()
				return outcome
			}
			if err := mc.executeMongoDBCommand(ctx, client, targetDB, cmd); err != nil {
				if ctx.Err() != nil {
					mCopy := m
					outcome.failedMig = &mCopy
					outcome.failedErr = err
					auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultLockReleaseTimeout)
					_ = mc.recordMigration(auditCtx, mdb, versionID, mCopy, task.schema, types.MigrationStatusFailed, err.Error())
					cancel()
					return outcome
				}
				msg := fmt.Sprintf("command %d failed: %v", idx+1, err)
				warnings = append(warnings, msg)
				common.LogWarn(ctx, "MongoDB undo continue-on-error warning for %s on database %s: %s", m.File, task.schema, msg)
			}
		}

		errSummary := strings.Join(warnings, "; ")
		if err := mc.recordMigration(ctx, mdb, versionID, m, task.schema, types.MigrationStatusUndone, errSummary); err != nil {
			mCopy := m
			outcome.failedMig = &mCopy
			outcome.failedErr = fmt.Errorf("failed to record undone migration metadata: %w", err)
			return outcome
		}
		outcome.applied = append(outcome.applied, item)
	}
	return outcome
}

// extractFirstObject slices the first balanced {...} JSON/JS object starting at or after s[0],
// ignoring braces inside single- or double-quoted strings.
func extractFirstObject(s string) (string, bool) {
	start := strings.Index(s, "{")
	if start == -1 {
		return "", false
	}
	depth := 0
	var quote byte
	for i := start; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if c == '\\' && i+1 < len(s) {
				i++
				continue
			}
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '\'' || c == '"' {
			quote = c
			continue
		}
		if c == '{' {
			depth++
		} else if c == '}' {
			depth--
			if depth == 0 {
				return s[start : i+1], true
			}
		}
	}
	return "", false
}

// handleDelete executes deleteOne or deleteMany on a MongoDB collection.
func (mc *mongoDBConnector) handleDelete(ctx context.Context, col *mongo.Collection, args string, many bool) error {
	obj, ok := extractFirstObject(args)
	if !ok {
		return fmt.Errorf("invalid delete syntax")
	}
	filterJSON := mc.jsToJSON(obj)
	var filter bson.M
	if err := bson.UnmarshalExtJSON([]byte(filterJSON), false, &filter); err != nil {
		return fmt.Errorf("failed to parse delete filter: %w", err)
	}
	if many {
		_, err := col.DeleteMany(ctx, filter)
		return err
	}
	_, err := col.DeleteOne(ctx, filter)
	return err
}

// handleDropIndex executes dropIndex('indexName') or dropIndex({field: 1}) on a MongoDB collection.
func (mc *mongoDBConnector) handleDropIndex(ctx context.Context, col *mongo.Collection, args string) error {
	trimmed := strings.TrimSpace(args)
	if strings.HasPrefix(trimmed, "(") && strings.HasSuffix(trimmed, ")") && len(trimmed) >= 2 {
		trimmed = strings.TrimSpace(trimmed[1 : len(trimmed)-1])
	}
	if trimmed == "" {
		return fmt.Errorf("invalid dropIndex syntax: missing index name or key spec")
	}
	if strings.HasPrefix(trimmed, "{") {
		obj, ok := extractFirstObject(trimmed)
		if !ok {
			return fmt.Errorf("invalid dropIndex syntax")
		}
		keyJSON := mc.jsToJSON(obj)
		var keys bson.D
		if err := bson.UnmarshalExtJSON([]byte(keyJSON), false, &keys); err != nil {
			return fmt.Errorf("failed to parse dropIndex key spec: %w", err)
		}
		cmd := bson.D{
			{Key: "dropIndexes", Value: col.Name()},
			{Key: "index", Value: keys},
		}
		return col.Database().RunCommand(ctx, cmd).Err()
	}
	if len(trimmed) >= 2 &&
		((trimmed[0] == '\'' && trimmed[len(trimmed)-1] == '\'') ||
			(trimmed[0] == '"' && trimmed[len(trimmed)-1] == '"')) {
		name := trimmed[1 : len(trimmed)-1]
		if name == "" {
			return fmt.Errorf("invalid dropIndex syntax: empty index name")
		}
		_, err := col.Indexes().DropOne(ctx, name)
		return err
	}
	return fmt.Errorf("invalid dropIndex syntax: %s", args)
}
