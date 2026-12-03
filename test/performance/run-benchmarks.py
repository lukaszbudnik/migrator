#!/usr/bin/env python3
"""100% Dockerized, reproducible benchmark suite for migrator and competing tools.

Requires ONLY `docker` and `python3` on the host (zero local psql, Flyway, Liquibase,
Atlas, golang-migrate, or Go installation needed). Every tool runs inside its own
ephemeral Docker container against a fresh PostgreSQL container on an isolated Docker
bridge network, ensuring zero state leakage and zero host contamination.

Suites:
  single        Compare migrator, golang-migrate, Atlas, Flyway, and Liquibase on a
                single schema: Phase 1 (0 -> N) and Phase 2 (N -> 2N).
  multi-compare Compare migrator's native multi-tenant fan-out against looping
                single-schema tools across T tenant schemas (T * M migrations).
  multi-scale   migrator multi-tenant scale simulations (e.g. 1000x20, 500x100).
  all           Run all suites above.
"""

import argparse
import datetime as dt
import json
import os
import pathlib
import platform
import re
import shutil
import subprocess
import sys
import tempfile
import threading
import time
import urllib.request
from typing import Any, Dict, List, Optional, Tuple

REPO_ROOT = pathlib.Path(__file__).resolve().parents[2]

IMAGES = {
    "postgres": "postgres:17-alpine",
    "migrator": "migrator-bench:local",
    "golang-migrate": "migrate/migrate:latest",
    "golang-migrate-bench": "migrator-bench-gomigrate:local",
    "atlas": "arigaio/atlas:latest",
    "atlas-bench": "migrator-bench-atlas:local",
    "flyway": "flyway/flyway:latest",
    "liquibase": "liquibase/liquibase:latest",
    "liquibase-bench": "migrator-bench-liquibase:local",
}

ALL_TOOLS = ["migrator", "golang-migrate", "atlas", "flyway", "liquibase"]
BENCH_NET = "migrator-bench-net"
PG_NAME = "migrator-bench-pg"
PG_USER = "postgres"
PG_PASS = "supersecret"
PG_DB = "migrator"
MIGRATOR_CTR = "migrator-bench-svc"
MIGRATOR_PORT = 18888


def run(cmd: List[str], check: bool = True, capture: bool = True) -> subprocess.CompletedProcess:
    return subprocess.run(cmd, check=check, text=True, capture_output=capture)


def parse_docker_mem_mib(mem_str: str) -> float:
    """Parse `docker stats` MemUsage prefix like '47.2MiB / 7.75GiB' -> MiB."""
    used = mem_str.split("/")[0].strip()
    m = re.match(r"^([0-9.]+)\s*([A-Za-z]+)$", used)
    if not m:
        return 0.0
    val = float(m.group(1))
    unit = m.group(2).lower()
    factors = {
        "b": 1.0 / (1024 * 1024),
        "kb": 1000.0 / (1024 * 1024),
        "kib": 1.0 / 1024.0,
        "mb": 1000.0 * 1000.0 / (1024 * 1024),
        "mib": 1.0,
        "gb": 1000.0 * 1000.0 * 1000.0 / (1024 * 1024),
        "gib": 1024.0,
    }
    return val * factors.get(unit, 1.0)


def read_cgroup_peak_mib(container_name: str) -> float:
    """Read exact Linux cgroup v2 memory.peak in MiB when container has /bin/sh."""
    res = subprocess.run(
        ["docker", "exec", container_name, "cat", "/sys/fs/cgroup/memory.peak"],
        capture_output=True,
        text=True,
        check=False,
    )
    if res.returncode == 0 and res.stdout.strip().isdigit():
        return int(res.stdout.strip()) / (1024.0 * 1024.0)
    return 0.0


def sample_container_peak_mib(container_name: str, stop_event: threading.Event, out: Dict[str, float]) -> None:
    peak = 0.0
    while not stop_event.is_set():
        res = subprocess.run(
            ["docker", "stats", "--no-stream", "--format", "{{.MemUsage}}", container_name],
            capture_output=True,
            text=True,
            check=False,
        )
        if res.returncode == 0 and res.stdout.strip():
            mem = parse_docker_mem_mib(res.stdout.strip().splitlines()[0])
            if mem > peak:
                peak = mem
        stop_event.wait(0.2)
    out["peak_mib"] = peak


def ensure_helper_images() -> None:
    """Build tiny local Docker wrappers so all CLI tools have /bin/sh (for exact cgroup peak &
    single-container multi-tenant loops) and Liquibase 5.0 has the same PG JDBC driver as Flyway."""
    wrappers = {
        IMAGES["golang-migrate-bench"]: (
            f"FROM {IMAGES['golang-migrate']} AS src\n"
            "FROM alpine:3.24\n"
            "COPY --from=src /migrate /usr/local/bin/migrate\n"
        ),
        IMAGES["atlas-bench"]: (
            f"FROM {IMAGES['atlas']} AS src\n"
            "FROM alpine:3.24\n"
            "COPY --from=src /atlas /usr/local/bin/atlas\n"
        ),
        IMAGES["liquibase-bench"]: (
            f"FROM {IMAGES['flyway']} AS fw\n"
            f"FROM {IMAGES['liquibase']}\n"
            "COPY --from=fw /flyway/drivers/postgresql-*.jar /liquibase/lib/\n"
        ),
    }
    for tag, dockerfile in wrappers.items():
        subprocess.run(
            ["docker", "build", "-q", "-t", tag, "-"],
            input=dockerfile,
            text=True,
            capture_output=True,
            check=True,
        )


