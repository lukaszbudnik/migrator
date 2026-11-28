package coordinator

import (
	"context"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/lukaszbudnik/migrator/common"
	"github.com/lukaszbudnik/migrator/config"
	"github.com/lukaszbudnik/migrator/db"
	"github.com/lukaszbudnik/migrator/loader"
	"github.com/lukaszbudnik/migrator/metrics"
	"github.com/lukaszbudnik/migrator/notifications"
	"github.com/lukaszbudnik/migrator/types"
)

// SourceMigrationFilters defines filters which can be used to fetch source migrations
type SourceMigrationFilters struct {
	Name          *string
	SourceDir     *string
	File          *string
	MigrationType *types.MigrationType
}

// Coordinator interface abstracts all operations performed by migrator
type Coordinator interface {
	GetTenants() []types.Tenant
	GetVersions() []types.Version
	GetVersionsByFile(string) []types.Version
	GetVersionByID(int32) (*types.Version, error)
	GetDBMigrationByID(int32) (*types.DBMigration, error)
	GetSourceMigrations(*SourceMigrationFilters) []types.Migration
	GetSourceMigrationByFile(string) (*types.Migration, error)
	VerifySourceMigrationsCheckSums() (bool, []types.Migration)
	CreateVersion(string, types.Action, bool) *types.CreateResults
	CreateTenant(string, types.Action, bool, string) *types.CreateResults
	HealthCheck() types.HealthResponse
	Dispose()
}

// coordinator struct is a struct for coordinator implementation
type coordinator struct {
	ctx       context.Context
	connector db.Connector
	loader    loader.Loader
	notifier  notifications.Notifier
	config    *config.Config
	metrics   metrics.Metrics
}

// Factory is a factory method for creating Coorginator instance
type Factory func(ctx context.Context, config *config.Config, metrics metrics.Metrics) Coordinator

// New creates instance of Coordinator
func New(ctx context.Context, config *config.Config, metrics metrics.Metrics, newConnector db.Factory, newLoader loader.Factory, newNotifier notifications.Factory) Coordinator {
	connector := newConnector(ctx, config)
	loader := newLoader(ctx, config)
	notifier := newNotifier(ctx, config)
	coordinator := &coordinator{
		connector: connector,
		loader:    loader,
		notifier:  notifier,
		config:    config,
		ctx:       ctx,
		metrics:   metrics,
	}
	return coordinator
}

func (c *coordinator) GetTenants() []types.Tenant {
	return c.connector.GetTenants()
}

func (c *coordinator) GetVersions() []types.Version {
	return c.connector.GetVersions()
}

func (c *coordinator) GetVersionsByFile(file string) []types.Version {
	return c.connector.GetVersionsByFile(file)
}

func (c *coordinator) GetVersionByID(ID int32) (*types.Version, error) {
	return c.connector.GetVersionByID(ID)
}

func (c *coordinator) GetSourceMigrations(filters *SourceMigrationFilters) []types.Migration {
	allSourceMigrations := c.loader.GetSourceMigrations()
	filteredMigrations := c.filterMigrations(allSourceMigrations, filters)
	return filteredMigrations
}

func (c *coordinator) GetSourceMigrationByFile(file string) (*types.Migration, error) {
	allSourceMigrations := c.loader.GetSourceMigrations()
	filters := SourceMigrationFilters{
		File: &file,
	}
	filteredMigrations := c.filterMigrations(allSourceMigrations, &filters)
	if len(filteredMigrations) == 0 {
		return nil, fmt.Errorf("source migration not found: %v", file)
	}
	return &filteredMigrations[0], nil
}

func (c *coordinator) GetDBMigrationByID(ID int32) (*types.DBMigration, error) {
	return c.connector.GetDBMigrationByID(ID)
}

