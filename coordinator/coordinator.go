package coordinator

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/lukaszbudnik/migrator/v5/common"
	"github.com/lukaszbudnik/migrator/v5/config"
	"github.com/lukaszbudnik/migrator/v5/db"
	"github.com/lukaszbudnik/migrator/v5/loader"
	"github.com/lukaszbudnik/migrator/v5/notifications"
	"github.com/lukaszbudnik/migrator/v5/types"
)

// SourceMigrationFilters defines filters which can be used to fetch source migrations
type SourceMigrationFilters struct {
	Name          *string
	SourceDir     *string
	File          *string
	MigrationType *types.MigrationType
}

// PendingMigrationFilters defines filters which can be used to query pending migrations
type PendingMigrationFilters struct {
	Tenant        *string
	SourceDir     *string
	MigrationType *types.MigrationType
}

// Coordinator interface abstracts all operations performed by migrator
type Coordinator interface {
	GetTenants(ctx context.Context) ([]types.Tenant, error)
	GetVersions(ctx context.Context) ([]types.Version, error)
	GetVersionsByFile(ctx context.Context, file string) ([]types.Version, error)
	GetVersionByID(ctx context.Context, ID int32) (*types.Version, error)
	GetDBMigrationByID(ctx context.Context, ID int32) (*types.DBMigration, error)
	GetSourceMigrations(ctx context.Context, filters *SourceMigrationFilters) ([]types.Migration, error)
	GetSourceMigrationByFile(ctx context.Context, file string) (*types.Migration, error)
	GetPendingMigrations(ctx context.Context, filters *PendingMigrationFilters) ([]types.PendingMigration, error)
	GetStatus(ctx context.Context, tenantFilter *string) (types.StatusOverview, error)
	VerifySourceMigrationsCheckSums(ctx context.Context) (bool, []types.Migration, error)
	CreateVersion(ctx context.Context, versionName string, action types.Action, dryRun bool) (*types.CreateResults, error)
	CreateVersionWithOptions(ctx context.Context, versionName string, action types.Action, dryRun bool, opts VersionOptions) (*types.CreateResults, error)
	CreateTenant(ctx context.Context, versionName string, action types.Action, dryRun bool, tenant string) (*types.CreateResults, error)
	HealthCheck(ctx context.Context) types.HealthResponse
	Dispose()
}

// coordinator struct is a struct for coordinator implementation
type coordinator struct {
	connector db.Connector
	loader    loader.Loader
	notifier  notifications.Notifier
	config    *config.Config
	metrics   types.Metrics
}

// Factory is a factory method for creating Coordinator instance
type Factory func(ctx context.Context, config *config.Config, metrics types.Metrics) (Coordinator, error)

// New creates instance of Coordinator
func New(ctx context.Context, config *config.Config, metrics types.Metrics, newConnector db.Factory, newLoader loader.Factory, newNotifier notifications.Factory) (Coordinator, error) {
	ctx = common.NormalizeContext(ctx)
	connector, err := newConnector(ctx, config)
	if err != nil {
		return nil, err
	}
	ldr := newLoader(ctx, config)
	notifier := newNotifier(ctx, config)
	return &coordinator{
		connector: connector,
		loader:    ldr,
		notifier:  notifier,
		config:    config,
		metrics:   metrics,
	}, nil
}

func normalizeCtx(ctx context.Context) context.Context {
	return common.NormalizeContext(ctx)
}

func (c *coordinator) GetTenants(ctx context.Context) ([]types.Tenant, error) {
	return c.connector.GetTenants(normalizeCtx(ctx))
}

func (c *coordinator) GetVersions(ctx context.Context) ([]types.Version, error) {
	return c.connector.GetVersions(normalizeCtx(ctx))
}

func (c *coordinator) GetVersionsByFile(ctx context.Context, file string) ([]types.Version, error) {
	return c.connector.GetVersionsByFile(normalizeCtx(ctx), file)
}

func (c *coordinator) GetVersionByID(ctx context.Context, ID int32) (*types.Version, error) {
	return c.connector.GetVersionByID(normalizeCtx(ctx), ID)
}

