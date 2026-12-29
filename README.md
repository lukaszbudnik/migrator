# migrator ![Docker](https://github.com/lukaszbudnik/migrator/actions/workflows/docker-publish.yml/badge.svg) ![Build](https://github.com/lukaszbudnik/migrator/actions/workflows/build.yml/badge.svg) [![codecov](https://codecov.io/gh/lukaszbudnik/migrator/branch/main/graph/badge.svg)](https://codecov.io/gh/lukaszbudnik/migrator) [![Go Reference](https://pkg.go.dev/badge/github.com/lukaszbudnik/migrator/v5.svg)](https://pkg.go.dev/github.com/lukaszbudnik/migrator/v5) ![License](https://img.shields.io/badge/license-Apache%202.0-blue)

**A fast, low-memory database migration tool with single-schema and multi-tenant support as first-class citizens.**

`migrator` is an open-source database migration tool written in Go for **PostgreSQL**, **MySQL (and its flavours)**, **MS SQL Server**, and **MongoDB**. It tracks and applies both single-schema and multi-tenant migrations natively: write a migration once, and `migrator` applies shared migrations once, rolls out tenant migrations to every tenant schema, provisions new tenants in one step, and records every change in an auditable version history. It ships as a single Go binary (~30 MB Docker image).

```mermaid
%%{init: {'flowchart': {'curve': 'linear'}}}%%
flowchart LR
    subgraph src["Migrations (disk / S3 / GCS / Azure Blob)"]
        ref["ref/"]
        config["config/"]
        tenants["tenants/"]
    end
    M["migrator"]
    subgraph db["Database (PostgreSQL / MySQL / SQL Server / MongoDB)"]
        sref[("ref schema")]
        sconfig[("config schema")]
        t1[("tenant: acme")]
        t2[("tenant: globex")]
        tn[("tenant: ...")]
        audit[("migrator schema: version audit & locks")]
    end
    ref --> M
    config --> M
    tenants --> M
    M -->|"once"| sref
    M -->|"once"| sconfig
    M -->|"for every tenant"| t1
    M -->|"for every tenant"| t2
    M -->|"for every tenant"| tn
    M -.->|"audit & locks"| audit

    style src fill:#fef9c3,stroke:#eab308,color:#1f2937
    style M fill:#e2e8f0,stroke:#475569,stroke-width:2px,color:#0f172a
    style db fill:#f1f5f9,stroke:#94a3b8,color:#1f2937
    style ref fill:#dbeafe,stroke:#60a5fa,color:#1e3a8a
    style sref fill:#dbeafe,stroke:#60a5fa,color:#1e3a8a
    style config fill:#fef3c7,stroke:#facc15,color:#78350f
    style sconfig fill:#fef3c7,stroke:#facc15,color:#78350f
    style tenants fill:#dcfce7,stroke:#4ade80,color:#14532d
    style t1 fill:#dcfce7,stroke:#4ade80,color:#14532d
    style t2 fill:#dcfce7,stroke:#4ade80,color:#14532d
    style tn fill:#dcfce7,stroke:#4ade80,color:#14532d
    style audit fill:#e2e8f0,stroke:#64748b,color:#1e293b

    linkStyle 0 stroke:#60a5fa,stroke-width:2px
    linkStyle 1 stroke:#facc15,stroke-width:2px
    linkStyle 2 stroke:#4ade80,stroke-width:2px
    linkStyle 3 stroke:#60a5fa,stroke-width:2px
    linkStyle 4 stroke:#facc15,stroke-width:2px
    linkStyle 5 stroke:#4ade80,stroke-width:2px
    linkStyle 6 stroke:#4ade80,stroke-width:2px
    linkStyle 7 stroke:#4ade80,stroke-width:2px
    linkStyle 8 stroke:#64748b,stroke-width:2px,stroke-dasharray:5 5
```

## ✨ Why migrator?

Most migration tools manage one schema. With schema-per-tenant SaaS, you end up writing custom loops to find tenants, onboard new ones, and track versions. `migrator` handles multi-tenancy out of the box:

