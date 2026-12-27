# migrator roadmap

Living document tracking planned improvements. Items are addressed top to bottom.
Each item has: **Problem**, **Proposal**, **Acceptance criteria**, and a **Status**.

Status legend: ⬜ todo · 🟨 in progress · ✅ (YYYY-MM-DD) done · ⏸️ parked

---

## Phase 0 — README rework (visibility)

### 0.1 Reposition the project ✅ (2026-11-28)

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

### 0.2 Refresh benchmarks ✅ (2026-12-03)

- [x] Re-run against current Flyway (`13.13.0`), Liquibase (`5.0.4`), Atlas (`v1.4.3`), and golang-migrate (`v4.20.1`) versions on PostgreSQL `17.12`.
- [x] Document hardware, versions, caveats, and methodology in [PERFORMANCE.md](PERFORMANCE.md); provide 100% Docker-based reproducible benchmark runner (`test/performance/run-benchmarks.sh`).

---

## Phase 1 — Correctness fixes

### 1.1 Concurrency lock ✅ (2026-11-28)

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

### 1.2 Enforce checksum validation ✅ (2026-11-28)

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

### 1.3 Per-tenant migration tracking ✅ (2026-11-28)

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

### 1.4 Fix `init()` transaction usage ✅ (2026-11-28)

**Problem:** In [db/db.go](db/db.go) `init()` begins a transaction but executes all DDL on `bc.db`, so the tx is meaningless. On error the tx is never rolled back (connection leak).

**Proposal:**
- Either execute on `tx` (Postgres/MSSQL benefit; MySQL DDL autocommits anyway) or drop the tx entirely and rely on idempotent `IF NOT EXISTS` DDL.
- Ensure rollback on every error path.
- Run `init()` under the lock from 1.1 to avoid races on first start of multiple replicas.

**Acceptance criteria:**
- [x] No unused tx, no leaked connection on failure.
- [x] Parallel first-start of multiple instances succeeds.

### 1.5 Partial-failure safety (MySQL/MongoDB) + per-tenant transactions ✅ (2026-12-04)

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

### 2.1 Pending migrations query ✅ (2026-12-04)

**Proposal:**
- GraphQL `pending` query returning, per schema/tenant, the migrations that would be applied (no `contents` by default).
- Filters: tenant, migration type, source dir.
- Essentially a cheap, read-only dry run (no tx, no DB writes).

### 2.2 Status overview ✅ (2026-12-04)

**Proposal:**
- GraphQL `status` query: per tenant → applied count, pending count, last version, checksum issues, last failure (from 1.5).
- Aggregate summary for dashboards; Prometheus gauges for pending migrations and tenants out of date.

**Acceptance criteria (2.1 + 2.2):**
- [x] Operator can answer "which tenants are behind and by what?" with a single query.
- [x] Metrics exported for alerting.

---

## Phase 3 — Go library + one-shot (Kubernetes Job) mode

### 3.1 Public Go library API ✅ (2026-12-24)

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

### 3.2 One-shot CLI mode ✅ (2026-12-25)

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
- [x] Example Go app embedding migrations via `go:embed`.
- [x] Kubernetes Job example in `tutorials/`.
- [x] Existing server users unaffected.

---

## Phase 4 — Multi-cloud, multi-arch & GitOps distribution

### 4.1 Google Cloud Storage (GCS) loader ✅ (2026-12-26)

**Problem:** migrator supports AWS S3 (`s3://`) and Azure Blob Storage, plus Google Cloud SQL for PostgreSQL/MySQL, but cannot yet load source migrations from Google Cloud Storage (`gs://`), leaving GCP users without native bucket support.

**Proposal:**
- Implement a `gcsLoader` in `loader/` matching `s3Loader` and `azureBlobLoader`:
  - Triggered when `baseLocation` starts with `gs://` (bucket + optional prefix, e.g. `gs://my-bucket/app/prod/migrations`).
  - Uses official `cloud.google.com/go/storage` SDK with Google Application Default Credentials (Workload Identity on GKE, service account key, metadata server).
  - Supports `GetSourceMigrations()` (with SHA-256 checksums and sorting consistent with disk/S3/Azure loaders) and `HealthCheck()`.
- Add unit tests (mocked GCS client) and opt-in integration tests (matching `S3_BUCKET` / `AZURE_STORAGE_ACCOUNT` env-var pattern, e.g. `GCS_BUCKET`).
- Document `gs://` in `README.md` (Source migrations + Key Features) and optionally add a GKE / Cloud SQL deployment tutorial.

