# Prometheus Metrics

When running in server mode (`migrator` / `migrator serve`), migrator exposes Prometheus metrics at `GET /metrics` (or `<pathPrefix>/metrics` if `pathPrefix` is set).

If you embed migrator as a Go library (`pkg/migrator`), pass `migrator.WithMetrics(...)` to record the same domain metrics into your application's registry — see [go-library.md](go-library.md).

---

## Migrator domain metrics

| Metric | Type | Description |
| --- | --- | --- |
| `migrator_gin_tenants_created` | Counter | Total number of tenants created |
| `migrator_gin_versions_created` | Counter | Total number of DB versions created |
| `migrator_gin_migrations_applied{type="single_migrations"}` | Counter | Single-schema migrations applied |
| `migrator_gin_migrations_applied{type="single_scripts"}` | Counter | Single-schema repeatable scripts applied |
| `migrator_gin_migrations_applied{type="tenant_migrations_total"}` | Counter | Total tenant migrations applied across all tenants |
| `migrator_gin_migrations_applied{type="tenant_scripts_total"}` | Counter | Total tenant scripts applied across all tenants |
| `migrator_gin_pending_migrations` | Gauge | Current pending non-script migrations across all schemas |
| `migrator_gin_tenants_out_of_date` | Gauge | Current tenants with pending migrations, checksum mismatches, or unresolved failures |
| `migrator_gin_tenants_failed` | Gauge | Current tenants with unresolved migration failures |

> **Tip:** The three fleet-health gauges (`migrator_gin_pending_migrations`, `migrator_gin_tenants_out_of_date`, and `migrator_gin_tenants_failed`) refresh automatically on `status` queries and after version/tenant runs — ideal for Prometheus alerting rules on tenant drift or partial failures.

---

## HTTP & Go runtime metrics

| Metric prefix | Description |
| --- | --- |
| `migrator_gin_request_*` | Gin HTTP request counts and sizes |
| `migrator_gin_response_*` | Gin HTTP response durations and status codes |
| `go_gc_*` | Go garbage collection statistics |
| `go_memstats_*` | Go memory allocator statistics |
| `process_*` | OS process CPU, memory, and file descriptor metrics |