func (c *coordinator) GetSourceMigrations(ctx context.Context, filters *SourceMigrationFilters) ([]types.Migration, error) {
	allSourceMigrations, err := c.loader.GetSourceMigrations(normalizeCtx(ctx))
	if err != nil {
		return nil, err
	}
	filteredMigrations := c.filterMigrations(allSourceMigrations, filters)
	return filteredMigrations, nil
}

func (c *coordinator) GetSourceMigrationByFile(ctx context.Context, file string) (*types.Migration, error) {
	allSourceMigrations, err := c.loader.GetSourceMigrations(normalizeCtx(ctx))
	if err != nil {
		return nil, err
	}
	filters := SourceMigrationFilters{
		File: &file,
	}
	filteredMigrations := c.filterMigrations(allSourceMigrations, &filters)
	if len(filteredMigrations) == 0 {
		return nil, fmt.Errorf("%w: source migration %s", types.ErrNotFound, file)
	}
	return &filteredMigrations[0], nil
}

func (c *coordinator) GetDBMigrationByID(ctx context.Context, ID int32) (*types.DBMigration, error) {
	return c.connector.GetDBMigrationByID(normalizeCtx(ctx), ID)
}

func (c *coordinator) GetAppliedMigrations(ctx context.Context) ([]types.DBMigration, error) {
	return c.connector.GetAppliedMigrations(normalizeCtx(ctx))
}

// GetPendingMigrations returns the migrations and scripts that would be applied on the next createVersion
// without acquiring locks, starting transactions, or writing to the database.
func (c *coordinator) GetPendingMigrations(ctx context.Context, filters *PendingMigrationFilters) ([]types.PendingMigration, error) {
	ctx = normalizeCtx(ctx)
	sourceMigrations, err := c.GetSourceMigrations(ctx, nil)
	if err != nil {
		return nil, err
	}
	appliedMigrations, err := c.GetAppliedMigrations(ctx)
	if err != nil {
		return nil, err
	}
	tenants, err := c.GetTenants(ctx)
	if err != nil {
		return nil, err
	}

	plan := c.computePlan(sourceMigrations, appliedMigrations, tenants)
	pending := []types.PendingMigration{}
	nonScriptPending := int32(0)

	for _, pm := range plan {
		m := pm.Migration
		isScript := m.MigrationType == types.MigrationTypeSingleScript || m.MigrationType == types.MigrationTypeTenantScript
		if !isScript {
			nonScriptPending += int32(len(pm.Schemas))
		}
		if filters != nil && filters.SourceDir != nil && m.SourceDir != *filters.SourceDir {
			continue
		}
		if filters != nil && filters.MigrationType != nil && m.MigrationType != *filters.MigrationType {
			continue
		}
		for _, schema := range pm.Schemas {
			if filters != nil && filters.Tenant != nil && schema != *filters.Tenant {
				continue
			}
			pending = append(pending, types.PendingMigration{
				Schema:        schema,
				Name:          m.Name,
				MigrationType: m.MigrationType,
				SourceDir:     m.SourceDir,
				File:          m.File,
				CheckSum:      m.CheckSum,
			})
		}
	}

	if filters == nil && c.metrics != nil {
		_ = c.metrics.SetGaugeValue("pending_migrations", []string{}, float64(nonScriptPending))
	}

	return pending, nil
}