**Acceptance criteria:**
- [x] `baseLocation: gs://<bucket>[/<prefix>]` loads single/tenant migrations and scripts identically to disk, S3, and Azure Blob.
- [x] `HealthCheck()` verifies bucket access.
- [x] Unit tests + env-gated integration test pass.
- [x] Documented in `README.md`.

### 4.2 Multi-arch Docker images & supply chain security ✅ (2026-12-23)

**Problem:** `docker-publish.yml` and `docker-image.yml` currently build and publish `linux/amd64` images only; `arm64` users (Apple Silicon local dev, AWS Graviton, Ampere, Azure Cobalt) must rely on emulation. Published images also lack SPDX SBOMs, SLSA `mode=max` build provenance, keyless Cosign signatures, and automated GitHub Release creation on `v*` tags.

**Proposal:**
- Update `Dockerfile` to cross-compile statically (`CGO_ENABLED=0`) from `--platform=$BUILDPLATFORM` for `TARGETOS`/`TARGETARCH`, cache `go mod download`, copy CA certificates (`/etc/ssl/certs/ca-certificates.crt`) into Alpine, and preserve `GIT_REF`/`GIT_SHA` ldflags.
- Update `.github/workflows/docker-image.yml` to build a multi-arch OCI archive (`linux/amd64,linux/arm64`) with `sbom: true` and `provenance: mode=max`, verify OCI manifests and attestation layers with `jq`, and run runtime smoke tests on both `linux/amd64` and `linux/arm64` containers (preserving the `Docker Image Build` required check name).
- Update `.github/workflows/docker-publish.yml` to trigger on `push` to `main` and `v*` tags (avoiding `GITHUB_TOKEN` anti-recursion on `release` events), publish multi-arch images + SBOM + SLSA provenance to Docker Hub (`lukasz/migrator`) and GHCR (`ghcr.io/lukaszbudnik/migrator`), verify pushed manifests/attestations, and sign/verify released image digests keylessly with Cosign OIDC.
- Add `.github/workflows/release.yml` to create idempotent GitHub Releases with auto-generated release notes on `v*` tags (skipping gracefully if the release already exists, marking pre-release tags containing `-`).
- Document multi-arch tags and `docker buildx imagetools inspect` / `cosign verify` verification commands in `README.md`.

**Acceptance criteria:**
- [x] Published images and PR CI OCI index include both `linux/amd64` and `linux/arm64` manifests (verified with `docker buildx imagetools inspect` / `jq`), and runtime smoke tests pass on both architectures.
- [x] SPDX SBOM and SLSA (`mode=max`) provenance attestations are attached and verified for both architectures.
- [x] Released `v*` tag image digests are signed keylessly with Cosign OIDC and verified via `cosign verify`.
- [x] `.github/workflows/release.yml` idempotently creates GitHub Releases with auto-generated notes on `v*` tags.
- [x] Multi-arch image tags and verification commands are documented in `README.md`.

### 4.3 Post-review Docker, loader, and library hardening ✅ (2026-12-25)

