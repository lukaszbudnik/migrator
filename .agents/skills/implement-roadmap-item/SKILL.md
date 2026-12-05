---
name: implement-roadmap-item
description: >-
  Implements a single item from ROADMAP.md end-to-end following migrator's
  backward-compatibility, 4-database testing, documentation, and PR workflow.
  Use when asked to implement, build, or ship a specific roadmap item (e.g.,
  "1.5", "0.2", "2.1") or the next pending item in ROADMAP.md.
---

# Implement Roadmap Item

Follow this procedure for **one** `ROADMAP.md` item per branch/PR. Always enforce `AGENTS.md`.

## Steps

1. **Sync and branch**
   - Run `git fetch origin && git checkout main && git merge --ff-only origin/main`.
   - Select the requested item ID in `ROADMAP.md` (or the first `⬜` item top-to-bottom if none was specified; parked `⏸️` items such as `0.2` are only picked when explicitly requested).
   - Create a branch off `main` using a descriptive prefix (`feat/<slug>`, `fix/<slug>`, `perf/<slug>`, `docs/<slug>`).

2. **Design and compatibility check**
   - Read the item's **Problem**, **Proposal**, and **Acceptance criteria** in `ROADMAP.md`, then inspect all affected packages (`config/`, `coordinator/`, `db/`, `loader/`, `server/`, `types/`).
   - Verify backward compatibility for existing configs, metadata tables, GraphQL clients, and all 4 DB drivers (PostgreSQL, MySQL, MSSQL, MongoDB).
   - If a requirement has unresolved design ambiguity or a breaking change not settled in `ROADMAP.md`, clarify with the user before coding (interactive mode) or document explicit safe defaults and escape hatches in the PR description (unattended mode).

3. **Mark in progress and implement**
   - Update the item's status in `ROADMAP.md` to `🟨`.
   - Implement the minimal, cohesive solution plus unit tests and 4-DB integration tests covering every acceptance criterion (happy path, error/partial-failure path, concurrency/race path, and backward-compatibility path).

4. **Run mandatory local verification gates**
   - Start test services if not running: `docker compose -f test/docker-compose-it.yaml up -d --wait`.
   - Run and verify zero errors/warnings:
     - `gofmt -l .` (must be empty)
     - `./staticcheck.sh`
     - `go vet ./...`
     - `./coverage.sh`
     - `go test -race -count=1 ./...`
   - If `server/`, `coordinator/`, or GraphQL/HTTP behavior changed, rebuild `migrator-dev` (`docker compose -f test/docker-compose-it.yaml up -d --build --wait migrator-dev`) and run `./test/http-integration-tests.sh`.
   - For benchmark/performance work (`0.2`), document hardware, tool versions, and reproducible Docker commands in `PERFORMANCE.md`.
   - Remove untracked test artifacts (`rm -f coverage.txt unit-tests.xml`).

5. **Adversarial self-review**
   - Inspect `git diff main...HEAD` and check specifically for:
     - Silent behavior changes or broken defaults for existing users
     - Unreleased DB locks, leaked transactions/connections, or goroutine leaks
     - MySQL implicit DDL autocommit and MongoDB non-transactional edge cases
     - MSSQL T-SQL batch compile-time validation (avoid referencing newly added columns inside `IF NOT EXISTS` creation blocks on pre-upgrade tables — rely on column `DEFAULT`s)
     - Preserving steady-state `HealthCheck()` DB pings and avoiding filename-only deduplication (consecutive `time.Now().UnixNano()` calls collide on fast Apple Silicon hosts)
     - Missing error context or skipped acceptance criteria

6. **Update documentation and `ROADMAP.md`**
   - Update `README.md` with any new config options, GraphQL APIs, or operator/DBA runbook notes.
   - Check off completed acceptance criteria in `ROADMAP.md`, flip the item status to `✅`, and append a concise row to the **Work log** table.

7. **Commit and hand off**
   - Verify `git status` contains only intended tracked changes.
   - Commit locally using Conventional Commits with a clear title + concise body (avoid bare one-liners or verbose walls of text).
   - Fill out `.github/pull_request_template.md` completely (Roadmap Item ID, `AI Agent / Model Used` formatted as `<AI Agent tool> / <Exact model + reasoning/effort>`, Summary, honest Backward Compatibility checkbox with escape hatch/remediation notes if applicable, and Verification Checklist). Never rely on bare `gh pr create --fill`.
   - If the user asked for unattended PR creation and `gh` is installed and authenticated: push the branch, open the PR using the filled template (`gh pr create --body-file -`), and monitor `gh pr checks --watch` (`Go Build and Test`, `Docker Image Build`, `CodeQL Analyze (go)`).
   - Otherwise, do not push; provide the exact `git push -u origin <branch>` command alongside the ready-to-paste filled PR template body.
