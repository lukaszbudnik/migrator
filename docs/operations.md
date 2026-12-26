# Multi-Tenant Operations & Architecture

Deep dive into how migrator structures migrations, locks concurrent runs, validates checksums, handles externally provisioned or lagging tenants, and isolates failures across large multi-tenant fleets.

- [Directory layout & core concepts](#directory-layout--core-concepts)
- [Metadata tables & schema creation rules](#metadata-tables--schema-creation-rules)
- [Concurrency locking](#concurrency-locking)
- [Custom tenants & legacy framework adoption](#custom-tenants--legacy-framework-adoption)
- [Checksum validation and Repair](#checksum-validation-and-repair)
- [Managing external and lagging tenants](#managing-external-and-lagging-tenants)
- [Transaction modes, failure isolation & parallel workers](#transaction-modes-failure-isolation--parallel-workers)

---

## Directory layout & core concepts

Migrator reads migration files from subdirectories of `baseLocation`. Each subdirectory maps to one of four types in `migrator.yaml`:

| Type | Config key | Applied to | Applied when |
| --- | --- | --- | --- |
| **Single migration** | `singleMigrations` | One schema named after the directory (e.g. `ref`) | Once |
| **Tenant migration** | `tenantMigrations` | Every tenant schema | Once per tenant |
| **Single script** | `singleScripts` | One schema named after the directory | Every run (after migrations) |
| **Tenant script** | `tenantScripts` | Every tenant schema | Every run (after migrations) |

Example layout:

```text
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

- **Ordering:** Single and tenant migrations sort together by file name across all directories. A timestamp prefix (`YYYYMMDDHHMM.sql`) is the recommended convention. Repeatable scripts always run after migrations.
- **`{schema}` placeholder:** Use `{schema}` inside SQL files and migrator substitutes the target schema name (either the directory name or each tenant's schema). Override the placeholder string with `schemaPlaceHolder` if migrating from a legacy tool (e.g. `schemaPlaceHolder: ":tenant"`).
- **Actions:** `Apply` (default) executes pending migrations; `Sync` marks migrations as applied without executing SQL/JS; `Repair` updates stored checksums after intentional edits; `Undo` reverts active versions using paired `{name}.undo.{ext}` files (see [undo.md](undo.md)). All four support `--dry-run` / `dryRun: true`.
- **Versions:** Every `apply`/`sync`/`repair`/`create-tenant` operation creates a named `Version` with a lifecycle status (`in_progress`, `completed`, `partial`, `failed`) grouping every executed migration (plus per-migration `status` and `error` on failures) for auditing and compliance.

---

## Metadata tables & schema creation rules

Keep these four defaults in mind when setting up database roles and migrations:

1. Migrator creates the `migrator` schema along with `migrator_versions` and `migrator_migrations` tables automatically (or the `migrator` database on MongoDB).
2. Unless you configure [custom tenants](#custom-tenants--legacy-framework-adoption), migrator also creates `migrator.migrator_tenants` automatically.
3. Calling `create-tenant` / `createTenant` creates the new tenant schema, registers the tenant, and applies all tenant migrations and scripts in one operation.
4. Single schemas (such as `ref` or `config`) are **not** created automatically — include `CREATE SCHEMA IF NOT EXISTS {schema};` in your first single-schema migration (see `test/migrations/` for examples).

---

## Concurrency locking

Before diffing or applying migrations, every mutating operation (`apply`, `sync`, `repair`, `create-tenant` / `createVersion`, `createTenant`) acquires a database-level exclusive lock so concurrent Kubernetes Jobs, pods, or CI runs never apply the same migration twice:

- **PostgreSQL:** session advisory lock (`pg_try_advisory_lock`)
- **MySQL:** `GET_LOCK`
- **MS SQL Server:** `sp_getapplock`
- **MongoDB:** lease-backed document in `migrator_locks`

Configure the wait timeout with `lockTimeout` in `migrator.yaml` (default `30s`). If the lock cannot be acquired in time, CLI mode exits with code `4` (`lock_conflict`) and `pkg/migrator` returns `migrator.ErrLockTimeout`.

---

## Custom tenants & legacy framework adoption

Migrator can run alongside or gradually replace an existing migration framework.

### Using your own tenants table or collection

Point migrator at your existing tenant registry with `tenantSelect` and `tenantInsert`:

**SQL example:**

```yaml
tenantSelect: select name from global.customers
tenantInsert: insert into global.customers (name, active, date_added) values (?, true, NOW())
```

**MongoDB example:**

```yaml
# Custom collection with default "name" field
tenantSelect: customers
tenantInsert: customers

# Or custom collection + custom field name
tenantSelect: customers.tenant_name
tenantInsert: customers.tenant_name
```

> **Deprecation note:** `tenantSelectSQL` and `tenantInsertSQL` are deprecated in favor of `tenantSelect` and `tenantInsert`. See [UPGRADING.md](../UPGRADING.md#deprecated-tenantselectsql-and-tenantinsertsql).

### Synchronising from a legacy migration tool

Before switching an existing database to migrator, run `Sync` once so migrator records already-applied source migrations without re-executing them:

```bash
# CLI: preview first, then record metadata
migrator sync --version-name initial-sync --dry-run
migrator sync --version-name initial-sync
```

*(In server mode, call `createVersion` with `"action": "Sync"`.)* After initial synchronisation, use `apply` for all future releases.

---

## Checksum validation and Repair

Before `Apply`, `Sync`, or `createTenant` runs, migrator compares the SHA-256 checksum of every source migration against the latest applied record in the database. Repeatable scripts (`singleScripts`, `tenantScripts`) are exempt.

If any already-applied migration was modified, migrator aborts before running any statements and reports the offending files.

> **Upgrading from an older release?** `validateCheckSums` defaults to `true`. See [UPGRADING.md](../UPGRADING.md#checksum-validation-enabled-by-default) for upgrade checks and the `validateCheckSums: false` escape hatch.

### 1. Inspect mismatches (`validate`)

```bash
# CLI (exits 3 on mismatch)
migrator validate

# Server mode: see docs/server-api.md for the GraphQL validate query
```

### 2. Reconcile deliberate edits (`repair`)

If an applied migration was edited intentionally (for example, whitespace, comments, or line endings), run `repair` to update stored checksums:

```bash
# Preview without writing
migrator repair --version-name repair-checksums --dry-run

# Persist repaired checksums
migrator repair --version-name repair-checksums
```

How `Repair` works:

- **No SQL/JS executed:** writes metadata rows only; never re-runs modified statements.
- **Offending files only:** pending migrations on disk are untouched — run `apply` afterwards to apply them. If there are no mismatches, `Repair` is a no-op (`version: null`).
- **Immutable audit trail:** creates a new named `Version` and appends updated `DBMigration` rows (latest record by `id` wins). Original versions stay intact, and `versions(file: "...")` returns both.
- **Dry-run supported:** preview with `--dry-run` / `"dryRun": true`.
- **Version-only action:** supported on `repair` / `createVersion`, not `create-tenant` / `createTenant`.

To disable checksum validation altogether, set `validateCheckSums: false` in `migrator.yaml`.

---

## Managing external and lagging tenants

Migrator tracks applied migrations per `(file, schema)` pair rather than by file name alone. On every `apply` / `createVersion`, migrator inspects every tenant returned by `tenantSelect` and applies only the migrations missing for that specific tenant — up-to-date tenants are untouched.

> **Upgrading from an older release?** See [UPGRADING.md](../UPGRADING.md#per-file-schema-tracking-for-external-or-lagging-tenants) for the `Sync --dry-run` pre-upgrade safety check.

### DBA / operator procedures for externally provisioned tenants

When an **external system** inserts a tenant directly into `migrator_tenants` (or your custom `tenantSelect` table) instead of calling `create-tenant` / `createTenant`, follow the procedure matching your situation:

1. **Tenant row added, schema does not exist yet:**
   - If your initial tenant migration begins with `CREATE SCHEMA IF NOT EXISTS {schema};` (or on MongoDB, where databases are created implicitly), no manual action is needed — the next `apply` creates the schema and applies all tenant migrations.
   - Otherwise, have your DBA or provisioning service create the empty schema with the required owner/grants (e.g. `CREATE SCHEMA acme;`), then run `apply`. Migrator never runs implicit `CREATE SCHEMA` during `apply`, preserving least-privilege migration roles.
2. **Tenant row added, empty schema already exists:**
   - *(Optional)* Preview with `migrator apply --version-name preview --dry-run` (or `migrator pending --tenant acme`).
   - Run `migrator apply --version-name <name>`. Migrator applies all tenant migrations to the new tenant only.
3. **Tenant row added, schema already has all tables (cloned from template, restored from backup, or legacy tenant):**
   - Preview with `migrator sync --version-name sync-acme --dry-run` to verify only the missing `(file, schema)` rows will be recorded.
   - Run `migrator sync --version-name sync-acme` to record metadata without executing SQL/JS, then resume normal `apply` runs.
4. **Tenant has partially applied migrations:**
   - **Tracked in `migrator_migrations`** (e.g. `001`–`002` recorded by migrator, `003`–`004` missed): no manual step needed — `apply` runs only `003`–`004` for that tenant.
   - **Applied manually outside migrator (untracked):** if migrations are idempotent (`IF NOT EXISTS`), run `apply`. Otherwise, either run `sync` against the release containing only the manually applied files (`001`–`002`) before applying `001`–`004`, or finish applying the remaining files manually and run `sync` once.

---

## Transaction modes, failure isolation & parallel workers

Configure `transactionMode` in `migrator.yaml` to match your database's DDL transaction model and tenant scale:

| Mode | Transaction scope | Best for | Default on |
| --- | --- | --- | --- |
| `version` | One transaction for the entire run | All-or-nothing deployments on databases with transactional DDL | PostgreSQL, MS SQL Server |
| `tenant` | One transaction per schema/tenant | Large fleets — isolates a bad tenant, reduces lock/WAL bloat, enables `tenantConcurrency` | *(opt-in)* |
| `migration` | One transaction per migration file per schema | Databases without transactional DDL — metadata commits immediately with each file so reruns resume at the exact failing file | MySQL, MongoDB |

### Per-driver guarantees

- **PostgreSQL & MS SQL Server:** Full transactional DDL in `version` and `tenant` modes. In `tenant` mode, a failure in migration *k* for one tenant rolls back that tenant cleanly while healthy tenants commit. Even when `version` mode rolls back a failing run, migrator writes a standalone `failed` audit version and the exact database error into `migrator_migrations`.
- **MySQL:** DDL statements trigger an implicit commit regardless of transaction scope. With the default `migration` mode, each migration commits its metadata row immediately after execution — if migration *k* of *n* fails, `1..k-1` stay `applied`, *k* is recorded as `failed` with the exact MySQL error, and re-running after fixing *k* resumes cleanly at `k..n`.
- **MongoDB:** Index/collection operations are non-transactional across databases. Each migration is recorded immediately as `applied` or `failed` (with the exact MongoDB command error), and failed records are excluded from applied history so reruns automatically resume from the failing file.

### Failure policy & parallel tenant execution

- `onTenantFailure: stop` *(default)* — stops starting further tenants after a failure, marks the version `partial` or `failed`, persists the error, and fails the operation.
- `onTenantFailure: continue` *(in `tenant` or `migration` mode)* — continues migrating healthy tenants, records every failure with its exact DB error, and returns `status: partial` (or `failed`) with `failedTenants` and `failedMigrations`.
- `tenantConcurrency: N` *(default `1`)* — migrates up to `N` tenant schemas in parallel in `tenant` or `migration` mode. Single-schema migrations always finish sequentially before tenant fan-out begins.

### Fleet health & clearing failures

Use read-only `migrator status` / `migrator pending` (or the GraphQL `status` / `pending` queries in [server-api.md](server-api.md)) to inspect lagging tenants, checksum mismatches, and unresolved failures. When a previously failed migration is fixed and succeeds in a subsequent run, `lastFailure` clears automatically and `failedTenants` returns to `0`.

> **Upgrading from an older release?** See [UPGRADING.md](../UPGRADING.md#transaction-modes-mongodb-errors--metadata-table-upgrade) for default changes and zero-downtime `ALTER TABLE` scripts for least-privilege SQL roles.
