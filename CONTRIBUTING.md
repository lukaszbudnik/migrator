# Contributing to migrator

Contributions are welcome! Whether you are fixing a bug, adding a roadmap feature, or improving documentation, please follow the workflow below.

> **AI coding agents:** Read [AGENTS.md](AGENTS.md) before making changes for non-negotiable backward-compatibility principles, 4-database parity rules, and PR conventions (including the `ai-generated` label and PR template).

## Local Development & Verification

Ensure Docker is running, then run the full quality and 4-database integration test suite (PostgreSQL, MySQL, MS SQL Server, and MongoDB):

```bash
# 1. Start the 4 database containers (PostgreSQL, MySQL, MS SQL Server, MongoDB)
docker compose -f test/docker-compose-it.yaml up -d --wait

# 2. Format, static analysis, and vet
gofmt -l .
./staticcheck.sh
go vet ./...

# 3. Unit and 4-database integration tests with coverage
./coverage.sh

# 4. Race detector (use -p 1 so packages sharing Docker DB locks run sequentially)
go test -race -p 1 -count=1 ./...

# 5. If HTTP/GraphQL or coordinator behavior changed, rebuild and run HTTP integration tests
docker compose -f test/docker-compose-it.yaml up -d --build --wait migrator-dev
./test/http-integration-tests.sh

# Optional: run GCS loader tests against local Firebase Storage emulator (requires firebase CLI + Java)
FIREBASE_EMULATOR_IT=1 go test -v ./loader -run TestGCSFirebaseEmulatorIntegration
# Or inside firebase emulators:exec:
# firebase emulators:exec --only storage --project demo-migrator 'GCS_BUCKET=demo-migrator.appspot.com go test -v ./loader -run TestGCS'
```

## Pull Request Guidelines

- Target `main` with one logical change per PR and use Conventional Commits (`feat:`, `fix:`, `docs:`, `perf:`, `ci:`, `chore:`).
- Keep existing YAML configs, metadata tables, GraphQL v2 APIs, and `pkg/migrator` contracts backward compatible; document any unavoidable operator changes in [UPGRADING.md](UPGRADING.md) and `docs/`.
- Fill out `.github/pull_request_template.md` and keep your working tree free of generated test artifacts (`coverage.txt`, `unit-tests.xml`).