func (c *coordinator) GetAppliedMigrations() []types.DBMigration {
	return c.connector.GetAppliedMigrations()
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

// VerifySourceMigrationsCheckSums verifies if CheckSum of source and applied DB migrations match
// VerifySourceMigrationsCheckSums allows CheckSum of scripts to be different (they are applied every time and are often updated)
// returns bool indicating if offending (i.e., modified) disk migrations were found
// if bool is false the function returns a slice of offending migrations
// if bool is true the slice of offending migrations is empty
func (c *coordinator) VerifySourceMigrationsCheckSums() (bool, []types.Migration) {
	sourceMigrations := c.GetSourceMigrations(nil)
	appliedMigrations := c.GetAppliedMigrations()

	valid, mismatches := c.verifyCheckSums(sourceMigrations, appliedMigrations)
	offendingMigrations := make([]types.Migration, 0, len(mismatches))
	for _, m := range mismatches {
		offendingMigrations = append(offendingMigrations, m.source)
	}
	return valid, offendingMigrations
}

func (c *coordinator) CreateVersion(versionName string, action types.Action, dryRun bool) *types.CreateResults {
	summary, version := c.createVersionLocked(versionName, action, dryRun)

	c.recordVersionMetrics(summary)

	c.sendNotification(summary)

	return &types.CreateResults{Summary: summary, Version: version}
}

func (c *coordinator) createVersionLocked(versionName string, action types.Action, dryRun bool) (*types.Summary, *types.Version) {
	if err := c.connector.AcquireLock(); err != nil {
		panic(fmt.Sprintf("Could not acquire lock: %v", err.Error()))
	}
	defer func() {
		if err := c.connector.ReleaseLock(); err != nil {
			common.LogError(c.ctx, "Failed to release lock: %v", err.Error())
		}
	}()

	sourceMigrations := c.GetSourceMigrations(nil)
	appliedMigrations := c.GetAppliedMigrations()

	if action == types.ActionRepair {
		_, mismatches := c.verifyCheckSums(sourceMigrations, appliedMigrations)
		repairPlan := make([]types.PlannedMigration, 0, len(mismatches))
		for _, m := range mismatches {
			repairPlan = append(repairPlan, types.PlannedMigration{
				Migration: m.source,
				Schemas:   m.schemas,
			})
		}
		tenants := c.GetTenants()
		common.LogInfo(c.ctx, "Found migrations to repair: %d", len(repairPlan))
		return c.connector.CreateVersionWithPlan(versionName, action, repairPlan, int32(len(tenants)), dryRun)
	}

	if c.config.ShouldValidateCheckSums() {
		if valid, mismatches := c.verifyCheckSums(sourceMigrations, appliedMigrations); !valid {
			panic(formatCheckSumError(mismatches))
		}
	}

	tenants := c.GetTenants()
	plan := c.computePlan(sourceMigrations, appliedMigrations, tenants)
	common.LogInfo(c.ctx, "Found migrations to apply: %d", len(plan))

	return c.connector.CreateVersionWithPlan(versionName, action, plan, int32(len(tenants)), dryRun)
}

func (c *coordinator) CreateTenant(versionName string, action types.Action, dryRun bool, tenant string) *types.CreateResults {
	summary, version := c.createTenantLocked(versionName, action, dryRun, tenant)

	c.recordTenantMetrics(summary)

	c.sendNotification(summary)

	return &types.CreateResults{Summary: summary, Version: version}
}

func (c *coordinator) createTenantLocked(versionName string, action types.Action, dryRun bool, tenant string) (*types.Summary, *types.Version) {
	if action == types.ActionRepair {
		panic("Action Repair is not supported for createTenant; use createVersion with action Repair instead")
	}

	if err := c.connector.AcquireLock(); err != nil {
		panic(fmt.Sprintf("Could not acquire lock: %v", err.Error()))
	}
	defer func() {
		if err := c.connector.ReleaseLock(); err != nil {
			common.LogError(c.ctx, "Failed to release lock: %v", err.Error())
		}
	}()

	sourceMigrations := c.GetSourceMigrations(nil)

	if c.config.ShouldValidateCheckSums() {
		appliedMigrations := c.GetAppliedMigrations()
		if valid, mismatches := c.verifyCheckSums(sourceMigrations, appliedMigrations); !valid {
			panic(formatCheckSumError(mismatches))
		}
	}

	// filter only tenant schemas
	migrationsToApply := c.filterTenantMigrations(sourceMigrations)
	common.LogInfo(c.ctx, "Migrations to apply for new tenant: %d", len(migrationsToApply))

	return c.connector.CreateTenant(tenant, versionName, action, migrationsToApply, dryRun)
}

func (c *coordinator) HealthCheck() types.HealthResponse {
	checks := []types.HealthChecks{}
	response := types.HealthResponse{Status: types.HealthStatusUp}

	// DB check
	err := c.connector.HealthCheck()
	if err == nil {
		checks = append(checks, types.HealthChecks{Name: "DB", Status: types.HealthStatusUp})
	} else {
		checks = append(checks, types.HealthChecks{Name: "DB", Status: types.HealthStatusDown, Data: &types.HealthData{Details: err.Error()}})
		response.Status = types.HealthStatusDown
	}

	// Loader check
	err = c.loader.HealthCheck()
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
func (c *coordinator) sendNotification(results *types.Summary) {
	if resp, err := c.notifier.Notify(results); err != nil {
		common.LogError(c.ctx, "Notifier error: %v", err.Error())
	} else {
		common.LogInfo(c.ctx, "Notifier response: %v", resp)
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
	c.metrics.IncrementGaugeValue("tenants_created", []string{})
	// creating tenant creates new version
	c.recordVersionMetrics(summary)
}

func (c *coordinator) recordVersionMetrics(summary *types.Summary) {
	c.metrics.IncrementGaugeValue("versions_created", []string{})
	c.metrics.AddGaugeValue("migrations_applied", []string{"single_scripts"}, float64(summary.SingleScripts))
	// total is for all tenants in the system
	c.metrics.AddGaugeValue("migrations_applied", []string{"tenant_scripts_total"}, float64(summary.TenantScriptsTotal))
	c.metrics.AddGaugeValue("migrations_applied", []string{"single_migrations"}, float64(summary.SingleMigrations))
	// total is for all tenants in the system
	c.metrics.AddGaugeValue("migrations_applied", []string{"tenant_migrations_total"}, float64(summary.TenantMigrationsTotal))
}
