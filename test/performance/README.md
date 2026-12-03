# Reproducible Docker Benchmarks

`run-benchmarks.sh` (wrapping `run-benchmarks.py`) runs all benchmark suites **100% inside Docker containers** against a fresh `postgres:17-alpine` container per tool on an isolated bridge network (`migrator-bench-net`).

## Prerequisites

- **Docker** (with Docker daemon running)
- **Python 3** (standard library only — no `pip install`, no local `psql`, `go`, `java`, `flyway`, `liquibase`, `atlas`, or `migrate` binaries needed)

## Usage

```bash
# Run all suites (Suite A: 10k+10k single-schema, Suite B: 100x10+10 multi-tenant, Suite C: 1000x20x10 & 500x100x5)
./test/performance/run-benchmarks.sh

# Quick smoke run (~1 minute)
./test/performance/run-benchmarks.sh --suite single --single-count 100
./test/performance/run-benchmarks.sh --suite multi-compare --multi-tenants 10 --multi-count 10

# Select specific tools and export structured JSON
./test/performance/run-benchmarks.sh \
  --suite single \
  --single-count 10000 \
  --tools migrator,golang-migrate,atlas,flyway,liquibase \
  --json-out /tmp/migrator-bench.json

# Run only migrator multi-tenant scale showcase
./test/performance/run-benchmarks.sh --suite multi-scale --scale-1000-versions 10 --scale-500-versions 5
```

All generated SQL files and configs are written to a temporary directory and cleaned up automatically; all containers and the temporary Docker network are removed on exit.
