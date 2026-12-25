# Agent Engineering Rules — migrator

Multi-tenant database migration service written in Go (PostgreSQL, MySQL, MS SQL Server, MongoDB; disk/S3/Azure Blob loaders; GraphQL v2 API).

## Repository Map

- `config/` — YAML/env configuration loading and validation
- `coordinator/` — migration diffing, checksum validation, lock orchestration, Sync/Repair
- `db/` — SQL & MongoDB connectors, dialects, locking, unit (`db_test.go`) and 4-DB integration tests (`db_integration_test.go`, `db_mongodb_integration_test.go`)
- `loader/` — disk, AWS S3, and Azure Blob migration loaders
- `server/` — Gin HTTP server, GraphQL v2 schema/resolvers, health checks
- `metrics/`, `notifications/`, `data/`, `types/`, `common/` — Prometheus metrics, webhooks, helpers, shared types
- `ROADMAP.md` — prioritized backlog with acceptance criteria and inline `✅ (YYYY-MM-DD)` status

## Non-Negotiable Principles

1. **Backward compatibility first:** Existing YAML configs, metadata tables (`migrator_versions`, `migrator_migrations`), GraphQL APIs, and exported connector interfaces must keep working with zero surprises for enterprise operators. Any unavoidable behavioral change must provide an explicit config escape hatch, descriptive error messages, and operator/DBA remediation steps in `README.md`.
2. **All 4 databases are first-class:** Any DB, dialect, or coordinator change must work and be integration-tested across PostgreSQL, MySQL, MS SQL Server, and MongoDB. Account for MySQL implicit DDL commits and MongoDB non-transactional DDL.
3. **One logical change per PR (trunk-based on `main`):** Never bundle unrelated refactors. Always sync local `main` (`git fetch origin && git checkout main && git merge --ff-only origin/main`) before creating a feature/fix branch (`feat/`, `fix/`, `perf/`, `ci/`, `docs/`, `chore/`) targeting `main`. Pushes to `main` publish `:edge`; releases are cut via semver `v*` tags on `main`. Use Conventional Commits. Never commit directly to `main`. AI agents opening PRs must attach the `ai-generated` GitHub label (`gh pr create --label ai-generated ...`) and fill out `.github/pull_request_template.md` (including `AI Agent / Model Used`; external fork contributors without label permissions rely on automated review to reconcile `ai-generated`).
4. **Clean working tree:** Never commit generated test artifacts (`coverage.txt`, `unit-tests.xml`, temporary `*.txt` files).

## Mandatory Verification Gates

Run all applicable checks before finishing any code change:

1. `gofmt -l .` — zero unformatted Go files
2. `./staticcheck.sh` — zero findings (uses `honnef.co/go/tools/cmd/staticcheck@v0.8.2` via `go run`)
3. `go vet ./...` — zero warnings
4. Ensure test DB containers are up: `docker compose -f test/docker-compose-it.yaml up -d --wait`
5. `./coverage.sh` — all unit and 4-DB integration tests pass
6. `go test -race -p 1 -count=1 ./...` — zero data races (`-p 1` serializes package runs sharing the MySQL/MongoDB Docker containers' server-wide lock)
7. If `server/`, `coordinator/`, or HTTP/GraphQL behavior changed: rebuild `migrator-dev` (`docker compose -f test/docker-compose-it.yaml up -d --build --wait migrator-dev`) and run `./test/http-integration-tests.sh`
8. Update `README.md` (new config fields, GraphQL APIs, or operator notes) and `ROADMAP.md` (acceptance checkboxes and inline heading status `✅ (YYYY-MM-DD)`) for roadmap work

## Required CI Checks on `main`

- `Go Build and Test` (`.github/workflows/build.yml` — also runs post-merge on `push` to `main`)
- `Docker Image Build` (`.github/workflows/docker-image.yml`)
- `CodeQL Analyze (go)` (`.github/workflows/codeql-analysis.yml`)