// GetStatus returns a read-only fleet-wide and per-tenant migration status overview and refreshes
// Prometheus status gauges (pending_migrations, tenants_out_of_date, tenants_failed).
func (c *coordinator) GetStatus(ctx context.Context, tenantFilter *string) (types.StatusOverview, error) {
	ctx = normalizeCtx(ctx)
	sourceMigrations, err := c.GetSourceMigrations(ctx, nil)
	if err != nil {
		return types.StatusOverview{}, err
	}
	appliedMigrations, err := c.GetAppliedMigrations(ctx)
	if err != nil {
		return types.StatusOverview{}, err
	}
	versions, err := c.GetVersions(ctx)
	if err != nil {
		return types.StatusOverview{}, err
	}
	tenants, err := c.GetTenants(ctx)
	if err != nil {
		return types.StatusOverview{}, err
	}

	overview := types.StatusOverview{
		TotalTenants:  int32(len(tenants)),
		ChecksumValid: true,
		Tenants:       []types.TenantStatus{},
	}

	// Global latest version
	var latestVer *types.Version
	for i := range versions {
		if latestVer == nil || versions[i].ID > latestVer.ID {
			latestVer = &versions[i]
		}
	}
	if latestVer != nil {
		vid := latestVer.ID
		vname := latestVer.Name
		vstatus := types.NormalizeVersionStatus(string(latestVer.Status))
		overview.LastVersionID = &vid
		overview.LastVersionName = &vname
		overview.LastVersionStatus = &vstatus
	}

	// Checksum validation
	checksumValid, mismatches := c.verifyCheckSums(sourceMigrations, appliedMigrations)
	overview.ChecksumValid = checksumValid
	mismatchesBySchema := make(map[string][]string)
	for _, m := range mismatches {
		for _, schema := range m.schemas {
			mismatchesBySchema[schema] = append(mismatchesBySchema[schema], m.source.File)
		}
	}

	// Applied non-script files (distinct per schema)
	appliedSingleFiles := make(map[string]bool)
	appliedTenantFiles := make(map[string]map[string]bool)
	for _, am := range appliedMigrations {
		if am.MigrationType == types.MigrationTypeSingleScript || am.MigrationType == types.MigrationTypeTenantScript {
			continue
		}
		if am.MigrationType == types.MigrationTypeSingleMigration {
			appliedSingleFiles[am.File] = true
		} else {
			if appliedTenantFiles[am.Schema] == nil {
				appliedTenantFiles[am.Schema] = make(map[string]bool)
			}
			appliedTenantFiles[am.Schema][am.File] = true
		}
	}

	// Count pending non-script single migrations and collect source tenant migrations
	var pendingSingleCount int32
	var sourceTenantMigrations []types.Migration
	for _, m := range sourceMigrations {
		switch m.MigrationType {
		case types.MigrationTypeSingleMigration:
			if !appliedSingleFiles[m.File] {
				pendingSingleCount++
			}
		case types.MigrationTypeTenantMigration:
			sourceTenantMigrations = append(sourceTenantMigrations, m)
		}
	}

	// Scan version history for per-schema last applied version and latest attempt per (file, schema)
	type versionRef struct {
		id   int32
		name string
	}
	type attemptRecord struct {
		dbmID       int32
		versionID   int32
		versionName string
		status      types.MigrationStatus
		file        string
		errMsg      string
		created     types.FailureInfo
	}
	lastAppliedVersionBySchema := make(map[string]versionRef)
	latestAttempt := make(map[migrationSchemaKey]attemptRecord)

	for _, v := range versions {
		for _, dbm := range v.DBMigrations {
			st := types.NormalizeMigrationStatus(string(dbm.Status))
			if st == types.MigrationStatusApplied {
				if prev, ok := lastAppliedVersionBySchema[dbm.Schema]; !ok || v.ID > prev.id {
					lastAppliedVersionBySchema[dbm.Schema] = versionRef{id: v.ID, name: v.Name}
				}
			}
			key := migrationSchemaKey{file: dbm.File, schema: dbm.Schema}
			prev, exists := latestAttempt[key]
			isNewer := !exists || dbm.ID > prev.dbmID || (dbm.ID == prev.dbmID && v.ID > prev.versionID)
			if isNewer {
				latestAttempt[key] = attemptRecord{
					dbmID:       dbm.ID,
					versionID:   v.ID,
					versionName: v.Name,
					status:      st,
					file:        dbm.File,
					errMsg:      dbm.Error,
					created: types.FailureInfo{
						VersionID:   v.ID,
						VersionName: v.Name,
						File:        dbm.File,
						Error:       dbm.Error,
						Created:     dbm.Created,
					},
				}
			}
		}
	}

	// Determine most recent unresolved failure per schema
	unresolvedFailureBySchema := make(map[string]attemptRecord)
	for key, rec := range latestAttempt {
		if rec.status != types.MigrationStatusFailed {
			continue
		}
		prev, exists := unresolvedFailureBySchema[key.schema]
		if !exists || rec.dbmID > prev.dbmID || (rec.dbmID == prev.dbmID && rec.versionID > prev.versionID) {
			unresolvedFailureBySchema[key.schema] = rec
		}
	}

	overview.TotalPendingMigrations = pendingSingleCount

	for _, t := range tenants {
		appliedSet := appliedTenantFiles[t.Name]
		appliedCount := int32(len(appliedSet))
		var pendingCount int32
		for _, m := range sourceTenantMigrations {
			if !appliedSet[m.File] {
				pendingCount++
			}
		}

		schemaMismatches := mismatchesBySchema[t.Name]
		if schemaMismatches == nil {
			schemaMismatches = []string{}
		}

		var lastFail *types.FailureInfo
		if rec, hasFail := unresolvedFailureBySchema[t.Name]; hasFail {
			fi := rec.created
			lastFail = &fi
		}

		var lastVerID *int32
		var lastVerName *string
		if ref, ok := lastAppliedVersionBySchema[t.Name]; ok {
			id := ref.id
			name := ref.name
			lastVerID = &id
			lastVerName = &name
		}

		upToDate := pendingCount == 0 && len(schemaMismatches) == 0 && lastFail == nil
		if upToDate {
			overview.UpToDateTenants++
		} else {
			overview.OutOfDateTenants++
		}
		if lastFail != nil {
			overview.FailedTenants++
		}
		overview.TotalPendingMigrations += pendingCount

		if tenantFilter == nil || *tenantFilter == t.Name {
			overview.Tenants = append(overview.Tenants, types.TenantStatus{
				Tenant:             t.Name,
				AppliedCount:       appliedCount,
				PendingCount:       pendingCount,
				UpToDate:           upToDate,
				LastVersionID:      lastVerID,
				LastVersionName:    lastVerName,
				ChecksumMismatches: schemaMismatches,
				LastFailure:        lastFail,
			})
		}
	}

	c.updateStatusMetrics(overview)
	return overview, nil
}

