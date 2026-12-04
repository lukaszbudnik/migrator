# migrator roadmap & work log

Living document tracking planned improvements. Items are addressed top to bottom.
Each item has: **Problem**, **Proposal**, **Acceptance criteria**, and a **Status**.

Status legend: ⬜ todo · 🟨 in progress · ✅ done · ⏸️ parked

---

## Phase 0 — README rework (visibility)

### 0.1 Reposition the project ✅

**Problem:** README leads with "orders of magnitude faster". Performance is rarely the deciding factor when choosing a migration tool, and the benchmarks (Flyway 7 / Liquibase 4, 2021) are stale. The truly unique value — first-class multi-tenancy — is buried.

**Proposal:**
- New tagline along the lines of: *"The DB migration tool built for multi-tenant SaaS."*
- Lead with the multi-tenant story: single vs tenant migrations, `createTenant`, versions as an audit trail.
- Add a short "Why migrator?" section and a comparison table vs Flyway, Liquibase, Atlas, golang-migrate, goose (honest — including what migrator does *not* do yet).
- Add a 30-second diagram (mermaid) showing source dirs → single schemas / N tenant schemas.
- Move performance to a supporting bullet linking to PERFORMANCE.md.
- Trim duplication (Docker image info and supported DBs are listed twice).
- Move the full GraphQL schema and config reference lower (or to `docs/`), keep Quick Start near the top.
- Mention Apache 2.0 licensing prominently (differentiator vs Liquibase's licence change — verify facts before publishing).

**Acceptance criteria:**
- [x] A new visitor understands within the first screen what migrator is for and why it is different.
- [x] Comparison table present and factually verified.
- [x] No duplicated sections; README noticeably shorter above the fold. *(optional `docs/` split tracked in backlog B16)*

### 0.2 Refresh benchmarks ✅

- [x] Re-run against current Flyway (`13.13.0`), Liquibase (`5.0.4`), Atlas (`v1.4.3`), and golang-migrate (`v4.20.1`) versions on PostgreSQL `17.12`.
- [x] Document hardware, versions, caveats, and methodology in [PERFORMANCE.md](PERFORMANCE.md); provide 100% Docker-based reproducible benchmark runner (`test/performance/run-benchmarks.sh`).

---

## Phase 1 — Correctness fixes

### 1.1 Concurrency lock ✅

**Problem:** Nothing prevents two concurrent `createVersion` / `createTenant` calls (two pods, two CI jobs, retries) from computing the same diff and applying the same migrations twice.

**Proposal:**
- Acquire a DB-level lock for the duration of any mutating operation:
  - PostgreSQL: `pg_advisory_lock(<constant key>)` (session-level) or `pg_advisory_xact_lock` inside the tx.
  - MySQL: `GET_LOCK('migrator', timeout)` / `RELEASE_LOCK`.
  - MSSQL: `sp_getapplock @Resource='migrator', @LockMode='Exclusive'`.
  - MongoDB: lock document in `migrator` DB with TTL / unique index.
- Add `dialect.AcquireLock/ReleaseLock` (or a `Locker` abstraction).
- Configurable lock timeout (`lockTimeout` in `migrator.yaml`), clear error when lock cannot be obtained.
- Compute "migrations to apply" **after** acquiring the lock (today the diff is computed in the coordinator before the connector is called — must move or re-check under lock).

**Acceptance criteria:**
- [x] Integration test: N parallel `createVersion` calls → each migration applied exactly once.
- [x] Lock released on success, failure, and panic.
- [x] Works for all 4 drivers.

### 1.2 Enforce checksum validation ✅

**Problem:** `coordinator.VerifySourceMigrationsCheckSums()` exists but is only called from tests. Editing an already-applied migration goes unnoticed.

**Proposal:**
- Call verification at the start of `createVersion` / `createTenant` (under the lock from 1.1).
- Fail with a descriptive error listing offending files (scripts remain exempt, as today).
- Config switch `validateCheckSums: true|false` (default `true`) for escape hatch.
- Expose a GraphQL query (e.g. `validate`) returning offending migrations.
- Add a `repair` action (new `Action` enum value) that updates stored checksums to match source after a deliberate change, recorded as its own version for auditability.

**Acceptance criteria:**
- [x] Modified applied migration blocks `createVersion` with a clear error.
- [x] `repair` resolves it and leaves an audit trail.
- [x] Documented in README.

### 1.3 Per-tenant migration tracking ✅

**Problem:** `coordinator.difference()` keys applied migrations by `File` only. If a migration was applied to tenant A, migrator treats it as applied everywhere. Tenants added outside migrator (custom `tenantSelect` table) or tenants that missed migrations never catch up.

**Proposal:**
- Compute the diff per `(file, schema)`: for tenant migrations, for each tenant determine the missing set.
- Connector API change: pass a per-schema plan (e.g. `map[schema][]Migration` or `[]PlannedMigration{Migration, Schema}`) instead of `(tenants, migrations)`.
- Summary counters adapt accordingly.
- Keep `Sync` semantics working per tenant.
- Consider a DB-side query that returns `(file, schema)` pairs only (no `contents`) to reduce memory — see backlog item on storage bloat.

**Acceptance criteria:**
- [x] Tenant inserted directly into the tenants table receives all tenant migrations on the next `createVersion`.
- [x] Existing users' data works without migration of the metadata tables (or a documented upgrade path).
- [x] Unit + integration tests for "lagging tenant" scenario.

### 1.4 Fix `init()` transaction usage ✅

**Problem:** In [db/db.go](db/db.go) `init()` begins a transaction but executes all DDL on `bc.db`, so the tx is meaningless. On error the tx is never rolled back (connection leak).

**Proposal:**
- Either execute on `tx` (Postgres/MSSQL benefit; MySQL DDL autocommits anyway) or drop the tx entirely and rely on idempotent `IF NOT EXISTS` DDL.
- Ensure rollback on every error path.
- Run `init()` under the lock from 1.1 to avoid races on first start of multiple replicas.

**Acceptance criteria:**
- [x] No unused tx, no leaked connection on failure.
- [x] Parallel first-start of multiple instances succeeds.

### 1.5 Partial-failure safety (MySQL/MongoDB) + per-tenant transactions ✅

These two are tightly connected and should be designed together.

**Problem A — MySQL/MongoDB partial failures:** Everything runs in one transaction, but MySQL implicitly commits each DDL statement (MongoDB has no multi-statement DDL transactions either). If a run fails halfway, DDL changes persist while `migrator_migrations` rows are rolled back → the next run re-applies already-applied DDL.

**Problem B — one giant transaction:** A single tx spanning `tenants × migrations` (e.g. 1000 × 20) means long-held locks, WAL/undo bloat, and one bad tenant blocks everyone.

**Proposal:**
- Introduce a transaction strategy: `transactionMode: version | tenant | migration`.
  - `version` — today's behaviour (only truly atomic on PostgreSQL / MSSQL).
  - `tenant` — one tx per schema; failed tenant doesn't block others.
  - `migration` — one tx per migration file per schema (default for MySQL / MongoDB), metadata row written in the same tx/immediately after, so state always matches reality.
- Version gets a status: `in_progress | completed | failed | partial`, with per-migration status rows.
- Failure policy: `onTenantFailure: stop | continue`.
- Resumable: re-running after a failure applies only what's missing (relies on 1.3).
- Optional parallelism across tenants (`tenantConcurrency: N`) once per-tenant tx exists.
- Document per-driver guarantees clearly in README.

**Acceptance criteria:**
- [x] MySQL test: failure on migration k of n → metadata reflects exactly k-1 applied; rerun applies only the remainder.
- [x] Postgres test: `tenant` mode isolates a failing tenant; others succeed.
- [x] Version status visible via GraphQL.

---

## Phase 2 — Status & pending

### 2.1 Pending migrations query ✅

**Proposal:**
- GraphQL `pending` query returning, per schema/tenant, the migrations that would be applied (no `contents` by default).
- Filters: tenant, migration type, source dir.
- Essentially a cheap, read-only dry run (no tx, no DB writes).

### 2.2 Status overview ✅

**Proposal:**
- GraphQL `status` query: per tenant → applied count, pending count, last version, checksum issues, last failure (from 1.5).
- Aggregate summary for dashboards; Prometheus gauges for pending migrations and tenants out of date.

**Acceptance criteria (2.1 + 2.2):**
- [x] Operator can answer "which tenants are behind and by what?" with a single query.
- [x] Metrics exported for alerting.

---

## Phase 3 — Go library + one-shot (Kubernetes Job) mode

### 3.1 Public Go library API ⬜

**Problem:** migrator can only run as a server; Go apps cannot embed it (as they can goose / golang-migrate).

**Proposal:**
- Extract a stable public package, e.g. `github.com/lukaszbudnik/migrator/pkg/migrator`:
  ```go
  m, err := migrator.New(ctx, cfg)         // or functional options
  defer m.Close()
  res, err := m.Apply(ctx, migrator.ApplyOptions{VersionName: sha, DryRun: false})
  res, err := m.CreateTenant(ctx, "acme", migrator.ApplyOptions{...})
  st,  err := m.Status(ctx)
  p,   err := m.Pending(ctx)
  ok,  err := m.Validate(ctx)
  ```
- Return `error` instead of panicking (requires panic→error refactor in `db/` and `coordinator/`; can be done incrementally behind the public API).
- Support `fs.FS` as a migration source (enables `//go:embed migrations`).
- Server becomes a thin layer on top of the library.
- Semantic versioning for the public API.

### 3.2 One-shot CLI mode ⬜

**Proposal:**
- Subcommands on the same binary / image:
  - `migrator serve` (current behaviour, default for backward compatibility)
  - `migrator apply --version-name $SHA [--dry-run]`
  - `migrator create-tenant <name>`
  - `migrator status` / `migrator pending` / `migrator validate` / `migrator repair`
- Exit codes suitable for CI and Kubernetes Jobs / init containers (0 ok, non-zero on failure / validation error / lock timeout).
- Human and `--output json` formats.
- Tutorials: Kubernetes Job, Helm pre-upgrade hook, init container, GitHub Actions step.

**Acceptance criteria (3.1 + 3.2):**
- [ ] Example Go app embedding migrations via `go:embed`.
- [ ] Kubernetes Job example in `tutorials/`.
- [ ] Existing server users unaffected.

---

## Phase 4 — Multi-cloud storage parity

### 4.1 Google Cloud Storage (GCS) loader ⬜

**Problem:** migrator supports AWS S3 (`s3://`) and Azure Blob Storage, plus Google Cloud SQL for PostgreSQL/MySQL, but cannot yet load source migrations from Google Cloud Storage (`gs://`), leaving GCP users without native bucket support.

**Proposal:**
- Implement a `gcsLoader` in `loader/` matching `s3Loader` and `azureBlobLoader`:
  - Triggered when `baseLocation` starts with `gs://` (bucket + optional prefix, e.g. `gs://my-bucket/app/prod/migrations`).
  - Uses official `cloud.google.com/go/storage` SDK with Google Application Default Credentials (Workload Identity on GKE, service account key, metadata server).
  - Supports `GetSourceMigrations()` (with SHA-256 checksums and sorting consistent with disk/S3/Azure loaders) and `HealthCheck()`.
- Add unit tests (mocked GCS client) and opt-in integration tests (matching `S3_BUCKET` / `AZURE_STORAGE_ACCOUNT` env-var pattern, e.g. `GCS_BUCKET`).
- Document `gs://` in `README.md` (Source migrations + Key Features) and optionally add a GKE / Cloud SQL deployment tutorial.

**Acceptance criteria:**
- [ ] `baseLocation: gs://<bucket>[/<prefix>]` loads single/tenant migrations and scripts identically to disk, S3, and Azure Blob.
- [ ] `HealthCheck()` verifies bucket access.
- [ ] Unit tests + env-gated integration test pass.
- [ ] Documented in `README.md`.

---

## Phase 5 — Backlog (to be prioritised)

| # | Idea | Notes |
|---|------|-------|
| B1 | Fleet-style tenant rollouts | Canary on X% of tenants, then waves with configurable concurrency; per-tenant status via API. Strong differentiator; builds on 1.3, 1.5, 2.x. |
| B2 | Database-per-tenant model | Many SaaS isolate tenants per DB rather than per schema; needs per-tenant DSN/connection management. |
| B3 | Undo / down migrations | Optional `*.undo.sql` pairs, or documented forward-fix policy. |
| B4 | Non-transactional migrations & statement splitting | Per-file "no tx" flag (e.g. Postgres `CREATE INDEX CONCURRENTLY`), MSSQL `GO` batches, MySQL `DELIMITER` for procedures. |
| B5 | Built-in API authentication | API keys / OIDC JWT validation; currently relies on oauth2-proxy. |
| B6 | Richer placeholders / templating | Env vars and tenant metadata in migration files, not just `{schema}`. |
| B7 | Panic → error refactor | Pervasive `panic` in `db/` and `coordinator/`; partially required by 3.1. |
| B8 | Metadata storage bloat | Full `contents` stored per tenant per migration and loaded on every run; store contents once (by checksum) and query only `(file, schema, checksum)` for diffs. |
| B9 | Drift detection / schema diff | Compare actual schema vs expected; flag tenants diverging from each other. |
| B10 | GitOps integrations | Kubernetes operator/CRD, official GitHub Action, Helm chart. |
| B11 | More databases | e.g. CockroachDB, YugabyteDB (Postgres-compatible, likely cheap), Oracle, SQLite (great for tests/library use). |
| B12 | More migration sources | HTTP, Git, `fs.FS` (overlaps with 3.1; GCS promoted to 4.1). |
| B13 | Baseline action | Explicit "baseline at version X" in addition to `Sync`. |
| B14 | Migration linting | Detect destructive / locking DDL before apply (Atlas-style). |
| B15 | Comparison vs Atlas | Dedicated doc positioning migrator vs Atlas (most relevant Go-native competitor). |
| B16 | Move long reference sections to `docs/` | Split GraphQL schema & full `migrator.yaml` reference out of `README.md` to shorten it further. |

---

## Work log

| Date | Item | Change | PR / commit |
|------|------|--------|-------------|
| 2026-11-28 | — | Roadmap created after project review | — |
| 2026-11-28 | 0.1 | README reworked: multi-tenant tagline, mermaid diagram, "Why migrator?", comparison table, new "Core concepts" section, deduplicated install/DB sections, tutorials table, performance demoted, roadmap link | — |
| 2026-11-28 | 0.2 | Benchmark refresh parked | — |
| 2026-11-28 | 1.1 | Implemented DB-level concurrency locking across PostgreSQL, MySQL, MSSQL, and MongoDB, configurable `lockTimeout`, coordinator lock-before-diff, fixed shared `config.Driver` mutation race for PostgreSQL, and added unit & integration tests | `feat/concurrency-lock` |
| 2026-11-28 | 1.2 | Enforced SHA-256 checksum validation on `createVersion` / `createTenant` (`validateCheckSums`, default `true`), exposed GraphQL `validate` query, implemented append-only `Repair` action with audit versions, updated README, and added unit & multi-DB integration tests | `feat/checksum-validation` |
| 2026-11-28 | 1.3 | Implemented per-`(file, schema)` migration tracking via `PlannedMigration` & `CreateVersionWithPlan`, per-tenant `Apply`/`Sync`/`Repair`, added unit & 4-DB lagging-tenant integration tests, documented enterprise DBA runbook and upgrade path, and removed retired Go Report Card badge | `feat/per-tenant-tracking` |
| 2026-11-28 | 1.4 | Fixed `init()` to execute DDL on `tx.Exec` with guaranteed `tx.Rollback()` on failure, added double-checked DB locking for safe parallel first-start without blocking steady-state `/health` probes, fixed `GetTenantSelect()` check in `init()`, and added unit & parallel cold-start integration tests | `fix/init-transaction` |
| 2026-11-28 | CI | Switched Dependabot to monthly grouped updates (AWS SDK, Azure SDK, Go deps, Actions), replaced legacy automerge action with native `dependabot/fetch-metadata` + `gh pr merge --auto`, and promoted GCS loader (`gs://`) to Phase 4.1 | `ci/dependabot-automerge` |
| 2026-12-03 | 0.2 | Replaced legacy local benchmark scripts with 100% Dockerized benchmark runner (`test/performance/run-benchmarks.sh`), re-ran single-schema (10k+10k), multi-tenant comparison (100×10+10), and migrator scale (200k/250k) suites against Flyway 13.13.0, Liquibase 5.0.4, Atlas v1.4.3, and golang-migrate v4.20.1 on PostgreSQL 17.12, and refreshed `PERFORMANCE.md` and `README.md` | `perf/refresh-benchmarks` |
| 2026-12-04 | 1.5, 2.1, 2.2 | Added `transactionMode` (`version`/`tenant`/`migration`, defaulting to `migration` on MySQL/MongoDB and `version` on PostgreSQL/MSSQL), `onTenantFailure` (`stop`/`continue`), `tenantConcurrency`, auto-upgrading version/migration `status` and `error` metadata columns across all 4 DBs (including MongoDB error propagation and rolled-back `version`-mode audit errors), GraphQL `pending` and `status` queries, Prometheus alerting gauges (`pending_migrations`, `tenants_out_of_date`, `tenants_failed`), README operator docs, and full unit/4-DB/HTTP integration tests | `feat/tx-modes-and-status` |
