package migrator

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/lukaszbudnik/migrator/config"
	"github.com/lukaszbudnik/migrator/coordinator"
	"github.com/lukaszbudnik/migrator/db"
	"github.com/lukaszbudnik/migrator/loader"
	"github.com/lukaszbudnik/migrator/notifications"
)

// Migrator is the embeddable multi-tenant database migration client.
type Migrator struct {
	mu     sync.RWMutex
	coord  coordinator.Coordinator
	closed bool
}

var _ Service = (*Migrator)(nil)

func cloneConfig(src *Config) Config {
	dst := *src
	if src.SingleMigrations != nil {
		dst.SingleMigrations = append([]string(nil), src.SingleMigrations...)
	}
	if src.TenantMigrations != nil {
		dst.TenantMigrations = append([]string(nil), src.TenantMigrations...)
	}
	if src.SingleScripts != nil {
		dst.SingleScripts = append([]string(nil), src.SingleScripts...)
	}
	if src.TenantScripts != nil {
		dst.TenantScripts = append([]string(nil), src.TenantScripts...)
	}
	if src.WebHookHeaders != nil {
		dst.WebHookHeaders = append([]string(nil), src.WebHookHeaders...)
	}
	if src.ValidateCheckSums != nil {
		v := *src.ValidateCheckSums
		dst.ValidateCheckSums = &v
	}
	return dst
}

func validateConfig(cfg *Config) error {
	if strings.TrimSpace(cfg.BaseLocation) == "" {
		return fmt.Errorf("%w: baseLocation is required", ErrInvalidConfig)
	}
	if strings.TrimSpace(cfg.Driver) == "" {
		return fmt.Errorf("%w: driver is required", ErrInvalidConfig)
	}
	if strings.TrimSpace(cfg.DataSource) == "" {
		return fmt.Errorf("%w: dataSource is required", ErrInvalidConfig)
	}
	if len(cfg.SingleMigrations) == 0 {
		return fmt.Errorf("%w: singleMigrations must contain at least one directory", ErrInvalidConfig)
	}
	if cfg.LogLevel != "" && cfg.LogLevel != "DEBUG" && cfg.LogLevel != "INFO" && cfg.LogLevel != "ERROR" && cfg.LogLevel != "PANIC" {
		return fmt.Errorf("%w: invalid logLevel %q", ErrInvalidConfig, cfg.LogLevel)
	}
	if strings.TrimSpace(cfg.LockTimeout) != "" {
		if d, err := time.ParseDuration(strings.TrimSpace(cfg.LockTimeout)); err != nil || d <= 0 {
			return fmt.Errorf("%w: invalid lockTimeout %q: must be a positive duration", ErrInvalidConfig, cfg.LockTimeout)
		}
	}
	if m := strings.ToLower(strings.TrimSpace(cfg.TransactionMode)); m != "" &&
		m != config.TransactionModeVersion && m != config.TransactionModeTenant && m != config.TransactionModeMigration {
		return fmt.Errorf("%w: invalid transactionMode %q: must be one of version, tenant, migration", ErrInvalidConfig, cfg.TransactionMode)
	}
	if p := strings.ToLower(strings.TrimSpace(cfg.OnTenantFailure)); p != "" &&
		p != config.OnTenantFailureStop && p != config.OnTenantFailureContinue {
		return fmt.Errorf("%w: invalid onTenantFailure %q: must be one of stop, continue", ErrInvalidConfig, cfg.OnTenantFailure)
	}
	if cfg.TenantConcurrency < 0 {
		return fmt.Errorf("%w: tenantConcurrency must be >= 0", ErrInvalidConfig)
	}
	return nil
}

// New constructs a Migrator instance from cfg and optional functional options.
func New(ctx context.Context, cfg *Config, opts ...Option) (*Migrator, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if cfg == nil {
		return nil, fmt.Errorf("%w: config must not be nil", ErrInvalidConfig)
	}

	var o options
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}

	if o.fsysSet && o.fsys == nil {
		return nil, fmt.Errorf("%w: migration fs.FS must not be nil", ErrInvalidConfig)
	}

	cfgCopy := cloneConfig(cfg)
	if o.fsys != nil && strings.TrimSpace(cfgCopy.BaseLocation) == "" {
		cfgCopy.BaseLocation = "."
	}

	if err := validateConfig(&cfgCopy); err != nil {
		return nil, err
	}

	connFactory := o.connectorFactory
	if connFactory == nil {
		connFactory = db.New
	}

	ldrFactory := o.loaderFactory
	if ldrFactory == nil {
		if o.fsys != nil {
			fsys := o.fsys
			ldrFactory = func(lCtx context.Context, lCfg *Config) loader.Loader {
				return loader.NewFromFS(lCtx, lCfg, fsys)
			}
		} else {
			ldrFactory = loader.New
		}
	}

	notifierFactory := o.notifierFactory
	if notifierFactory == nil {
		notifierFactory = notifications.New
	}

	coord, err := coordinator.New(ctx, &cfgCopy, o.metrics, connFactory, ldrFactory, notifierFactory)
	if err != nil {
		return nil, err
	}

	return &Migrator{coord: coord}, nil
}

