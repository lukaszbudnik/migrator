package types

import (
	"fmt"

	"github.com/graph-gophers/graphql-go"
)

// MigrationType stores information about type of migration
type MigrationType uint32

const (
	// MigrationTypeSingleMigration is used to mark single migration
	MigrationTypeSingleMigration MigrationType = 1
	// MigrationTypeTenantMigration is used to mark tenant migrations
	MigrationTypeTenantMigration MigrationType = 2
	// MigrationTypeSingleScript is used to mark single SQL script which is executed always
	MigrationTypeSingleScript MigrationType = 3
	// MigrationTypeTenantScript is used to mark tenant SQL scripts which is executed always
	MigrationTypeTenantScript MigrationType = 4
)

// ImplementsGraphQLType maps MigrationType Go type
// to the graphql scalar type in the schema
func (MigrationType) ImplementsGraphQLType(name string) bool {
	return name == "MigrationType"
}

// String converts MigrationType Go type to string literal
func (t MigrationType) String() string {
	switch t {
	case MigrationTypeSingleMigration:
		return "SingleMigration"
	case MigrationTypeTenantMigration:
		return "TenantMigration"
	case MigrationTypeSingleScript:
		return "SingleScript"
	case MigrationTypeTenantScript:
		return "TenantScript"
	default:
		return fmt.Sprintf("Unknown(%d)", uint32(t))
	}
}

// UnmarshalGraphQL converts string literal to MigrationType Go type
func (t *MigrationType) UnmarshalGraphQL(input interface{}) error {
	if str, ok := input.(string); ok {
		switch str {
		case "SingleMigration":
			*t = MigrationTypeSingleMigration
		case "TenantMigration":
			*t = MigrationTypeTenantMigration
		case "SingleScript":
			*t = MigrationTypeSingleScript
		case "TenantScript":
			*t = MigrationTypeTenantScript
		default:
			return fmt.Errorf("unknown MigrationType literal: %v", str)
		}
		return nil
	}
	return fmt.Errorf("wrong type for MigrationType: %T", input)
}

// Tenant contains basic information about tenant
type Tenant struct {
	Name string `json:"name"`
}

// VersionStatus represents the lifecycle state of a migrator version run
type VersionStatus string

const (
	VersionStatusInProgress VersionStatus = "in_progress"
	VersionStatusCompleted  VersionStatus = "completed"
	VersionStatusFailed     VersionStatus = "failed"
	VersionStatusPartial    VersionStatus = "partial"
)

// NormalizeVersionStatus maps empty/legacy values to VersionStatusCompleted
func NormalizeVersionStatus(s string) VersionStatus {
	switch VersionStatus(s) {
	case VersionStatusInProgress, VersionStatusCompleted, VersionStatusFailed, VersionStatusPartial:
		return VersionStatus(s)
	default:
		return VersionStatusCompleted
	}
}

// MigrationStatus represents the execution state of an individual migration record
type MigrationStatus string

const (
	MigrationStatusApplied MigrationStatus = "applied"
	MigrationStatusFailed  MigrationStatus = "failed"
	MigrationStatusUndone  MigrationStatus = "undone"
)

// NormalizeMigrationStatus maps empty/legacy values to MigrationStatusApplied
func NormalizeMigrationStatus(s string) MigrationStatus {
	switch MigrationStatus(s) {
	case MigrationStatusApplied, MigrationStatusFailed, MigrationStatusUndone:
		return MigrationStatus(s)
	default:
		return MigrationStatusApplied
	}
}

// Version contains information about migrator versions
type Version struct {
	ID           int32         `json:"id"`
	Name         string        `json:"name"`
	Status       VersionStatus `json:"status"`
	Created      graphql.Time  `json:"created"`
	DBMigrations []DBMigration `json:"dbMigrations"`
}

// Migration contains basic information about migration
type Migration struct {
	Name          string        `json:"name"`
	SourceDir     string        `json:"sourceDir"`
	File          string        `json:"file"`
	MigrationType MigrationType `json:"migrationType"`
	Contents      string        `json:"contents,omitempty"`
	CheckSum      string        `json:"checkSum"`
}

// DBMigration embeds Migration and adds DB-specific fields
type DBMigration struct {
	Migration
	ID        int32           `json:"id"`
	VersionID int32           `json:"versionId,omitempty"`
	Schema    string          `json:"schema"`
	Status    MigrationStatus `json:"status"`
	Error     string          `json:"error,omitempty"`
	Created   graphql.Time    `json:"created"`
}

// PlannedMigration pairs a migration with the exact target schemas it should run against
type PlannedMigration struct {
	Migration Migration
	Schemas   []string
}

// PendingMigration represents a single pending migration for a specific target schema (without SQL contents)
type PendingMigration struct {
	Schema        string        `json:"schema"`
	Name          string        `json:"name"`
	MigrationType MigrationType `json:"migrationType"`
	SourceDir     string        `json:"sourceDir"`
	File          string        `json:"file"`
	CheckSum      string        `json:"checkSum"`
}

// FailureInfo describes the most recent unresolved migration failure for a schema/tenant
type FailureInfo struct {
	VersionID   int32        `json:"versionId"`
	VersionName string       `json:"versionName"`
	File        string       `json:"file"`
	Error       string       `json:"error"`
	Created     graphql.Time `json:"created"`
}

// TenantStatus summarizes migration state for a single tenant schema
type TenantStatus struct {
	Tenant             string       `json:"tenant"`
	AppliedCount       int32        `json:"appliedCount"`
	PendingCount       int32        `json:"pendingCount"`
	UpToDate           bool         `json:"upToDate"`
	LastVersionID      *int32       `json:"lastVersionId,omitempty"`
	LastVersionName    *string      `json:"lastVersionName,omitempty"`
	ChecksumMismatches []string     `json:"checksumMismatches"`
	LastFailure        *FailureInfo `json:"lastFailure,omitempty"`
}