type migrationSchemaKey struct {
	file   string
	schema string
}

type checkSumMismatch struct {
	source  types.Migration
	applied types.Migration
	schemas []string
}

// latestAppliedBySchema computes the latest applied DBMigration per (file, schema)
// preserving deterministic first-seen schema order per file.
func latestAppliedBySchema(appliedMigrations []types.DBMigration) (map[migrationSchemaKey]types.DBMigration, map[string][]string) {
	latest := make(map[migrationSchemaKey]types.DBMigration, len(appliedMigrations))
	schemasByFile := make(map[string][]string)
	seen := make(map[migrationSchemaKey]bool, len(appliedMigrations))

	for _, am := range appliedMigrations {
		key := migrationSchemaKey{file: am.File, schema: am.Schema}
		latest[key] = am
		if !seen[key] {
			seen[key] = true
			schemasByFile[am.File] = append(schemasByFile[am.File], am.Schema)
		}
	}
	return latest, schemasByFile
}

func (c *coordinator) verifyCheckSums(sourceMigrations []types.Migration, appliedMigrations []types.DBMigration) (bool, []checkSumMismatch) {
	latest, schemasByFile := latestAppliedBySchema(appliedMigrations)

	var mismatches []checkSumMismatch
	for _, src := range sourceMigrations {
		if src.MigrationType == types.MigrationTypeSingleScript || src.MigrationType == types.MigrationTypeTenantScript {
			continue
		}
		appliedSchemas, ok := schemasByFile[src.File]
		if !ok {
			continue
		}
		var offendingSchemas []string
		var sampleApplied types.Migration
		for _, schema := range appliedSchemas {
			applied := latest[migrationSchemaKey{file: src.File, schema: schema}]
			if src.CheckSum != applied.CheckSum {
				if len(offendingSchemas) == 0 {
					sampleApplied = applied.Migration
				}
				offendingSchemas = append(offendingSchemas, schema)
			}
		}
		if len(offendingSchemas) > 0 {
			mismatches = append(mismatches, checkSumMismatch{
				source:  src,
				applied: sampleApplied,
				schemas: offendingSchemas,
			})
		}
	}
	return len(mismatches) == 0, mismatches
}

func formatCheckSumError(mismatches []checkSumMismatch) string {
	details := make([]string, 0, len(mismatches))
	for _, m := range mismatches {
		details = append(details, fmt.Sprintf("%s (applied: %s, source: %s)", m.source.File, m.applied.CheckSum, m.source.CheckSum))
	}
	return fmt.Sprintf("Checksum validation failed for %d migration(s): %s. Run createVersion with action Repair to update stored checksums, or set validateCheckSums: false in config.", len(mismatches), strings.Join(details, ", "))
}

