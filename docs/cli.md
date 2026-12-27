# CLI Reference (One-Shot Mode)

Run migrator directly as a one-shot CLI for **local development, CI pipelines (GitHub Actions), Kubernetes Jobs, Helm hooks, init containers, and Kubernetes Operators/CRDs**.

Both one-shot CLI mode and HTTP/GraphQL server mode use the **exact same binary and Docker image**. Invoking `migrator` with no subcommand (or `migrator serve`) starts the HTTP/GraphQL server with full backward compatibility.

---

## Subcommands

```bash
migrator serve                                    # Default: start HTTP/GraphQL + Prometheus server
migrator apply --version-name "$SHA" [--dry-run]  # Apply pending migrations & scripts
migrator sync --version-name "$SHA" [--dry-run]   # Mark migrations applied without executing
migrator repair --version-name "$SHA" [--dry-run] # Update stored checksums for modified files
migrator undo --version-name "$SHA" [--target-version <id>] [--continue-on-error] [--dry-run]
migrator create-tenant acme [--version-name v1] [--sync] [--dry-run]
migrator status [--tenant acme] [--strict]        # Fleet overview (--strict exits 1 on drift/failure)
migrator pending [--tenant acme] [--source-dir ref] [--type TenantMigration]
migrator validate                                 # Verify stored checksums against source files
migrator health                                   # Check DB & loader connectivity
migrator version                                  # Print version info (no config/DB required)
migrator help                                     # Show usage (no config/DB required)
```

---

## Global flags & environment variables

Global flags are accepted before or after the subcommand (and after positional arguments such as `create-tenant acme`):

| Flag | Env var | Description |
| --- | --- | --- |
| `-configFile`, `--config-file`, `-c` | `MIGRATOR_YAML` | Path to `migrator.yaml` (default: `migrator.yaml`; container default: `/data/migrator.yaml`) |
| `--output`, `-o` | `MIGRATOR_OUTPUT` | `text` (default) or `json` (always emits one valid JSON object on `stdout`, even on errors, and suppresses `stderr` logs so `kubectl logs \| jq` stays clean) |
| `--timeout` | — | Optional command deadline in Go duration format (e.g. `5m`, `30s`) |
| `--termination-log` | `MIGRATOR_TERMINATION_LOG` | Write a compact (<4 KB) JSON result summary (e.g. `/dev/termination-log` for Kubernetes Jobs/Operators) |

### Subcommand flags

Subcommand flags are passed after the subcommand:

| Subcommand(s) | Flag | Env var | Description |
| --- | --- | --- | --- |
| `apply`, `sync`, `repair`, `undo`, `create-tenant` | `--version-name` | `MIGRATOR_VERSION_NAME` | Audit version name (required for `apply`/`sync`/`repair`/`undo`; defaults to `create-tenant-<name>` for `create-tenant`) |
| `apply`, `sync`, `repair`, `undo`, `create-tenant` | `--dry-run` | — | Preview planned changes without committing (safe on all DBs) |
| `undo` | `--target-version` | — | Optional inclusive version ID to revert down through (`0` reverts all active versions; omitted reverts only the latest active version). See [undo.md](undo.md). |
| `undo` | `--continue-on-error` | — | Recovery mode: executes undo statements individually past errors and includes unresolved `failed` migrations (e.g. MySQL/MongoDB partial failures) |
| `create-tenant` | `--tenant` | — | Tenant name (alternative to the positional `<name>` argument) |
| `create-tenant` | `--sync` | — | Record tenant migrations as applied without executing SQL/JS |
| `status` | `--tenant` | — | Filter reported tenant list and scope `--strict` checks to that tenant |
| `status` | `--strict` | — | Exit `1` if any migration is pending, checksums are invalid, or a tenant has unresolved failures |
| `pending` | `--tenant` | — | Filter pending migrations by tenant schema |
| `pending` | `--source-dir` | — | Filter pending migrations by source directory |
| `pending` | `--type` | — | Filter by type (`SingleMigration`, `TenantMigration`, `SingleScript`, `TenantScript`, or kebab-case equivalents) |

---

## Deterministic exit codes

| Code | Error Code (`--output json`) | Meaning |
| --- | --- | --- |
| `0` | — | Success (or idempotent 0-migration no-op) |
| `1` | `migration_failed` / `status_not_ready` / `health_down` / `missing_undo` / `not_found` | Runtime error, missing `.undo` file, unknown target version, partial/failed tenant summary (even under `onTenantFailure=continue`), health check `DOWN`, or `status --strict` drift |
| `2` | `usage_or_config` | Invalid CLI flags, arguments, schema name, or YAML configuration error |
| `3` | `checksum_mismatch` | Checksum validation failed (`validate` or `ErrChecksumMismatch` during `apply`/`sync`/`create-tenant`) |
| `4` | `lock_conflict` | Database concurrency lock timeout or lock already held |
| `130` | `interrupted` | Interrupted by `SIGINT` / `SIGTERM` (cancels active context and releases held DB locks) |

---

## Structured output & Kubernetes termination logs

Use `--output json` together with `--termination-log /dev/termination-log` in Kubernetes Jobs, Helm hooks, and Operators:

- `--output json` suppresses `INFO`/`DEBUG` logs to `stderr`, guaranteeing that merged pod logs (`kubectl logs job/migrator-apply | jq .`) always contain a single valid JSON object.
- `--termination-log /dev/termination-log` writes a compact, UTF-8-safe JSON summary guaranteed to stay under Kubernetes's 4096-byte termination message limit, making migration results readable via pod status (`state.terminated.message`).

```bash
# Inspect full JSON output from a Kubernetes Job
kubectl logs job/migrator-apply | jq .

# Inspect compact termination summary directly from Pod status
kubectl get pod -l job-name=migrator-apply \
  -o jsonpath='{.items[0].status.containerStatuses[0].state.terminated.message}' | jq .
```

For the official reusable GitHub Action (`lukaszbudnik/migrator@v5`), see [github-action.md](github-action.md). For full runnable manifests (Kubernetes `batch/v1` Job, Helm `pre-install`/`pre-upgrade` hook, Argo CD `PreSync` hook, and `validate` + `status --strict` init containers), see [tutorials/kubernetes-job](../tutorials/kubernetes-job).
