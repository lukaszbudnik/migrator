package data

import (
	"github.com/lukaszbudnik/migrator/coordinator"
	"github.com/lukaszbudnik/migrator/types"
)

// SchemaDefinition contains GraphQL migrator schema
const SchemaDefinition = `
schema {
  query: Query
  mutation: Mutation
}
enum MigrationType {
  SingleMigration
  TenantMigration
  SingleScript
  TenantScript
}
enum Action {
  // Apply is the default action, migrator reads all source migrations and applies them
  Apply
  // Sync is an action where migrator reads all source migrations and marks them as applied in DB
  // typical use cases are:
  // importing source migrations from a legacy tool or synchronising tenant migrations when tenant was created using external tool
  Sync
  // Repair updates stored checksums and contents for already-applied migrations whose source files changed,
  // recording an audit version without executing any migration statements or applying pending migrations
  Repair
}
enum VersionStatus {
  in_progress
  completed
  failed
  partial
}
enum MigrationStatus {
  applied
  failed
}
scalar Time
interface Migration {
  name: String!
  migrationType: MigrationType!
  sourceDir: String!
  file: String!
  contents: String!
  checkSum: String!
}
type SourceMigration implements Migration {
  name: String!
  migrationType: MigrationType!
  sourceDir: String!
  file: String!
  contents: String!
  checkSum: String!
}
type DBMigration implements Migration {
  id: Int!
  name: String!
  migrationType: MigrationType!
  sourceDir: String!
  file: String!
  contents: String!
  checkSum: String!
  schema: String!
  status: MigrationStatus!
  error: String!
  created: Time!
}
type Tenant {
  name: String!
}
type Version {
  id: Int!
  name: String!
  status: VersionStatus!
  created: Time!
  dbMigrations: [DBMigration!]!
}
input SourceMigrationFilters {
  name: String
  sourceDir: String
  file: String
  migrationType: MigrationType
}
input PendingMigrationFilters {
  tenant: String
  sourceDir: String
  migrationType: MigrationType
}
type PendingMigration {
  schema: String!
  name: String!
  migrationType: MigrationType!
  sourceDir: String!
  file: String!
  checkSum: String!
}
type FailureInfo {
  versionId: Int!
  versionName: String!
  file: String!
  error: String!
  created: Time!
}
type TenantStatus {
  tenant: String!
  appliedCount: Int!
  pendingCount: Int!
  upToDate: Boolean!
  lastVersionId: Int
  lastVersionName: String
  checksumMismatches: [String!]!
  lastFailure: FailureInfo
}
type StatusOverview {
  totalTenants: Int!
  upToDateTenants: Int!
  outOfDateTenants: Int!
  failedTenants: Int!
  totalPendingMigrations: Int!
  checksumValid: Boolean!
  lastVersionId: Int
  lastVersionName: String
  lastVersionStatus: VersionStatus
  tenants: [TenantStatus!]!
}
input VersionInput {
  versionName: String!
  action: Action = Apply
  dryRun: Boolean = false
}
input TenantInput {
  tenantName: String!
  versionName: String!
  action: Action = Apply
  dryRun: Boolean = false
}
type Summary {
  // lifecycle status of this version run (completed, partial, failed, in_progress)
  status: VersionStatus!
  // date time operation started
  startedAt: Time!
  // how long the operation took in seconds
  duration: Float!
  // number of tenants in the system
  tenants: Int!
  // number of tenants that failed during this run
  failedTenants: Int!
  // number of migration executions that failed during this run
  failedMigrations: Int!
  // number of loaded and applied single schema migrations
  singleMigrations: Int!
  // number of loaded multi-tenant schema migrations
  tenantMigrations: Int!
  // total number of applied multi-tenant schema migrations across target tenants
  tenantMigrationsTotal: Int!
  // sum of singleMigrations and tenantMigrationsTotal
  migrationsGrandTotal: Int!
  // number of loaded and applied single schema scripts
  singleScripts: Int!
  // number of loaded multi-tenant schema scripts
  tenantScripts: Int!
  // number of applied multi-tenant schema migrations (equals to tenants * tenantScripts)
  tenantScriptsTotal: Int!
  // sum of singleScripts and tenantScriptsTotal
  scriptsGrandTotal: Int!
}
type CreateResults {
  summary: Summary!
  version: Version
}
type ValidationResult {
  // true when all applied non-script migrations match their source checksums
  valid: Boolean!
  // source migrations whose checksum differs from the applied DB migration
  offendingMigrations: [SourceMigration!]!
}
type Query {
  // returns array of SourceMigration objects
  // all parameters are optional and can be used to filter source migrations
  // note that if the input query includes "contents" field this operation can produce large amounts of data 
  // if you want to return "contents" field it may be better to get individual source migrations using sourceMigration(file: String!)
  sourceMigrations(filters: SourceMigrationFilters): [SourceMigration!]!
  // returns a single SourceMigration
  // this operation can be used to fetch a complete SourceMigration including "contents" field
  // file is the unique identifier for a source migration file which you can get from sourceMigrations()
  sourceMigration(file: String!): SourceMigration
  // returns array of Version objects
  // file is optional and can be used to return versions in which given source migration file was applied
  // note that if input query includes DBMigration array and "contents" field this operation can produce large amounts of data
  // if you want to return "contents" field it may be better to get individual versions using either 
  // version(id: Int!) or even get individual DB migration using dbMigration(id: Int!)
  versions(file: String): [Version!]!
  // returns a single Version
  // id is the unique identifier of a version which you can get from versions()
  // note that if input query includes "contents" field this operation can produce large amounts of data
  // if you want to return "contents" field it may be better to get individual DB migration using dbMigration(id: Int!)
  version(id: Int!): Version
  // returns a single DBMigration
  // this operation can be used to fetch a complete DBMigration including "contents" field
  // id is the unique identifier of a DB migration which you can get from versions(file: String) or version(id: Int!)
  dbMigration(id: Int!): DBMigration
  // returns array of Tenant objects
  tenants(): [Tenant!]!
  // validates source migration checksums against applied DB migrations
  validate(): ValidationResult!
  // returns pending migrations per schema/tenant without SQL contents (read-only, no DB writes)
  pending(filters: PendingMigrationFilters): [PendingMigration!]!
  // returns fleet-wide and per-tenant migration status overview and refreshes Prometheus status gauges
  // optional tenant filter narrows the tenants list while overview totals reflect the full fleet
  status(tenant: String): StatusOverview!
}
type Mutation {
  // creates new DB version by applying all eligible DB migrations & scripts
  createVersion(input: VersionInput!): CreateResults!
  // creates new tenant by applying only tenant-specific DB migrations & scripts, also creates new DB version
  createTenant(input: TenantInput!): CreateResults!
}
`