// VerifySourceMigrationsCheckSums verifies if CheckSum of source and applied DB migrations match.
// Scripts are exempt because they run on every invocation and are routinely updated.
func (c *coordinator) VerifySourceMigrationsCheckSums(ctx context.Context) (bool, []types.Migration, error) {
	ctx = normalizeCtx(ctx)
	sourceMigrations, err := c.GetSourceMigrations(ctx, nil)
	if err != nil {
		return false, nil, err
	}
	appliedMigrations, err := c.GetAppliedMigrations(ctx)
	if err != nil {
		return false, nil, err
	}

	valid, mismatches := c.verifyCheckSums(sourceMigrations, appliedMigrations)
	offendingMigrations := make([]types.Migration, 0, len(mismatches))
	for _, m := range mismatches {
		offendingMigrations = append(offendingMigrations, m.source)
	}
	return valid, offendingMigrations, nil
}

func (c *coordinator) CreateVersion(ctx context.Context, versionName string, action types.Action, dryRun bool) (*types.CreateResults, error) {
	return c.CreateVersionWithOptions(ctx, versionName, action, dryRun, VersionOptions{})
}

func (c *coordinator) CreateVersionWithOptions(ctx context.Context, versionName string, action types.Action, dryRun bool, opts VersionOptions) (*types.CreateResults, error) {
	ctx = normalizeCtx(ctx)
	if action != types.ActionApply && action != types.ActionSync && action != types.ActionRepair && action != types.ActionUndo {
		return nil, fmt.Errorf("%w: unknown action %d", types.ErrInvalidAction, int(action))
	}
	if action != types.ActionUndo && (opts.TargetVersion != nil || opts.ContinueOnError) {
		return nil, fmt.Errorf("%w: targetVersion and continueOnError are only supported for action Undo", types.ErrInvalidAction)
	}
	if opts.TargetVersion != nil && *opts.TargetVersion < 0 {
		return nil, fmt.Errorf("%w: targetVersion must be >= 0, got %d", types.ErrInvalidAction, *opts.TargetVersion)
	}
	summary, version, plannedNonScript, err := c.createVersionLocked(ctx, versionName, action, dryRun, opts)
	if err != nil {
		if summary != nil {
			return &types.CreateResults{Summary: summary, Version: version}, err
		}
		return nil, err
	}
	if summary == nil {
		return nil, nil
	}

	if action == types.ActionUndo {
		if c.metrics != nil && !dryRun && version != nil {
			c.metrics.IncrementGaugeValue("versions_created", []string{})
			if summary.MigrationsGrandTotal > 0 {
				// GetStatus refreshes status gauges internally via updateStatusMetrics.
				_, _ = c.GetStatus(ctx, nil)
			}
		}
	} else {
		c.recordVersionMetrics(summary)
		if !dryRun && action != types.ActionRepair {
			remainingPending := plannedNonScript - summary.MigrationsGrandTotal
			if remainingPending < 0 {
				remainingPending = 0
			}
			c.setStatusGauges(remainingPending, summary.FailedTenants, summary.FailedTenants)
		}
	}

	c.sendNotification(ctx, summary)

	return &types.CreateResults{Summary: summary, Version: version}, nil
}

func countNonScriptPlanned(plan []types.PlannedMigration) int32 {
	var total int32
	for _, pm := range plan {
		if pm.Migration.MigrationType == types.MigrationTypeSingleMigration || pm.Migration.MigrationType == types.MigrationTypeTenantMigration {
			total += int32(len(pm.Schemas))
		}
	}
	return total
}

