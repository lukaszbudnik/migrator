# Official GitHub Action

Run `migrator` natively inside GitHub Actions using the official Composite Action (`lukaszbudnik/migrator`). It downloads checksummed static release binaries on demand, caches them in `RUNNER_TOOL_CACHE`, emits structured outputs and a Markdown step summary, and preserves migrator's deterministic exit codes.

> **Note:** Until `v5.0.0` is tagged, pass `version: edge` (Linux runners; uses `ghcr.io/lukaszbudnik/migrator:edge` with `--network host`). When `version: latest` resolves to an older pre-v5 CalVer release that predates static release binaries, the Action automatically emits a warning and falls back to `:edge` on Linux runners with Docker.

---

## Quick start

```yaml
name: Database migrations

on:
  push:
    branches: [main]

jobs:
  migrate:
    runs-on: ubuntu-latest
    env:
      DATABASE_URL: ${{ secrets.DATABASE_URL }}
    steps:
      - uses: actions/checkout@v4

      - name: Validate migration checksums
        uses: lukaszbudnik/migrator@v5
        with:
          command: validate
          config: migrator.yaml

      - name: Apply migrations
        id: migrate
        uses: lukaszbudnik/migrator@v5
        with:
          command: apply
          config: migrator.yaml
          version-name: ${{ github.sha }}

      - name: Check migration drift (strict)
        uses: lukaszbudnik/migrator@v5
        with:
          command: status
          config: migrator.yaml
          strict: 'true'

      - name: Show applied count
        env:
          APPLIED: ${{ steps.migrate.outputs.migrations-applied }}
          VERSION_ID: ${{ steps.migrate.outputs.version-id }}
        run: echo "Applied ${APPLIED} migration(s) in version ${VERSION_ID}"
```

Reference `${DATABASE_URL}` directly inside `migrator.yaml` (`dataSource: "${DATABASE_URL}"`); migrator expands environment variables natively without writing secrets to disk.

---

## Execution model

| `version` input | How it runs | Best for |
| --- | --- | --- |
| `latest` *(default)* | Queries GitHub Releases API, downloads the OS/arch archive + `checksums.txt`, verifies SHA-256, caches in `RUNNER_TOOL_CACHE`. Falls back to `edge` on Linux if the latest release is pre-v5. | Standard CI/CD workflows |
| `v5.0.0` *(pinned tag)* | Downloads and SHA-256 verifies that exact release tag and caches it in `RUNNER_TOOL_CACHE`. | Reproducible production deployments |
| `edge` | Runs `ghcr.io/lukaszbudnik/migrator:edge` via Docker (`--network host` on Linux). | Testing unreleased `main` builds before `v5.0.0` |
| `local` | Executes the binary specified by `binary-path`. | Testing locally built binaries in repo CI |

Supported release binaries published by `.github/workflows/release.yml` on `v*` tags:
- `linux/amd64`, `linux/arm64` (`.tar.gz`)
- `darwin/amd64`, `darwin/arm64` (`.tar.gz`)
- `windows/amd64`, `windows/arm64` (`.zip`)
- `checksums.txt` (SHA-256 for every archive)

> **Server mode:** The `serve` command is intentionally rejected in the one-shot GitHub Action. Use the Docker image directly to run the long-lived HTTP/GraphQL server.

---

## Inputs

| Input | Default | Description |
| --- | --- | --- |
| `command` | `apply` | One-shot CLI command: `version`, `validate`, `pending`, `status`, `apply`, `sync`, `repair`, `undo`, `create-tenant`, or `health` |
| `config` | `migrator.yaml` | Path to `migrator.yaml` (ignored when `command` is `version`) |
| `version-name` | `""` | Audit version name (`apply`, `sync`, `repair`, `undo`, `create-tenant`). Defaults to `github.sha` for `apply`/`sync`/`repair`/`undo` |
| `tenant` | `""` | Tenant filter (`status`, `pending`) or target tenant name (required for `create-tenant`) |
| `strict` | `false` | Exit `1` on pending migrations, checksum mismatches, or failed tenants (`status`) |
| `dry-run` | `false` | Preview planned changes without committing (`apply`, `sync`, `repair`, `undo`, `create-tenant`) |
| `target-version` | `""` | Inclusive version ID to revert down through (`undo`; `0` reverts all active versions) |
| `continue-on-error` | `false` | Recovery mode: run undo statements individually past errors and include unresolved failed migrations (`undo`) |
| `sync` | `false` | Record tenant migrations as applied without executing SQL/JS (`create-tenant`) |
| `source-dir` | `""` | Filter pending migrations by source directory (`pending`) |
| `migration-type` | `""` | Filter pending migrations by type: `SingleMigration`, `TenantMigration`, `SingleScript`, or `TenantScript` (`pending`) |
| `timeout` | `""` | Optional command deadline in Go duration format (for example `5m`, `30s`) |
| `output` | `json` | CLI output format (`json` or `text`) |
| `termination-log` | `""` | Optional path to write a compact (<4 KB) JSON termination summary |
| `version` | `latest` | Version to execute: `latest`, `edge`, pinned semver tag (`vX.Y.Z`), or `local` |
| `binary-path` | `""` | Path to pre-built binary when `version: local` |
| `summary` | `true` | Write a Markdown summary table to `$GITHUB_STEP_SUMMARY` |
| `working-directory` | `.` | Working directory for running `migrator` and resolving relative config paths |

