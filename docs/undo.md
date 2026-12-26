# Undo / Down Migrations

`migrator` supports **optional, backward-compatible undo migrations** paired with your forward migration files, across **PostgreSQL**, **MySQL**, **MS SQL Server**, and **MongoDB**.

- [File naming convention](#file-naming-convention)
- [How version targeting works (inclusive `--target-version`)](#how-version-targeting-works-inclusive---target-version)
- [Fail-fast vs. recovery mode (`--continue-on-error`)](#fail-fast-vs-recovery-mode---continue-on-error)
- [Best practices by database engine](#best-practices-by-database-engine)
- [Walkthrough: recovering a 4-step partial migration](#walkthrough-recovering-a-4-step-partial-migration)
- [Usage (CLI, GraphQL & Go Library)](#usage-cli-graphql--go-library)

---

## File naming convention

Place an optional `{name}.undo.{ext}` file alongside each forward migration `{name}.{ext}` in the same `singleMigrations` or `tenantMigrations` directory:

```text
migrations/
├── ref/
│   ├── 202601010001_countries.sql
│   └── 202601010001_countries.undo.sql
└── tenants/
    ├── 202601010002_orders.sql
    └── 202601010002_orders.undo.sql
```

- Forward operations (`apply`, `sync`, `pending`, `status`, `validate`) automatically ignore all `*.undo.*` files across disk, `fs.FS`, AWS S3, Google Cloud Storage (GCS), and Azure Blob Storage.
- MongoDB uses the exact same convention with `.js` / `.undo.js`.
- Repeatable scripts (`singleScripts`, `tenantScripts`) are skipped during `undo`.
- **Pre-flight safety check:** Before modifying any database, `migrator` verifies every migration in the undo plan has a matching `{name}.undo.{ext}` file. If any file is missing, it aborts with `ErrMissingUndoMigration` (listing the missing files) so no version is left half-reverted.

---

## How version targeting works (inclusive `--target-version`)

`undo` always operates at **whole-version granularity** in **reverse dependency order**: for each reverted version, `tenantMigrations` run in reverse order first, followed by `singleMigrations` in reverse order (protecting cross-schema foreign keys).

Assume versions `10 → 11 → 12` are currently applied:

| Command | Versions reverted | Resulting state |
| --- | --- | --- |
| `migrator undo --version-name rb-1` | **`12`** (latest active only) | `10` and `11` remain active |
| `migrator undo --version-name rb-to-10 --target-version 10` | **`12`, `11`, and `10` (inclusive)** | All three reverted |
| `migrator undo --version-name rb-all --target-version 0` | **All active versions** | Clean empty migration state |

> **Important:** `--target-version <id>` is **inclusive** — the version `<id>` itself **is reverted** along with every active version newer than `<id>`. Always preview with `--dry-run` first before rolling back production databases.

### Immutable audit trail & re-applying fixes

`undo` never deletes rows from `migrator_versions` or `migrator_migrations`. It records a new named audit `Version` with `status = 'undone'` rows containing the executed undo script and checksum:

- Undone `(file, schema)` pairs immediately show up in `pending` again.
- Any unresolved failure for an undone migration clears automatically (`failedTenants` drops to `0`).
- You can edit the fixed forward migration and run `apply` again with **zero checksum mismatch errors**.

---

## Fail-fast vs. recovery mode (`--continue-on-error`)

`migrator` uses a **hybrid safety model**:

1. **Default — fail-fast (recommended for normal rollbacks):**
   - Reverts only `applied` `(file, schema)` records, honoring your configured `transactionMode` (`version`, `tenant`, `migration`) and `onTenantFailure` (`stop`, `continue`).
   - Stops immediately if an undo statement fails, preventing accidental destructive follow-up steps (such as dropping a table that still has unexpected dependencies).
   - If the newest version contains only `failed` migrations (e.g. a crashed non-transactional migration on MySQL or MongoDB), default `undo` **refuses to skip it** and prompts you to re-run with `--continue-on-error`.

2. **Recovery mode — `--continue-on-error` (`continueOnError: true`):**
   - Splits each `.undo.sql` / `.undo.js` file into individual statements and executes them **one by one** outside a single failing transaction.
   - If a statement fails (for example, dropping a column that was never added), `migrator` logs a warning, **continues executing the remaining cleanup statements**, and records `status = 'undone'` with all warning messages stored in `DBMigration.error`.
   - Also includes unresolved `failed` `(file, schema)` records in the selected version(s) so half-applied MySQL/MongoDB failures can be cleaned up cleanly.

---

## Best practices by database engine

| Database | DDL Transactionality | What happens when forward step 3 fails | Recommended `.undo` pattern |
| --- | --- | --- | --- |
| **PostgreSQL** | Fully transactional | Steps 1 & 2 roll back automatically; nothing persisted | Normal fail-fast `undo` for applied versions; use `IF EXISTS` as defensive practice |
| **MS SQL Server** | Fully transactional | Steps 1 & 2 roll back automatically; nothing persisted | Normal fail-fast `undo` for applied versions; use `IF EXISTS` as defensive practice |
| **MySQL** *(MariaDB / TiDB / Percona)* | Implicit commit on DDL | Steps 1 & 2 **remain persisted**; migration marked `failed` | Always write defensive `IF EXISTS` DDL and run `undo --continue-on-error` to clean up |
| **MongoDB** | Non-transactional | Steps 1 & 2 **remain persisted**; migration marked `failed` | Use `deleteOne`, `deleteMany`, `dropIndex`, `drop` + `undo --continue-on-error` |

> **Tip:** Prefer `DROP TABLE IF EXISTS`, `DROP COLUMN IF EXISTS`, and `DROP INDEX IF EXISTS` in `.undo.sql` files so rollbacks stay idempotent and safe across all engines.

---

## Walkthrough: recovering a 4-step partial migration

Consider this forward migration (`20260201_orders.sql`):

```sql
-- 1. Succeeds
CREATE TABLE {schema}.orders (id INT PRIMARY KEY, status VARCHAR(20));
-- 2. Succeeds
INSERT INTO {schema}.orders (id, status) VALUES (1, 'new');
-- 3. FAILS (e.g. typo / invalid constraint)
ALTER TABLE {schema}.orders ADD COLUMN bad_col INVALID_TYPE;
-- 4. Never runs
UPDATE {schema}.orders SET status = 'migrated' WHERE id = 1;
```

Its paired undo file (`20260201_orders.undo.sql`):

```sql
UPDATE {schema}.orders SET status = 'new' WHERE id = 1;
ALTER TABLE {schema}.orders DROP COLUMN bad_col;
DELETE FROM {schema}.orders WHERE id = 1;
DROP TABLE IF EXISTS {schema}.orders;
```

- **On PostgreSQL & MS SQL Server:** Step 3 aborts the transaction, so **steps 1 and 2 are automatically rolled back** by the database. Just fix `20260201_orders.sql` and re-run `apply`. (Even if you run `undo --continue-on-error`, `migrator` executes each statement separately so Postgres never hits `SQLSTATE 25P02`, clears the `failed` audit status, and lets you re-apply cleanly.)
- **On MySQL & MongoDB:** Because DDL/index commands cannot be rolled back atomically, **steps 1 and 2 stay persisted** while `migrator` records step 3 as `failed`.
  1. Running plain `migrator undo --version-name cleanup` safely refuses to skip the failed version and tells you to pass `--continue-on-error`.
  2. Running `migrator undo --version-name cleanup --continue-on-error` executes statements 1–4 independently:
     - Statement 1 (`UPDATE`) runs harmlessly (or warns if column/table is absent).
     - Statement 2 (`DROP COLUMN bad_col`) warns and **continues** instead of aborting.
     - Statement 3 (`DELETE FROM {schema}.orders`) removes the row inserted by step 2.
     - Statement 4 (`DROP TABLE IF EXISTS {schema}.orders`) removes the table created by step 1.
  3. `migrator` records `status = 'undone'` with the warning summary in `error`, resets `failedTenants` to `0`, and lets you fix and re-run `migrator apply`.

---

## Usage (CLI, GraphQL & Go Library)

### CLI

```bash
# Preview undoing the latest active version (safe on all DBs, including MySQL)
migrator undo --version-name rollback-preview --dry-run

# Revert the latest active version (fail-fast)
migrator undo --version-name rollback-v42

# Revert inclusively down through version ID 10 (10 itself IS reverted)
migrator undo --version-name rollback-to-10 --target-version 10

# Revert all active versions
migrator undo --version-name rollback-all --target-version 0

# Recovery mode for partially applied MySQL / MongoDB failures
migrator undo --version-name cleanup-v42 --continue-on-error
```

### GraphQL v2

```graphql
mutation UndoVersion($input: VersionInput!) {
  createVersion(input: $input) {
    version {
      id
      name
      status
      dbMigrations { id file schema status error }
    }
    summary { status duration tenants migrationsGrandTotal }
  }
}
```

Variables:

```json
{
  "input": {
    "versionName": "rollback-to-10",
    "action": "Undo",
    "targetVersion": 10,
    "continueOnError": false,
    "dryRun": true
  }
}
```

### Go Library (`pkg/migrator`)

```go
target := int32(10)
res, err := m.Undo(ctx, migrator.UndoOptions{
    VersionName:     "rollback-to-10",
    TargetVersion:   &target, // nil = latest only; 0 = all active; >0 = inclusive
    ContinueOnError: false,
    DryRun:          false,
})
```
