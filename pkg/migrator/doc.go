// Package migrator provides an embeddable, concurrency-safe multi-tenant
// database migration client for PostgreSQL, MySQL, MS SQL Server, and MongoDB.
//
// # Quickstart (//go:embed)
//
//	//go:embed migrations
//	var migrationsFS embed.FS
//
//	cfg := &migrator.Config{
//		BaseLocation:     "migrations",
//		Driver:           "postgres",
//		DataSource:       os.Getenv("DATABASE_URL"),
//		SingleMigrations: []string{"ref"},
//		TenantMigrations: []string{"tenants"},
//	}
//
//	m, err := migrator.New(ctx, cfg, migrator.WithFS(migrationsFS))
//	if err != nil {
//		return err
//	}
//	defer m.Close()
//
//	res, err := m.Apply(ctx, migrator.ApplyOptions{VersionName: sha})
//	if err != nil {
//		return err
//	}
//
// # Versioning & API Stability (Go SemVer vs. Docker CalVer)
//
// This package follows Semantic Versioning 2.0.0 and Go Semantic Import
// Versioning (SIV). The root go.mod declares module
// github.com/lukaszbudnik/migrator (v0/v1 module path without a /vN suffix).
//
// Standalone server and Docker image releases use CalVer tags (for example
// v2026.1.0 and v2027.0.1). Because CalVer major numbers are not valid Go
// Semantic Import Versions for a module path without /vN, Go callers should
// NOT use CalVer tags with go get. Instead:
//   - Pin the latest commit on main: go get github.com/lukaszbudnik/migrator/pkg/migrator@main
//   - Or pin a specific commit SHA: go get github.com/lukaszbudnik/migrator/pkg/migrator@<commit-sha>
//   - Or use a Go-compatible SemVer tag (v1.x.y, e.g. @v1.0.0) once published.
//
// Any future breaking change to the exported pkg/migrator API will increment
// the Go module path to /v2. Only exported symbols in pkg/migrator (New,
// Migrator, Service, Option, WithFS, WithMetrics, Config, LoadConfigFile,
// LoadConfigBytes, ApplyOptions, constants, Err* sentinels, and domain types)
// are covered by this stability guarantee; internal packages (db, coordinator,
// loader, data, server, notifications, common, types) are excluded.
//
// # Concurrency & Lifecycle
//
// A *Migrator is safe for concurrent use by multiple goroutines. Read-only
// methods (Status, Pending, Validate, Tenants, Versions, VersionByID,
// DBMigrationByID, SourceMigrations, SourceMigrationByFile, HealthCheck) run
// concurrently. Mutating calls (Apply, CreateTenant) serialize cleanly within
// the same *Migrator, waiting up to Config.LockTimeout and honoring per-call
// context cancellation. Close drains in-flight calls, releases held locks and
// connection pools, and is idempotent; calls after Close return ErrClosed.
//
// # Context Propagation
//
// New(ctx, ...) checks ctx only during construction and never stores it on
// the Migrator or its underlying connector, loader, or notifier. Every Service
// method propagates its own per-call ctx down to database queries, lock waits,
// migration loaders, and webhook requests.
//
// # Partial Results on Failure
//
// Under onTenantFailure=stop in granular SQL transaction modes (tenant or
// migration) or MongoDB, a mid-run failure returns BOTH a non-nil partial
// *CreateResults (reflecting completed and failed items) AND a non-nil error.
// Failed runs do not increment success counters or emit success webhooks.
package migrator