---

## Outputs

All outputs are populated automatically when `output: json` (the default).

| Output | Description |
| --- | --- |
| `ok` | `true` when the command succeeded, `false` otherwise |
| `exit-code` | Deterministic exit code (`0` ok, `1` error, `2` config, `3` checksum, `4` lock, `130` interrupted) |
| `error-code` | Structured error code on failure (for example `checksum_mismatch`, `lock_conflict`) |
| `error` | Error message on failure |
| `version-id` | Created or latest version ID when available |
| `version-status` | Version or health status (`completed`, `partial`, `failed`, `UP`, `DOWN`) |
| `migrations-applied` | Total migrations applied (`summary.migrationsGrandTotal`) when available |
| `scripts-applied` | Total scripts applied (`summary.scriptsGrandTotal`) when available |
| `failed-tenants` | Number of failed tenants when available |
| `failed-migrations` | Number of failed migrations when available |
| `json` | Full JSON result emitted by `migrator` |

---

## Common recipes

### PR dry-run & undo recovery

```yaml
- name: Preview pending migrations on PR
  uses: lukaszbudnik/migrator@v5
  with:
    command: apply
    dry-run: 'true'
    version-name: pr-${{ github.event.pull_request.number }}

- name: Roll back latest version
  uses: lukaszbudnik/migrator@v5
  with:
    command: undo
    version-name: rollback-${{ github.run_id }}
    # Optional: target-version: '10' (inclusive; '0' reverts all active versions)
    # Optional: continue-on-error: 'true'
```

### Cloud storage loaders (OIDC authentication)

Authenticate with your cloud provider in a preceding step so the native `migrator` binary picks up standard SDK credentials automatically:

- **AWS S3 (`s3://`):**
  ```yaml
  - uses: aws-actions/configure-aws-credentials@v4
    with:
      role-to-assume: arn:aws:iam::123456789012:role/migrator-ci
      aws-region: eu-central-1
  - uses: lukaszbudnik/migrator@v5
    with:
      command: apply
      config: migrator.yaml
  ```
- **Google Cloud Storage (`gs://`):**
  ```yaml
  - uses: google-github-actions/auth@v2
    with:
      workload_identity_provider: ${{ secrets.GCP_WIP }}
      service_account: ${{ secrets.GCP_SA }}
  - uses: lukaszbudnik/migrator@v5
    with:
      command: apply
      config: migrator.yaml
  ```
- **Azure Blob Storage (`https://*.blob.core.windows.net/...`):**
  ```yaml
  - uses: azure/login@v2
    with:
      client-id: ${{ secrets.AZURE_CLIENT_ID }}
      tenant-id: ${{ secrets.AZURE_TENANT_ID }}
      subscription-id: ${{ secrets.AZURE_SUBSCRIPTION_ID }}
  - uses: lukaszbudnik/migrator@v5
    with:
      command: apply
      config: migrator.yaml
  ```

### Security notes

- All Action inputs in `action.yml` are passed to `.github/action/run.sh` strictly through `env:` (zero `${{ inputs.* }}` interpolation inside shell scripts).
- Pass database passwords via GitHub Secrets and environment variables, never hardcoded in `migrator.yaml`.
- When using `version: latest` or a pinned tag in high-volume workflows, set `GH_TOKEN: ${{ github.token }}` in `env:` to avoid anonymous GitHub API rate limits.

---

## See also

- [CLI Reference (One-Shot Mode)](cli.md)
- [Undo / Down Migrations](undo.md)
- [Kubernetes Job, Helm Hook, Init Container & Argo CD PreSync](../tutorials/kubernetes-job)
