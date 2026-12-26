package coordinator

import (
	"fmt"
	"path"
	"sort"
	"strings"

	"github.com/lukaszbudnik/migrator/v5/loader"
	"github.com/lukaszbudnik/migrator/v5/types"
)

// VersionOptions configures optional arguments for CreateVersionWithOptions.
type VersionOptions struct {
	TargetVersion   *int32
	ContinueOnError bool
}

type portableUndoKey struct {
	migrationType types.MigrationType
	dirBase       string
	forwardName   string
}

func baseNameAnySep(p string) string {
	idx := strings.LastIndexAny(p, "/\\")
	if idx >= 0 {
		return p[idx+1:]
	}
	return p
}

func dirBaseAnySep(p string) string {
	idx := strings.LastIndexAny(p, "/\\")
	if idx >= 0 {
		return baseNameAnySep(strings.TrimRight(p[:idx], "/\\"))
	}
	return path.Base(p)
}

func computeUndoPlan(versions []types.Version, undoMigrations []types.Migration, opts VersionOptions) ([]types.PlannedMigration, error) {
	if opts.TargetVersion != nil && *opts.TargetVersion < 0 {
		return nil, fmt.Errorf("%w: targetVersion must be >= 0, got %d", types.ErrInvalidAction, *opts.TargetVersion)
	}

	versionByID := make(map[int32]types.Version, len(versions))
	var versionIDs []int32
	var allRows []types.DBMigration

	for _, v := range versions {
		versionByID[v.ID] = v
		versionIDs = append(versionIDs, v.ID)
		for _, dbm := range v.DBMigrations {
			if dbm.MigrationType == types.MigrationTypeSingleScript || dbm.MigrationType == types.MigrationTypeTenantScript {
				continue
			}
			if dbm.VersionID == 0 {
				dbm.VersionID = v.ID
			}
			dbm.Status = types.NormalizeMigrationStatus(string(dbm.Status))
			allRows = append(allRows, dbm)
		}
	}

	sort.Slice(allRows, func(i, j int) bool {
		if allRows[i].ID != allRows[j].ID {
			return allRows[i].ID < allRows[j].ID
		}
		return allRows[i].VersionID < allRows[j].VersionID
	})

	type pairState struct {
		activeVerID int32
		activeDBM   types.DBMigration
		failedVerID int32
		failedDBM   types.DBMigration
	}
	states := make(map[migrationSchemaKey]*pairState)

	for _, dbm := range allRows {
		k := migrationSchemaKey{file: dbm.File, schema: dbm.Schema}
		st := states[k]
		if st == nil {
			st = &pairState{}
			states[k] = st
		}
		switch dbm.Status {
		case types.MigrationStatusApplied:
			if st.activeVerID == 0 {
				st.activeVerID = dbm.VersionID
				st.activeDBM = dbm
			}
			st.failedVerID = 0
		case types.MigrationStatusUndone:
			st.activeVerID = 0
			st.failedVerID = 0
		case types.MigrationStatusFailed:
			if st.activeVerID == 0 {
				st.failedVerID = dbm.VersionID
				st.failedDBM = dbm
			}
		}
	}

	appliedByVer := make(map[int32][]types.DBMigration)
	failedByVer := make(map[int32][]types.DBMigration)
	for _, st := range states {
		if st.activeVerID > 0 {
			appliedByVer[st.activeVerID] = append(appliedByVer[st.activeVerID], st.activeDBM)
		}
		if st.failedVerID > 0 {
			failedByVer[st.failedVerID] = append(failedByVer[st.failedVerID], st.failedDBM)
		}
	}

	sort.Slice(versionIDs, func(i, j int) bool {
		return versionIDs[i] > versionIDs[j]
	})

	// Safety guard: when targetVersion is omitted and !ContinueOnError, do not silently skip
	// a newer failed-only version and accidentally roll back an older healthy version.
	if opts.TargetVersion == nil && !opts.ContinueOnError {
		for _, vid := range versionIDs {
			hasApplied := len(appliedByVer[vid]) > 0
			hasFailed := len(failedByVer[vid]) > 0
			if hasApplied || hasFailed {
				if !hasApplied && hasFailed {
					v := versionByID[vid]
					return nil, fmt.Errorf("%w: latest version %d (%q) has failed migrations and no applied migrations; re-run undo with --continue-on-error (or --target-version %d with continueOnError) to clean up partially applied changes", types.ErrInvalidAction, v.ID, v.Name, v.ID)
				}
				break
			}
		}
	}

	if opts.TargetVersion != nil && *opts.TargetVersion > 0 {
		if _, ok := versionByID[*opts.TargetVersion]; !ok {
			return nil, fmt.Errorf("%w: target version %d not found", types.ErrNotFound, *opts.TargetVersion)
		}
	}

	var eligible []int32
	for _, vid := range versionIDs {
		if len(appliedByVer[vid]) > 0 || (opts.ContinueOnError && len(failedByVer[vid]) > 0) {
			eligible = append(eligible, vid)
		}
	}

	var selected []int32
	switch {
	case opts.TargetVersion == nil:
		if len(eligible) == 0 {
			return nil, nil
		}
		selected = eligible[:1]
	case *opts.TargetVersion == 0:
		if len(eligible) == 0 {
			return nil, nil
		}
		selected = eligible
	default:
		tv := *opts.TargetVersion
		foundTarget := false
		for _, vid := range eligible {
			if vid >= tv {
				selected = append(selected, vid)
				if vid == tv {
					foundTarget = true
				}
			}
		}
		if !foundTarget {
			return nil, fmt.Errorf("%w: target version %d has no undoable migrations (already undone, metadata-only, or failed-only without continueOnError)", types.ErrInvalidAction, tv)
		}
	}

	// Build exact and portable undo file lookup maps.
	undoByExact := make(map[string]types.Migration, len(undoMigrations))
	undoByPortable := make(map[portableUndoKey]types.Migration, len(undoMigrations))
	for _, u := range undoMigrations {
		if fwdFile, ok := loader.ForwardFileForUndo(u.File); ok {
			undoByExact[fwdFile] = u
		}
		if fwdName, ok := loader.ForwardNameForUndo(baseNameAnySep(u.Name)); ok {
			pk := portableUndoKey{
				migrationType: u.MigrationType,
				dirBase:       dirBaseAnySep(u.SourceDir),
				forwardName:   fwdName,
			}
			undoByPortable[pk] = u
		}
	}

	lookupUndo := func(dbm types.DBMigration) (types.Migration, bool) {
		if u, ok := undoByExact[dbm.File]; ok {
			return u, true
		}
		pk := portableUndoKey{
			migrationType: dbm.MigrationType,
			dirBase:       dirBaseAnySep(dbm.SourceDir),
			forwardName:   baseNameAnySep(dbm.Name),
		}
		u, ok := undoByPortable[pk]
		return u, ok
	}

	var plan []types.PlannedMigration
	var missingFiles []string
	seenMissing := make(map[string]bool)

	for _, vid := range selected {
		items := make([]types.DBMigration, 0, len(appliedByVer[vid])+len(failedByVer[vid]))
		items = append(items, appliedByVer[vid]...)
		if opts.ContinueOnError {
			items = append(items, failedByVer[vid]...)
		}
		sort.Slice(items, func(i, j int) bool {
			return items[i].ID > items[j].ID
		})

		var tenantOrder []string
		tenantSchemas := make(map[string][]string)
		tenantSample := make(map[string]types.DBMigration)
		tenantSeenSchema := make(map[migrationSchemaKey]bool)

		var singleOrder []string
		singleSample := make(map[string]types.DBMigration)
		singleSchemas := make(map[string][]string)
		singleSeenSchema := make(map[migrationSchemaKey]bool)

		for _, dbm := range items {
			k := migrationSchemaKey{file: dbm.File, schema: dbm.Schema}
			if dbm.MigrationType == types.MigrationTypeTenantMigration {
				if _, exists := tenantSample[dbm.File]; !exists {
					tenantSample[dbm.File] = dbm
					tenantOrder = append(tenantOrder, dbm.File)
				}
				if !tenantSeenSchema[k] {
					tenantSeenSchema[k] = true
					tenantSchemas[dbm.File] = append(tenantSchemas[dbm.File], dbm.Schema)
				}
			} else {
				if _, exists := singleSample[dbm.File]; !exists {
					singleSample[dbm.File] = dbm
					singleOrder = append(singleOrder, dbm.File)
				}
				if !singleSeenSchema[k] {
					singleSeenSchema[k] = true
					singleSchemas[dbm.File] = append(singleSchemas[dbm.File], dbm.Schema)
				}
			}
		}

		appendGroup := func(order []string, samples map[string]types.DBMigration, schemas map[string][]string) {
			for _, f := range order {
				dbm := samples[f]
				undoSrc, ok := lookupUndo(dbm)
				if !ok {
					expected := loader.UndoFileFor(dbm.File)
					if !seenMissing[expected] {
						seenMissing[expected] = true
						missingFiles = append(missingFiles, expected)
					}
					continue
				}
				plan = append(plan, types.PlannedMigration{
					Migration: types.Migration{
						Name:          dbm.Name,
						SourceDir:     dbm.SourceDir,
						File:          dbm.File,
						MigrationType: dbm.MigrationType,
						Contents:      undoSrc.Contents,
						CheckSum:      undoSrc.CheckSum,
					},
					Schemas: schemas[f],
				})
			}
		}

		// Reverse dependency order: tenant migrations first, then single-schema migrations.
		appendGroup(tenantOrder, tenantSample, tenantSchemas)
		appendGroup(singleOrder, singleSample, singleSchemas)
	}

	if len(missingFiles) > 0 {
		return nil, fmt.Errorf("%w: missing undo migration file(s): %s", types.ErrMissingUndoMigration, strings.Join(missingFiles, ", "))
	}

	return plan, nil
}
