# migrator Performance Benchmarks

All 2026 benchmarks run **100% inside Docker containers** against a fresh `postgres:17-alpine` container per tool on an isolated Docker bridge network (`migrator-bench-net`), requiring zero local database or CLI installations on the host.

- [2026 Results (Dockerized)](#2026-results-dockerized)
  - [Hardware, Versions & Methodology](#hardware-versions--methodology)
  - [Suite A: Single-Schema Comparison (10k + 10k migrations)](#suite-a-single-schema-comparison-10k--10k-migrations)
  - [Suite B: Multi-Tenant Comparison (100 tenants × 10 + 10 migrations)](#suite-b-multi-tenant-comparison-100-tenants--10--10-migrations)
  - [Suite C: migrator Multi-Tenant Scale Showcase (200k–250k migrations)](#suite-c-migrator-multi-tenant-scale-showcase-200k250k-migrations)
  - [Fairness & Architectural Notes](#fairness--architectural-notes)
  - [Reproducing the Benchmarks](#reproducing-the-benchmarks)
- [Historical Results (2021 & 2018)](#historical-results-2021--2018)

---

## 2026 Results (Dockerized)

### Hardware, Versions & Methodology

| Component | Details |
| --- | --- |
| **Date** | 2026-12-03 |
| **Host** | Apple M4 (24 GiB RAM), macOS 26.6.2 (`arm64`) |
| **Container runtime** | Docker Desktop Linux VM (`aarch64`, 10 vCPUs, 7.75 GiB RAM allocated) |
| **Database** | `postgres:17-alpine` — **PostgreSQL 17.12** (fresh container per tool, `max_connections=200`, `max_locks_per_transaction=512`) |
| **migrator** | Local build from `main` (`df2692b`, Go 1.26.0, `alpine:3.24` image) |
| **golang-migrate** | `migrate/migrate:latest` — **v4.20.1** |
| **Atlas** | `arigaio/atlas:latest` — **v1.4.3** (`atlas.sum` hashed prior to timed `migrate apply`) |
| **Flyway** | `flyway/flyway:latest` — **Flyway OSS Edition 13.13.0** by Redgate (PostgreSQL JDBC `42.7.14`) |
| **Liquibase** | `liquibase/liquibase:latest` — **Liquibase 5.0.4** (with PostgreSQL JDBC `42.7.14`) |

**Workload:** Identical SQL statements across all 5 tools (matching the 2021 benchmark): 1 bootstrap migration creating `table_for_inserts` plus `N - 1` migrations where every 10th migration creates `table_K (a int, b float, c varchar(100))` + 1 tracking insert, and the other 9 migrations insert 10 rows into `table_K` + 1 tracking insert. After every phase, PostgreSQL is queried directly to verify exact table counts and distinct row counts.

**Memory metric:** Exact Linux kernel `cgroup v2` high-water mark (`/sys/fs/cgroup/memory.peak`, reported in MiB) recorded identically inside each tool's container.

---

### Suite A: Single-Schema Comparison (10k + 10k migrations)

#### Phase 1 — Applying first 10,000 migrations on an empty database (`0 → 10,000`)

| Rank | Tool | Migrations | Time (s) | Peak Memory (MiB) | Relative Speed |
| --- | --- | --- | ---: | ---: | --- |
| 1 | **migrator** | 0 → 10,000 | **3.12** | 110.2 | 1.0× (baseline) |
| 2 | **golang-migrate** `v4.20.1` | 0 → 10,000 | **12.44** | **90.4** | 4.0× slower |
| 3 | **Liquibase** `v5.0.4` | 0 → 10,000 | **15.77** | 501.1 | 5.1× slower |
| 4 | **Atlas** `v1.4.3` | 0 → 10,000 | **33.10** | 205.3 | 10.6× slower |
| 5 | **Flyway** `13.13.0` | 0 → 10,000 | **108.66** | 343.8 | 34.8× slower |

#### Phase 2 — Applying 10,000 additional migrations on top of 10,000 existing (`10,000 → 20,000`)

| Rank | Tool | Migrations | Time (s) | Peak Memory (MiB) | Relative Speed |
| --- | --- | --- | ---: | ---: | --- |
| 1 | **migrator** | 10,000 → 20,000 | **4.01** | 169.0 | 1.0× (baseline) |
| 2 | **golang-migrate** `v4.20.1` | 10,000 → 20,000 | **13.36** | **99.2** | 3.3× slower |
| 3 | **Liquibase** `v5.0.4` | 10,000 → 20,000 | **19.36** | 689.7 | 4.8× slower |
| 4 | **Atlas** `v1.4.3` | 10,000 → 20,000 | **42.17** | 271.4 | 10.5× slower |
| 5 | **Flyway** `13.13.0` | 10,000 → 20,000 | **284.91** | 424.9 | 71.0× slower |

*Notable shift since 2021:* Liquibase 5.0 improved dramatically in throughput (down from ~25 minutes in 2021 to 19.4s for `10k → 20k`), though JVM memory remains high (501–690 MiB). Flyway 13 still slows sharply when validating large histories (`108.7s → 284.9s`). `migrator` completes `10k → 20k` in `4.01s` even with full SHA-256 checksum validation enabled across all 10,000 previously applied migrations.

---

### Suite B: Multi-Tenant Comparison (100 tenants × 10 + 10 migrations)

In schema-per-tenant SaaS, single-schema tools must be invoked in a loop per tenant schema. To avoid penalizing CLI tools with Docker daemon startup overhead, all 100 schema iterations for `golang-migrate`, `Atlas`, `Flyway`, and `Liquibase` ran inside a **single container** via a shell loop, while `migrator` ran natively in **1 GraphQL API call**.

#### Phase 1 — Initial rollout across 100 tenants (`0 → 1,000` migrations)

| Rank | Tool | Execution Mode | Time (s) | Peak Memory (MiB) | Relative Speed |
| --- | --- | --- | ---: | ---: | --- |
| 1 | **migrator** | 1 native API call | **0.21** | 64.7 | 1.0× (baseline) |
| 2 | **golang-migrate** `v4.20.1` | 100 schema loop | **2.88** | **36.7** | 13.7× slower |
| 3 | **Atlas** `v1.4.3` | 100 schema loop | **10.37** | 81.3 | 49.4× slower |
| 4 | **Flyway** `13.13.0` | 100 schema loop | **64.57** | 167.3 | 307× slower |
| 5 | **Liquibase** `v5.0.4` | 100 schema loop | **104.81** | 165.7 | 499× slower |

#### Phase 2 — Incremental release across 100 tenants (`1,000 → 2,000` migrations)

| Rank | Tool | Execution Mode | Time (s) | Peak Memory (MiB) | Relative Speed |
| --- | --- | --- | ---: | ---: | --- |
| 1 | **migrator** | 1 native API call | **0.21** | 67.2 | 1.0× (baseline) |
| 2 | **golang-migrate** `v4.20.1` | 100 schema loop | **2.80** | **33.8** | 13.3× slower |
| 3 | **Atlas** `v1.4.3` | 100 schema loop | **11.76** | 76.5 | 56.0× slower |
| 4 | **Flyway** `13.13.0` | 100 schema loop | **70.97** | 174.9 | 338× slower |
| 5 | **Liquibase** `v5.0.4` | 100 schema loop | **111.07** | 162.1 | 529× slower |

---

### Suite C: migrator Multi-Tenant Scale Showcase (200k–250k migrations)

Refreshing the two large-scale multi-tenant simulations from 2021:

1. **1,000 tenants × 20 SQL files per version** (~20,000 migrations/version, 10 versions → `201,001` total)
2. **500 tenants × 100 SQL files per version** (~50,000 migrations/version, 5 versions → `250,501` total)

#### 1,000 tenants (10 versions, 201k migrations)

| Version | Applied Migrations (before → after) | Time (s) | Peak Memory (MiB) |
| --- | --- | ---: | ---: |
| 1 | 0 → 21,001 | 3.99 | 48.7 |
| 2 | 21,001 → 41,001 | 3.72 | 70.5 |
| 3 | 41,001 → 61,001 | 3.82 | 119.2 |
| 4 | 61,001 → 81,001 | 3.83 | 184.8 |
| 5 | 81,001 → 101,001 | 3.82 | 184.8 |
| 6 | 101,001 → 121,001 | 3.92 | 190.6 |
| 7 | 121,001 → 141,001 | 4.11 | 315.0 |
| 8 | 141,001 → 161,001 | 4.17 | 332.0 |
| 9 | 161,001 → 181,001 | 4.05 | 382.1 |
| 10 | 181,001 → 201,001 | 4.08 | 482.9 |

#### 500 tenants (5 versions, 250k migrations)

| Version | Applied Migrations (before → after) | Time (s) | Peak Memory (MiB) |
| --- | --- | ---: | ---: |
| 1 | 0 → 50,501 | 9.08 | 109.7 |
| 2 | 50,501 → 100,501 | 9.14 | 127.8 |
| 3 | 100,501 → 150,501 | 9.24 | 211.3 |
| 4 | 150,501 → 200,501 | 9.56 | 416.1 |
| 5 | 200,501 → 250,501 | 9.60 | 527.9 |

**Scale takeaways:**
- Sustained **~5,000–5,500 migrations/second** end-to-end on PostgreSQL 17.12 inside Docker Desktop on Apple M4, with nearly flat execution time across versions.
- Memory grows linearly at **~2.1–2.4 MiB per 1,000 stored migrations** because `migrator` currently loads full SQL `contents` for all previously applied migrations when computing diffs (tracked for optimization in [ROADMAP.md](ROADMAP.md) Backlog **B8**).

---

### Fairness & Architectural Notes

When interpreting these numbers, keep four architectural differences in mind:

1. **Transaction granularity:** `migrator` currently applies a version inside a single PostgreSQL transaction (minimal commit overhead, atomic on Postgres/MSSQL; configurable `tenant` / `migration` transaction modes are planned in [ROADMAP.md](ROADMAP.md) **Phase 1.5**). `golang-migrate`, `Atlas`, `Flyway`, and `Liquibase` commit per migration file, which incurs more fsync/commit round-trips on 10k-file workloads in exchange for per-file isolation.
2. **Service vs. CLI invocation:** `migrator` runs as a warm HTTP service, whereas the other four are CLI binaries. On 10,000 single-schema migrations, process startup is negligible (<1s); on the 100-tenant loop benchmark, per-tenant CLI/JVM startup dominates for Flyway and Liquibase unless you write a custom JVM wrapper using their Java APIs.
3. **Checksum & audit tracking:** `migrator`, `Flyway`, `Liquibase`, and `Atlas` verify migration integrity/checksums and store per-file history. `golang-migrate` stores only a single integer version in `schema_migrations`, which accounts for its smaller memory footprint.
4. **Cgroup memory accounting:** `/sys/fs/cgroup/memory.peak` includes both anonymous process RSS and container filesystem page cache (reading thousands of small `.sql` files contributes to page cache for every tool equally).

---

### Reproducing the Benchmarks

Only **Docker** and **Python 3** are required on the host (nothing is installed locally and no repository files are modified):

```bash
# Run all 3 suites (single-schema 10k+10k, multi-tenant 100x10+10, scale 1000x20 & 500x100)
./test/performance/run-benchmarks.sh

# Quick smoke run (~1 minute)
./test/performance/run-benchmarks.sh --suite single --single-count 100
./test/performance/run-benchmarks.sh --suite multi-compare --multi-tenants 10 --multi-count 10

# Run a single suite or subset of tools and export JSON
./test/performance/run-benchmarks.sh --suite single --tools migrator,golang-migrate,atlas --json-out /tmp/bench.json
```

See [test/performance/README.md](test/performance/README.md) for all flags and options.

---

## Historical Results (2021 & 2018)

<details>
<summary>2021 results (migrator v2021.1.0 vs Flyway 7.14.0 vs Liquibase 4.4.3)</summary>

Frameworks tested in 2021 on an Intel MacBook:
- `migrator` `v2021.1.0`
- `Flyway Teams Edition 7.14.0`
- `Liquibase Community 4.4.3`

**0 → 10,000 migrations (empty database):**

| rank | framework | number of migrations (before - after) | time (s) | memory (MB) |
| ---- | --------- | ------------------------------------- | -------- | ----------- |
| 1. | migrator | 0 - 10000 | 31 | 47 |
| 2. | liquibase | 0 - 10000 | 298 | 385 |
| 3. | flyway | 0 - 10000 | 540 | 265 |

**10,000 → 20,000 migrations:**

| rank | framework | number of migrations (before - after) | time (s) | memory (MB) |
| ---- | --------- | ------------------------------------- | -------- | ----------- |
| 1. | migrator | 10000 - 20000 | 43 | 79 |
| 2. | flyway | 10000 - 20000 | 816 | 324 |
| 3. | liquibase | 10000 - 20000 | 1533 | 660 |

**2021 migrator multi-tenant scale showcase:**
- 1,000 tenants × 20 files × 10 versions (`0 → 201,001`): `56–71s` per version (`66 → 380 MB`)
- 500 tenants × 100 files × 5 versions (`0 → 250,501`): `167–181s` per version (`126 → 396 MB`)

</details>

<details>
<summary>2018 results (migrator vs proprietary Ruby tool vs Flyway)</summary>

| # tenants | # existing migrations | # migrations to apply | migrator | ruby | flyway |
| --------- | --------------------- | --------------------- | -------- | ---- | ------ |
| 10 | 0 | 10001 | 154s | 670s | 2360s |
| 10 | 10001 | 20 | 2s | 455s | 340s |

</details>
