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

1. **Sync active target branch, branch off it, and start metrics timer**
   - Fetch remotes and dynamically resolve the active target branch (latest `origin/release/*` if one exists, otherwise `main`):
     ```bash
     git fetch origin --prune
     TARGET_BRANCH=$(git branch -r --list 'origin/release/*' | sed 's|^[ *]*origin/||' | sort -V | tail -n1)
     TARGET_BRANCH=${TARGET_BRANCH:-main}
     git checkout "$TARGET_BRANCH" && git merge --ff-only "origin/$TARGET_BRANCH"
     ```
   - Select the requested item ID in `ROADMAP.md` (or the first `⬜` item top-to-bottom if none was specified; parked `⏸️` items such as `0.2` are only picked when explicitly requested).
   - Create a branch off `$TARGET_BRANCH` using a descriptive prefix (`feat/<slug>`, `fix/<slug>`, `perf/<slug>`, `docs/<slug>`).
   - Start deterministic development metrics tracking (stored in `/tmp`, keeping the repo working tree clean):
     ```bash
     python3 .agents/skills/implement-roadmap-item/scripts/collect_dev_metrics.py start \
       --item <ID> --base "$TARGET_BRANCH" [--conversation-id <id>]
     ```
     *(Pass `--conversation-id <id>` in Antigravity or `--transcript <path>` in Claude Code so exact token counts are scoped strictly to this task; other agent runtimes simply omit those flags.)*

2. **Design and compatibility check**
   - Read the item's **Problem**, **Proposal**, and **Acceptance criteria** in `ROADMAP.md`, then inspect all affected packages (`config/`, `coordinator/`, `db/`, `loader/`, `server/`, `types/`).
   - Verify backward compatibility for existing configs, metadata tables, GraphQL clients, and all 4 DB drivers (PostgreSQL, MySQL, MSSQL, MongoDB).
   - If a requirement has unresolved design ambiguity or a breaking change not settled in `ROADMAP.md`, clarify with the user before coding (interactive mode) or document explicit safe defaults and escape hatches in the PR description (unattended mode).

3. **Mark in progress and implement**
   - Update the item's status in `ROADMAP.md` to `🟨`.
   - Implement the minimal, cohesive solution plus unit tests and 4-DB integration tests covering every acceptance criterion (happy path, error/partial-failure path, concurrency/race path, and backward-compatibility path).

4. **Run mandatory local verification gates**
   - Start test services if not running: `docker compose -f test/docker-compose-it.yaml up -d --wait`.
   - Run and verify zero errors/warnings (wrapping Go verification commands with `collect_dev_metrics.py run -- ...` so exact rounds, failures, test counts, and durations are recorded automatically):
     - `gofmt -l .` (must be empty)
     - `python3 .agents/skills/implement-roadmap-item/scripts/collect_dev_metrics.py run -- ./staticcheck.sh`
     - `python3 .agents/skills/implement-roadmap-item/scripts/collect_dev_metrics.py run -- go vet ./...`
     - `python3 .agents/skills/implement-roadmap-item/scripts/collect_dev_metrics.py run -- ./coverage.sh`
     - `python3 .agents/skills/implement-roadmap-item/scripts/collect_dev_metrics.py run -- go test -race -count=1 ./...`
   - If `server/`, `coordinator/`, or GraphQL/HTTP behavior changed, rebuild `migrator-dev` (`docker compose -f test/docker-compose-it.yaml up -d --build --wait migrator-dev`) and run `./test/http-integration-tests.sh`.
   - For benchmark/performance work (`0.2`), document hardware, tool versions, and reproducible Docker commands in `PERFORMANCE.md`.
   - Remove untracked test artifacts (`rm -f coverage.txt unit-tests.xml`).

5. **Adversarial self-review**
   - Inspect `git diff "$TARGET_BRANCH"...HEAD` and check specifically for:
     - Silent behavior changes or broken defaults for existing users
     - Unreleased DB locks, leaked transactions/connections, or goroutine leaks
     - MySQL implicit DDL autocommit and MongoDB non-transactional edge cases
     - MSSQL T-SQL batch compile-time validation (avoid referencing newly added columns inside `IF NOT EXISTS` creation blocks on pre-upgrade tables — rely on column `DEFAULT`s)
     - Preserving steady-state `HealthCheck()` DB pings and avoiding filename-only deduplication (consecutive `time.Now().UnixNano()` calls collide on fast Apple Silicon hosts)
     - Missing error context or skipped acceptance criteria

