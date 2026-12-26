package migrator

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/lukaszbudnik/migrator/v5/common"
	"github.com/lukaszbudnik/migrator/v5/coordinator"
	"github.com/lukaszbudnik/migrator/v5/db"
	"github.com/lukaszbudnik/migrator/v5/loader"
	"github.com/lukaszbudnik/migrator/v5/notifications"
)

// Migrator is the embeddable, concurrency-safe multi-tenant database migration client.
type Migrator struct {
	mu          sync.RWMutex
	writeMu     chan struct{}
	closing     chan struct{}
	closeOnce   sync.Once
	lockTimeout time.Duration
	coord       coordinator.Coordinator
	closed      bool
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

// New constructs a Migrator instance from cfg and optional functional options.
// ctx is checked only during construction and is never retained; each Service
// method propagates its own per-call context.
func New(ctx context.Context, cfg *Config, opts ...Option) (*Migrator, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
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
	if o.fsysSet && o.loaderFactory != nil {
		return nil, fmt.Errorf("%w: WithFS and custom loader factory cannot both be set", ErrInvalidConfig)
	}

	cfgCopy := cloneConfig(cfg)
	if o.fsys != nil && strings.TrimSpace(cfgCopy.BaseLocation) == "" {
		cfgCopy.BaseLocation = "."
	}

	cfgForValidation := cfgCopy
	if o.loaderFactory != nil && strings.TrimSpace(cfgForValidation.BaseLocation) == "" {
		cfgForValidation.BaseLocation = "."
	}
	if err := cfgForValidation.Validate(); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidConfig, err)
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

	// Pass context.Background() so a bounded startup ctx never poisons subsequent calls.
	coord, err := coordinator.New(context.Background(), &cfgCopy, o.metrics, connFactory, ldrFactory, notifierFactory)
	if err != nil {
		return nil, err
	}

	writeMu := make(chan struct{}, 1)
	writeMu <- struct{}{}

	return &Migrator{
		writeMu:     writeMu,
		closing:     make(chan struct{}),
		lockTimeout: cfgCopy.GetLockTimeout(),
		coord:       coord,
	}, nil
}

func (m *Migrator) begin(ctx context.Context) (context.Context, error) {
	ctx = common.NormalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case <-m.closing:
		return nil, ErrClosed
	default:
	}
	m.mu.RLock()
	if m.closed {
		m.mu.RUnlock()
		return nil, ErrClosed
	}
	return ctx, nil
}

func (m *Migrator) beginWrite(ctx context.Context) (context.Context, func(), error) {
	ctx = common.NormalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	select {
	case <-m.closing:
		return nil, nil, ErrClosed
	default:
	}

	deadline := time.Now().Add(m.lockTimeout)
	if err := m.acquireWriteSlot(ctx, deadline); err != nil {
		return nil, nil, err
	}

	select {
	case <-m.closing:
		m.releaseWriteSlot()
		return nil, nil, ErrClosed
	default:
	}

	m.mu.RLock()
	if m.closed {
		m.mu.RUnlock()
		m.releaseWriteSlot()
		return nil, nil, ErrClosed
	}

	ctx = context.WithValue(ctx, common.LockDeadlineKey{}, deadline)
	release := func() {
		m.mu.RUnlock()
		m.releaseWriteSlot()
	}
	return ctx, release, nil
}

func (m *Migrator) acquireWriteSlot(ctx context.Context, deadline time.Time) error {
	select {
	case <-m.closing:
		return ErrClosed
	default:
	}
	select {
	case <-m.writeMu:
		return nil
	default:
	}

	remaining := time.Until(deadline)
	if remaining <= 0 {
		return fmt.Errorf("%w: timed out after %v waiting for database lock", ErrLockTimeout, m.lockTimeout)
	}
	timer := time.NewTimer(remaining)
	defer timer.Stop()

	select {
	case <-m.closing:
		return ErrClosed
	case <-m.writeMu:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("context canceled while waiting for database lock: %w", ctx.Err())
	case <-timer.C:
		return fmt.Errorf("%w: timed out after %v waiting for database lock", ErrLockTimeout, m.lockTimeout)
	}
}

func (m *Migrator) releaseWriteSlot() {
	m.writeMu <- struct{}{}
}

// Apply creates a new version and executes pending migrations and scripts (or sync/repair).
// Concurrent Apply and CreateTenant calls on the same Migrator serialize cleanly up to Config.LockTimeout.
// Under onTenantFailure=stop in granular SQL modes (tenant/migration) or MongoDB, a mid-run failure
// returns both partial *CreateResults and a non-nil error without recording success metrics or webhooks.
func (m *Migrator) Apply(ctx context.Context, opts ApplyOptions) (*CreateResults, error) {
	ctx, release, err := m.beginWrite(ctx)
	if err != nil {
		return nil, err
	}
	defer release()

	return m.coord.CreateVersionWithOptions(ctx, opts.VersionName, opts.Action, opts.DryRun, coordinator.VersionOptions{
		TargetVersion:   opts.TargetVersion,
		ContinueOnError: opts.ContinueOnError,
	})
}

