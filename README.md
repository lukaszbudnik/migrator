# migrator ![Docker](https://github.com/lukaszbudnik/migrator/actions/workflows/docker-publish.yml/badge.svg) ![Build](https://github.com/lukaszbudnik/migrator/actions/workflows/build.yml/badge.svg) [![codecov](https://codecov.io/gh/lukaszbudnik/migrator/branch/main/graph/badge.svg)](https://codecov.io/gh/lukaszbudnik/migrator) ![License](https://img.shields.io/badge/license-Apache%202.0-blue)

**The DB migration tool built for multi-tenant SaaS.**

Write a tenant migration once. migrator applies it to every tenant schema, provisions new tenants on demand, and records every change in an auditable version history. It is a lightweight Go service (30MB Docker image) for PostgreSQL, MySQL, MS SQL Server, and MongoDB.

```mermaid
flowchart LR
    subgraph src["Migrations (disk / S3 / Azure Blob)"]
        ref["ref/"]
        config["config/"]
        tenants["tenants/"]
    end
    M(("migrator"))
    ref --> M
    config --> M
    tenants --> M
    M -->|"once"| sref[("ref schema")]
    M -->|"once"| sconfig[("config schema")]
    M -->|"for every tenant"| t1[("tenant: acme")]
    M -->|"for every tenant"| t2[("tenant: globex")]
    M -->|"for every tenant"| tn[("tenant: ...")]
```

## 🤔 Why migrator?

Flyway, Liquibase, and most Go migration tools manage **one schema's history**. If you run a schema-per-tenant (or database-per-tenant) SaaS, you end up writing your own loop around them: finding the tenants, running migrations for each one, onboarding new tenants, and working out which tenant is on which version.

migrator makes tenants a first-class concept:

- **🏢 Tenant-aware migrations**: keep single-schema migrations and tenant migrations in separate directories. Tenant migrations are applied to all tenants automatically.
- **➕ Tenant provisioning**: the `createTenant` API creates the schema, registers the tenant, and applies all tenant migrations in one call. It can also use your existing tenants table.
- **📜 Versions as an audit trail**: every run creates a named DB version (for example, your commit SHA) listing exactly what was applied, where, and when. Useful for auditing and compliance.
- **📡 Service, not just a CLI**: a GraphQL API to apply migrations, inspect versions, and query source and applied migrations, with built-in Prometheus metrics, health checks, and webhook notifications.
- **☁️ Cloud-native sources**: read migrations from a local disk, AWS S3, or Azure Blob Storage.
- **🔁 Easy adoption**: `Sync` existing migrations from a legacy framework and switch without re-running anything.
- **🚀 Fast and lightweight**: a single Go binary in a 30MB image. Applies 10k migrations in ~3s and 100 tenants × 10 migrations in ~0.2s on PostgreSQL 17, see [PERFORMANCE.md](PERFORMANCE.md).
- **🆓 Apache 2.0**: fully open source, no paid tier.

## ⚖️ How it compares