func (m *Migrator) begin(ctx context.Context) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	m.mu.RLock()
	if m.closed {
		m.mu.RUnlock()
		return ErrClosed
	}
	return nil
}

// Apply creates a new version and executes pending migrations and scripts (or sync/repair).
func (m *Migrator) Apply(ctx context.Context, opts ApplyOptions) (*CreateResults, error) {
	if err := m.begin(ctx); err != nil {
		return nil, err
	}
	defer m.mu.RUnlock()
	return m.coord.CreateVersion(opts.VersionName, opts.Action, opts.DryRun)
}

// CreateTenant provisions a new tenant schema/database, registers it, and applies tenant migrations and scripts.
func (m *Migrator) CreateTenant(ctx context.Context, tenant string, opts ApplyOptions) (*CreateResults, error) {
	if err := m.begin(ctx); err != nil {
		return nil, err
	}
	defer m.mu.RUnlock()
	return m.coord.CreateTenant(opts.VersionName, opts.Action, opts.DryRun, tenant)
}

// Status returns a read-only fleet-wide and per-tenant migration status overview.
func (m *Migrator) Status(ctx context.Context, tenant *string) (StatusOverview, error) {
	if err := m.begin(ctx); err != nil {
		return StatusOverview{}, err
	}
	defer m.mu.RUnlock()
	overview, err := m.coord.GetStatus(tenant)
	if err != nil {
		return StatusOverview{}, err
	}
	if overview.Tenants == nil {
		overview.Tenants = []TenantStatus{}
	}
	return overview, nil
}

// Pending returns migrations and scripts that would execute on the next Apply call.
func (m *Migrator) Pending(ctx context.Context, filters *PendingMigrationFilters) ([]PendingMigration, error) {
	if err := m.begin(ctx); err != nil {
		return nil, err
	}
	defer m.mu.RUnlock()
	pending, err := m.coord.GetPendingMigrations(filters)
	if err != nil {
		return nil, err
	}
	if pending == nil {
		pending = []PendingMigration{}
	}
	return pending, nil
}

// Validate checks stored migration checksums against the configured migration source.
func (m *Migrator) Validate(ctx context.Context) (ValidationResult, error) {
	if err := m.begin(ctx); err != nil {
		return ValidationResult{}, err
	}
	defer m.mu.RUnlock()
	valid, offending, err := m.coord.VerifySourceMigrationsCheckSums()
	if err != nil {
		return ValidationResult{}, err
	}
	if offending == nil {
		offending = []Migration{}
	}
	return ValidationResult{
		Valid:               valid,
		OffendingMigrations: offending,
	}, nil
}

// Tenants returns all registered tenants.
func (m *Migrator) Tenants(ctx context.Context) ([]Tenant, error) {
	if err := m.begin(ctx); err != nil {
		return nil, err
	}
	defer m.mu.RUnlock()
	return m.coord.GetTenants()
}

// Versions returns all versions, optionally filtered to versions containing file.
func (m *Migrator) Versions(ctx context.Context, file *string) ([]Version, error) {
	if err := m.begin(ctx); err != nil {
		return nil, err
	}
	defer m.mu.RUnlock()
	if file != nil {
		return m.coord.GetVersionsByFile(*file)
	}
	return m.coord.GetVersions()
}

// VersionByID returns a single version by ID.
func (m *Migrator) VersionByID(ctx context.Context, id int32) (*Version, error) {
	if err := m.begin(ctx); err != nil {
		return nil, err
	}
	defer m.mu.RUnlock()
	return m.coord.GetVersionByID(id)
}

// DBMigrationByID returns a single recorded DB migration by ID.
func (m *Migrator) DBMigrationByID(ctx context.Context, id int32) (*DBMigration, error) {
	if err := m.begin(ctx); err != nil {
		return nil, err
	}
	defer m.mu.RUnlock()
	return m.coord.GetDBMigrationByID(id)
}

// SourceMigrations returns source migrations matching optional filters.
func (m *Migrator) SourceMigrations(ctx context.Context, filters *SourceMigrationFilters) ([]Migration, error) {
	if err := m.begin(ctx); err != nil {
		return nil, err
	}
	defer m.mu.RUnlock()
	return m.coord.GetSourceMigrations(filters)
}

// SourceMigrationByFile returns a single source migration identified by its file path.
func (m *Migrator) SourceMigrationByFile(ctx context.Context, file string) (*Migration, error) {
	if err := m.begin(ctx); err != nil {
		return nil, err
	}
	defer m.mu.RUnlock()
	return m.coord.GetSourceMigrationByFile(file)
}

// HealthCheck verifies connectivity to both the database and the migration source.
func (m *Migrator) HealthCheck(ctx context.Context) HealthResponse {
	if err := m.begin(ctx); err != nil {
		return HealthResponse{
			Status: HealthStatusDown,
			Checks: []HealthChecks{{
				Name:   "Migrator",
				Status: HealthStatusDown,
				Data:   &HealthData{Details: err.Error()},
			}},
		}
	}
	defer m.mu.RUnlock()
	return m.coord.HealthCheck()
}

// Close releases underlying database connections and locks. It is idempotent.
func (m *Migrator) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil
	}
	m.closed = true
	if m.coord != nil {
		m.coord.Dispose()
	}
	return nil
}
