# HTTP & GraphQL Server API

Run migrator as a long-lived HTTP service to apply migrations, onboard new tenants on demand, inspect version history, expose Prometheus metrics, and answer Kubernetes health probes.

- [Starting the server](#starting-the-server)
- [HTTP endpoints](#http-endpoints)
  - [`GET /`](#get-)
  - [`GET /v2/config`](#get-v2config)
  - [`GET /v2/schema`](#get-v2schema)
  - [`POST /v2/service`](#post-v2service)
  - [Request tracing](#request-tracing)
- [GraphQL examples (`curl`)](#graphql-examples-curl)
- [Health checks (`GET /health`)](#health-checks-get-health)
- [Full API v2 GraphQL schema](#full-api-v2-graphql-schema)

---

## Starting the server

Invoking `migrator` with no subcommand (or `migrator serve`) starts the HTTP/GraphQL server on `port` (default `8080`):

```bash
docker run -d --name migrator -p 8080:8080 \
  -v "$PWD/demo:/data:ro" \
  ghcr.io/lukaszbudnik/migrator:latest
```

To try server mode with all four databases (PostgreSQL, MySQL, MS SQL Server, and MongoDB) pre-configured from a local clone of the repository:

```bash
git clone https://github.com/lukaszbudnik/migrator.git
cd migrator
docker compose -f ./test/docker-compose.yaml up
```

This starts `migrator` on port `8181`, `migrator-dev` (built from source) on `8282`, plus `postgres` (`5432`), `mysql` (`3306`), `mssql` (`1433`), and `mongodb` (`27017`).

---

## HTTP endpoints

| Method & Path | Content-Type | Description |
| --- | --- | --- |
| `GET /` | `application/json` | Build release, commit SHA, and supported API versions |
| `GET /v2/config` | `application/yaml` | Active configuration |
| `GET /v2/schema` | `text/plain` | Plain-text GraphQL v2 schema |
| `POST /v2/service` | `application/json` | GraphQL v2 queries and mutations |
| `GET /health` | `application/json` | Eclipse MicroProfile Health 3.0 check (`DB` + `Loader`) |
| `GET /metrics` | `text/plain` | Prometheus metrics — see [metrics.md](metrics.md) |

> If `pathPrefix` is set in `migrator.yaml` (e.g. `/migrator`), all routes are served under that prefix (such as `/migrator/v2/service`).

### `GET /`

Returns build information and supported API versions:

```bash
curl http://localhost:8080/
```

```json
{
  "release": "refs/tags/v5.0.0",
  "sha": "43a6858b74832c185783969b3afbf7c2547a533a",
  "apiVersions": ["v2"]
}
```

### `GET /v2/config`

Returns the active migrator configuration as `application/yaml`:

```bash
curl http://localhost:8080/v2/config
```

```yaml
baseLocation: test/migrations
driver: postgres
dataSource: user=postgres dbname=migrator host=127.0.0.1 port=5432 sslmode=disable
singleMigrations:
- ref
- config
tenantMigrations:
- tenants
pathPrefix: /
```

### `GET /v2/schema`

Returns migrator's GraphQL schema as plain text (GraphQL introspection is also supported):

```bash
curl http://localhost:8080/v2/schema
```

### `POST /v2/service`

GraphQL v2 endpoint handling all queries and mutations. Every mutation (`createVersion`, `createTenant`) creates a named DB `Version` grouping all applied migrations for auditing and compliance.

The recommended way to consume `/v2/service` in production is with a GraphQL client generated from `/v2/schema` in your language of choice (Go, Java, Python, TypeScript, C#, etc.).

### Request tracing

Pass an `X-Request-ID` header with any HTTP request for end-to-end log tracing and auditing. When absent, migrator generates a unique request ID automatically.

---

## GraphQL examples (`curl`)

Set `MIGRATOR_PORT=8080` (or `8181` when using `test/docker-compose.yaml`):

### Apply migrations (`createVersion`)

```bash
MIGRATOR_PORT=8080
COMMIT_SHA="v1.0.0"

curl -s -d @- http://localhost:$MIGRATOR_PORT/v2/service <<EOF | jq
{
  "query": "mutation CreateVersion(\$input: VersionInput!) {
    createVersion(input: \$input) {
      version { id, name, status }
      summary { status, duration, tenants, migrationsGrandTotal, scriptsGrandTotal }
    }
  }",
  "variables": {
    "input": { "versionName": "$COMMIT_SHA" }
  }
}
EOF
```

### Provision a new tenant (`createTenant`)

```bash
TENANT_NAME="acme"

curl -s -d @- http://localhost:$MIGRATOR_PORT/v2/service <<EOF | jq -r '.data.createTenant'
{
  "query": "mutation CreateTenant(\$input: TenantInput!) {
    createTenant(input: \$input) {
      version { id, name }
      summary { startedAt, duration, tenants, migrationsGrandTotal, scriptsGrandTotal }
    }
  }",
  "operationName": "CreateTenant",
  "variables": {
    "input": {
      "versionName": "create-tenant-$TENANT_NAME",
      "tenantName": "$TENANT_NAME"
    }
  }
}
EOF
```

### List versions and tenants

```bash
# List versions
curl -s -d @- http://localhost:$MIGRATOR_PORT/v2/service <<EOF | jq -r ".data.versions"
{
  "query": "query Versions { versions { id, name, status, created } }",
  "operationName": "Versions"
}
EOF

# List tenants
curl -s -d @- http://localhost:$MIGRATOR_PORT/v2/service <<EOF | jq -r ".data.tenants"
{
  "query": "query Tenants { tenants { name } }",
  "operationName": "Tenants"
}
EOF
```

### Validate checksums and repair deliberate edits

```bash
# Read-only checksum validation
curl -s -d @- http://localhost:$MIGRATOR_PORT/v2/service <<EOF | jq
{
  "query": "query Validate {
    validate {
      valid
      offendingMigrations { file, migrationType, checkSum }
    }
  }",
  "operationName": "Validate"
}
EOF

# Reconcile modified checksums without executing SQL/JS
curl -s -d @- http://localhost:$MIGRATOR_PORT/v2/service <<EOF | jq
{
  "query": "mutation RepairVersion(\$input: VersionInput!) {
    createVersion(input: \$input) {
      version { id, name, dbMigrations { id, file, schema, checkSum } }
      summary { singleMigrations, tenantMigrations, tenantMigrationsTotal, migrationsGrandTotal }
    }
  }",
  "operationName": "RepairVersion",
  "variables": {
    "input": { "versionName": "repair-checksums", "action": "Repair", "dryRun": false }
  }
}
EOF
```

### Inspect pending migrations (`pending`) and fleet health (`status`)

Both `pending` and `status` are read-only queries (no DB lock, no transactions, no writes):

```bash
# Preview pending migrations for a specific tenant (no SQL contents returned)
curl -s -d @- http://localhost:$MIGRATOR_PORT/v2/service <<EOF | jq
{
  "query": "query Pending(\$filters: PendingMigrationFilters) {
    pending(filters: \$filters) { schema, file, migrationType, sourceDir, checkSum }
  }",
  "operationName": "Pending",
  "variables": {
    "filters": { "tenant": "acme", "migrationType": "TenantMigration" }
  }
}
EOF

# Fleet-wide status, lagging tenants, checksum issues, and unresolved failures
curl -s -d @- http://localhost:$MIGRATOR_PORT/v2/service <<EOF | jq
{
  "query": "query Status {
    status {
      totalTenants
      upToDateTenants
      outOfDateTenants
      failedTenants
      totalPendingMigrations
      checksumValid
      lastVersionId
      lastVersionName
      lastVersionStatus
      tenants {
        tenant
        appliedCount
        pendingCount
        upToDate
        lastVersionId
        lastVersionName
        checksumMismatches
        lastFailure { versionId, versionName, file, error, created }
      }
    }
  }",
  "operationName": "Status"
}
EOF
```

---

## Health checks (`GET /health`)

Migrator implements the [Eclipse MicroProfile Health 3.0 RC4](https://download.eclipse.org/microprofile/microprofile-health-3.0-RC4/microprofile-health-spec.html) specification at `/health`.

When all checks pass, `/health` returns **HTTP 200 OK**:

```json
{
  "status": "UP",
  "checks": [
    { "name": "DB", "status": "UP" },
    { "name": "Loader", "status": "UP" }
  ]
}
```

If any check fails, `/health` returns **HTTP 503 Service Unavailable** with diagnostic details in `data`:

```json
{
  "status": "DOWN",
  "checks": [
    {
      "name": "DB",
      "status": "DOWN",
      "data": {
        "details": "failed to connect to database: dial tcp 127.0.0.1:5432: connect: connection refused"
      }
    },
    {
      "name": "Loader",
      "status": "DOWN",
      "data": {
        "details": "open /nosuchdir/migrations: no such file or directory"
      }
    }
  ]
}
```

---

## Full API v2 GraphQL schema

```graphql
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
  // Undo reverts active forward versions using paired {name}.undo.{ext} files, recording an audit version
  // with status 'undone'. When targetVersion is omitted, only the latest active version is undone; when set,
  // active versions down through targetVersion (inclusive) are undone (0 undoes all active versions).
  Undo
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
  undone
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
  // optional inclusive lower bound version ID for action Undo (0 reverts all active versions)
  targetVersion: Int
  // optional recovery mode for action Undo: executes statements individually and includes failed migrations
  continueOnError: Boolean = false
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
```