|                                   | migrator                   | Flyway                     | Liquibase                         | Atlas                   | golang-migrate / goose |
| --------------------------------- | -------------------------- | -------------------------- | --------------------------------- | ----------------------- | ---------------------- |
| Native multi-tenant (per schema)  | ✅ built in                | ❌ loop per schema yourself | ❌ loop per schema yourself        | ⚠️ via dynamic targets   | ❌ loop yourself        |
| Tenant provisioning API           | ✅                         | ❌                         | ❌                                | ❌                      | ❌                     |
| Runs as a service (HTTP API)      | ✅ GraphQL                 | ❌                         | ❌                                | ❌                      | ❌                     |
| Runtime                           | Go                         | JVM                        | JVM                               | Go                      | Go                     |
| Migration format                  | SQL, MongoDB JS            | SQL, Java                  | SQL, XML / YAML / JSON            | SQL, HCL (declarative)  | SQL (goose: also Go)   |
| Undo / down migrations            | ❌ (forward only)          | 💲 paid editions            | ✅                                | ✅                      | ✅                     |
| CLI / one-shot mode               | ✅ [CLI](#-cli-one-shot-mode) | ✅                         | ✅                                | ✅                      | ✅                     |
| Embeddable Go library             | ✅ [`pkg/migrator`](#-go-library-pkgmigrator) | n/a                        | n/a                               | ✅                      | ✅                     |
| Licence                           | Apache 2.0                 | Apache 2.0 (Community)     | FSL (since 5.0), Apache 2.0 ≤ 4.x | Apache 2.0 core + paid  | MIT                    |

Choose migrator if you run a multi-tenant product and want tenant fan-out, onboarding, and auditing handled for you. If you have a single schema and need features like declarative schema diffing or rollbacks, the other tools may suit you better today. See the [roadmap](ROADMAP.md) for what's coming.

## 🔌 Works with

- **PostgreSQL** 9.6+ (and flavours: Amazon RDS/Aurora, Google CloudSQL)
- **MySQL** 5.7+ (and flavours: MariaDB, TiDB, Percona, Amazon RDS/Aurora, Google CloudSQL)
- **Microsoft SQL Server** 2008+
- **MongoDB** 4.0+

See [Supported databases](#-supported-databases) for driver details.

## 📋 Table of Contents

- [🚀 Quick Start Guide](#-quick-start-guide)
- [🧩 Core concepts](#-core-concepts)
- [📦 Installation](#-installation)
- [⚙️ Configuration](#-configuration)
- [📁 Source migrations](#-source-migrations)
- [🗄️ Supported databases](#-supported-databases)
- [🔧 Customisation and legacy frameworks support](#-customisation-and-legacy-frameworks-support)
- [📡 API](#-api)
- [📊 Metrics](#-metrics)
- [🏥 Health Checks](#-health-checks)
- [💻 CLI (One-Shot Mode)](#-cli-one-shot-mode)
- [📚 Go Library (pkg/migrator)](#-go-library-pkgmigrator)
- [📚 Tutorials](#-tutorials)
- [⚡ Performance](#-performance)
- [🗺️ Roadmap](#-roadmap)

## 🚀 Quick Start Guide

You can apply your first migrations with migrator in a few seconds. A ready-to-use docker-compose file sets up migrator and test databases.

### 1. Get the migrator project

```bash
git clone https://github.com/lukaszbudnik/migrator.git
cd migrator
```

### 2. Start migrator and test DB containers

```bash
docker-compose -f ./test/docker-compose.yaml up
```

docker-compose will start and configure the following services:

1. `migrator` - service using latest official migrator image, listening on port `8181`
2. `migrator-dev` - service built from local branch, listening on port `8282`
3. `postgres` - PostgreSQL service, listening on port `5432`
4. `mysql` - MySQL service, listening on port `3306`
5. `mssql` - MS SQL Server, listening on port `1433`
6. `mongodb` - MongoDB service, listening on port `27017`

### 3. Play around with migrator

Apply migrations, list versions and tenants, and onboard a new tenant:

```bash
MIGRATOR_PORT=8181
COMMIT_SHA="your-version-here"

# Create new version
curl -s -d @- http://localhost:$MIGRATOR_PORT/v2/service <<EOF | jq
{
  "query": "mutation CreateVersion(\$input: VersionInput!) {
    createVersion(input: \$input) {
      version { id, name }
    }
  }",
  "variables": {
    "input": {
      "versionName": "$COMMIT_SHA"
    }
  }
}
EOF

# Fetch migrator versions
curl -s -d @- http://localhost:$MIGRATOR_PORT/v2/service <<EOF | jq -r ".data.versions"
{
  "query": "
  query Versions {
    versions {
        id,
        name,
        created,
      }
  }",
  "operationName": "Versions"
}
EOF

# Fetch tenants
curl -s -d @- http://localhost:$MIGRATOR_PORT/v2/service <<EOF | jq -r ".data.tenants"
{
  "query": "
  query Tenants {
    tenants {
        name
      }
  }",
  "operationName": "Tenants"
}
EOF

# Create new tenant
TENANT_NAME="newcustomer$RANDOM"
VERSION_NAME="create-tenant-$TENANT_NAME"
curl -s -d @- http://localhost:$MIGRATOR_PORT/v2/service <<EOF | jq -r '.data.createTenant'
{
  "query": "
  mutation CreateTenant(\$input: TenantInput!) {
    createTenant(input: \$input) {
      version {
        id,
        name,
      }
      summary {
        startedAt
        duration
        tenants
        migrationsGrandTotal
        scriptsGrandTotal
      }
    }
  }",
  "operationName": "CreateTenant",
  "variables": {
    "input": {
      "versionName": "$VERSION_NAME",
      "tenantName": "$TENANT_NAME"
    }
  }
}
EOF
```

> **💡 Tip**: For the complete GraphQL schema and production deployment guides, see the [📡 API](#-api) and [📚 Tutorials](#-tutorials) sections below.

## 🧩 Core concepts

migrator reads migrations from subdirectories of `baseLocation`. Each subdirectory is listed in the config under one of four types:

| Type                 | Config key         | Applied to                                         | Applied when                     |
| -------------------- | ------------------ | -------------------------------------------------- | -------------------------------- |
| **Single migration** | `singleMigrations` | one schema, named after the directory (e.g. `ref`) | once                             |
| **Tenant migration** | `tenantMigrations` | every tenant schema                                | once per tenant                  |
| **Single script**    | `singleScripts`    | one schema, named after the directory              | on every run (after migrations)  |
| **Tenant script**    | `tenantScripts`    | every tenant schema                                | on every run (after migrations)  |

An example layout:

```
migrations/
├── ref/                 # singleMigrations -> "ref" schema
│   ├── 202401010001.sql
│   └── 202401020001.sql
├── tenants/             # tenantMigrations -> every tenant schema
│   ├── 202401010002.sql
│   └── 202401030001.sql
└── tenants-scripts/     # tenantScripts -> every tenant schema, on every run
    └── refresh-views.sql
```

- **Ordering**: single and tenant migrations are sorted together by file name across all directories, so a timestamp prefix (`YYYYMMDDHHMM.sql`) is the recommended naming convention. Scripts run after migrations.
- **`{schema}` placeholder**: use it in SQL and migrator replaces it with the target schema (the directory name or the tenant name).
- **Tenants**: by default, tenants are stored in `migrator.migrator_tenants`. You can point migrator at your own table (see [Custom tenants support](#custom-tenants-support)). Applied migrations are tracked per `(file, schema)` pair, so lagging or externally added tenants automatically catch up on the next `createVersion` (see [Managing external and lagging tenants](#managing-external-and-lagging-tenants)).
- **Versions**: every `createVersion` / `createTenant` call creates a named version with a lifecycle status (`in_progress`, `completed`, `partial`, `failed`) grouping all executed migrations (including per-migration `status` and `error` on failures) for auditing and troubleshooting.
- **Transaction modes & partial-failure safety**: choose `transactionMode: version | tenant | migration`, failure policy `onTenantFailure: stop | continue`, and parallel tenant workers `tenantConcurrency: N`. MySQL and MongoDB default to `migration` mode so metadata always matches reality across implicit/non-transactional DDL; PostgreSQL and MS SQL Server default to `version` and support `tenant` mode for per-tenant isolation. See [Transaction modes, partial-failure safety, and status queries](#transaction-modes-partial-failure-safety-and-status-queries).
- **Read-only status & pending queries**: use `pending` to preview pending migrations per tenant/schema without DB writes, and `status` to inspect per-tenant counts, last applied version, checksum issues, and unresolved failures alongside Prometheus alerting gauges.
- **Actions**: `Apply` (default) executes pending migrations, `Sync` records migrations as applied without executing them (useful for adopting migrator on an existing database), and `Repair` reconciles stored checksums after deliberate edits to already-applied migrations. All three support `dryRun`.
- **Checksum validation**: a SHA-256 checksum is stored for every applied migration and verified before `createVersion` and `createTenant` run (scripts are exempt). If an already-applied migration was modified, the run is blocked until reconciled via `Repair` (or disabled with `validateCheckSums: false`). See [Checksum validation and Repair](#checksum-validation-and-repair).
- **Concurrency locking**: `createVersion` and `createTenant` acquire a database-level exclusive lock (PostgreSQL advisory lock, MySQL `GET_LOCK`, MS SQL `sp_getapplock`, MongoDB lease-backed lock document) before computing pending migrations, so concurrent pods or CI jobs never apply the same migration twice. Configure the wait timeout with `lockTimeout` (default `30s`).

## 📦 Installation

Official multi-arch Docker images (`linux/amd64` and `linux/arm64`) are published to:

- Docker Hub: [lukasz/migrator](https://hub.docker.com/r/lukasz/migrator)
- GitHub Container Registry: [ghcr.io/lukaszbudnik/migrator](https://github.com/lukaszbudnik/migrator/pkgs/container/migrator)

```bash
docker pull lukasz/migrator:latest
docker pull ghcr.io/lukaszbudnik/migrator:latest
```

The image is ultra-lightweight (~30MB), which makes it a good fit for microservice deployments.

Tags and releases:

- `edge` is built and pushed from every commit to `main` with multi-arch manifests, SPDX SBOM, and SLSA provenance (`mode=max`).
- Pushing a `v*` semver tag (for example `v5.0.0`) publishes `latest` and semver tags (`5`, `5.0`, `5.0.0`), signs image digests keylessly with Cosign, and automatically creates a GitHub Release with generated release notes. Pre-release tags containing `-` (such as `v5.0.0-rc.1`) are published as GitHub pre-releases without updating `latest`.
- **Upgrading from CalVer (`v2026.x`):** Starting with `v5.0.0`, migrator returns to standard SemVer (continuing its pre-2020 `v1.0`–`v4.2` lineage) so Docker images, GitHub Releases, and the Go module (`github.com/lukaszbudnik/migrator/v5`) share one tag. Because automated image updaters (Renovate/Dependabot) sort `2026.1.0 > 5.0.0`, operators pinning `v2026.x` must bump to `5.0.0` manually once; subsequent `v5.x`/`v6.x` updates are detected normally.

### Verifying manifests, SBOM, provenance, and signatures

Inspect the multi-arch image index, SPDX SBOM, and SLSA build provenance:

```bash
docker buildx imagetools inspect lukasz/migrator:latest
docker buildx imagetools inspect ghcr.io/lukaszbudnik/migrator:latest
docker buildx imagetools inspect --format '{{json .SBOM}}' ghcr.io/lukaszbudnik/migrator:latest
docker buildx imagetools inspect --format '{{json .Provenance}}' ghcr.io/lukaszbudnik/migrator:latest
```

Verify keyless Cosign signatures (Cosign v3+, GitHub Actions OIDC) on a released version tag:

```bash
DIGEST=$(docker buildx imagetools inspect --format '{{.Manifest.Digest}}' ghcr.io/lukaszbudnik/migrator:5.0.0)

cosign verify \
  --certificate-oidc-issuer=https://token.actions.githubusercontent.com \
  --certificate-identity-regexp='^https://github\.com/lukaszbudnik/migrator/\.github/workflows/docker-publish\.yml@refs/tags/v' \
  "ghcr.io/lukaszbudnik/migrator@${DIGEST}"

cosign verify \
  --certificate-oidc-issuer=https://token.actions.githubusercontent.com \
  --certificate-identity-regexp='^https://github\.com/lukaszbudnik/migrator/\.github/workflows/docker-publish\.yml@refs/tags/v' \
  "lukasz/migrator@${DIGEST}"
```

## ⚙️ Configuration

### migrator.yaml

The migrator configuration file is a simple YAML file. Below is a sample `migrator.yaml` showing the description, syntax, and sample values for all available properties.

```yaml
# required, location where all migrations are stored, see singleSchemas and tenantSchemas below
baseLocation: test/migrations
# required, database driver implementation used, see section "Supported databases"
driver: postgres
# required, dataSource format is specific to database driver implementation used, see section "Supported databases"
dataSource: "user=postgres dbname=migrator_test host=192.168.99.100 port=55432 sslmode=disable"
# optional, override only if you have a specific way of determining tenants
# for SQL databases: SQL select statement, for MongoDB: collection name or collection.field format
tenantSelect: "select name from migrator.migrator_tenants"
# optional, override only if you have a specific way of creating tenants
# for SQL databases: SQL insert statement, for MongoDB: collection name or collection.field format
tenantInsert: "insert into migrator.migrator_tenants (name) values ($1)"
# DEPRECATED (since v2025.1.0): tenantSelectSQL and tenantInsertSQL will be REMOVED in v2027.0.0
# Use tenantSelect and tenantInsert instead. If both old and new fields are present, only new fields are used.
# tenantSelectSQL: "select name from migrator.migrator_tenants"
# tenantInsertSQL: "insert into migrator.migrator_tenants (name) values ($1)"
# optional, override only if you have a specific schema placeholder, default is:
schemaPlaceHolder: { schema }
# required, directories of single schema SQL migrations, these are subdirectories of baseLocation
singleMigrations:
  - public
  - ref
  - config
# optional, directories of tenant schemas SQL migrations, these are subdirectories of baseLocation
tenantMigrations:
  - tenants
# optional, directories of single SQL scripts which are applied always, these are subdirectories of baseLocation
singleScripts:
  - config-scripts
# optional, directories of tenant SQL scripts which are applied always for all tenants, these are subdirectories of baseLocation
tenantScripts:
  - tenants-scripts
# optional, default is 8080
port: 8080
# path prefix is optional and defaults to '/'
# path prefix is used for application HTTP request routing by Application Load Balancers/Application Gateways
# for example when deploying to AWS ECS and using AWS ALB the path prefix could be set as below
# then all HTTP requests should be prefixed with that path, for example: /migrator/v2/config, /migrator/v2/service, etc.
pathPrefix: /migrator
# the webhook configuration section is optional
# the default Content-Type header is application/json but can be overridden via webHookHeaders below
webHookURL: https://your.server.com/services/TTT/BBB/XXX
# if the webhook expects a payload in a specific format there is an option to provide a payload template
# see webhook template for more information
webHookTemplate: '{"text": "New version: ${summary.versionId} started at: ${summary.startedAt} and took ${summary.duration}. Full results are: ${summary}"}'
# should you need more control over HTTP headers use below
webHookHeaders:
  - "Authorization: Basic QWxhZGRpbjpPcGVuU2VzYW1l"
  - "Content-Type: application/json"
  - "X-Custom-Header: value1,value2"
# optional, allows to filter logs produced by migrator, valid values are: DEBUG, INFO, ERROR, PANIC
# defaults to INFO
logLevel: INFO
# optional, maximum time to wait for the database concurrency lock before failing
# accepts Go duration format (e.g. 30s, 1m, 500ms); defaults to 30s
lockTimeout: 30s
# optional, verify SHA-256 checksums of already-applied migrations before Apply/Sync/createTenant
# defaults to true; set to false to bypass checksum validation
validateCheckSums: true
# optional, transaction boundary strategy: version | tenant | migration
# defaults to "version" for PostgreSQL/MSSQL and "migration" for MySQL/MongoDB
transactionMode: tenant
# optional, behavior when a tenant fails in tenant or migration transactionMode: stop | continue
# defaults to "stop"
onTenantFailure: stop
# optional, number of parallel tenant workers when transactionMode is "tenant" or "migration"
# defaults to 1 (sequential); single-schema migrations always run sequentially before tenant fan-out
tenantConcurrency: 1
```

### Env variables substitution

migrator supports env variable substitution in the config file. Every `${NAME}` pattern is replaced with the value of the env variable `NAME`. Some common use cases:

```yaml
dataSource: "user=${DB_USER} password=${DB_PASSWORD} dbname=${DB_NAME} host=${DB_HOST} port=${DB_PORT}"
webHookHeaders:
  - "X-Security-Token: ${SECURITY_TOKEN}"
```

### WebHook template

By default, when a webhook is configured, migrator posts a JSON representation of the `Summary` struct to its endpoint.

If your webhook expects a payload in a specific format (for example, Slack or MS Teams incoming webhooks), you can set the `webHookTemplate` property in the configuration file. The template can have the following placeholders:

- `${summary}` - replaced by a JSON representation of the `Summary` struct, with all double quotes escaped so that the template remains a valid JSON document
- `${summary.field}` - replaced by the given field of the `Summary` struct

Placeholders can be mixed:

```yaml
webHookTemplate: '{"text": "New version created: ${summary.versionId} started at: ${summary.startedAt} and took ${summary.duration}. Migrations/scripts total: ${summary.migrationsGrandTotal}/${summary.scriptsGrandTotal}. Full results are: ${summary}"}'
```

## 📁 Source migrations

Migrations can be read from a local disk, AWS S3, or Azure Blob Containers. Contributions adding more cloud storage options are welcome.

### Local storage

If the `baseLocation` property is a path (relative or absolute), the local storage implementation is used:

```
# relative path
baseLocation: test/migrations
# absolute path
baseLocation: /project/migrations
```

### AWS S3

If `baseLocation` starts with the `s3://` prefix, the AWS S3 implementation is used. The `baseLocation` property is then treated as a bucket name followed by an optional prefix:

```
# S3 bucket
baseLocation: s3://your-bucket-migrator
# S3 bucket with optional prefix
baseLocation: s3://your-bucket-migrator/appcodename/prod/artefacts
```

migrator uses the official AWS SDK for Go v2 and its [Auth schema resolution workflow](https://docs.aws.amazon.com/sdk-for-go/v2/developer-guide/configure-auth.html#auth-scheme-resolution-workflow).

### Azure Blob Containers

If `baseLocation` matches the `^https://.*\.blob\.core\.windows\.net/.*` regex, the Azure Blob implementation is used. The `baseLocation` property is then treated as a container URL, which can also have an optional prefix:

```
# Azure Blob container URL
baseLocation: https://storageaccountname.blob.core.windows.net/mycontainer
# Azure Blob container URL with optional prefix
baseLocation: https://storageaccountname.blob.core.windows.net/mycontainer/appcodename/prod/artefacts
```

migrator uses the official Azure SDK for Go and the [Azure Identity library](https://learn.microsoft.com/en-us/azure/developer/go/sdk/authentication/authentication-overview).

## 🗄️ Supported databases

migrator supports the following databases, including their flavours (Percona, MariaDB for MySQL, etc.). Review the Go driver implementation for details on supported features and the expected `dataSource` format.

### PostgreSQL 9.6+

Schema-based multi-tenant database, with transactions spanning DDL statements, driver used: https://github.com/lib/pq.

The following versions and flavours are supported by the driver:

- PostgreSQL
- Amazon RDS PostgreSQL - PostgreSQL-compatible relational database built for the cloud
- Amazon Aurora PostgreSQL - PostgreSQL-compatible relational database built for the cloud
- Google CloudSQL PostgreSQL - PostgreSQL-compatible relational database built for the cloud

### MySQL 5.7+

Database-based multi-tenant database, transactions do not span DDL statements, driver used: https://github.com/go-sql-driver/mysql.

The following versions and flavours are supported by the driver:

- MySQL
- MariaDB - enhanced near linearly scalable multi-master MySQL
- TiDB - an open-source, cloud-native, distributed SQL database designed for high availability, horizontal and vertical scalability, strong consistency, and high performance.
- Percona - an enhanced drop-in replacement for MySQL
- Amazon RDS MySQL - MySQL-compatible relational database built for the cloud
- Amazon Aurora MySQL - MySQL-compatible relational database built for the cloud
- Google CloudSQL MySQL - MySQL-compatible relational database built for the cloud

### Microsoft SQL Server 2008+

A relational database management system developed by Microsoft, driver used: https://github.com/microsoft/go-mssqldb.

The Go driver supports all Microsoft SQL Server versions starting with 2008.

### MongoDB 4.0+

Document-oriented NoSQL database, driver used: https://github.com/mongodb/mongo-go-driver.

MongoDB uses database-based multi-tenancy (similar to MySQL). Migrations are JavaScript files that are parsed and executed using the native Go MongoDB driver. The migrator metadata (versions, migrations, tenants) is stored in a dedicated `migrator` database.

**Supported operations:**

- `db.collection.insertOne({...})` - Insert a document
- `db.collection.createIndex({...}, {...})` - Create an index
- `db.collection.updateOne({filter}, {update})` - Update a single document
- `db.collection.updateMany({filter}, {update})` - Update multiple documents
- `db.getSiblingDB('dbname').collection.operation(...)` - Access different database

**Supported JavaScript features:**

- `new Date()` - Automatically converted to current timestamp

**Note:** Single scripts execute in their source directory database (e.g., `ref-scripts`). To access collections in other databases, use `db.getSiblingDB('dbname')`.

Sample MongoDB configuration:

```yaml
baseLocation: migrations
driver: mongodb
dataSource: "mongodb://localhost:27017"
singleMigrations:
  - ref
  - configuration
singleScripts:
  - ref-scripts
tenantMigrations:
  - tenants
tenantScripts:
  - tenants-scripts
```

Sample migration file (`001_create_users.js`):

```javascript
db.users.createIndex({ email: 1 }, { unique: true });
db.users.insertOne({ name: "admin", role: "admin" });
```

## 🔧 Customisation and legacy frameworks support

migrator can be used alongside an existing legacy DB migration framework.

### Custom tenants support

If you already store information about your tenants, you can configure migrator to use it.
Set these 2 configuration properties in the config file:

- `tenantSelect` - for SQL databases: a select statement which returns names of the tenants; for MongoDB: collection name or `collection.field` format
- `tenantInsert` - for SQL databases: an insert statement which creates a new tenant entry (must be a valid prepared statement that accepts tenant name as parameter); for MongoDB: collection name or `collection.field` format

**⚠️ DEPRECATION NOTICE:** `tenantSelectSQL` and `tenantInsertSQL` are deprecated since v2025.1.0 and **will be REMOVED in v2027.0.0**. Please migrate to `tenantSelect` and `tenantInsert`. The old field names are still supported for backward compatibility, but a warning will be logged when used. If both old and new fields are present, only the new fields will be used.

**SQL Database Example:**

```yaml
tenantSelect: select name from global.customers
tenantInsert: insert into global.customers (name, active, date_added) values (?, true, NOW())
```

**MongoDB Example:**

```yaml
# Use custom collection with default 'name' field
tenantSelect: customers
tenantInsert: customers

# Or specify custom field name
tenantSelect: customers.tenant_name
tenantInsert: customers.tenant_name
```

### Custom schema placeholder

SQL migrations and scripts can use the `{schema}` placeholder, which migrator automatically replaces with the current schema. For example:

```sql
create schema if not exists {schema};
create table if not exists {schema}.modules ( k int, v text );
insert into {schema}.modules values ( 123, '123' );
```

If your legacy DB migration framework uses a different schema placeholder, you can override the default one
by setting the `schemaPlaceHolder` configuration property:

For example:

```yaml
schemaPlaceHolder: :tenant
```

### Synchronising legacy migrations to migrator

Before switching from a legacy tool, you need to synchronise source migrations to migrator. migrator doesn't know which migrations other tools have applied, so otherwise it will try to apply every source migration it finds.

Synchronising loads all source migrations and marks them as applied. To do it, call the `CreateVersion` operation with the action set to `Sync`.

After the initial synchronisation, you can use migrator for all subsequent DB migrations.

### Checksum validation and Repair

Before applying new migrations (`createVersion` with `Apply` or `Sync`) or onboarding a new tenant (`createTenant`), migrator compares the SHA-256 checksum of every source migration against the latest applied record in the database. Repeatable scripts (`singleScripts`, `tenantScripts`) are exempt because they are expected to change and re-run on every version.

If any already-applied migration file was modified, migrator blocks the operation before executing any statements and returns an error listing the offending files with their applied and source checksums.

> **⚠️ Behavioral change on upgrade:** `validateCheckSums` defaults to `true`. If your repository already contains edits to historical migration files applied with an earlier version of migrator, your first `createVersion` or `createTenant` call after upgrading will fail validation until you either run `Repair` once or set `validateCheckSums: false` in `migrator.yaml`.

#### 1. Inspect mismatches with `validate`

Use the read-only `validate` query to check for checksum mismatches without modifying the database:

```bash
curl -s -d @- http://localhost:$MIGRATOR_PORT/v2/service <<EOF | jq
{
  "query": "query Validate {
    validate {
      valid
      offendingMigrations {
        file
        migrationType
        checkSum
      }
    }
  }",
  "operationName": "Validate"
}
EOF
```

#### 2. Reconcile deliberate edits with `action: Repair`

If a previously applied migration was edited intentionally (for example, fixing formatting, comments, or line endings), run `createVersion` with `action: Repair` to record the updated checksums:

```bash
curl -s -d @- http://localhost:$MIGRATOR_PORT/v2/service <<EOF | jq
{
  "query": "mutation RepairVersion(\$input: VersionInput!) {
    createVersion(input: \$input) {
      version {
        id
        name
        dbMigrations {
          id
          file
          schema
          checkSum
        }
      }
      summary {
        singleMigrations
        tenantMigrations
        tenantMigrationsTotal
        migrationsGrandTotal
      }
    }
  }",
  "operationName": "RepairVersion",
  "variables": {
    "input": {
      "versionName": "repair-checksums",
      "action": "Repair",
      "dryRun": false
    }
  }
}
EOF
```

How `Repair` works:

- **No SQL/JS executed:** `Repair` only writes metadata records; it never re-executes the modified migration statements.
- **Offending migrations only:** new pending migrations on disk are untouched — run `createVersion` with `action: Apply` afterwards to apply them. If there are no checksum mismatches, `Repair` is a no-op (`version: null`).
- **Immutable audit trail:** `Repair` creates a new named `Version` and appends updated `DBMigration` rows (latest record by `id` is used for subsequent validation). Original applied versions remain unchanged, and `versions(file: "...")` returns both the original version and the repair version.
- **Dry-run supported:** pass `"dryRun": true` to preview what would be repaired without persisting anything.
- **Version-only action:** `action: Repair` is only supported on `createVersion` (not `createTenant`).

If you need an escape hatch to bypass checksum validation altogether, set `validateCheckSums: false` in `migrator.yaml`.

### Managing external and lagging tenants

migrator tracks applied tenant migrations per `(file, schema)` pair rather than only by file name. On every `createVersion`, migrator inspects each tenant returned by `tenantSelect` and computes only the migrations missing for that specific tenant — already-up-to-date tenants are untouched.

> **⚠️ Behavioral change on upgrade:** Earlier versions of migrator tracked applied migrations by file name only. If your database contains tenants that were inserted directly into `migrator_tenants` (or your custom `tenantSelect` table) and whose tables were created manually **without** recording rows in `migrator_migrations`, the next `createVersion(action: Apply)` after upgrading will detect those tenants as lagging and attempt to apply all historical tenant migrations to them.
>
> **Safe upgrade check for existing installations:** before running `Apply` after upgrading, run `createVersion` with `"action": "Sync"` and `"dryRun": true` to see whether any legacy tenants are missing metadata rows. If so, run `createVersion` with `"action": "Sync"` and `"dryRun": false` once to record only the missing `(file, schema)` rows without executing any SQL/JS, then resume normal `Apply` runs.

#### DBA / operator procedures for externally provisioned tenants

When using migrator's `createTenant` mutation, migrator creates the tenant schema, inserts the tenant entry, and applies all tenant migrations in one call. If an **external system** adds a tenant directly to `migrator_tenants` or your custom `tenantSelect` table instead, follow the procedure matching your situation:

1. **Tenant row added, schema does not exist yet:**
   - If your initial tenant migration begins with `CREATE SCHEMA IF NOT EXISTS {schema};` (or you use MongoDB, where databases are created implicitly), no manual step is required — the next `createVersion(action: Apply)` creates the schema and applies all tenant migrations.
   - Otherwise, have your DBA or external provisioning service create the empty schema with the required owner/grants (e.g. `CREATE SCHEMA acme;`), then run `createVersion(action: Apply)`. migrator does not implicitly execute `CREATE SCHEMA` during `createVersion`, preserving least-privilege migration roles.
2. **Tenant row added, empty schema already exists:**
   - *(Optional)* Preview the exact plan with `createVersion(action: Apply, dryRun: true)` and inspect `version.dbMigrations { file schema }`.
   - Run `createVersion(action: Apply)`. migrator applies all tenant migrations to the new tenant only.
3. **Tenant row added, schema already has all tables (cloned from template, restored from backup, or pre-existing legacy tenant):**
   - Preview with `createVersion(action: Sync, dryRun: true)` to confirm only the missing `(file, schema)` rows for that tenant will be recorded.
   - Run `createVersion(action: Sync)` to mark those migrations as applied without executing any statements, then resume normal `Apply` runs.
4. **Tenant has partially applied migrations:**
   - **Tracked in `migrator_migrations`** (e.g. migrations `001`–`002` were recorded by migrator, `003`–`004` were missed): no manual step needed — `createVersion(action: Apply)` applies only `003`–`004` to that tenant (previewable with `dryRun: true`).
   - **Applied manually outside migrator (untracked in `migrator_migrations`):** if your migrations are idempotent (`IF NOT EXISTS`), run `createVersion(action: Apply)`. Otherwise, either run `createVersion(action: Sync)` against the release containing only the manually applied files (`001`–`002`) before deploying latest (`001`–`004`) with `Apply`, or finish applying the remaining files manually and run `createVersion(action: Sync)` once.

### Transaction modes, partial-failure safety, and status queries

migrator supports three transaction strategies via `transactionMode` to match each database's transactional DDL capabilities and multi-tenant scale:

| Mode | Transaction scope | Best for | Default on |
| ---- | ----------------- | -------- | ---------- |
| `version` | One transaction for the entire `createVersion` run | All-or-nothing deployments on databases with transactional DDL | PostgreSQL, MS SQL Server |
| `tenant` | One transaction per schema/tenant | Large multi-tenant fleets — isolates a bad tenant, reduces lock/WAL bloat, enables `tenantConcurrency` | *(opt-in)* |
| `migration` | One transaction per migration file per schema | Databases without transactional DDL — metadata row commits immediately with each migration so reruns resume at the exact failing file | MySQL, MongoDB |

**Per-driver guarantees:**

- **PostgreSQL & MS SQL Server:** Full transactional DDL in `version` and `tenant` modes. In `tenant` mode, if migration *k* fails for one tenant, all migrations for that tenant roll back cleanly while healthy tenants commit. Even when `version` mode rolls back a failing run, migrator records a standalone `failed` audit version and the exact database error message in `migrator_migrations`.
- **MySQL:** DDL statements (`CREATE TABLE`, `ALTER TABLE`, etc.) trigger an implicit commit in MySQL regardless of transaction scope. With the default `migration` mode, each migration commits its own metadata row immediately after execution — if migration *k* of *n* fails, migrations `1..k-1` remain recorded as `applied`, migration *k* is recorded as `failed` with the exact MySQL error, and re-running `createVersion` after fixing migration *k* resumes at `k..n` without re-applying `1..k-1`.
- **MongoDB:** Schema/index operations are non-transactional across databases. Each migration is recorded immediately as `applied` or `failed` (with the exact MongoDB command error), and failed migrations are excluded from applied history so reruns automatically resume from the failing file.

**Failure policy & parallel tenant execution:**

- `onTenantFailure: stop` *(default)* stops launching further tenants after a failure, marks the version `partial` (if some migrations succeeded) or `failed` (if none succeeded), persists the error, and returns an error from `createVersion`.
- `onTenantFailure: continue` *(in `tenant` or `migration` mode)* continues processing remaining healthy tenants, records every failure with its exact DB error, and returns the `CreateResults` payload with `status: partial` (or `failed`), `failedTenants`, and `failedMigrations`.
- `tenantConcurrency: N` *(default `1`)* executes tenant schemas concurrently with up to `N` workers in `tenant` or `migration` mode. Single-schema migrations always execute sequentially first before tenant fan-out.

> **⚠️ Behavioral changes & zero-downtime upgrade notes:**
>
> 1. **MySQL and MongoDB default `transactionMode`:** MySQL and MongoDB now default to `transactionMode: migration` instead of `version` so partial failures never leave metadata out of sync with implicitly committed DDL. If you need the legacy single-transaction behavior on MySQL, set `transactionMode: version` explicitly in `migrator.yaml`.
> 2. **MongoDB command errors:** MongoDB migrations now fail and record their error when a command fails instead of logging and continuing.
> 3. **Automatic metadata table upgrade:** On first startup against an existing pre-upgrade SQL database, migrator automatically adds `migrator_versions.status` (`DEFAULT 'completed'`), `migrator_migrations.status` (`DEFAULT 'applied'`), and `migrator_migrations.error` (`NULL`) under the DB lock with zero downtime. Legacy MongoDB documents without a `status` field are treated as `completed` / `applied` automatically. If your SQL migration role does not hold `ALTER TABLE` privileges on the `migrator` schema, have a DBA run once before upgrading:
>    - **PostgreSQL:** `ALTER TABLE migrator.migrator_versions ADD COLUMN IF NOT EXISTS status varchar(20) NOT NULL DEFAULT 'completed'; ALTER TABLE migrator.migrator_migrations ADD COLUMN IF NOT EXISTS status varchar(20) NOT NULL DEFAULT 'applied'; ALTER TABLE migrator.migrator_migrations ADD COLUMN IF NOT EXISTS error text;`
>    - **MySQL:** `ALTER TABLE migrator.migrator_versions ADD COLUMN status varchar(20) NOT NULL DEFAULT 'completed'; ALTER TABLE migrator.migrator_migrations ADD COLUMN status varchar(20) NOT NULL DEFAULT 'applied'; ALTER TABLE migrator.migrator_migrations ADD COLUMN error text;`
>    - **MS SQL Server:** `ALTER TABLE [migrator].migrator_versions ADD status varchar(20) NOT NULL DEFAULT 'completed'; ALTER TABLE [migrator].migrator_migrations ADD status varchar(20) NOT NULL DEFAULT 'applied'; ALTER TABLE [migrator].migrator_migrations ADD error nvarchar(max) NULL;`

#### Inspecting pending migrations (`pending`) and fleet health (`status`)

Both `pending` and `status` are cheap, read-only queries (no DB lock, no transactions, no writes):

```bash
# Preview pending migrations for a specific tenant (no SQL contents returned)
curl -s -d @- http://localhost:$MIGRATOR_PORT/v2/service <<EOF | jq
{
  "query": "query Pending(\$filters: PendingMigrationFilters) {
    pending(filters: \$filters) {
      schema
      file
      migrationType
      sourceDir
      checkSum
    }
  }",
  "operationName": "Pending",
  "variables": {
    "filters": { "tenant": "acme", "migrationType": "TenantMigration" }
  }
}
EOF

# Inspect fleet-wide status, lagging tenants, checksum issues, and unresolved failures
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
        lastFailure {
          versionId
          versionName
          file
          error
          created
        }
      }
    }
  }",
  "operationName": "Status"
}
EOF
```

When a previously failed migration is fixed and applied in a subsequent `createVersion`, `lastFailure` clears automatically and `failedTenants` drops to `0`.

### Final comments

When using migrator please remember that:

- migrator creates `migrator` schema together with `migrator_versions` and `migrator_migrations` tables automatically
- if you're not using [Custom tenants support](#custom-tenants-support) migrator creates `migrator_tenants` table automatically
- when adding a new tenant migrator creates a new DB schema and applies all tenant migrations and scripts
- single schemas are not created automatically, you must add an initial migration with `create schema {schema}` SQL statement (see sample migrations in `test` folder)

## 📡 API

To return build information and the list of supported API versions, run:

```bash
MIGRATOR_PORT=8181
curl http://localhost:${MIGRATOR_PORT}/
```

Sample HTTP response:

```json
{
  "release": "refs/tags/v2023.0.1",
  "sha": "43a6858b74832c185783969b3afbf7c2547a533a",
  "apiVersions": ["v2"]
}
```

### /v2 - GraphQL API

API v2 is a GraphQL API. API v2 was introduced in migrator v2020.1.0.

API v2 introduced a formal concept of a DB version. Every migrator action creates a new DB version. Version logically groups all applied DB migrations for auditing and compliance purposes. You can browse versions together with executed DB migrations using the GraphQL API.

### GET /v2/config

Returns migrator's config as `application/yaml`.

Sample request:

```bash
curl http://localhost:${MIGRATOR_PORT}/v2/config
```

Sample HTTP response:

```
baseLocation: test/migrations
driver: sqlserver
dataSource: sqlserver://SA:YourStrongPassw0rd@127.0.0.1:32774/?database=migratortest&connection+timeout=1&dial+timeout=1
singleMigrations:
- ref
- config
tenantMigrations:
- tenants
pathPrefix: /
```

### GET /v2/schema

Returns migrator's GraphQL schema as `plain/text`.

migrator supports GraphQL introspection, but getting the schema as plain text is often more convenient.

Sample request:

```bash
curl http://localhost:${MIGRATOR_PORT}/v2/schema
```

The API v2 GraphQL schema and its description is as follows:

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
```

### POST /v2/service

This is the GraphQL endpoint. It handles both query and mutation requests.

See [Quick Start Guide](#-quick-start-guide) for a few curl examples to get you started.

The preferred way to consume migrator's GraphQL endpoint is with a GraphQL client. You can generate one from the GraphQL schema in any language you use (Java, Python, C#, JavaScript, Go, etc.).

### Request tracing

migrator supports request tracing via the `X-Request-ID` header, which you can send with any request for tracing and/or auditing. If the header is absent, migrator generates one for you.

## 📊 Metrics

migrator exposes Prometheus metrics at the `/metrics` endpoint. Besides migrator-specific metrics, it exposes many OS process and Go metrics.

The following metrics are available:

- `go_gc_*` - Go garbage collection
- `go_memstats_*` - Go memory
- `process_*` - OS process
- `migrator_gin_request_*` - Gin request metrics
- `migrator_gin_response_*` - Gin response metrics
- `migrator_gin_tenants_created` - migrator tenants created
- `migrator_gin_versions_created` - migrator versions created
- `migrator_gin_migrations_applied{type="single_migrations"}` - migrator single migrations applied
- `migrator_gin_migrations_applied{type="single_scripts"}` - migrator single scripts applied
- `migrator_gin_migrations_applied{type="tenant_migrations_total"}` - migrator total tenant migrations applied (for all tenants)
- `migrator_gin_migrations_applied{type="tenant_scripts_total"}` - migrator total tenant scripts applied (for all tenants)
- `migrator_gin_pending_migrations` - number of pending non-script migrations across all schemas
- `migrator_gin_tenants_out_of_date` - number of tenants with pending migrations, checksum mismatches, or unresolved failures
- `migrator_gin_tenants_failed` - number of tenants with unresolved migration failures

## 🏥 Health Checks

Health checks are available at the `/health` endpoint. migrator implements the [Eclipse MicroProfile Health 3.0 RC4](https://download.eclipse.org/microprofile/microprofile-health-3.0-RC4/microprofile-health-spec.html) spec.

A successful response returns HTTP 200 OK code:

```json
{
  "status": "UP",
  "checks": [
    {
      "name": "DB",
      "status": "UP"
    },
    {
      "name": "Loader",
      "status": "UP"
    }
  ]
}
```

If any check has status DOWN, the overall status is DOWN and the health check returns HTTP 503 Service Unavailable. The failed check has a `data` field explaining why it is DOWN:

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

## 💻 CLI (One-Shot Mode)

Run migrator directly as a one-shot CLI for **Kubernetes Jobs, Helm hooks, init containers, Kubernetes Operators/CRDs, and GitHub Actions** — using the exact same binary and Docker image (`migrator` with no subcommand or `migrator serve` preserves the HTTP/GraphQL server).

### Subcommands

```bash
migrator serve                                    # Default: start HTTP/GraphQL + Prometheus server
migrator apply --version-name "$SHA" [--dry-run]  # Apply pending migrations & scripts
migrator sync --version-name "$SHA" [--dry-run]   # Mark migrations applied without executing
migrator repair --version-name "$SHA" [--dry-run] # Update stored checksums for modified files
migrator create-tenant acme [--version-name v1] [--sync] [--dry-run]
migrator status [--tenant acme] [--strict]        # Fleet overview (--strict exits 1 on drift/failure)
migrator pending [--tenant acme] [--source-dir ref] [--type TenantMigration]
migrator validate                                 # Verify stored checksums against source
migrator health                                   # Check DB & loader connectivity
migrator version                                  # Print version info (no config/DB required)
migrator help                                     # Show usage (no config/DB required)
```

### Global flags & environment variables

Global flags work before or after the subcommand (and after positional arguments like `create-tenant acme`):

| Flag | Env var | Description |
| --- | --- | --- |
| `-configFile`, `--config-file`, `-c` | `MIGRATOR_YAML` | Path to `migrator.yaml` (default: `migrator.yaml`, container: `/data/migrator.yaml`) |
| `--output`, `-o` | `MIGRATOR_OUTPUT` | `text` (default) or `json` (always emits one valid JSON object to `stdout`, even on errors) |
| `--timeout` | — | Optional command deadline (e.g. `5m`, `30s`) |
| `--termination-log` | `MIGRATOR_TERMINATION_LOG` | Write compact (<4KB) JSON result summary (e.g. `/dev/termination-log` for K8s Operators) |
| `--version-name` | `MIGRATOR_VERSION_NAME` | Audit version name for `apply`, `sync`, `repair`, and `create-tenant` |

### Exit codes

| Code | Meaning |
| --- | --- |
| `0` | Success (or idempotent 0-migration no-op) |
| `1` | Runtime error, partial/failed tenant summary (even under `onTenantFailure=continue`), health down, or `status --strict` drift |
| `2` | Invalid CLI flags, arguments, or configuration error |
| `3` | Checksum validation failed (`validate` or `ErrChecksumMismatch`) |
| `4` | Database lock timeout or lock already held |
| `130` | Interrupted by `SIGINT` / `SIGTERM` (cancels context and releases held DB locks) |

See [tutorials/kubernetes-job](tutorials/kubernetes-job) for Kubernetes Job, Helm pre-upgrade hook, init container, and GitHub Actions examples.

## 📚 Go Library (pkg/migrator)

Embed migrator directly in any Go application using `github.com/lukaszbudnik/migrator/v5/pkg/migrator` — including `//go:embed` migration bundles via `migrator.WithFS(...)`.

### Install

```bash
go get github.com/lukaszbudnik/migrator/v5@v5.0.0

# Or track the latest commit on main before a tag is cut:
# go get github.com/lukaszbudnik/migrator/v5@main
```

> **Versioning & API stability:** migrator uses a single Semantic Versioning tag (starting at `v5.0.0`, continuing the pre-2020 `v1.0`–`v4.2` lineage) across Docker images, GitHub Releases, and Go modules. The root `go.mod` declares `module github.com/lukaszbudnik/migrator/v5`, satisfying Go Semantic Import Versioning 1:1 with zero mapping table and no annual import-path churn. Minor and patch releases keep `/v5` unchanged until a breaking `v6.0.0` release. Stability guarantees cover only exported symbols in `pkg/migrator` (see `pkg/migrator/doc.go`); internal packages (`db`, `coordinator`, `loader`, `data`, `server`, `notifications`, `common`, `types`) are excluded.

```go
//go:embed migrations
var migrationsFS embed.FS

cfg := &migrator.Config{
    BaseLocation:     "migrations",
    Driver:           "postgres",
    DataSource:       os.Getenv("DATABASE_URL"),
    SingleMigrations: []string{"ref"},
    TenantMigrations: []string{"tenants"},
}

m, err := migrator.New(ctx, cfg, migrator.WithFS(migrationsFS))
if err != nil {
    return err
}
defer m.Close()

res, err := m.Apply(ctx, migrator.ApplyOptions{VersionName: sha})
if err != nil {
    return err
}
st, err := m.Status(ctx, nil)
```

- **Full `Service` API:** `Apply`, `CreateTenant`, `Status`, `Pending`, `Validate`, `Tenants`, `Versions`, `VersionByID`, `DBMigrationByID`, `SourceMigrations`, `SourceMigrationByFile`, `HealthCheck`, and idempotent `Close`.
- **Concurrency & context safety:** `*Migrator` is safe for concurrent use across goroutines (read-only calls run concurrently; `Apply`/`CreateTenant` serialize up to `Config.LockTimeout`). `New(ctx, ...)` never stores `ctx`; every method propagates its own per-call `ctx`.
- **Partial results on failure:** Under `onTenantFailure=stop` in granular SQL modes (`tenant`/`migration`) or MongoDB, a mid-run failure returns both partial `*CreateResults` and a non-nil `error` without incrementing success metrics or emitting success webhooks.
- **Config helpers:** `LoadConfigFile(path)` and `LoadConfigBytes(data)` reuse migrator's YAML schema and `${ENV}` substitution.
- **Functional options:** `WithFS(fs.FS)` and `WithMetrics`.
- **Typed sentinel errors (match with `errors.Is`):** `ErrLockTimeout`, `ErrLockAlreadyHeld`, `ErrChecksumMismatch`, `ErrInvalidConfig`, `ErrUnsupportedDriver`, `ErrInvalidSchemaName`, `ErrNotFound`, `ErrInvalidAction`, and `ErrClosed`.
- **Runnable example:** see [examples/embed](examples/embed) (`go test -v ./examples/embed`).

> **Breaking internal Go API note (`v5.0.0`):** Existing YAML configs, metadata tables (`migrator_versions`, `migrator_migrations`, `migrator_tenants`), HTTP/GraphQL v2 APIs, and Prometheus metrics are 100% unchanged for server and Docker operators (and `lukasz/migrator:2026.1.0` remains available). As part of eliminating all production `panic` calls and threading per-call `context.Context`, internal Go interfaces (`loader.Loader`, `db.Connector`, `coordinator.Coordinator`, `notifications.Notifier`, `data.RootResolver`, `server.Factory`) now take `ctx` and return `error` instead of panicking. Go callers importing those internal packages directly should pin a pre-`3.1` commit pseudo-version (`go get github.com/lukaszbudnik/migrator@cee7668`) or migrate to `github.com/lukaszbudnik/migrator/v5/pkg/migrator`.

## 📚 Tutorials

In-depth tutorials:

| Tutorial | What you'll learn |
| -------- | ----------------- |
| [Running migrator as a Kubernetes Job / CI step](tutorials/kubernetes-job) | Run one-shot migrations in Kubernetes Jobs, Helm pre-upgrade hooks, init containers, and GitHub Actions. |
| [Deploying migrator to AWS ECS](tutorials/aws-ecs) | Deploy to ECS, load migrations from S3, apply them to RDS, with secrets in AWS Secrets Manager (IAM, ECS, ECR, Secrets Manager, RDS, S3). |
| [Deploying migrator to AWS EKS](tutorials/aws-eks) | Deploy to EKS, load migrations from S3, apply them to RDS (IAM, EKS, ECR, RDS, S3). |
| [Deploying migrator to Azure AKS](tutorials/azure-aks) | Publish to ACR, deploy to AKS, load migrations from Blob Storage, apply them to Azure Database for PostgreSQL. |
| [Securing migrator with OAuth2](tutorials/oauth2-proxy) | Put oauth2-proxy in front of migrator to handle authorization. |
| [Securing migrator with OIDC](tutorials/oauth2-proxy-oidc-haproxy) | Combine oauth2-proxy (authorization) and haproxy with a custom Lua script (authentication). |

## ⚡ Performance

migrator is a single Go binary with a small memory footprint. In reproducible Docker benchmarks (PostgreSQL 17.12, Apple M4, 2026), it applied 10k single-schema migrations in **3.1s** (3–71× faster than golang-migrate, Liquibase 5, Atlas, and Flyway 13), rolled out 100 tenants × 10 migrations in **0.21s** (13–500× faster than looping single-schema CLIs), and sustained ~5,000 migrations/second across 250k multi-tenant migrations. See [PERFORMANCE.md](PERFORMANCE.md) for full methodology, caveats, and one-command Docker reproduction scripts.

## 🗺️ Roadmap

Planned work (concurrency locking, checksum enforcement, per-tenant status, CLI one-shot mode, Go library, and more) is tracked in [ROADMAP.md](ROADMAP.md). Feedback and contributions are welcome.

## Change log

See [migrator/releases](https://github.com/lukaszbudnik/migrator/releases) for the full list of versions, features, and changes.

## Contributing

Contributions are most welcome!

For contributing, code style, and running unit & integration tests, see [CONTRIBUTING.md](CONTRIBUTING.md).

## License

Apache 2.0 License - see [LICENSE](LICENSE).