- **🏢 Built for multi-tenant SaaS:** Put shared (`singleMigrations`) and per-tenant (`tenantMigrations`) files in separate folders. Add new tenants in one call (`create-tenant`). Lagging tenants catch up on the next run.
- **⚡ Very fast:** Applies **10,000 migrations in 3.1s** and **100 tenants × 10 migrations in 0.21s** on PostgreSQL 17. That is **13–500× faster** than looping single-schema CLIs, sustaining ~5,000 migrations/s at 250k scale. See [PERFORMANCE.md](PERFORMANCE.md).
- **🪶 Tiny memory footprint:** Ships as one static Go binary in a **~30 MB** `amd64`/`arm64` image. Uses **~65 MiB** peak RAM on 100-tenant runs, with no JVM startup or 165–690 MiB heap overhead.
- **🚀 Four ways to run:** Use the **GitHub Action**, the **One-Shot CLI** (local, CI, Kubernetes Jobs), the **HTTP/GraphQL server**, or the **Go library** (`pkg/migrator`).
- **🛡️ Safe and open source:** Includes DB locks, SHA-256 checksum checks with `repair`, and flexible transaction modes (`version`, `tenant`, `migration`). Reads files from disk, S3, GCS, or Azure Blob under **Apache 2.0** (no paid tier).

### How it compares

| Feature | migrator | Flyway | Liquibase | Atlas | golang-migrate / goose |
| --- | --- | --- | --- | --- | --- |
| Native multi-tenant (per schema/DB) | ✅ built in | ❌ loop yourself | ❌ loop yourself | ⚠️ dynamic targets | ❌ loop yourself |
| Tenant onboarding (CLI / API) | ✅ | ❌ | ❌ | ❌ | ❌ |
| One-shot CLI (K8s Jobs / CI) | ✅ | ✅ | ✅ | ✅ | ✅ |
| GitHub Action | ✅ official | ✅ official | ✅ official (`setup-liquibase`) | ✅ official | ⚠️ community only |
| Long-lived HTTP / GraphQL service | ✅ | ❌ | ❌ | ❌ | ❌ |
| Embeddable Go library | ✅ `pkg/migrator` | n/a | n/a | ✅ | ✅ |
| Runtime | Go (~30 MB) | JVM | JVM | Go | Go |
| Databases | Postgres, MySQL, MSSQL, MongoDB | SQL | SQL | SQL | SQL |
| Undo / down migrations | ✅ optional `*.undo.*` ([docs](docs/undo.md)) | 💲 paid | ✅ | ✅ | ✅ |
| License | Apache 2.0 | Apache 2.0 (OSS) | FSL / Apache 2.0 ≤ 4.x | Apache 2.0 + paid | MIT |

## ⚡ 60-Second Quick Start

Try `migrator` on your machine with **only Docker**. No repo clone needed. These commands start PostgreSQL, create two tenants (`acme` and `globex`), and roll out a migration to both:

```bash
# 1. Start a local PostgreSQL container
docker network create migrator-demo
docker run -d --name migrator-pg --network migrator-demo \
  -e POSTGRES_PASSWORD=secret -e POSTGRES_DB=demo postgres:17-alpine

# 2. Create sample migrations (shared + per-tenant) and migrator.yaml
mkdir -p demo/ref demo/tenants
cat <<'EOF' > demo/ref/001_countries.sql
CREATE SCHEMA IF NOT EXISTS {schema};
CREATE TABLE {schema}.countries (code char(2) PRIMARY KEY, name text NOT NULL);
EOF
cat <<'EOF' > demo/tenants/001_orders.sql
CREATE TABLE {schema}.orders (id serial PRIMARY KEY, total numeric NOT NULL);
EOF
cat <<'EOF' > demo/migrator.yaml
baseLocation: /data
driver: postgres
dataSource: "user=postgres password=secret dbname=demo host=migrator-pg port=5432 sslmode=disable"
singleMigrations: [ref]
tenantMigrations: [tenants]
EOF

# 3. Helper function (works in both bash and zsh)
migrator() {
  docker run --rm --network migrator-demo -v "$PWD/demo:/data:ro" \
    ghcr.io/lukaszbudnik/migrator:latest "$@"
}

migrator apply --version-name v1          # Applies ref/001_countries.sql
migrator create-tenant acme               # Creates schema "acme" + applies tenants/001_orders.sql
migrator create-tenant globex             # Creates schema "globex" + applies tenants/001_orders.sql

# 4. Add one tenant migration — migrator fans it out to both tenants
echo "CREATE INDEX idx_orders_total ON {schema}.orders (total);" > demo/tenants/002_indexes.sql
migrator apply --version-name v2
migrator status

# Clean up
docker rm -f migrator-pg && docker network rm migrator-demo && rm -rf demo && unset -f migrator
```

