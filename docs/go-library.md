# Go Library (`pkg/migrator`)

Embed migrator directly inside any Go application using `github.com/lukaszbudnik/migrator/v5/pkg/migrator` — including migrations compiled right into your binary via `//go:embed` and `migrator.WithFS(...)`.

---

## Install

```bash
go get github.com/lukaszbudnik/migrator/v5@v5.0.0

# Or track main before a tag is cut:
# go get github.com/lukaszbudnik/migrator/v5@main
```

### Versioning & API stability

Migrator uses a single Semantic Versioning tag (starting at `v5.0.0`, continuing the pre-2020 `v1.0`–`v4.2` lineage) across Docker images, GitHub Releases, and Go modules. The root `go.mod` declares `module github.com/lukaszbudnik/migrator/v5`, satisfying Go Semantic Import Versioning 1:1 with zero version-mapping tables.

- **Public stability contract:** Exported symbols in `pkg/migrator` (see `pkg/migrator/doc.go`) follow SemVer guarantees; minor and patch releases keep `/v5` unchanged.
- **Internal packages:** `db`, `coordinator`, `loader`, `data`, `server`, `notifications`, `common`, and `types` are excluded from public Go API stability guarantees. See [UPGRADING.md](../UPGRADING.md#internal-go-api-breaking-changes-v500) if you imported internal packages before `v5.0.0`.

---

## Embedded migrations example (`//go:embed`)

```go
package main

import (
	"context"
	"embed"
	"os"

	"github.com/lukaszbudnik/migrator/v5/pkg/migrator"
)

//go:embed migrations
var migrationsFS embed.FS

func runMigrations(ctx context.Context, versionSHA string) error {
	cfg := &migrator.Config{
		BaseLocation:     "migrations",
		Driver:           "postgres",
		DataSource:       os.Getenv("DATABASE_URL"),
		SingleMigrations: []string{"ref"},
		TenantMigrations: []string{"tenants"},
	}

	m, err := migrator.New(ctx, cfg, migrator.WithFS(migrationsFS))
	if err != nil {
		return err
	}
	defer m.Close()

	if _, err := m.Apply(ctx, migrator.ApplyOptions{VersionName: versionSHA}); err != nil {
		return err
	}
	_, err = m.Status(ctx, nil)
	return err
}
```

See [examples/embed](../examples/embed) for a complete runnable project (`go test -v ./examples/embed`).

---

## API highlights

- **Full `Service` interface:** `Apply`, `Undo`, `CreateTenant`, `Status`, `Pending`, `Validate`, `Tenants`, `Versions`, `VersionByID`, `DBMigrationByID`, `SourceMigrations`, `SourceMigrationByFile`, `HealthCheck`, and idempotent `Close`. See [undo.md](undo.md) for `UndoOptions` (`TargetVersion` inclusive semantics and `ContinueOnError` recovery mode).
- **Concurrency & context safety:** `*Migrator` is safe for concurrent use across goroutines — read-only queries run concurrently while `Apply` and `CreateTenant` serialize up to `Config.LockTimeout`. `New(ctx, ...)` never stores `ctx`; every method propagates its own per-call `ctx`.
- **Partial results on failure:** Under `onTenantFailure: stop` in granular SQL modes (`tenant` / `migration`) or MongoDB, a mid-run failure returns both partial `*CreateResults` and a non-nil `error` without incrementing success metrics or triggering success webhooks.
- **Config helpers:** `LoadConfigFile(path)` and `LoadConfigBytes(data)` reuse migrator's YAML schema, validation, and `${ENV}` substitution.
- **Functional options:** `WithFS(fs.FS)` (for `embed.FS`, `os.DirFS`, `fstest.MapFS`) and `WithMetrics(...)`.
- **Typed sentinel errors (match with `errors.Is`):**
  - `ErrLockTimeout`
  - `ErrLockAlreadyHeld`
  - `ErrChecksumMismatch`
  - `ErrInvalidConfig`
  - `ErrUnsupportedDriver`
  - `ErrInvalidSchemaName`
  - `ErrNotFound`
  - `ErrInvalidAction`
  - `ErrClosed`
  - `ErrMissingUndoMigration`