func (c *coordinator) createVersionLocked(ctx context.Context, versionName string, action types.Action, dryRun bool, opts VersionOptions) (*types.Summary, *types.Version, int32, error) {
	if err := c.connector.AcquireLock(ctx); err != nil {
		return nil, nil, 0, fmt.Errorf("could not acquire lock: %w", err)
	}
	defer func() {
		if err := c.connector.ReleaseLock(context.WithoutCancel(ctx)); err != nil {
			common.LogError(ctx, "Failed to release lock: %v", err.Error())
		}
	}()

	if action == types.ActionUndo {
		versions, err := c.GetVersions(ctx)
		if err != nil {
			return nil, nil, 0, err
		}
		st := reconstructUndoState(versions)
		selected, err := selectUndoVersions(st, opts)
		if err != nil {
			return nil, nil, 0, err
		}
		var undoPlan []types.PlannedMigration
		if len(selected) > 0 {
			undoMigrations, err := c.loader.GetUndoMigrations(ctx)
			if err != nil {
				return nil, nil, 0, err
			}
			undoPlan, err = buildUndoPlan(st, selected, undoMigrations, opts)
			if err != nil {
				return nil, nil, 0, err
			}
		}
		tenants, err := c.GetTenants(ctx)
		if err != nil {
			return nil, nil, 0, err
		}
		common.LogInfo(ctx, "Found migrations to undo: %d", len(undoPlan))
		summary, version, err := c.connector.ExecutePlan(ctx, versionName, types.ActionUndo, undoPlan, int32(len(tenants)), dryRun, db.PlanOptions{ContinueOnError: opts.ContinueOnError})
		return summary, version, 0, err
	}

	sourceMigrations, err := c.GetSourceMigrations(ctx, nil)
	if err != nil {
		return nil, nil, 0, err
	}
	appliedMigrations, err := c.GetAppliedMigrations(ctx)
	if err != nil {
		return nil, nil, 0, err
	}

	if action == types.ActionRepair {
		_, mismatches := c.verifyCheckSums(sourceMigrations, appliedMigrations)
		repairPlan := make([]types.PlannedMigration, 0, len(mismatches))
		for _, m := range mismatches {
			repairPlan = append(repairPlan, types.PlannedMigration{
				Migration: m.source,
				Schemas:   m.schemas,
			})
		}
		tenants, err := c.GetTenants(ctx)
		if err != nil {
			return nil, nil, 0, err
		}
		common.LogInfo(ctx, "Found migrations to repair: %d", len(repairPlan))
		summary, version, err := c.connector.CreateVersionWithPlan(ctx, versionName, action, repairPlan, int32(len(tenants)), dryRun)
		return summary, version, 0, err
	}

	if c.config.ShouldValidateCheckSums() {
		if valid, mismatches := c.verifyCheckSums(sourceMigrations, appliedMigrations); !valid {
			return nil, nil, 0, fmt.Errorf("%w: %s", types.ErrChecksumMismatch, formatCheckSumError(mismatches))
		}
	}

	tenants, err := c.GetTenants(ctx)
	if err != nil {
		return nil, nil, 0, err
	}
	plan := c.computePlan(sourceMigrations, appliedMigrations, tenants)
	common.LogInfo(ctx, "Found migrations to apply: %d", len(plan))

	summary, version, err := c.connector.CreateVersionWithPlan(ctx, versionName, action, plan, int32(len(tenants)), dryRun)
	return summary, version, countNonScriptPlanned(plan), err
}

func (c *coordinator) CreateTenant(ctx context.Context, versionName string, action types.Action, dryRun bool, tenant string) (*types.CreateResults, error) {
	ctx = normalizeCtx(ctx)
	summary, version, err := c.createTenantLocked(ctx, versionName, action, dryRun, tenant)
	if err != nil {
		if summary != nil {
			return &types.CreateResults{Summary: summary, Version: version}, err
		}
		return nil, err
	}
	if summary == nil {
		return nil, nil
	}

	c.recordTenantMetrics(summary)

	c.sendNotification(ctx, summary)

	return &types.CreateResults{Summary: summary, Version: version}, nil
}