Running `migrator status` prints a clean fleet summary:

```text
Tenants: 2 total, 2 up-to-date, 0 out-of-date, 0 failed | Pending: 0 | Checksum valid: true | Last version: completed
TENANT  APPLIED  PENDING  UP_TO_DATE  CHECKSUM_MISMATCHES  LAST_FAILURE
acme    2        0        true        0                    -
globex  2        0        true        0                    -
```

## 🚀 Choose Your Mode

### 1. GitHub Action

Run migrations natively in GitHub Actions with checksummed static binaries, caching, structured outputs, and step summaries:

```yaml
- name: Apply database migrations
  uses: lukaszbudnik/migrator@v5
  with:
    command: apply
    config: migrator.yaml
    version-name: ${{ github.sha }}
```

See **[docs/github-action.md](docs/github-action.md)** for all inputs, outputs, caching, and cloud-auth recipes.

### 2. One-Shot CLI (Kubernetes Jobs & Local)

Run short-lived jobs with clear exit codes (`0` ok, `1` general error, `2` config error, `3` checksum error, `4` lock error, `130` signal error) and JSON output.

**Kubernetes Job** — see [tutorials/kubernetes-job](tutorials/kubernetes-job) for Helm hook, Argo CD `PreSync`, and init-container manifests:

```yaml
apiVersion: batch/v1
kind: Job
metadata:
  name: migrator-apply
spec:
  backoffLimit: 2
  template:
    spec:
      restartPolicy: Never
      containers:
        - name: migrator
          image: ghcr.io/lukaszbudnik/migrator:latest
          args: ["apply", "--version-name", "v1.2.3", "--output", "json", "--termination-log", "/dev/termination-log"]
          volumeMounts:
            - name: config
              mountPath: /data
```

See **[docs/cli.md](docs/cli.md)** for all commands, flags, exit codes, and termination logs.

### 3. HTTP / GraphQL Server (Service Mode)

Start the same image with no arguments (or `serve`). It runs a GraphQL v2 API, health checks, webhooks, and Prometheus metrics:

```bash
docker run -d --name migrator -p 8080:8080 \
  -v "$PWD/demo:/data:ro" \
  ghcr.io/lukaszbudnik/migrator:latest
```

| Endpoint | Purpose |
| --- | --- |
| `POST /v2/service` | GraphQL v2 API (`createVersion`, `createTenant`, `status`, `pending`, `validate`) |
| `GET /v2/schema` | Plain-text GraphQL schema (introspection also enabled) |
| `GET /health` | MicroProfile Health 3.0 check (`DB` + `Loader`) |
| `GET /metrics` | Prometheus metrics for versions, migrations, and tenant drift |

See **[docs/server-api.md](docs/server-api.md)** for the full GraphQL schema, `curl` calls, and health checks. See **[docs/metrics.md](docs/metrics.md)** for Prometheus metrics.

### 4. Go Library (`pkg/migrator`)

Embed SQL or MongoDB files in your Go binary with `//go:embed` and `migrator.WithFS(...)`:

```bash
go get github.com/lukaszbudnik/migrator/v5@v5.0.1
```

