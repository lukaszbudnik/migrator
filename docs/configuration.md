# Configuration, Storage & Databases

Complete reference for configuring `migrator.yaml`, choosing a migration storage backend, connecting to supported databases, and verifying official container images.

- [Configuration (`migrator.yaml`)](#configuration-migratoryaml)
  - [Environment variable substitution](#environment-variable-substitution)
  - [WebHook payload templates](#webhook-payload-templates)
- [Source migrations (Storage backends)](#source-migrations-storage-backends)
  - [Local disk](#local-disk)
  - [AWS S3](#aws-s3)
  - [Google Cloud Storage (GCS)](#google-cloud-storage-gcs)
  - [Azure Blob Storage](#azure-blob-storage)
- [Supported databases](#supported-databases)
  - [PostgreSQL 9.6+](#postgresql-96)
  - [MySQL 5.7+](#mysql-57)
  - [Microsoft SQL Server 2008+](#microsoft-sql-server-2008)
  - [MongoDB 4.0+](#mongodb-40)
- [Installation & supply chain verification](#installation--supply-chain-verification)

---

## Configuration (`migrator.yaml`)

Below is an annotated `migrator.yaml` showing every supported property, default, and sample value:

```yaml
# Required: location where migration directories live (local path, s3://..., gs://..., or Azure Blob URL)
baseLocation: test/migrations

# Required: database driver (postgres | mysql | sqlserver | mongodb)
driver: postgres

# Required: driver-specific connection string (see "Supported databases" below)
dataSource: "user=postgres dbname=migrator_test host=127.0.0.1 port=5432 sslmode=disable"

# Optional: override only if you store tenants in your own table/collection
# SQL: SELECT statement returning tenant names; MongoDB: "collection" or "collection.field"
tenantSelect: "select name from migrator.migrator_tenants"

# Optional: override only if you store tenants in your own table/collection
# SQL: prepared INSERT statement accepting tenant name; MongoDB: "collection" or "collection.field"
tenantInsert: "insert into migrator.migrator_tenants (name) values ($1)"

# DEPRECATED (since v2025.1.0): use tenantSelect and tenantInsert instead.
# See UPGRADING.md for migration details.
# tenantSelectSQL: "select name from migrator.migrator_tenants"
# tenantInsertSQL: "insert into migrator.migrator_tenants (name) values ($1)"

# Optional: placeholder replaced with the target schema name in SQL files (default: "{schema}")
schemaPlaceHolder: "{schema}"

# Required (at least one): subdirectories under baseLocation for single-schema migrations
singleMigrations:
  - public
  - ref
  - config

# Optional: subdirectories under baseLocation for per-tenant migrations
tenantMigrations:
  - tenants

# Optional: subdirectories under baseLocation for repeatable single-schema scripts
singleScripts:
  - config-scripts

# Optional: subdirectories under baseLocation for repeatable per-tenant scripts
tenantScripts:
  - tenants-scripts

# Optional: HTTP server listen port (default: 8080)
port: 8080

# Optional: HTTP route prefix for ALB/Ingress routing (default: "/")
# Example: pathPrefix: /migrator exposes /migrator/v2/service, /migrator/v2/config, etc.
pathPrefix: /migrator

# Optional: webhook endpoint notified after version/tenant creation
webHookURL: https://your.server.com/services/TTT/BBB/XXX

# Optional: custom webhook payload template (see "WebHook payload templates" below)
webHookTemplate: '{"text": "New version: ${summary.versionId} started at: ${summary.startedAt} and took ${summary.duration}. Full results are: ${summary}"}'

# Optional: custom HTTP headers sent with webhook requests (default Content-Type: application/json)
webHookHeaders:
  - "Authorization: Basic QWxhZGRpbjpPcGVuU2VzYW1l"
  - "Content-Type: application/json"
  - "X-Custom-Header: value1,value2"

# Optional: log filter level — DEBUG, INFO, ERROR, or PANIC (default: INFO)
logLevel: INFO

# Optional: maximum wait time for the database concurrency lock in Go duration format (default: 30s)
lockTimeout: 30s

# Optional: verify SHA-256 checksums of applied migrations before Apply/Sync/createTenant (default: true)
validateCheckSums: true

# Optional: transaction boundary strategy — version | tenant | migration
# Defaults to "version" on PostgreSQL/MSSQL and "migration" on MySQL/MongoDB
transactionMode: tenant

# Optional: behavior on tenant failure in tenant/migration mode — stop | continue (default: stop)
onTenantFailure: stop

# Optional: parallel tenant workers in tenant/migration mode (default: 1 = sequential)
# Single-schema migrations always run sequentially before tenant fan-out
tenantConcurrency: 1
```

### Environment variable substitution

Every `${NAME}` placeholder in `migrator.yaml` is replaced with the value of the `NAME` environment variable at load time:

```yaml
dataSource: "user=${DB_USER} password=${DB_PASSWORD} dbname=${DB_NAME} host=${DB_HOST} port=${DB_PORT}"
webHookHeaders:
  - "X-Security-Token: ${SECURITY_TOKEN}"
```

### WebHook payload templates

By default, when `webHookURL` is configured, migrator posts the JSON representation of the `Summary` struct.

If your webhook receiver expects a specific envelope (such as Slack or Microsoft Teams incoming webhooks), configure `webHookTemplate` using these placeholders:

- `${summary}` — JSON representation of `Summary` with double quotes escaped so the surrounding document stays valid JSON.
- `${summary.field}` — individual field of `Summary` (e.g., `${summary.versionId}`, `${summary.startedAt}`, `${summary.duration}`, `${summary.migrationsGrandTotal}`, `${summary.scriptsGrandTotal}`).

Placeholders can be combined:

```yaml
webHookTemplate: '{"text": "New version created: ${summary.versionId} started at: ${summary.startedAt} and took ${summary.duration}. Migrations/scripts total: ${summary.migrationsGrandTotal}/${summary.scriptsGrandTotal}. Full results are: ${summary}"}'
```

---

## Source migrations (Storage backends)

Migrator selects its loader automatically from the `baseLocation` format. Contributions adding additional cloud storage providers are welcome.

### Local disk

Any relative or absolute filesystem path uses the local disk loader:

```yaml
# relative path
baseLocation: test/migrations
# absolute path
baseLocation: /project/migrations
```

### AWS S3

Any `baseLocation` starting with `s3://` uses the AWS S3 loader (bucket name with optional key prefix):

```yaml
# S3 bucket
baseLocation: s3://your-bucket-migrator
# S3 bucket with prefix
baseLocation: s3://your-bucket-migrator/appcodename/prod/artefacts
```

Authentication uses the official AWS SDK for Go v2 and its [Auth scheme resolution workflow](https://docs.aws.amazon.com/sdk-for-go/v2/developer-guide/configure-auth.html#auth-scheme-resolution-workflow).

### Google Cloud Storage (GCS)

Any `baseLocation` starting with `gs://` uses the Google Cloud Storage loader (bucket name with optional object prefix):

```yaml
# GCS bucket
baseLocation: gs://your-bucket-migrator
# GCS bucket with prefix
baseLocation: gs://your-bucket-migrator/appcodename/prod/artefacts
```

Authentication uses the official `cloud.google.com/go/storage` SDK with [Google Application Default Credentials (ADC)](https://cloud.google.com/docs/authentication/application-default-credentials) — supporting GKE Workload Identity, Cloud Run / GCE metadata server, and `GOOGLE_APPLICATION_CREDENTIALS` service account keys. Least-privilege IAM `roles/storage.objectViewer` is sufficient because `HealthCheck()` verifies access via prefix listing instead of bucket metadata lookup.

For local testing against the Firebase Storage Emulator or fake-gcs-server, set `STORAGE_EMULATOR_HOST` (both `host:port` and `http://host:port` are supported).

### Azure Blob Storage

Any `baseLocation` matching `^https://.*\.blob\.core\.windows\.net/.*` uses the Azure Blob Storage loader (container URL with optional prefix):

```yaml
# Azure Blob container URL
baseLocation: https://storageaccountname.blob.core.windows.net/mycontainer
# Azure Blob container URL with prefix
baseLocation: https://storageaccountname.blob.core.windows.net/mycontainer/appcodename/prod/artefacts
```

Authentication uses the official Azure SDK for Go and the [Azure Identity library](https://learn.microsoft.com/en-us/azure/developer/go/sdk/authentication/authentication-overview).

---

## Supported databases

Migrator supports four database engines and their compatible cloud/open-source flavours. Refer to each Go driver for driver-specific `dataSource` connection options.

### PostgreSQL 9.6+

- **Multi-tenancy model:** Schema-based, with transactional DDL.
- **Driver:** [`github.com/lib/pq`](https://github.com/lib/pq) (`driver: postgres`).
- **Supported flavours:** PostgreSQL, Amazon RDS PostgreSQL, Amazon Aurora PostgreSQL, Google Cloud SQL for PostgreSQL.

### MySQL 5.7+

- **Multi-tenancy model:** Database-based (DDL triggers implicit commits; defaults to `transactionMode: migration`).
- **Driver:** [`github.com/go-sql-driver/mysql`](https://github.com/go-sql-driver/mysql) (`driver: mysql`).
- **Supported flavours:** MySQL, MariaDB, TiDB, Percona Server, Amazon RDS MySQL, Amazon Aurora MySQL, Google Cloud SQL for MySQL.

### Microsoft SQL Server 2008+

- **Multi-tenancy model:** Schema-based, with transactional DDL.
- **Driver:** [`github.com/microsoft/go-mssqldb`](https://github.com/microsoft/go-mssqldb) (`driver: sqlserver`).
- **Supported versions:** All Microsoft SQL Server releases from 2008 onward.

### MongoDB 4.0+

- **Multi-tenancy model:** Database-based (similar to MySQL). Metadata (`migrator_versions`, `migrator_migrations`, `migrator_tenants`) is stored in a dedicated `migrator` database.
- **Driver:** [`github.com/mongodb/mongo-go-driver`](https://github.com/mongodb/mongo-go-driver) (`driver: mongodb`).
- **Migration format:** JavaScript files parsed and executed via the native Go MongoDB driver.

**Supported JavaScript operations:**

- `db.collection.insertOne({...})` — insert a document
- `db.collection.createIndex({...}, {...})` — create an index
- `db.collection.updateOne({filter}, {update})` — update a single document
- `db.collection.updateMany({filter}, {update})` — update multiple documents
- `db.collection.deleteOne({filter})` — delete a single document (undo)
- `db.collection.deleteMany({filter})` — delete multiple documents (undo)
- `db.collection.dropIndex('name' | {key: 1})` — drop an index by name or key spec (undo)
- `db.collection.drop()` — drop a collection (undo)
- `db.getSiblingDB('dbname').collection.operation(...)` — target a different database
- `new Date()` — automatically evaluated to the current timestamp

> **Note:** Single scripts execute against their source directory database (for example, `ref-scripts`). Use `db.getSiblingDB('dbname')` to operate on collections in another database.

**Sample MongoDB `migrator.yaml`:**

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

**Sample MongoDB migration (`001_create_users.js`):**

```javascript
db.users.createIndex({ email: 1 }, { unique: true });
db.users.insertOne({ name: "admin", role: "admin" });
```

---

## Installation & supply chain verification

Official multi-arch Docker images (`linux/amd64` and `linux/arm64`, ~30 MB) are published to:

- **Docker Hub:** [`lukasz/migrator`](https://hub.docker.com/r/lukasz/migrator)
- **GitHub Container Registry:** [`ghcr.io/lukaszbudnik/migrator`](https://github.com/lukaszbudnik/migrator/pkgs/container/migrator)

```bash
docker pull lukasz/migrator:latest
docker pull ghcr.io/lukaszbudnik/migrator:latest
```

### Release tags

- `edge` — built from every commit on `main` with multi-arch manifests, SPDX SBOM, and SLSA provenance (`mode=max`).
- `v*` semver tags (e.g. `v5.0.0`) — publish `latest` plus semver tags (`5`, `5.0`, `5.0.0`), sign digests keylessly with Cosign, and create a GitHub Release. Pre-release tags containing `-` (e.g. `v5.0.0-rc.1`) publish as GitHub pre-releases without updating `latest`.
- Upgrading from CalVer (`v2026.x`)? See [UPGRADING.md](../UPGRADING.md#upgrading-from-calver-v2026x-to-semver-v500).

### Verifying manifests, SBOM, provenance, and signatures

Inspect multi-arch manifests, SPDX SBOMs, and SLSA build provenance:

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