**Problem:** Automated adversarial reviews of `4.2` (PR #817) and `3.1` (PR #820) identified non-blocking build, runtime, and code-quality improvements: `ARG TARGETARCH` placement in `Dockerfile` invalidates the `go mod download` BuildKit cache across architectures; `docker-entrypoint.sh` runs `migrator` without `exec` (preventing PID 1 `SIGTERM` delivery); `docker-image.yml` and `docker-publish.yml` perform redundant QEMU setup and multi-call `imagetools inspect` queries; `server.serviceHolder` can lazily re-open a service if a request arrives after `close()`; SQL/MongoDB connectors duplicate version-finalization and per-migration execution helpers; long-lived S3/Azure loaders rebuild SDK clients on every call; `pkg/migrator` transitively pulls in `ginprom`/`gin` via `metrics.Metrics`; and `AGENTS.md` does not yet document the `ai-generated` GitHub PR label requirement.

**Proposal:**
- **Docker & CI workflows (`Dockerfile`, `docker-entrypoint.sh`, `.github/workflows/docker-image.yml`, `.github/workflows/docker-publish.yml`):** Move `ARG TARGETOS`/`TARGETARCH` below `RUN go mod download` and `COPY . .`; use `exec migrator` in `docker-entrypoint.sh`; scope QEMU in `docker-image.yml` to `platforms: arm64`, build/load smoke images inside the `for arch in amd64 arm64` loop, and use fast container teardown; remove unused QEMU setup from `docker-publish.yml`, export deduplicated registry digest refs via `$GITHUB_ENV`, and consolidate 4 `docker buildx imagetools inspect` calls per registry into a single cached Go-template JSON query.
- **Server, DB, Loader & `pkg/migrator` hardening (`server/`, `db/`, `loader/`, `types/`, `metrics/`, `coordinator/`, `notifications/`, `pkg/migrator/`):** Add a `closed` guard to `server.serviceHolder` returning `migrator.ErrClosed` after `close()`; reuse `insertVersionStandalone` in `recordFailedAuditVersion`, extract shared per-migration execution in `executeSchemaTask`, and extract a shared SQL/MongoDB granular version-finalization helper; lazily cache AWS S3 and Azure Blob SDK clients on long-lived loaders (retrying cleanly if initial client creation fails); define the `Metrics` interface in `types` (keeping `type Metrics = types.Metrics` in `metrics`) so `pkg/migrator` and `coordinator` no longer transitively depend on `ginprom`/`gin`; and apply `common.NormalizeContext` + minor whitespace cleanups.
- **AI PR label governance (`AGENTS.md`, `.github/pull_request_template.md`):** Document that AI agents opening PRs must attach the `ai-generated` GitHub label (`gh pr create --label ai-generated ...`) and populate `AI Agent / Model Used`.

**Acceptance criteria:**
- [x] `Dockerfile` shares `go mod download` cache across `linux/amd64` and `linux/arm64`, `docker-entrypoint.sh` uses `exec`, and `docker-image.yml` / `docker-publish.yml` incorporate the streamlined QEMU, `$GITHUB_ENV`, and single-call `imagetools inspect` checks.
- [x] `serviceHolder` rejects post-`close()` resurrection with `migrator.ErrClosed`; S3 and Azure loaders cache initialized SDK clients concurrency-safely with retry on transient init failure; SQL/MongoDB granular finalization and per-migration helpers are deduplicated.
- [x] `go list -deps ./pkg/migrator` no longer includes `github.com/gin-gonic/gin` or `github.com/Depado/ginprom`, while `metrics.Metrics` remains 100% backward compatible.
- [x] `AGENTS.md` and `.github/pull_request_template.md` document the `ai-generated` GitHub label requirement, and all unit, `-race`, 4-DB integration, HTTP integration, and multi-arch Docker checks pass.

### 4.4 Official GitHub Action & static release binaries ✅ (2026-12-27)

*(Scoped from backlog `B10`; Helm chart and Kubernetes Operator/CRD remain deferred in `B10`.)*

**Problem:** Operators using GitHub Actions currently pull and run raw Docker images manually with `docker run`, and GitHub Releases do not publish checksummed static `migrator` binaries for native runner execution or CI scripting.

**Proposal:**
- Extend `.github/workflows/release.yml` to build and attach checksummed static `CGO_ENABLED=0` binaries (`linux`, `darwin`, `windows` × `amd64`, `arm64`) plus `checksums.txt` on `v*` tag releases.
- Ship an official root Composite GitHub Action (`action.yml` + `.github/action/run.sh`) wrapping the one-shot CLI (`version`, `validate`, `pending`, `status`, `apply`, `sync`, `repair`, `undo`) with native binary execution, `RUNNER_TOOL_CACHE` caching, SHA-256 verification, `edge` Docker fallback, `$GITHUB_OUTPUT`, `$GITHUB_STEP_SUMMARY`, and `::error::` annotations — keeping zero Node.js build overhead and `v5` tag alignment with the Go module and Docker image.
- Document GitHub Action usage, cloud-auth examples, and an Argo CD `PreSync` Job hook pattern alongside existing Kubernetes Job manifests.

**Acceptance criteria:**
- [x] `.github/workflows/release.yml` builds, checksums (`checksums.txt`), and attaches static `CGO_ENABLED=0` archives for `linux`/`darwin`/`windows` (`amd64`/`arm64`) on `v*` releases.
- [x] Root `action.yml` + `.github/action/run.sh` passes all inputs safely via `env:` (zero `${{ inputs.* }}` interpolation in `run:`), rejects `serve`, verifies checksums, caches downloads in `RUNNER_TOOL_CACHE`, supports `local`/`edge`/`latest`/`vX.Y.Z`, emits structured outputs + step summary + `::error::`, and preserves the CLI exit code.
- [x] Automated Go tests (`cli/action_test.go`, `cli/action_unix_test.go`) and a live `uses: ./` smoke test in `.github/workflows/build.yml` verify metadata security invariants, checksum verification/tamper rejection, caching, input validation, and PostgreSQL execution.
- [x] Documented in `docs/github-action.md`, linked from `README.md` and `docs/cli.md`, and `tutorials/kubernetes-job/README.md` includes an Argo CD `PreSync` hook example alongside updated GitHub Actions guidance.

---

## Phase 5 — Rollback & migration authoring

### 5.1 Undo / down migrations ✅ (2026-12-26)

*(Promoted from backlog `B3`.)*

**Problem:** `migrator` is forward-only; operators rolling back a bad deployment across hundreds of tenant schemas or cleaning up half-applied non-transactional failures on MySQL/MongoDB must craft and run manual cleanup scripts.

**Proposal:**
- Backward-compatible sidecar naming convention: `{name}.{ext}` (forward) paired with optional `{name}.undo.{ext}` (e.g., `.undo.sql`, `.undo.js`) in the same `singleMigrations` / `tenantMigrations` directory. Forward loaders (`disk`, `fs.FS`, `S3`, `Azure Blob`) ignore `*.undo.*` files during forward operations.
- Whole-version undo granularity: by default (`targetVersion` omitted), `undo` reverts only the single most recent active forward version; `--target-version <id>` reverts active versions down through `<id>` **inclusive** (e.g., with `10 → 11 → 12`, `--target-version 10` reverts `12`, `11`, and `10` inclusive; `--target-version 0` reverts all active versions). Repeatable scripts (`singleScripts`, `tenantScripts`) are skipped.
- Reverse dependency execution order per undone version: `tenantMigrations` execute in reverse order first, followed by `singleMigrations` in reverse order, preserving cross-schema foreign-key safety.
- Pre-flight validation: before any DB write, verify every migration in the computed undo plan has a matching `{name}.undo.{ext}` file; fail upfront with `ErrMissingUndoMigration` listing all missing undo files if any is absent.
- Hybrid failure & partial-migration semantics:
  - **Default (fail-fast):** reverts `applied` `(file, schema)` records honoring `transactionMode` (`version`, `tenant`, `migration`) and `onTenantFailure` (`stop`, `continue`).
  - **Recovery mode (`--continue-on-error` / `continueOnError: true`):** splits each undo file into individual statements and executes them one-by-one (continuing past statement errors and logging/recording warnings), and also includes unresolved `failed` `(file, schema)` records in the selected version(s) to clean up half-applied MySQL/MongoDB migrations.
- Immutable audit trail: records a new `Version` whose `DBMigration` rows use `status = 'undone'` (`MigrationStatusUndone`) with the executed undo contents and checksum (zero `ALTER TABLE` schema changes); `GetAppliedMigrations`, `Pending`, `Status`, and `Validate` treat undone `(file, schema)` pairs as unapplied so fixed migrations can be re-applied cleanly.
- First-class 4-DB parity: add MongoDB undo commands (`deleteOne`, `deleteMany`, `dropIndex`, `drop`) alongside PostgreSQL, MySQL, and MS SQL Server.
- Expose across `pkg/migrator` (`Service.Undo` + `ActionUndo`), GraphQL v2 (`Action.Undo`, `MigrationStatus.undone`, `VersionInput.targetVersion`, `VersionInput.continueOnError`), and CLI (`migrator undo --version-name <name> [--target-version <id>] [--continue-on-error] [--dry-run]`).
- Keep `README.md` concise and add `docs/undo.md` documenting inclusive `--target-version`, PG/SQL Server transactional DDL vs. MySQL/MongoDB defensive `IF EXISTS` DDL, and the 4-step partial-migration recovery walkthrough.

**Acceptance criteria:**
- [x] `{name}.undo.{ext}` files are excluded from forward `apply`/`pending`/`status`/`validate` across disk, `fs.FS`, S3, and Azure Blob loaders, and pre-flight validation fails with `ErrMissingUndoMigration` before any DB change when a targeted migration lacks an `.undo` file.
- [x] Default `undo` reverts the latest active version in reverse dependency order (`tenantMigrations` then `singleMigrations`), `--target-version <id>` reverts inclusively down through `<id>` (`0` reverts all active versions), and `--dry-run` previews without executing destructive DDL on any driver.
- [x] Undone migrations are recorded with `status = 'undone'` in an immutable audit `Version`, become pending again, clear unresolved failure status, and can be edited and re-applied without checksum mismatch errors.
- [x] Default fail-fast mode and `--continue-on-error` statement-by-statement recovery mode (including half-applied `failed` migrations and MongoDB `deleteOne`/`deleteMany`/`dropIndex`/`drop`) are verified by unit and 4-DB integration tests across PostgreSQL, MySQL, MS SQL Server, and MongoDB.
- [x] Documented in `docs/undo.md` (plus `docs/cli.md`, `docs/server-api.md`, `docs/go-library.md`, `docs/configuration.md`) while keeping `README.md` concise.

### 5.2 Richer placeholders & tenant metadata templating ⬜

*(Promoted from backlog `B6`.)*

**Problem:** Migration files currently support only the `{schema}` placeholder; teams migrating per-tenant configs, roles, or environment-specific seed data must duplicate scripts or run external templating steps.

**Proposal:**
- Support optional environment variables and per-tenant metadata placeholders in migration/script files alongside `{schema}` (preserving existing `schemaPlaceHolder` defaults).
- Keep checksum calculation deterministic and clearly documented (source template vs. rendered SQL/JS).

**Acceptance criteria:**
- [ ] Opt-in placeholder substitution works consistently across all 4 databases without altering existing migrations that use `{schema}` only.
- [ ] Missing required template variables fail clearly before executing statements.

---

## Phase 6 — Enterprise multi-tenant scale & isolation

### 6.1 Fleet-style canary & wave tenant rollouts ⬜

*(Promoted from backlog `B1`.)*

**Problem:** Rolling out a risky migration to hundreds or thousands of tenants at once maximizes blast radius when a subtle data edge case affects production tenants.

**Proposal:**
- Support staged tenant rollouts building on per-tenant tracking (`1.3`), granular transactions/concurrency (`1.5`), and fleet status queries (`2.x`): canary on X% (or explicit tenant list), then progressive waves with health/failure gates before advancing.
- Expose wave progress and pause/abort status via `status`, GraphQL, CLI, and Prometheus metrics.

**Acceptance criteria:**
- [ ] Operators can roll out a version to a canary subset before advancing to remaining tenant waves.
- [ ] A failure threshold halts subsequent waves cleanly while preserving accurate per-tenant status across all 4 databases.

### 6.2 Database-per-tenant isolation model ⬜

*(Promoted from backlog `B2`.)*

**Problem:** Some regulated or high-scale SaaS architectures isolate tenants in separate databases or instances rather than schemas within one database, which requires per-tenant DSN/connection routing.

**Proposal:**
- Design and implement optional per-tenant database/DSN resolution (connection pooling, lock scoping per target DB, health/status reporting, and credential lookup).
- Preserve existing schema-per-tenant behavior as the default with zero config changes for current operators.

**Acceptance criteria:**
- [ ] Tenants can be mapped to distinct databases/DSNs with proper locking, checksum tracking, and partial-failure isolation.
- [ ] Existing schema-per-tenant configs and metadata tables remain 100% backward compatible.

---

## Phase 7 — Backlog (to be prioritised)

| # | Idea | Notes |
|---|------|-------|
| B4 | Non-transactional migrations & statement splitting | Per-file "no tx" flag (e.g. Postgres `CREATE INDEX CONCURRENTLY`), MSSQL `GO` batches, MySQL `DELIMITER` for procedures. |
| B5 | Built-in API authentication | API keys / OIDC JWT validation; currently relies on oauth2-proxy. |
| B7 | Panic → error refactor | Done ✅ (2026-12-24) as part of 3.1. |
| B8 | Metadata storage bloat | Full `contents` stored per tenant per migration and loaded on every run; store contents once (by checksum) and query only `(file, schema, checksum)` for diffs. |
| B9 | Drift detection / schema diff | Compare actual schema vs expected; flag tenants diverging from each other. |
| B10 | Helm chart & Kubernetes Operator/CRD | Deferred from `4.4` (official GitHub Action & static release binaries stayed in `4.4`). Revisit if operators outgrow plain Kubernetes Job / Argo CD `PreSync` manifests. |
| B11 | More databases | e.g. CockroachDB, YugabyteDB (Postgres-compatible, likely cheap), Oracle, SQLite (great for tests/library use). |
| B12 | More migration sources | HTTP, Git, `fs.FS` (overlaps with 3.1; GCS promoted to 4.1). |
| B13 | Baseline action | Explicit "baseline at version X" in addition to `Sync`. |
| B14 | Migration linting | Detect destructive / locking DDL before apply (Atlas-style). |
| B15 | Comparison vs Atlas | Dedicated doc positioning migrator vs Atlas (most relevant Go-native competitor). |
| B16 | Move long reference sections to `docs/` | Done ✅ (2026-12-25) — slimmed `README.md` for first-time users and moved detailed reference docs to `docs/` and `UPGRADING.md`. |