// StatusOverview provides an aggregate dashboard overview across all tenants
type StatusOverview struct {
	TotalTenants           int32          `json:"totalTenants"`
	UpToDateTenants        int32          `json:"upToDateTenants"`
	OutOfDateTenants       int32          `json:"outOfDateTenants"`
	FailedTenants          int32          `json:"failedTenants"`
	TotalPendingMigrations int32          `json:"totalPendingMigrations"`
	ChecksumValid          bool           `json:"checksumValid"`
	LastVersionID          *int32         `json:"lastVersionId,omitempty"`
	LastVersionName        *string        `json:"lastVersionName,omitempty"`
	LastVersionStatus      *VersionStatus `json:"lastVersionStatus,omitempty"`
	Tenants                []TenantStatus `json:"tenants"`
}

// Summary contains summary information about executed migrations
type Summary struct {
	VersionID             int32         `json:"versionId"`
	Status                VersionStatus `json:"status"`
	StartedAt             graphql.Time  `json:"startedAt"`
	Duration              float64       `json:"duration"`
	Tenants               int32         `json:"tenants"`
	FailedTenants         int32         `json:"failedTenants"`
	FailedMigrations      int32         `json:"failedMigrations"`
	SingleMigrations      int32         `json:"singleMigrations"`
	TenantMigrations      int32         `json:"tenantMigrations"`
	TenantMigrationsTotal int32         `json:"tenantMigrationsTotal"` // tenant migrations for all tenants
	MigrationsGrandTotal  int32         `json:"migrationsGrandTotal"`  // total number of all migrations applied
	SingleScripts         int32         `json:"singleScripts"`
	TenantScripts         int32         `json:"tenantScripts"`
	TenantScriptsTotal    int32         `json:"tenantScriptsTotal"` // tenant scripts for all tenants
	ScriptsGrandTotal     int32         `json:"scriptsGrandTotal"`  // total number of all scripts applied
}

// CreateResults contains results of CreateVersion or CreateTenant
type CreateResults struct {
	Summary *Summary
	Version *Version
}

// ValidationResult contains the result of validating source migration checksums against applied DB migrations
type ValidationResult struct {
	Valid               bool        `json:"valid"`
	OffendingMigrations []Migration `json:"offendingMigrations"`
}

// Action stores information about migrator action
type Action int

const (
	// ActionApply (the default action) tells migrator to apply all source migrations
	ActionApply Action = iota
	// ActionSync tells migrator to synchronise source migrations and not apply them
	ActionSync
	// ActionRepair records updated checksums for modified already-applied migrations without executing them
	ActionRepair
	// ActionUndo reverts previously applied migrations using paired {name}.undo.{ext} files
	ActionUndo
)

// ImplementsGraphQLType maps Action Go type
// to the graphql scalar type in the schema
func (Action) ImplementsGraphQLType(name string) bool {
	return name == "Action"
}

// String converts Action Go type to string literal
func (a Action) String() string {
	switch a {
	case ActionSync:
		return "Sync"
	case ActionApply:
		return "Apply"
	case ActionRepair:
		return "Repair"
	case ActionUndo:
		return "Undo"
	default:
		return fmt.Sprintf("Unknown(%d)", int(a))
	}
}

// UnmarshalGraphQL converts string literal to Action Go type
func (a *Action) UnmarshalGraphQL(input interface{}) error {
	if str, ok := input.(string); ok {
		switch str {
		case "Sync":
			*a = ActionSync
		case "Apply":
			*a = ActionApply
		case "Repair":
			*a = ActionRepair
		case "Undo":
			*a = ActionUndo
		default:
			return fmt.Errorf("unknown Action literal: %v", str)
		}
		return nil
	}
	return fmt.Errorf("wrong type for Action: %T", input)
}

// VersionInput is used by GraphQL to create new version in DB
type VersionInput struct {
	VersionName     string
	Action          Action
	DryRun          bool
	TargetVersion   *int32
	ContinueOnError bool
}

// TenantInput is used by GraphQL to create a new tenant in DB
type TenantInput struct {
	VersionName string
	Action      Action
	DryRun      bool
	TenantName  string
}

// APIVersion represents migrator API versions
type APIVersion string

const (
	// APIV1 - REST API - removed in v2021.0.0
	APIV1 APIVersion = "v1"
	// APIV2 - GraphQL API - current
	APIV2 APIVersion = "v2"
)

// VersionInfo contains build information and supported API versions
type VersionInfo struct {
	Release     string       `json:"release"`
	Sha         string       `json:"sha"`
	APIVersions []APIVersion `json:"apiVersions"`
}

// Eclipse MicroProfile Health spec
// https://download.eclipse.org/microprofile/microprofile-health-3.0-RC4/microprofile-health-spec.html

type HealthStatus string

const (
	HealthStatusUp   HealthStatus = "UP"
	HealthStatusDown HealthStatus = "DOWN"
)

type HealthResponse struct {
	Status HealthStatus   `json:"status"`
	Checks []HealthChecks `json:"checks"`
}

type HealthChecks struct {
	Name   string       `json:"name"`
	Status HealthStatus `json:"status"`
	Data   *HealthData  `json:"data,omitempty"` // optional thus pointer
}

type HealthData struct {
	Details string `json:"details"`
}

// Metrics abstracts gauge operations recorded by migrator without coupling callers to an HTTP framework.
type Metrics interface {
	SetGaugeValue(name string, labelValues []string, value float64) error
	AddGaugeValue(name string, labelValues []string, value float64) error
	IncrementGaugeValue(name string, labelValues []string) error
}
