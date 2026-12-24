package migrator

import (
	"context"
	"fmt"

	"github.com/lukaszbudnik/migrator/config"
	"github.com/lukaszbudnik/migrator/coordinator"
	"github.com/lukaszbudnik/migrator/db"
	"github.com/lukaszbudnik/migrator/loader"
	"github.com/lukaszbudnik/migrator/metrics"
	"github.com/lukaszbudnik/migrator/notifications"
	"github.com/lukaszbudnik/migrator/types"
)

// Config configures a Migrator instance.
type Config = config.Config

// Action selects the operation performed by Apply or CreateTenant.
type Action = types.Action

const (
	ActionApply  Action = types.ActionApply
	ActionSync   Action = types.ActionSync
	ActionRepair Action = types.ActionRepair
)

// MigrationType identifies whether a migration or script targets a single schema or all tenants.
type MigrationType = types.MigrationType

const (
	MigrationTypeSingleMigration MigrationType = types.MigrationTypeSingleMigration
	MigrationTypeTenantMigration MigrationType = types.MigrationTypeTenantMigration
	MigrationTypeSingleScript    MigrationType = types.MigrationTypeSingleScript
	MigrationTypeTenantScript    MigrationType = types.MigrationTypeTenantScript
)

// VersionStatus represents the lifecycle state of a migrator version run.
type VersionStatus = types.VersionStatus

const (
	VersionStatusInProgress VersionStatus = types.VersionStatusInProgress
	VersionStatusCompleted  VersionStatus = types.VersionStatusCompleted
	VersionStatusFailed     VersionStatus = types.VersionStatusFailed
	VersionStatusPartial    VersionStatus = types.VersionStatusPartial
)

// MigrationStatus represents the execution state of an individual migration record.
type MigrationStatus = types.MigrationStatus

const (
	MigrationStatusApplied MigrationStatus = types.MigrationStatusApplied
	MigrationStatusFailed  MigrationStatus = types.MigrationStatusFailed
)

// HealthStatus represents the UP/DOWN state of a health check.
type HealthStatus = types.HealthStatus

const (
	HealthStatusUp   HealthStatus = types.HealthStatusUp
	HealthStatusDown HealthStatus = types.HealthStatusDown
)

// Domain types re-exported for public library callers.
type (
	Tenant                  = types.Tenant
	Version                 = types.Version
	Migration               = types.Migration
	DBMigration             = types.DBMigration
	PendingMigration        = types.PendingMigration
	FailureInfo             = types.FailureInfo
	TenantStatus            = types.TenantStatus
	StatusOverview          = types.StatusOverview
	Summary                 = types.Summary
	CreateResults           = types.CreateResults
	ValidationResult        = types.ValidationResult
	HealthResponse          = types.HealthResponse
	HealthChecks            = types.HealthChecks
	HealthData              = types.HealthData
	SourceMigrationFilters  = coordinator.SourceMigrationFilters
	PendingMigrationFilters = coordinator.PendingMigrationFilters
	Metrics                 = metrics.Metrics
	ConnectorFactory        = db.Factory
	LoaderFactory           = loader.Factory
	NotifierFactory         = notifications.Factory
)

// ApplyOptions configures Apply and CreateTenant calls.
// The zero value of Action is ActionApply.
type ApplyOptions struct {
	VersionName string
	Action      Action
	DryRun      bool
}

// Service defines the public operations exposed by migrator.
type Service interface {
	Apply(ctx context.Context, opts ApplyOptions) (*CreateResults, error)
	CreateTenant(ctx context.Context, tenant string, opts ApplyOptions) (*CreateResults, error)
	Status(ctx context.Context, tenant *string) (StatusOverview, error)
	Pending(ctx context.Context, filters *PendingMigrationFilters) ([]PendingMigration, error)
	Validate(ctx context.Context) (ValidationResult, error)
	Tenants(ctx context.Context) ([]Tenant, error)
	Versions(ctx context.Context, file *string) ([]Version, error)
	VersionByID(ctx context.Context, id int32) (*Version, error)
	DBMigrationByID(ctx context.Context, id int32) (*DBMigration, error)
	SourceMigrations(ctx context.Context, filters *SourceMigrationFilters) ([]Migration, error)
	SourceMigrationByFile(ctx context.Context, file string) (*Migration, error)
	HealthCheck(ctx context.Context) HealthResponse
	Close() error
}

// LoadConfigFile reads and validates a YAML configuration file.
func LoadConfigFile(path string) (*Config, error) {
	cfg, err := config.FromFile(path)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidConfig, err)
	}
	return cfg, nil
}

// LoadConfigBytes parses and validates YAML configuration bytes.
func LoadConfigBytes(data []byte) (*Config, error) {
	cfg, err := config.FromBytes(data)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidConfig, err)
	}
	return cfg, nil
}
