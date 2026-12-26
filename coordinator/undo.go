package coordinator

import (
	"fmt"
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

func dirBaseName(p string) string {
	trimmed := strings.TrimRight(p, "/\\")
	if trimmed == "" {
		return ""
	}
	return baseNameAnySep(trimmed)
}

type undoState struct {
	versionByID  map[int32]types.Version
	versionIDs   []int32
	appliedByVer map[int32][]types.DBMigration
	failedByVer  map[int32][]types.DBMigration
}

func reconstructUndoState(versions []types.Version) undoState {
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

	return undoState{
		versionByID:  versionByID,
		versionIDs:   versionIDs,
		appliedByVer: appliedByVer,
		failedByVer:  failedByVer,
	}
}

func selectUndoVersions(st undoState, opts VersionOptions) ([]int32, error) {
	if opts.TargetVersion != nil && *opts.TargetVersion < 0 {
		return nil, fmt.Errorf("%w: targetVersion must be >= 0, got %d", types.ErrInvalidAction, *opts.TargetVersion)
	}

	// Safety guard: when targetVersion is omitted and !ContinueOnError, do not silently skip
	// a newer failed-only version and accidentally roll back an older healthy version.
	if opts.TargetVersion == nil && !opts.ContinueOnError {
		for _, vid := range st.versionIDs {
			hasApplied := len(st.appliedByVer[vid]) > 0
			hasFailed := len(st.failedByVer[vid]) > 0
			if hasApplied || hasFailed {
				if !hasApplied && hasFailed {
					v := st.versionByID[vid]
					return nil, fmt.Errorf("%w: latest version %d (%q) has failed migrations and no applied migrations; re-run undo with --continue-on-error (or --target-version %d with continueOnError) to clean up partially applied changes", types.ErrInvalidAction, v.ID, v.Name, v.ID)
				}
				break
			}
		}
	}

	if opts.TargetVersion != nil && *opts.TargetVersion > 0 {
		if _, ok := st.versionByID[*opts.TargetVersion]; !ok {
			return nil, fmt.Errorf("%w: target version %d not found", types.ErrNotFound, *opts.TargetVersion)
		}
	}

	var eligible []int32
	for _, vid := range st.versionIDs {
		if len(st.appliedByVer[vid]) > 0 || (opts.ContinueOnError && len(st.failedByVer[vid]) > 0) {
			eligible = append(eligible, vid)
		}
	}

	switch {
	case opts.TargetVersion == nil:
		if len(eligible) == 0 {
			return nil, nil
		}
		return eligible[:1], nil
	case *opts.TargetVersion == 0:
		if len(eligible) == 0 {
			return nil, nil
		}
		return eligible, nil
	default:
		tv := *opts.TargetVersion
		var selected []int32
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
		return selected, nil
	}
}

func buildUndoLookup(undoMigrations []types.Migration) func(types.DBMigration) (types.Migration, bool) {
	undoByExact := make(map[string]types.Migration, len(undoMigrations))
	undoByPortable := make(map[portableUndoKey]types.Migration, len(undoMigrations))
	for _, u := range undoMigrations {
		if fwdFile, ok := loader.ForwardFileForUndo(u.File); ok {
			undoByExact[fwdFile] = u
		}
		if fwdName, ok := loader.ForwardNameForUndo(baseNameAnySep(u.Name)); ok {
			pk := portableUndoKey{
				migrationType: u.MigrationType,
				dirBase:       dirBaseName(u.SourceDir),
				forwardName:   fwdName,
			}
			undoByPortable[pk] = u
		}
	}

	return func(dbm types.DBMigration) (types.Migration, bool) {
		if u, ok := undoByExact[dbm.File]; ok {
			return u, true
		}
		pk := portableUndoKey{
			migrationType: dbm.MigrationType,
			dirBase:       dirBaseName(dbm.SourceDir),
			forwardName:   baseNameAnySep(dbm.Name),
		}
		u, ok := undoByPortable[pk]
		return u, ok
	}
}

func sortFilesReverseCanonical(files []string, samples map[string]types.DBMigration) {
	sort.Slice(files, func(i, j int) bool {
		a := samples[files[i]]
		b := samples[files[j]]
		an := baseNameAnySep(a.Name)
		bn := baseNameAnySep(b.Name)
		if an != bn {
			return an > bn
		}
		return a.File > b.File
	})
}

func buildUndoPlan(st undoState, selected []int32, undoMigrations []types.Migration, opts VersionOptions) ([]types.PlannedMigration, error) {
	lookupUndo := buildUndoLookup(undoMigrations)

	var plan []types.PlannedMigration
	var missingFiles []string
	seenMissing := make(map[string]bool)

	for _, vid := range selected {
		items := make([]types.DBMigration, 0, len(st.appliedByVer[vid])+len(st.failedByVer[vid]))
		items = append(items, st.appliedByVer[vid]...)
		if opts.ContinueOnError {
			items = append(items, st.failedByVer[vid]...)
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

		// Sort tenant files by reverse canonical forward order (Name desc, File desc)
		// rather than cross-tenant auto-increment ID, which can invert under concurrent workers.
		// Single-schema migrations always execute sequentially on 1 thread, so non-zero DBMigration.ID
		// reflects exact config.SingleMigrations order even when dir names are non-alphabetical.
		sortFilesReverseCanonical(tenantOrder, tenantSample)
		sort.Slice(singleOrder, func(i, j int) bool {
			a := singleSample[singleOrder[i]]
			b := singleSample[singleOrder[j]]
			if a.ID != b.ID && a.ID > 0 && b.ID > 0 {
				return a.ID > b.ID
			}
			an := baseNameAnySep(a.Name)
			bn := baseNameAnySep(b.Name)
			if an != bn {
				return an > bn
			}
			return a.File > b.File
		})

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

func computeUndoPlan(versions []types.Version, undoMigrations []types.Migration, opts VersionOptions) ([]types.PlannedMigration, error) {
	st := reconstructUndoState(versions)
	selected, err := selectUndoVersions(st, opts)
	if err != nil {
		return nil, err
	}
	if len(selected) == 0 {
		return nil, nil
	}
	return buildUndoPlan(st, selected, undoMigrations, opts)
}