// Undo reverts the latest active forward version (or active versions down through TargetVersion inclusive;
// TargetVersion 0 reverts all active versions) using paired {name}.undo.{ext} files.
func (m *Migrator) Undo(ctx context.Context, opts UndoOptions) (*CreateResults, error) {
	ctx, release, err := m.beginWrite(ctx)
	if err != nil {
		return nil, err
	}
	defer release()

	return m.coord.CreateVersionWithOptions(ctx, opts.VersionName, ActionUndo, opts.DryRun, coordinator.VersionOptions{
		TargetVersion:   opts.TargetVersion,
		ContinueOnError: opts.ContinueOnError,
	})
}

// CreateTenant provisions a new tenant schema/database, registers it, and applies tenant migrations and scripts.
// Concurrent Apply and CreateTenant calls on the same Migrator serialize cleanly up to Config.LockTimeout.
// Under onTenantFailure=stop in granular SQL modes (tenant/migration) or MongoDB, a mid-run failure
// returns both partial *CreateResults and a non-nil error without recording success metrics or webhooks.
func (m *Migrator) CreateTenant(ctx context.Context, tenant string, opts ApplyOptions) (*CreateResults, error) {
	if opts.TargetVersion != nil || opts.ContinueOnError {
		return nil, fmt.Errorf("%w: targetVersion and continueOnError are not supported on CreateTenant", ErrInvalidAction)
	}
	ctx, release, err := m.beginWrite(ctx)
	if err != nil {
		return nil, err
	}
	defer release()

	return m.coord.CreateTenant(ctx, opts.VersionName, opts.Action, opts.DryRun, tenant)
}

// Status returns a read-only fleet-wide and per-tenant migration status overview.
func (m *Migrator) Status(ctx context.Context, tenant *string) (StatusOverview, error) {
	ctx, err := m.begin(ctx)
	if err != nil {
		return StatusOverview{}, err
	}
	defer m.mu.RUnlock()
	overview, err := m.coord.GetStatus(ctx, tenant)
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
	ctx, err := m.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer m.mu.RUnlock()
	pending, err := m.coord.GetPendingMigrations(ctx, filters)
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
	ctx, err := m.begin(ctx)
	if err != nil {
		return ValidationResult{}, err
	}
	defer m.mu.RUnlock()
	valid, offending, err := m.coord.VerifySourceMigrationsCheckSums(ctx)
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
	ctx, err := m.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer m.mu.RUnlock()
	return m.coord.GetTenants(ctx)
}

// Versions returns all versions, optionally filtered to versions containing file.
func (m *Migrator) Versions(ctx context.Context, file *string) ([]Version, error) {
	ctx, err := m.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer m.mu.RUnlock()
	if file != nil {
		return m.coord.GetVersionsByFile(ctx, *file)
	}
	return m.coord.GetVersions(ctx)
}

// VersionByID returns a single version by ID.
func (m *Migrator) VersionByID(ctx context.Context, id int32) (*Version, error) {
	ctx, err := m.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer m.mu.RUnlock()
	return m.coord.GetVersionByID(ctx, id)
}

// DBMigrationByID returns a single recorded DB migration by ID.
func (m *Migrator) DBMigrationByID(ctx context.Context, id int32) (*DBMigration, error) {
	ctx, err := m.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer m.mu.RUnlock()
	return m.coord.GetDBMigrationByID(ctx, id)
}

// SourceMigrations returns source migrations matching optional filters.
func (m *Migrator) SourceMigrations(ctx context.Context, filters *SourceMigrationFilters) ([]Migration, error) {
	ctx, err := m.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer m.mu.RUnlock()
	return m.coord.GetSourceMigrations(ctx, filters)
}

// SourceMigrationByFile returns a single source migration identified by its file path.
func (m *Migrator) SourceMigrationByFile(ctx context.Context, file string) (*Migration, error) {
	ctx, err := m.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer m.mu.RUnlock()
	return m.coord.GetSourceMigrationByFile(ctx, file)
}

// HealthCheck verifies connectivity to both the database and the migration source.
func (m *Migrator) HealthCheck(ctx context.Context) HealthResponse {
	ctx, err := m.begin(ctx)
	if err != nil {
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
	return m.coord.HealthCheck(ctx)
}

// Close releases underlying database connections and locks. It is idempotent.
func (m *Migrator) Close() error {
	m.closeOnce.Do(func() {
		close(m.closing)
	})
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