func (c *coordinator) createTenantLocked(ctx context.Context, versionName string, action types.Action, dryRun bool, tenant string) (*types.Summary, *types.Version, error) {
	if action == types.ActionRepair {
		return nil, nil, fmt.Errorf("%w: action Repair is not supported for createTenant; use createVersion with action Repair instead", types.ErrInvalidAction)
	}
	if action == types.ActionUndo {
		return nil, nil, fmt.Errorf("%w: action Undo is not supported for createTenant; use createVersion with action Undo instead", types.ErrInvalidAction)
	}
	if action != types.ActionApply && action != types.ActionSync {
		return nil, nil, fmt.Errorf("%w: unknown action %d", types.ErrInvalidAction, int(action))
	}

	if err := c.connector.AcquireLock(ctx); err != nil {
		return nil, nil, fmt.Errorf("could not acquire lock: %w", err)
	}
	defer func() {
		if err := c.connector.ReleaseLock(context.WithoutCancel(ctx)); err != nil {
			common.LogError(ctx, "Failed to release lock: %v", err.Error())
		}
	}()

	sourceMigrations, err := c.GetSourceMigrations(ctx, nil)
	if err != nil {
		return nil, nil, err
	}

	if c.config.ShouldValidateCheckSums() {
		appliedMigrations, err := c.GetAppliedMigrations(ctx)
		if err != nil {
			return nil, nil, err
		}
		if valid, mismatches := c.verifyCheckSums(sourceMigrations, appliedMigrations); !valid {
			return nil, nil, fmt.Errorf("%w: %s", types.ErrChecksumMismatch, formatCheckSumError(mismatches))
		}
	}

	// filter only tenant schemas
	migrationsToApply := c.filterTenantMigrations(sourceMigrations)
	common.LogInfo(ctx, "Migrations to apply for new tenant: %d", len(migrationsToApply))

	return c.connector.CreateTenant(ctx, tenant, versionName, action, migrationsToApply, dryRun)
}

func (c *coordinator) HealthCheck(ctx context.Context) types.HealthResponse {
	ctx = normalizeCtx(ctx)
	checks := []types.HealthChecks{}
	response := types.HealthResponse{Status: types.HealthStatusUp}

	// DB check
	err := c.connector.HealthCheck(ctx)
	if err == nil {
		checks = append(checks, types.HealthChecks{Name: "DB", Status: types.HealthStatusUp})
	} else {
		checks = append(checks, types.HealthChecks{Name: "DB", Status: types.HealthStatusDown, Data: &types.HealthData{Details: err.Error()}})
		response.Status = types.HealthStatusDown
	}

	// Loader check
	err = c.loader.HealthCheck(ctx)
	if err == nil {
		checks = append(checks, types.HealthChecks{Name: "Loader", Status: types.HealthStatusUp})
	} else {
		checks = append(checks, types.HealthChecks{Name: "Loader", Status: types.HealthStatusDown, Data: &types.HealthData{Details: err.Error()}})
		response.Status = types.HealthStatusDown
	}

	response.Checks = checks

	return response
}

func (c *coordinator) Dispose() {
	if closer, ok := c.loader.(io.Closer); ok {
		_ = closer.Close()
	}
	c.connector.Dispose()
}

// computePlan computes the per-(file, schema) execution plan for a version run.
// Single migrations run once if not yet applied; tenant migrations run for every tenant missing that file;
// single and tenant scripts always run.
func (c *coordinator) computePlan(sourceMigrations []types.Migration, appliedMigrations []types.DBMigration, tenants []types.Tenant) []types.PlannedMigration {
	appliedSingleFiles := make(map[string]bool)
	appliedTenantPairs := make(map[migrationSchemaKey]bool)

	for _, am := range appliedMigrations {
		if am.MigrationType == types.MigrationTypeSingleScript || am.MigrationType == types.MigrationTypeTenantScript {
			continue
		}
		if am.MigrationType == types.MigrationTypeSingleMigration {
			appliedSingleFiles[am.File] = true
		} else {
			appliedTenantPairs[migrationSchemaKey{file: am.File, schema: am.Schema}] = true
		}
	}

	plan := make([]types.PlannedMigration, 0)
	for _, m := range sourceMigrations {
		switch m.MigrationType {
		case types.MigrationTypeSingleMigration:
			if !appliedSingleFiles[m.File] {
				plan = append(plan, types.PlannedMigration{
					Migration: m,
					Schemas:   []string{filepath.Base(m.SourceDir)},
				})
			}
		case types.MigrationTypeSingleScript:
			plan = append(plan, types.PlannedMigration{
				Migration: m,
				Schemas:   []string{filepath.Base(m.SourceDir)},
			})
		case types.MigrationTypeTenantMigration:
			var targetSchemas []string
			for _, t := range tenants {
				if !appliedTenantPairs[migrationSchemaKey{file: m.File, schema: t.Name}] {
					targetSchemas = append(targetSchemas, t.Name)
				}
			}
			if len(targetSchemas) > 0 {
				plan = append(plan, types.PlannedMigration{
					Migration: m,
					Schemas:   targetSchemas,
				})
			}
		case types.MigrationTypeTenantScript:
			if len(tenants) > 0 {
				targetSchemas := make([]string, 0, len(tenants))
				for _, t := range tenants {
					targetSchemas = append(targetSchemas, t.Name)
				}
				plan = append(plan, types.PlannedMigration{
					Migration: m,
					Schemas:   targetSchemas,
				})
			}
		}
	}

	return plan
}