def run_detached_timed_container(name: str, docker_args: List[str]) -> Tuple[float, float, str]:
    """Run a one-shot CLI container detached, sampling peak MiB and reading cgroup v2 memory.peak."""
    subprocess.run(["docker", "rm", "-f", name], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    stop_ev = threading.Event()
    mem_box: Dict[str, float] = {"peak_mib": 0.0}

    t0 = time.perf_counter()
    create_res = run(["docker", "run", "-d", "--name", name] + docker_args)
    _ = create_res.stdout.strip()

    sampler = threading.Thread(target=sample_container_peak_mib, args=(name, stop_ev, mem_box), daemon=True)
    sampler.start()

    wait_res = run(["docker", "wait", name])
    elapsed = time.perf_counter() - t0

    stop_ev.set()
    sampler.join(timeout=2.0)

    exit_code = int(wait_res.stdout.strip().splitlines()[-1])
    log_res = run(["docker", "logs", name], check=False)
    logs = log_res.stdout + "\n" + log_res.stderr

    # Extract exact kernel cgroup v2 memory.peak if echoed by wrapper command
    cg_peak_mib = 0.0
    m = re.search(r"__CGROUP_PEAK__=(\d+)", logs)
    if m:
        cg_peak_mib = int(m.group(1)) / (1024.0 * 1024.0)

    # Refine elapsed with container runtime from docker inspect when available
    insp = run(
        ["docker", "inspect", "--format", "{{.State.StartedAt}}|{{.State.FinishedAt}}", name],
        check=False,
    )
    if insp.returncode == 0 and "|" in insp.stdout:
        s_str, f_str = insp.stdout.strip().split("|", 1)
        try:
            def parse_ts(ts: str) -> dt.datetime:
                ts = re.sub(r"\.(\d{6})\d+Z$", r".\1+00:00", ts)
                ts = ts.replace("Z", "+00:00")
                return dt.datetime.fromisoformat(ts)

            ctr_sec = (parse_ts(f_str) - parse_ts(s_str)).total_seconds()
            if ctr_sec > 0:
                elapsed = ctr_sec
        except ValueError:
            pass

    subprocess.run(["docker", "rm", "-f", name], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    if exit_code != 0:
        raise RuntimeError(f"Container {name} exited with {exit_code}:\n{logs[-2000:]}")
    peak_mib = cg_peak_mib if cg_peak_mib > 0 else mem_box["peak_mib"]
    return round(elapsed, 2), round(peak_mib, 1), logs


def ensure_network() -> None:
    res = subprocess.run(["docker", "network", "inspect", BENCH_NET], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    if res.returncode != 0:
        run(["docker", "network", "create", BENCH_NET])


def cleanup_all() -> None:
    for ctr in [MIGRATOR_CTR, PG_NAME, "bench-cli"]:
        subprocess.run(["docker", "rm", "-f", ctr], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    subprocess.run(["docker", "network", "rm", BENCH_NET], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)


def start_fresh_postgres() -> None:
    subprocess.run(["docker", "rm", "-f", PG_NAME], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    ensure_network()
    run(
        [
            "docker",
            "run",
            "-d",
            "--name",
            PG_NAME,
            "--network",
            BENCH_NET,
            "-e",
            f"POSTGRES_PASSWORD={PG_PASS}",
            "-e",
            f"POSTGRES_DB={PG_DB}",
            IMAGES["postgres"],
            "-c",
            "max_connections=200",
            "-c",
            "max_locks_per_transaction=512",
        ]
    )
    for _ in range(60):
        r = subprocess.run(
            ["docker", "exec", PG_NAME, "pg_isready", "-U", PG_USER, "-d", PG_DB],
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
        )
        if r.returncode == 0:
            # Wait briefly for Postgres post-init restart to settle
            time.sleep(1.0)
            r2 = subprocess.run(
                ["docker", "exec", PG_NAME, "psql", "-U", PG_USER, "-d", PG_DB, "-tAq", "-c", "SELECT 1"],
                capture_output=True,
                text=True,
            )
            if r2.returncode == 0 and r2.stdout.strip() == "1":
                return
        time.sleep(0.5)
    raise RuntimeError("PostgreSQL container failed to become ready")


def psql_exec(sql: str) -> str:
    res = subprocess.run(
        ["docker", "exec", "-i", PG_NAME, "psql", "-U", PG_USER, "-d", PG_DB, "-v", "ON_ERROR_STOP=1", "-tAq"],
        input=sql,
        text=True,
        capture_output=True,
        check=True,
    )
    return res.stdout.strip()


def generate_sql_content(idx: int, schema_prefix: str = "") -> str:
    """Generate identical SQL workload to the 2021 benchmark.

    idx == 0: bootstrap table_for_inserts + sentinel row (-1).
    idx >= 1: every 10th migration (1, 11, 21, ...) creates table_K + 1 tracking row;
              the other 9 migrations insert 10 rows into table_K + 1 tracking row.
    """
    if idx == 0:
        return (
            f"CREATE TABLE {schema_prefix}table_for_inserts (\n"
            f"  col int\n"
            f");\n"
            f"INSERT INTO {schema_prefix}table_for_inserts VALUES (-1);\n"
        )
    zero_based = idx - 1
    table_num = (zero_based // 10) + 1
    if zero_based % 10 == 0:
        return (
            f"CREATE TABLE {schema_prefix}table_{table_num} (\n"
            f"  a int,\n"
            f"  b float,\n"
            f"  c varchar(100)\n"
            f");\n"
            f"INSERT INTO {schema_prefix}table_for_inserts VALUES ({zero_based});\n"
        )
    lines = [
        f"INSERT INTO {schema_prefix}table_{table_num} (a, b, c) VALUES ({zero_based * 10 + j}, {j}.5, 'val_{zero_based}_{j}');"
        for j in range(10)
    ]
    lines.append(f"INSERT INTO {schema_prefix}table_for_inserts VALUES ({zero_based});")
    return "\n".join(lines) + "\n"


def write_migrations_for_tool(
    tool: str,
    target_dir: pathlib.Path,
    start_idx: int,
    end_idx_inclusive: int,
    schema_prefix: str = "",
) -> None:
    """Write SQL files for indices [start_idx .. end_idx_inclusive] in tool's native format."""
    target_dir.mkdir(parents=True, exist_ok=True)
    for idx in range(start_idx, end_idx_inclusive + 1):
        sql = generate_sql_content(idx, schema_prefix=schema_prefix)
        num = idx + 1  # 1-based version number
        if tool == "migrator":
            fname = f"V{num:06d}__m{idx}.sql"
            content = sql
        elif tool == "flyway":
            fname = f"V{num:06d}__m{idx}.sql"
            content = sql
        elif tool == "liquibase":
            fname = f"V{num:06d}__m{idx}.sql"
            content = f"--liquibase formatted sql\n--changeset bench:{num}\n{sql}"
        elif tool == "golang-migrate":
            fname = f"{num:06d}_m{idx}.up.sql"
            content = sql
        elif tool == "atlas":
            fname = f"{num:06d}_m{idx}.sql"
            content = sql
        else:
            raise ValueError(f"Unknown tool: {tool}")
        (target_dir / fname).write_text(content, encoding="utf-8")


def verify_schema_counts(schema: str, expected_migrations_after_bootstrap: int) -> None:
    """Assert exact expected rows in table_for_inserts and table_* count in Postgres."""
    expected_rows = expected_migrations_after_bootstrap + 1  # +1 for bootstrap (-1)
    expected_tables = ((expected_migrations_after_bootstrap - 1) // 10) + 1 + 1  # table_1..K + table_for_inserts
    out = psql_exec(
        f"SELECT (SELECT count(distinct col) FROM {schema}.table_for_inserts), "
        f"(SELECT count(*) FROM information_schema.tables WHERE table_schema = '{schema}' AND table_name LIKE 'table_%');"
    )
    rows_str, tables_str = out.split("|")
    got_rows, got_tables = int(rows_str), int(tables_str)
    if got_rows != expected_rows or got_tables != expected_tables:
        raise RuntimeError(
            f"Verification failed for schema '{schema}': "
            f"rows={got_rows} (expected {expected_rows}), tables={got_tables} (expected {expected_tables})"
        )


def start_migrator_container(work_dir: pathlib.Path, single_dirs: List[str], tenant_dirs: List[str]) -> None:
    subprocess.run(["docker", "rm", "-f", MIGRATOR_CTR], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    cfg = [
        "baseLocation: /data/migrations",
        "driver: postgres",
        f'dataSource: "user={PG_USER} password={PG_PASS} dbname={PG_DB} host={PG_NAME} port=5432 sslmode=disable"',
        "singleMigrations:",
    ]
    for s in single_dirs:
        cfg.append(f"  - {s}")
    if tenant_dirs:
        cfg.append("tenantMigrations:")
        for t in tenant_dirs:
            cfg.append(f"  - {t}")
        cfg.append('schemaPlaceHolder: ":tenant"')
    cfg.append("port: 8888")
    cfg.append("logLevel: ERROR")
    (work_dir / "migrator.yaml").write_text("\n".join(cfg) + "\n", encoding="utf-8")

    run(
        [
            "docker",
            "run",
            "-d",
            "--name",
            MIGRATOR_CTR,
            "--network",
            BENCH_NET,
            "-p",
            f"{MIGRATOR_PORT}:8888",
            "-v",
            f"{work_dir}:/data",
            IMAGES["migrator"],
            "-configFile=/data/migrator.yaml",
        ]
    )
    for _ in range(40):
        try:
            with urllib.request.urlopen(f"http://127.0.0.1:{MIGRATOR_PORT}/health", timeout=2) as resp:
                if resp.status == 200:
                    return
        except Exception:  # noqa: BLE001
            time.sleep(0.25)
    logs = run(["docker", "logs", MIGRATOR_CTR], check=False).stdout
    raise RuntimeError(f"migrator container did not become healthy:\n{logs}")


def call_migrator_create_version(version_name: str) -> Tuple[float, float, Dict[str, Any]]:
    payload = json.dumps(
        {
            "query": (
                "mutation CreateVersion($input: VersionInput!) { "
                "createVersion(input: $input) { "
                "version { id name } "
                "summary { startedAt duration tenants migrationsGrandTotal scriptsGrandTotal } "
                "} }"
            ),
            "operationName": "CreateVersion",
            "variables": {"input": {"versionName": version_name}},
        }
    ).encode("utf-8")
    req = urllib.request.Request(
        f"http://127.0.0.1:{MIGRATOR_PORT}/v2/service",
        data=payload,
        headers={"Content-Type": "application/json"},
    )

    stop_ev = threading.Event()
    mem_box: Dict[str, float] = {"peak_mib": 0.0}
    sampler = threading.Thread(target=sample_container_peak_mib, args=(MIGRATOR_CTR, stop_ev, mem_box), daemon=True)
    sampler.start()

    t0 = time.perf_counter()
    with urllib.request.urlopen(req, timeout=3600) as resp:
        body = json.loads(resp.read().decode("utf-8"))
    elapsed = time.perf_counter() - t0

    stop_ev.set()
    sampler.join(timeout=2.0)

    if body.get("errors"):
        raise RuntimeError(f"migrator GraphQL error: {body['errors']}")
    cg_peak = read_cgroup_peak_mib(MIGRATOR_CTR)
    peak_mib = max(mem_box["peak_mib"], cg_peak)
    return round(elapsed, 2), round(peak_mib, 1), body["data"]["createVersion"]["summary"]


def run_cli_tool_once(tool: str, work_dir: pathlib.Path, schema: str = "public") -> Tuple[float, float]:
    """Run one migration pass for a CLI tool against `schema` on the fresh Postgres container."""
    peak_tail = '; rc=$?; echo "__CGROUP_PEAK__=$(cat /sys/fs/cgroup/memory.peak 2>/dev/null || echo 0)"; exit $rc'

    if tool == "golang-migrate":
        dsn = f"postgres://{PG_USER}:{PG_PASS}@{PG_NAME}:5432/{PG_DB}?sslmode=disable&search_path={schema}"
        cmd = f'migrate -path=/migrations -database="{dsn}" up{peak_tail}'
        sec, mem, _ = run_detached_timed_container(
            "bench-cli",
            ["--network", BENCH_NET, "-v", f"{work_dir}/sql:/migrations:ro", IMAGES["golang-migrate-bench"], "sh", "-c", cmd],
        )
        return sec, mem

    if tool == "atlas":
        run(
            [
                "docker",
                "run",
                "--rm",
                "-v",
                f"{work_dir}/sql:/migrations",
                IMAGES["atlas"],
                "migrate",
                "hash",
                "--dir",
                "file:///migrations",
            ]
        )
        dsn = f"postgres://{PG_USER}:{PG_PASS}@{PG_NAME}:5432/{PG_DB}?sslmode=disable&search_path={schema}"
        cmd = f'atlas migrate apply --dir file:///migrations --url "{dsn}"{peak_tail}'
        sec, mem, _ = run_detached_timed_container(
            "bench-cli",
            ["--network", BENCH_NET, "-v", f"{work_dir}/sql:/migrations:ro", IMAGES["atlas-bench"], "sh", "-c", cmd],
        )
        return sec, mem

    if tool == "flyway":
        cmd = (
            f"flyway -url=jdbc:postgresql://{PG_NAME}:5432/{PG_DB} "
            f"-user={PG_USER} -password={PG_PASS} "
            f"-locations=filesystem:/flyway/sql -schemas={schema} -defaultSchema={schema} "
            f"-connectRetries=3 -outputType=json migrate{peak_tail}"
        )
        sec, mem, _ = run_detached_timed_container(
            "bench-cli",
            ["--network", BENCH_NET, "--entrypoint", "sh", "-v", f"{work_dir}/sql:/flyway/sql:ro", IMAGES["flyway"], "-c", cmd],
        )
        return sec, mem

    if tool == "liquibase":
        changelog = (
            '<?xml version="1.0" encoding="UTF-8"?>\n'
            '<databaseChangeLog\n'
            '    xmlns="http://www.liquibase.org/xml/ns/dbchangelog"\n'
            '    xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance"\n'
            '    xsi:schemaLocation="http://www.liquibase.org/xml/ns/dbchangelog\n'
            '    http://www.liquibase.org/xml/ns/dbchangelog/dbchangelog-latest.xsd">\n'
            '    <includeAll path="sql" relativeToChangelogFile="true"/>\n'
            '</databaseChangeLog>\n'
        )
        (work_dir / "changelog.xml").write_text(changelog, encoding="utf-8")
        cmd = (
            f"liquibase --changelog-file=changelog.xml --search-path=/liquibase/changelog "
            f"--url=jdbc:postgresql://{PG_NAME}:5432/{PG_DB} "
            f"--username={PG_USER} --password={PG_PASS} "
            f"--default-schema-name={schema} --liquibase-schema-name={schema} "
            f"--log-level=WARNING update{peak_tail}"
        )
        sec, mem, _ = run_detached_timed_container(
            "bench-cli",
            ["--network", BENCH_NET, "--entrypoint", "sh", "-v", f"{work_dir}:/liquibase/changelog:ro", IMAGES["liquibase-bench"], "-c", cmd],
        )
        return sec, mem

    raise ValueError(f"Unsupported CLI tool: {tool}")


def run_single_schema_suite(tools: List[str], count: int) -> List[Dict[str, Any]]:
    """Run Phase 1 (0 -> count) and Phase 2 (count -> 2*count) for each selected tool."""
    print(f"\n=== Suite A: Single-Schema Comparison (Phase 1: 0 -> {count}, Phase 2: {count} -> {2 * count}) ===")
    results: List[Dict[str, Any]] = []
    # Note: index 0 is bootstrap, indices 1..count-1 give `count` total files in Phase 1,
    # and indices count..2*count-1 give `count` additional files in Phase 2 (2*count total).
    p1_end = count - 1
    p2_end = (2 * count) - 1

    for tool in tools:
        print(f"\n--- Running {tool} ({count} + {count} migrations) ---")
        start_fresh_postgres()
        tmp = pathlib.Path(tempfile.mkdtemp(prefix=f"bench-{tool}-"))
        try:
            if tool == "migrator":
                mig_dir = tmp / "migrations" / "public"
                write_migrations_for_tool("migrator", mig_dir, 0, p1_end, schema_prefix="public.")
                start_migrator_container(tmp, single_dirs=["public"], tenant_dirs=[])
                t1, m1, s1 = call_migrator_create_version("bench-v1")
                verify_schema_counts("public", p1_end)
                print(f"  Phase 1 (0 -> {count}): {t1}s | peak {m1} MiB | summary={s1}")

                write_migrations_for_tool("migrator", mig_dir, count, p2_end, schema_prefix="public.")
                t2, m2, s2 = call_migrator_create_version("bench-v2")
                verify_schema_counts("public", p2_end)
                print(f"  Phase 2 ({count} -> {2 * count}): {t2}s | peak {m2} MiB | summary={s2}")
                subprocess.run(["docker", "rm", "-f", MIGRATOR_CTR], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
            else:
                sql_dir = tmp / "sql"
                write_migrations_for_tool(tool, sql_dir, 0, p1_end, schema_prefix="")
                t1, m1 = run_cli_tool_once(tool, tmp, schema="public")
                verify_schema_counts("public", p1_end)
                print(f"  Phase 1 (0 -> {count}): {t1}s | peak {m1} MiB")

                write_migrations_for_tool(tool, sql_dir, count, p2_end, schema_prefix="")
                t2, m2 = run_cli_tool_once(tool, tmp, schema="public")
                verify_schema_counts("public", p2_end)
                print(f"  Phase 2 ({count} -> {2 * count}): {t2}s | peak {m2} MiB")

            results.append(
                {
                    "tool": tool,
                    "phase1_range": f"0 - {count}",
                    "phase1_sec": t1,
                    "phase1_mem_mib": m1,
                    "phase2_range": f"{count} - {2 * count}",
                    "phase2_sec": t2,
                    "phase2_mem_mib": m2,
                }
            )
        finally:
            shutil.rmtree(tmp, ignore_errors=True)
    return results


def create_tenants_in_postgres(num_tenants: int, register_in_migrator: bool) -> List[str]:
    tenants = [f"tenant_{i:04d}" for i in range(1, num_tenants + 1)]
    stmts = [f"CREATE SCHEMA IF NOT EXISTS {t};" for t in tenants]
    if register_in_migrator:
        stmts.append("CREATE SCHEMA IF NOT EXISTS migrator;")
        stmts.append(
            "CREATE TABLE IF NOT EXISTS migrator.migrator_tenants "
            "(id serial primary key, name varchar(200) not null);"
        )
        values = ", ".join(f"('{t}')" for t in tenants)
        stmts.append(f"INSERT INTO migrator.migrator_tenants (name) VALUES {values};")
    psql_exec("\n".join(stmts))
    return tenants


def run_multi_tenant_comparison(tools: List[str], num_tenants: int, migrations_per_phase: int) -> List[Dict[str, Any]]:
    """Compare migrator native multi-tenancy vs looping single-schema tools across N tenant schemas."""
    total_p1 = num_tenants * migrations_per_phase
    total_p2 = total_p1 * 2
    print(
        f"\n=== Suite B: Multi-Tenant Comparison ({num_tenants} tenants x {migrations_per_phase} migrations = "
        f"{total_p1} per phase) ==="
    )
    results: List[Dict[str, Any]] = []
    p1_end = migrations_per_phase - 1
    p2_end = (2 * migrations_per_phase) - 1

    for tool in tools:
        print(f"\n--- Multi-tenant {tool} ({num_tenants} tenants x {migrations_per_phase} + {migrations_per_phase}) ---")
        start_fresh_postgres()
        tmp = pathlib.Path(tempfile.mkdtemp(prefix=f"bench-mt-{tool}-"))
        try:
            if tool == "migrator":
                # Keep one minimal public migration (required by singleMigrations min=1)
                pub_dir = tmp / "migrations" / "public"
                pub_dir.mkdir(parents=True, exist_ok=True)
                (pub_dir / "V000001__init.sql").write_text(
                    "CREATE TABLE IF NOT EXISTS public.bench_meta (id int);\n", encoding="utf-8"
                )
                ten_dir = tmp / "migrations" / "tenants"
                write_migrations_for_tool("migrator", ten_dir, 0, p1_end, schema_prefix=":tenant.")
                # Start migrator first so init() creates migrator_tenants, then insert tenants
                start_migrator_container(tmp, single_dirs=["public"], tenant_dirs=["tenants"])
                tenants = create_tenants_in_postgres(num_tenants, register_in_migrator=True)

                t1, m1, _ = call_migrator_create_version("mt-v1")
                verify_schema_counts(tenants[0], p1_end)
                verify_schema_counts(tenants[-1], p1_end)
                print(f"  Phase 1 (0 -> {total_p1}): {t1}s | peak {m1} MiB (1 API call)")

                write_migrations_for_tool("migrator", ten_dir, migrations_per_phase, p2_end, schema_prefix=":tenant.")
                t2, m2, _ = call_migrator_create_version("mt-v2")
                verify_schema_counts(tenants[0], p2_end)
                verify_schema_counts(tenants[-1], p2_end)
                print(f"  Phase 2 ({total_p1} -> {total_p2}): {t2}s | peak {m2} MiB (1 API call)")
                subprocess.run(["docker", "rm", "-f", MIGRATOR_CTR], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
            else:
                tenants = create_tenants_in_postgres(num_tenants, register_in_migrator=False)
                sql_dir = tmp / "sql"
                write_migrations_for_tool(tool, sql_dir, 0, p1_end, schema_prefix="")
                t1_total, m1_peak = run_cli_loop_in_single_container(tool, tmp, tenants)
                verify_schema_counts(tenants[0], p1_end)
                verify_schema_counts(tenants[-1], p1_end)
                print(f"  Phase 1 (0 -> {total_p1}): {t1_total}s | peak {m1_peak} MiB ({num_tenants} schema runs)")

                write_migrations_for_tool(tool, sql_dir, migrations_per_phase, p2_end, schema_prefix="")
                t2_total, m2_peak = run_cli_loop_in_single_container(tool, tmp, tenants)
                verify_schema_counts(tenants[0], p2_end)
                verify_schema_counts(tenants[-1], p2_end)
                print(f"  Phase 2 ({total_p1} -> {total_p2}): {t2_total}s | peak {m2_peak} MiB ({num_tenants} schema runs)")
                t1, m1, t2, m2 = t1_total, m1_peak, t2_total, m2_peak

            results.append(
                {
                    "tool": tool,
                    "tenants": num_tenants,
                    "migrations_per_phase": migrations_per_phase,
                    "phase1_total": total_p1,
                    "phase1_sec": t1,
                    "phase1_mem_mib": m1,
                    "phase2_total": total_p2,
                    "phase2_sec": t2,
                    "phase2_mem_mib": m2,
                }
            )
        finally:
            shutil.rmtree(tmp, ignore_errors=True)
    return results


def run_cli_loop_in_single_container(tool: str, work_dir: pathlib.Path, tenants: List[str]) -> Tuple[float, float]:
    """Run a fair per-schema shell loop inside ONE container (no per-tenant docker run overhead!)."""
    tenants_csv = " ".join(tenants)
    peak_tail = '; rc=$?; echo "__CGROUP_PEAK__=$(cat /sys/fs/cgroup/memory.peak 2>/dev/null || echo 0)"; exit $rc'

    if tool == "golang-migrate":
        script = (
            f"set -e; for s in {tenants_csv}; do "
            f'migrate -path=/migrations -database="postgres://{PG_USER}:{PG_PASS}@{PG_NAME}:5432/{PG_DB}?sslmode=disable&search_path=$s" up >/dev/null 2>&1; '
            f"done{peak_tail}"
        )
        sec, mem, _ = run_detached_timed_container(
            "bench-cli",
            ["--network", BENCH_NET, "-v", f"{work_dir}/sql:/migrations:ro", IMAGES["golang-migrate-bench"], "sh", "-c", script],
        )
        return sec, mem

    if tool == "atlas":
        run(
            [
                "docker",
                "run",
                "--rm",
                "-v",
                f"{work_dir}/sql:/migrations",
                IMAGES["atlas"],
                "migrate",
                "hash",
                "--dir",
                "file:///migrations",
            ]
        )
        script = (
            f"set -e; for s in {tenants_csv}; do "
            f'atlas migrate apply --dir file:///migrations --url "postgres://{PG_USER}:{PG_PASS}@{PG_NAME}:5432/{PG_DB}?sslmode=disable&search_path=$s" >/dev/null; '
            f"done{peak_tail}"
        )
        sec, mem, _ = run_detached_timed_container(
            "bench-cli",
            ["--network", BENCH_NET, "-v", f"{work_dir}/sql:/migrations:ro", IMAGES["atlas-bench"], "sh", "-c", script],
        )
        return sec, mem

    if tool == "flyway":
        script = (
            f"set -e; for s in {tenants_csv}; do "
            f"flyway -url=jdbc:postgresql://{PG_NAME}:5432/{PG_DB} -user={PG_USER} -password={PG_PASS} "
            f"-locations=filesystem:/flyway/sql -schemas=$s -defaultSchema=$s -connectRetries=3 migrate >/dev/null; "
            f"done{peak_tail}"
        )
        sec, mem, _ = run_detached_timed_container(
            "bench-cli",
            ["--network", BENCH_NET, "--entrypoint", "sh", "-v", f"{work_dir}/sql:/flyway/sql:ro", IMAGES["flyway"], "-c", script],
        )
        return sec, mem

    if tool == "liquibase":
        changelog = (
            '<?xml version="1.0" encoding="UTF-8"?>\n'
            '<databaseChangeLog\n'
            '    xmlns="http://www.liquibase.org/xml/ns/dbchangelog"\n'
            '    xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance"\n'
            '    xsi:schemaLocation="http://www.liquibase.org/xml/ns/dbchangelog\n'
            '    http://www.liquibase.org/xml/ns/dbchangelog/dbchangelog-latest.xsd">\n'
            '    <includeAll path="sql" relativeToChangelogFile="true"/>\n'
            '</databaseChangeLog>\n'
        )
        (work_dir / "changelog.xml").write_text(changelog, encoding="utf-8")
        script = (
            f"set -e; for s in {tenants_csv}; do "
            f"liquibase --changelog-file=changelog.xml --search-path=/liquibase/changelog "
            f"--url=jdbc:postgresql://{PG_NAME}:5432/{PG_DB} --username={PG_USER} --password={PG_PASS} "
            f"--default-schema-name=$s --liquibase-schema-name=$s --log-level=SEVERE update >/dev/null; "
            f"done{peak_tail}"
        )
        sec, mem, _ = run_detached_timed_container(
            "bench-cli",
            ["--network", BENCH_NET, "--entrypoint", "sh", "-v", f"{work_dir}:/liquibase/changelog:ro", IMAGES["liquibase-bench"], "-c", script],
        )
        return sec, mem

    raise ValueError(f"Unknown tool: {tool}")


def run_migrator_scale_simulation(num_tenants: int, migrations_per_version: int, versions: int) -> List[Dict[str, Any]]:
    """Run multi-version migrator scale simulation (matching 2021 1000x20 & 500x100 showcase)."""
    print(
        f"\n=== Suite C: migrator Scale Showcase ({num_tenants} tenants x {migrations_per_version} files x {versions} versions) ==="
    )
    start_fresh_postgres()
    tmp = pathlib.Path(tempfile.mkdtemp(prefix=f"bench-scale-{num_tenants}-"))
    rows: List[Dict[str, Any]] = []
    try:
        pub_dir = tmp / "migrations" / "public"
        pub_dir.mkdir(parents=True, exist_ok=True)
        (pub_dir / "V000001__init.sql").write_text(
            "CREATE TABLE IF NOT EXISTS public.bench_meta (id int);\n", encoding="utf-8"
        )
        ten_dir = tmp / "migrations" / "tenants"
        ten_dir.mkdir(parents=True, exist_ok=True)

        start_migrator_container(tmp, single_dirs=["public"], tenant_dirs=["tenants"])
        tenants = create_tenants_in_postgres(num_tenants, register_in_migrator=True)

        cumulative = 0
        next_idx = 0
        for v in range(1, versions + 1):
            # Version 1 includes bootstrap (idx 0) + migrations_per_version; subsequent versions add migrations_per_version
            batch = (migrations_per_version + 1) if v == 1 else migrations_per_version
            end_idx = next_idx + batch - 1
            write_migrations_for_tool("migrator", ten_dir, next_idx, end_idx, schema_prefix=":tenant.")
            t_sec, mem_mib, summary = call_migrator_create_version(f"scale-v{v}")
            applied = int(summary["migrationsGrandTotal"])
            before = cumulative
            cumulative += applied
            verify_schema_counts(tenants[0], end_idx)
            verify_schema_counts(tenants[-1], end_idx)
            print(f"  Version {v:2d} | {before:6d} -> {cumulative:6d} (+{applied}) | {t_sec:6.2f}s | peak {mem_mib:6.1f} MiB")
            rows.append(
                {
                    "version": v,
                    "before": before,
                    "after": cumulative,
                    "applied": applied,
                    "time_sec": t_sec,
                    "mem_mib": mem_mib,
                }
            )
            next_idx = end_idx + 1
    finally:
        subprocess.run(["docker", "rm", "-f", MIGRATOR_CTR], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        shutil.rmtree(tmp, ignore_errors=True)
    return rows


def collect_environment_metadata(build_migrator: bool) -> Dict[str, Any]:
    if build_migrator:
        print("Building migrator Docker image from local checkout...")
        run(["docker", "build", "-q", "-t", IMAGES["migrator"], str(REPO_ROOT)])
    ensure_helper_images()

    def get_ver(cmd: List[str]) -> str:
        r = subprocess.run(cmd, capture_output=True, text=True, check=False)
        out = (r.stdout + "\n" + r.stderr).strip()
        return out

    pg_ver = get_ver(["docker", "run", "--rm", IMAGES["postgres"], "postgres", "--version"]).splitlines()[0]
    fw_lines = [l for l in get_ver(["docker", "run", "--rm", IMAGES["flyway"], "--version"]).splitlines() if "Flyway" in l]
    lb_lines = [l for l in get_ver(["docker", "run", "--rm", IMAGES["liquibase"], "--version"]).splitlines() if "Liquibase Version" in l]
    at_lines = get_ver(["docker", "run", "--rm", IMAGES["atlas"], "version"]).splitlines()
    gm_ver = get_ver(["docker", "run", "--rm", IMAGES["golang-migrate"], "-version"]).splitlines()[0]
    docker_info = get_ver(["docker", "info", "--format", "{{.OperatingSystem}} | {{.Architecture}} | CPUs={{.NCPU}} | MemBytes={{.MemTotal}}"])
    git_sha = get_ver(["git", "-C", str(REPO_ROOT), "rev-parse", "--short", "HEAD"])
    cpu_brand = get_ver(["sysctl", "-n", "machdep.cpu.brand_string"]) if platform.system() == "Darwin" else platform.processor()

    return {
        "timestamp_utc": dt.datetime.now(dt.timezone.utc).isoformat(),
        "host_os": f"{platform.system()} {platform.release()} ({platform.machine()})",
        "host_cpu": cpu_brand,
        "docker_vm": docker_info,
        "versions": {
            "migrator_git_sha": git_sha,
            "postgres": pg_ver,
            "flyway": fw_lines[0] if fw_lines else "unknown",
            "liquibase": lb_lines[0] if lb_lines else "unknown",
            "atlas": at_lines[0] if at_lines else "unknown",
            "golang-migrate": gm_ver,
        },
        "images": IMAGES,
    }


def main() -> int:
    sys.stdout.reconfigure(line_buffering=True)
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--suite", choices=["single", "multi-compare", "multi-scale", "all"], default="all")
    parser.add_argument("--tools", default=",".join(ALL_TOOLS), help="Comma-separated tools to benchmark")
    parser.add_argument("--single-count", type=int, default=10000, help="Migrations per phase for Suite A (default: 10000)")
    parser.add_argument("--multi-tenants", type=int, default=100, help="Tenant count for Suite B (default: 100)")
    parser.add_argument("--multi-count", type=int, default=10, help="Migrations per phase per tenant for Suite B (default: 10)")
    parser.add_argument("--scale-1000-versions", type=int, default=10, help="Versions for 1000x20 simulation (default: 10)")
    parser.add_argument("--scale-500-versions", type=int, default=5, help="Versions for 500x100 simulation (default: 5)")
    parser.add_argument("--skip-build", action="store_true", help="Reuse existing migrator-bench:local image")
    parser.add_argument("--json-out", help="Optional path to save full JSON benchmark report")
    args = parser.parse_args()

    tools = [t.strip() for t in args.tools.split(",") if t.strip()]
    for t in tools:
        if t not in ALL_TOOLS:
            raise SystemExit(f"Unsupported tool: {t}. Choose from: {', '.join(ALL_TOOLS)}")

    report: Dict[str, Any] = {}
    try:
        report["environment"] = collect_environment_metadata(build_migrator=not args.skip_build)
        print("Environment:", json.dumps(report["environment"], indent=2))

        if args.suite in ("single", "all"):
            report["single_schema"] = run_single_schema_suite(tools, args.single_count)

        if args.suite in ("multi-compare", "all"):
            report["multi_tenant_comparison"] = run_multi_tenant_comparison(
                tools, args.multi_tenants, args.multi_count
            )

        if args.suite in ("multi-scale", "all"):
            report["migrator_scale_1000x20"] = run_migrator_scale_simulation(1000, 20, args.scale_1000_versions)
            report["migrator_scale_500x100"] = run_migrator_scale_simulation(500, 100, args.scale_500_versions)
    finally:
        cleanup_all()

    if args.json_out:
        pathlib.Path(args.json_out).write_text(json.dumps(report, indent=2), encoding="utf-8")
        print(f"\nSaved full JSON report to {args.json_out}")
    else:
        print("\n=== JSON SUMMARY ===")
        print(json.dumps(report, indent=2))
    return 0


if __name__ == "__main__":
    sys.exit(main())