```go
//go:embed migrations
var migrationsFS embed.FS

m, err := migrator.New(ctx, &migrator.Config{
    BaseLocation:     "migrations",
    Driver:           "postgres",
    DataSource:       os.Getenv("DATABASE_URL"),
    SingleMigrations: []string{"ref"},
    TenantMigrations: []string{"tenants"},
}, migrator.WithFS(migrationsFS))
if err != nil {
    return err
}
defer m.Close()

res, err := m.Apply(ctx, migrator.ApplyOptions{VersionName: sha})
```

See **[docs/go-library.md](docs/go-library.md)** for the full Go API and **[examples/embed](examples/embed)** for a runnable sample.

## 📖 Documentation

| Guide | What's inside |
| --- | --- |
| [Configuration, Storage & Databases](docs/configuration.md) | Full `migrator.yaml` options, `${ENV}` vars, webhooks, Disk/S3/GCS/Azure Blob loaders, 4 DB guides, Docker Cosign/SBOM checks |
| [Multi-Tenant Operations](docs/operations.md) | Folder layout, `{schema}`, locks, custom tenants, `Sync`, checksum `Repair`, lagging-tenant DBA steps, transaction modes & workers |
| [Undo / Down Migrations](docs/undo.md) | Optional `{name}.undo.{ext}` pairs, inclusive `--target-version`, fail-fast vs. `--continue-on-error` recovery, 4-DB best practices |
| [CLI Reference (One-Shot Mode)](docs/cli.md) | Subcommands, flags, env vars, exit codes, JSON & `/dev/termination-log` output |
| [Official GitHub Action](docs/github-action.md) | Composite Action inputs/outputs, SHA-256 verified release binaries, caching, and cloud-auth recipes |
| [HTTP & GraphQL Server API](docs/server-api.md) | Server startup, endpoints, `curl` examples, full GraphQL v2 schema, `/health` checks, 4-DB `docker compose` playground |
| [Prometheus Metrics](docs/metrics.md) | `/metrics` counters, tenant drift/failure gauges, and runtime stats |
| [Go Library (`pkg/migrator`)](docs/go-library.md) | Embedding files via `fs.FS`, thread safety, options, and error types |
| [Upgrading & Deprecation Notices](UPGRADING.md) | Upgrade checklists, behavior changes, escape hatches, and DBA SQL scripts |
| [Performance Benchmarks](PERFORMANCE.md) | Docker benchmarks vs. Flyway, Liquibase, Atlas, and golang-migrate (up to 250k migrations) |
| [Roadmap](ROADMAP.md) | Completed milestones and upcoming backlog |

## 📚 Tutorials

| Tutorial | What you'll learn |
| --- | --- |
| [Kubernetes Job, Helm Hook, Init Container & GitHub Actions](tutorials/kubernetes-job) | Run one-shot migrations in Kubernetes workloads and CI pipelines |
| [Deploying migrator to AWS ECS](tutorials/aws-ecs) | ECS + S3 migrations + RDS + Secrets Manager |
| [Deploying migrator to AWS EKS](tutorials/aws-eks) | EKS + S3 migrations + RDS + IAM |
| [Deploying migrator to Azure AKS](tutorials/azure-aks) | AKS + Azure Blob Storage + Azure Database for PostgreSQL |
| [Securing migrator with OAuth2](tutorials/oauth2-proxy) | Add auth with `oauth2-proxy` |
| [Securing migrator with OIDC](tutorials/oauth2-proxy-oidc-haproxy) | Combine `oauth2-proxy` and HAProxy for OIDC auth |

## 🤝 Contributing & Releases

- **Changelog:** See [GitHub Releases](https://github.com/lukaszbudnik/migrator/releases) for version history.
- **Contributing:** PRs and issues are welcome. See [CONTRIBUTING.md](CONTRIBUTING.md) for local setup and test steps.
- **AI coding agents:** Read [AGENTS.md](AGENTS.md) for repo rules, 4-DB test gates, compatibility rules, and PR conventions.
- **License:** Apache 2.0 — see [LICENSE](LICENSE).