6. **Update documentation and `ROADMAP.md`**
   - Update `README.md` with any new config options, GraphQL APIs, or operator/DBA runbook notes.
   - Check off completed acceptance criteria in `ROADMAP.md` and flip the item heading status to `✅ (YYYY-MM-DD)`.

7. **Collect metrics, commit, and hand off**
   - Verify `git status` contains only intended tracked changes.
   - Commit locally using Conventional Commits with a clear title + concise body (avoid bare one-liners or verbose walls of text).
   - Generate the deterministic metrics block right after the final green build and commit (never estimate or fabricate numbers; report `n/a` when token logs are unavailable in your agent runtime):
     ```bash
     python3 .agents/skills/implement-roadmap-item/scripts/collect_dev_metrics.py report \
       [--conversation-id <id>]
     ```
   - Fill out `.github/pull_request_template.md` completely (Roadmap Item ID, `AI Agent / Model Used` formatted as `<AI Agent tool> / <Exact model + reasoning/effort>`, Summary, honest Backward Compatibility checkbox with escape hatch/remediation notes if applicable, Verification Checklist, and pasting the generated `<details>` metrics block into the **Development & Verification Metrics** section). Never rely on bare `gh pr create --fill`.
   - If the user asked for unattended PR creation and `gh` is installed and authenticated: push the branch, open the PR targeting `$TARGET_BRANCH` using the filled template (`gh pr create --base "$TARGET_BRANCH" --label ai-generated --body-file -`; if creating from an external fork without label permissions, retry without `--label` and let the maintainer review workflow reconcile `ai-generated`), and monitor `gh pr checks --watch` (`Go Build and Test`, `Docker Image Build`, `CodeQL Analyze (go)`).
   - Otherwise, do not push; provide the exact `git push -u origin <branch>` command, the target base branch (`$TARGET_BRANCH`), and the ready-to-paste filled PR template body (with metrics).

## Addressing Review Feedback (Rework Rounds)

When a PR receives review comments or requested changes (from a human maintainer or automated review such as `review-roadmap-prs`), follow this procedure to keep commits, review scorecards, and per-round metrics chronologically traceable:

1. **Checkout the existing PR branch and read all feedback**
   - Stay on the open PR branch (`git checkout <branch> && git pull --ff-only`); do **not** create a new branch off `main` or `release/*`.
   - Read all PR comments (`gh pr view <PR> --comments` and `gh api repos/<owner>/<repo>/pulls/<PR>/comments`) and list every `[P0]`/blocking item.

2. **Start a fresh rework metrics session**
   - Run a fresh `start` command on the PR branch so wall-clock duration, verification rounds, and token usage measure **this rework round** cleanly (excluding idle review wait time):
     ```bash
     python3 .agents/skills/implement-roadmap-item/scripts/collect_dev_metrics.py start \
       --item <ID> [--conversation-id <id>]
     ```

3. **Implement fixes, add regression tests, and re-verify**
   - Address every blocking (`[P0]`) finding first with the smallest safe, well-tested fix, preserving backward compatibility across all 4 databases (`AGENTS.md`). Avoid speculative refactors during rework rounds that expand blast radius.
   - Add targeted unit/4-DB integration regression tests covering every raised finding and run all verification gates wrapped in `collect_dev_metrics.py run -- ...`.

4. **Commit as a new commit, push, and post a chronological rework comment**
   - Commit the rework as a **new commit** on the existing PR branch (do **not** amend or force-push previously audited commits).
   - Generate the rework metrics block (`collect_dev_metrics.py report`), push (`git push`), monitor `gh pr checks --watch`, and post a new PR comment (`gh pr comment <PR> --body-file -`) summarizing how each finding was resolved and pasting the rework round's `<details>` metrics block.