// filterTenantMigrations returns only migrations which are of type MigrationTypeTenantSchema
func (c *coordinator) filterTenantMigrations(sourceMigrations []types.Migration) []types.Migration {
	filteredTenantMigrations := []types.Migration{}
	for _, m := range sourceMigrations {
		if m.MigrationType == types.MigrationTypeTenantMigration || m.MigrationType == types.MigrationTypeTenantScript {
			filteredTenantMigrations = append(filteredTenantMigrations, m)
		}
	}

	return filteredTenantMigrations
}

// errors are silently discarded, adding tenant or applying migrations
// must not fail because of notification error
func (c *coordinator) sendNotification(ctx context.Context, results *types.Summary) {
	if resp, err := c.notifier.Notify(ctx, results); err != nil {
		common.LogError(ctx, "Notifier error: %v", err.Error())
	} else {
		common.LogInfo(ctx, "Notifier response: %v", resp)
	}
}

func (c *coordinator) filterMigrations(migrations []types.Migration, filters *SourceMigrationFilters) []types.Migration {
	filtered := []types.Migration{}
	for _, m := range migrations {
		match := c.matchMigration(m, filters)
		if match {
			filtered = append(filtered, m)
		}
	}
	return filtered
}

func (c *coordinator) matchMigration(m types.Migration, filters *SourceMigrationFilters) bool {
	match := true

	if filters == nil {
		return match
	}

	ps := reflect.ValueOf(filters)
	s := ps.Elem()
	for i := 0; i < s.Type().NumField(); i++ {
		// if filter is nil it means match
		if s.Field(i).IsNil() {
			continue
		}
		// args field names match migration names
		pm := reflect.ValueOf(m).FieldByName(s.Type().Field(i).Name)
		match = match && (pm.Interface() == s.Field(i).Elem().Interface())
		// if already non match don't bother further looping
		if !match {
			break
		}
	}
	return match
}

func (c *coordinator) recordTenantMetrics(summary *types.Summary) {
	if c.metrics == nil || summary == nil {
		return
	}
	c.metrics.IncrementGaugeValue("tenants_created", []string{})
	// creating tenant creates new version
	c.recordVersionMetrics(summary)
}

func (c *coordinator) recordVersionMetrics(summary *types.Summary) {
	if c.metrics == nil || summary == nil {
		return
	}
	c.metrics.IncrementGaugeValue("versions_created", []string{})
	c.metrics.AddGaugeValue("migrations_applied", []string{"single_scripts"}, float64(summary.SingleScripts))
	// total is for all tenants in the system
	c.metrics.AddGaugeValue("migrations_applied", []string{"tenant_scripts_total"}, float64(summary.TenantScriptsTotal))
	c.metrics.AddGaugeValue("migrations_applied", []string{"single_migrations"}, float64(summary.SingleMigrations))
	// total is for all tenants in the system
	c.metrics.AddGaugeValue("migrations_applied", []string{"tenant_migrations_total"}, float64(summary.TenantMigrationsTotal))
}

func (c *coordinator) updateStatusMetrics(overview types.StatusOverview) {
	c.setStatusGauges(overview.TotalPendingMigrations, overview.OutOfDateTenants, overview.FailedTenants)
}

func (c *coordinator) setStatusGauges(pendingMigrations int32, outOfDateTenants int32, failedTenants int32) {
	if c.metrics == nil {
		return
	}
	_ = c.metrics.SetGaugeValue("pending_migrations", []string{}, float64(pendingMigrations))
	_ = c.metrics.SetGaugeValue("tenants_out_of_date", []string{}, float64(outOfDateTenants))
	_ = c.metrics.SetGaugeValue("tenants_failed", []string{}, float64(failedTenants))
}
