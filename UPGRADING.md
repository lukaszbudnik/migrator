# Upgrading & Deprecation Notices

This guide collects every behavioral change, deprecation notice, escape hatch, and DBA remediation step across migrator releases so operators can upgrade with zero surprises.

- [Upgrading from CalVer (`v2026.x`) to SemVer (`v5.0.0`)](#upgrading-from-calver-v2026x-to-semver-v500)
  - [Container image updaters (Renovate / Dependabot)](#container-image-updaters-renovate--dependabot)
  - [Internal Go API breaking changes (`v5.0.0`)](#internal-go-api-breaking-changes-v500)
- [Deprecated: `tenantSelectSQL` and `tenantInsertSQL`](#deprecated-tenantselectsql-and-tenantinsertsql)
- [Checksum validation enabled by default](#checksum-validation-enabled-by-default)
- [Per-`(file, schema)` tracking for external or lagging tenants](#per-file-schema-tracking-for-external-or-lagging-tenants)
- [Transaction modes, MongoDB errors & metadata table upgrade](#transaction-modes-mongodb-errors--metadata-table-upgrade)

---

## Upgrading from CalVer (`v2026.x`) to SemVer (`v5.0.0`)

Starting with `v5.0.0`, migrator returns to standard Semantic Versioning (continuing its pre-2020 `v1.0`–`v4.2` lineage) so Docker images, GitHub Releases, and the Go module (`github.com/lukaszbudnik/migrator/v5`) share a single version tag.

For server and Docker operators, existing `migrator.yaml` files, metadata tables (`migrator_versions`, `migrator_migrations`, `migrator_tenants`), HTTP/GraphQL v2 APIs, and Prometheus metrics remain **100% backward compatible**.

### Container image updaters (Renovate / Dependabot)

Automated version-bump bots sort `2026.1.0 > 5.0.0`. Operators pinning `v2026.x` Docker tags must manually update their image tag to `5.0.0` once; subsequent `5.x` and `6.x` releases are detected automatically. The previous `lukasz/migrator:2026.1.0` image remains available.

### Internal Go API breaking changes (`v5.0.0`)

To eliminate production `panic` calls and thread per-call `context.Context` everywhere, internal Go interfaces (`loader.Loader`, `db.Connector`, `coordinator.Coordinator`, `notifications.Notifier`, `data.RootResolver`, `server.Factory`) now accept `ctx` and return `error` instead of panicking.

**Remediation for Go callers:**
- **Recommended:** Migrate to the stable public library API at `github.com/lukaszbudnik/migrator/v5/pkg/migrator` — see [docs/go-library.md](docs/go-library.md).
- **Escape hatch:** Pin the pre-`v5` commit pseudo-version if you directly import internal packages:
  ```bash
  go get github.com/lukaszbudnik/migrator@cee7668
  ```

---

## Deprecated: `tenantSelectSQL` and `tenantInsertSQL`

`tenantSelectSQL` and `tenantInsertSQL` were deprecated in `v2025.1.0` in favor of driver-agnostic `tenantSelect` and `tenantInsert`.

- Old field names still work for backward compatibility, emitting a deprecation warning in logs.
- If both old and new fields are configured, only `tenantSelect` and `tenantInsert` are used.
- **Action:** Rename `tenantSelectSQL` → `tenantSelect` and `tenantInsertSQL` → `tenantInsert` in `migrator.yaml`.

---

## Checksum validation enabled by default

`validateCheckSums` defaults to `true`. Before applying migrations (`apply`/`sync`/`create-tenant`), migrator verifies SHA-256 checksums of all previously applied non-script migrations against the source files.

If your repository already contains edits to historical migration files applied under an older migrator version, the first `apply` / `createVersion` or `createTenant` call after upgrading will fail validation.

**Safe upgrade procedure:**
1. Run read-only validation first: `migrator validate` (or GraphQL `query { validate { valid offendingMigrations { file } } }`).
2. Reconcile intentional historical edits once without executing SQL/JS:
   ```bash
   migrator repair --version-name repair-checksums --dry-run
   migrator repair --version-name repair-checksums
   ```
3. **Escape hatch:** Set `validateCheckSums: false` in `migrator.yaml` to bypass checksum checks altogether.

See [docs/operations.md#checksum-validation-and-repair](docs/operations.md#checksum-validation-and-repair) for details.

---

## Per-`(file, schema)` tracking for external or lagging tenants

Migrator tracks applied tenant migrations per `(file, schema)` pair instead of by file name only.

If your database contains tenants that were inserted directly into `migrator_tenants` (or your custom `tenantSelect` table) and whose tables were created manually **without** recording rows in `migrator_migrations`, the first `apply` / `createVersion(action: Apply)` after upgrading will detect those tenants as lagging and attempt to apply all historical tenant migrations to them.

**Safe upgrade procedure:**
1. Preview missing metadata rows before running `Apply`:
   ```bash
   migrator sync --version-name upgrade-sync-check --dry-run
   ```
   *(Or GraphQL `createVersion(input: { versionName: "upgrade-sync-check", action: Sync, dryRun: true })`.)*
2. If legacy tenants are listed as missing metadata rows, run `Sync` once (`--dry-run=false`) to backfill only the missing `(file, schema)` rows without executing any SQL/JS, then resume normal `Apply` runs.

See [docs/operations.md#managing-external-and-lagging-tenants](docs/operations.md#managing-external-and-lagging-tenants) for all DBA procedures.

---

## Transaction modes, MongoDB errors & metadata table upgrade

1. **MySQL and MongoDB default `transactionMode`:** Both drivers now default to `transactionMode: migration` instead of `version` so partial failures never leave metadata out of sync with implicitly committed / non-transactional DDL.
   - **Escape hatch:** Set `transactionMode: version` explicitly in `migrator.yaml` if you require legacy single-transaction behavior on MySQL.
2. **MongoDB command errors:** Failed MongoDB migration commands now fail the migration and record the error instead of logging and continuing.
3. **Zero-downtime metadata table upgrade:** On first startup against an existing SQL database, migrator automatically adds `migrator_versions.status` (`DEFAULT 'completed'`), `migrator_migrations.status` (`DEFAULT 'applied'`), and `migrator_migrations.error` (`NULL`) under the DB lock. Legacy MongoDB documents without a `status` field are treated as `completed` / `applied` automatically.

If your SQL migration user does **not** hold `ALTER TABLE` privileges on the `migrator` schema, have a DBA run the matching statement once before upgrading:

- **PostgreSQL:**
  ```sql
  ALTER TABLE migrator.migrator_versions ADD COLUMN IF NOT EXISTS status varchar(20) NOT NULL DEFAULT 'completed';
  ALTER TABLE migrator.migrator_migrations ADD COLUMN IF NOT EXISTS status varchar(20) NOT NULL DEFAULT 'applied';
  ALTER TABLE migrator.migrator_migrations ADD COLUMN IF NOT EXISTS error text;
  ```
- **MySQL:**
  ```sql
  ALTER TABLE migrator.migrator_versions ADD COLUMN status varchar(20) NOT NULL DEFAULT 'completed';
  ALTER TABLE migrator.migrator_migrations ADD COLUMN status varchar(20) NOT NULL DEFAULT 'applied';
  ALTER TABLE migrator.migrator_migrations ADD COLUMN error text;
  ```
- **MS SQL Server:**
  ```sql
  ALTER TABLE [migrator].migrator_versions ADD status varchar(20) NOT NULL DEFAULT 'completed';
  ALTER TABLE [migrator].migrator_migrations ADD status varchar(20) NOT NULL DEFAULT 'applied';
  ALTER TABLE [migrator].migrator_migrations ADD error nvarchar(max) NULL;
  ```
