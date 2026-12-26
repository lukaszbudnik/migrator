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
// # Versioning & API Stability (Go Semantic Import Versioning)
//
// migrator uses a single Semantic Versioning tag (starting at v5.0.0,
// continuing the pre-CalVer v1.0–v4.2 lineage) for Docker images, GitHub
// Releases, and Go modules. The root go.mod declares:
//
//	module github.com/lukaszbudnik/migrator/v5
//
// Install with:
//
//	go get github.com/lukaszbudnik/migrator/v5@v5.0.0
//
// (Or @latest / @main before a tag is cut.)
//
// Because the module path matches the tag major version (/v5), Go modules,
// Docker Hub, GHCR, and GitHub Releases share a 1:1 tag with no separate
// version mapping table and no annual import-path churn. Minor and patch
// releases (v5.1.0, v5.1.1, ...) keep the /v5 path unchanged until an
// intentional breaking major release (v6.0.0). Stability guarantees within a
// major version cover only exported symbols in pkg/migrator (New, Migrator,
// Service, Option, WithFS, WithMetrics, Config, LoadConfigFile,
// LoadConfigBytes, ApplyOptions, UndoOptions, constants, Err* sentinels, and domain types).
// Internal packages (db, coordinator, loader, data, server, notifications,
// common, types) are excluded from stability guarantees.
//
// # Concurrency & Lifecycle
//
// A *Migrator is safe for concurrent use by multiple goroutines. Read-only
// methods (Status, Pending, Validate, Tenants, Versions, VersionByID,
// DBMigrationByID, SourceMigrations, SourceMigrationByFile, HealthCheck) run
// concurrently. Mutating calls (Apply, Undo, CreateTenant) serialize cleanly within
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