// RootResolver is resolver for all the migrator data
type RootResolver struct {
	Coordinator coordinator.Coordinator
}

// Tenants resolves all tenants
func (r *RootResolver) Tenants() ([]types.Tenant, error) {
	tenants := r.Coordinator.GetTenants()
	return tenants, nil
}

// Versions resoves all versions, optionally can return versions with specific source migration (file is the identifier for source migrations)
func (r *RootResolver) Versions(args struct {
	File *string
}) ([]types.Version, error) {
	if args.File != nil {
		return r.Coordinator.GetVersionsByFile(*args.File), nil
	}
	return r.Coordinator.GetVersions(), nil
}

// Version resolves version by ID
func (r *RootResolver) Version(args struct {
	ID int32
}) (*types.Version, error) {
	return r.Coordinator.GetVersionByID(args.ID)
}

// SourceMigrations resolves source migrations using optional filters
func (r *RootResolver) SourceMigrations(args struct {
	Filters *coordinator.SourceMigrationFilters
}) ([]types.Migration, error) {
	sourceMigrations := r.Coordinator.GetSourceMigrations(args.Filters)
	return sourceMigrations, nil
}

// SourceMigration resolves source migration by its file name
func (r *RootResolver) SourceMigration(args struct {
	File string
}) (*types.Migration, error) {
	return r.Coordinator.GetSourceMigrationByFile(args.File)
}

// DBMigration resolves DB migration by ID
func (r *RootResolver) DBMigration(args struct {
	ID int32
}) (*types.DBMigration, error) {
	return r.Coordinator.GetDBMigrationByID(args.ID)
}

// Validate validates source migration checksums against applied DB migrations
func (r *RootResolver) Validate() (types.ValidationResult, error) {
	valid, offending := r.Coordinator.VerifySourceMigrationsCheckSums()
	if offending == nil {
		offending = []types.Migration{}
	}
	return types.ValidationResult{
		Valid:               valid,
		OffendingMigrations: offending,
	}, nil
}

// Pending resolves pending migrations per schema/tenant without SQL contents
func (r *RootResolver) Pending(args struct {
	Filters *coordinator.PendingMigrationFilters
}) ([]types.PendingMigration, error) {
	pending := r.Coordinator.GetPendingMigrations(args.Filters)
	if pending == nil {
		pending = []types.PendingMigration{}
	}
	return pending, nil
}

// Status resolves fleet-wide and per-tenant migration status overview
func (r *RootResolver) Status(args struct {
	Tenant *string
}) (types.StatusOverview, error) {
	overview := r.Coordinator.GetStatus(args.Tenant)
	if overview.Tenants == nil {
		overview.Tenants = []types.TenantStatus{}
	}
	return overview, nil
}

// CreateVersion creates new DB version
func (r *RootResolver) CreateVersion(args struct {
	Input types.VersionInput
}) (*types.CreateResults, error) {
	results := r.Coordinator.CreateVersion(args.Input.VersionName, args.Input.Action, args.Input.DryRun)
	return results, nil
}

// CreateTenant creates new tenant
func (r *RootResolver) CreateTenant(args struct {
	Input types.TenantInput
}) (*types.CreateResults, error) {
	results := r.Coordinator.CreateTenant(args.Input.VersionName, args.Input.Action, args.Input.DryRun, args.Input.TenantName)
	return results, nil
}
