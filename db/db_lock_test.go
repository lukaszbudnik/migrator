package db

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/lukaszbudnik/migrator/v2027/config"
	"github.com/lukaszbudnik/migrator/v2027/types"
	"github.com/stretchr/testify/assert"
)

func TestPostgreSQLAcquireAndReleaseLock(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	assert.Nil(t, err)
	defer sqlDB.Close()

	cfg := &config.Config{Driver: "postgres", LockTimeout: "1s"}
	d, err := newDialect(cfg)
	assert.Nil(t, err)
	connector := &baseConnector{config: cfg, dialect: d, db: sqlDB, initialised: true}

	mock.ExpectQuery(`select pg_try_advisory_lock\(\$1\)`).
		WithArgs(migratorAdvisoryLockID).
		WillReturnRows(sqlmock.NewRows([]string{"pg_try_advisory_lock"}).AddRow(true))
	mock.ExpectQuery(`select pg_advisory_unlock\(\$1\)`).
		WithArgs(migratorAdvisoryLockID).
		WillReturnRows(sqlmock.NewRows([]string{"pg_advisory_unlock"}).AddRow(true))

	assert.Nil(t, connector.AcquireLock(context.Background()))
	assert.NotNil(t, connector.lockConn)

	assert.Nil(t, connector.ReleaseLock(context.Background()))
	assert.Nil(t, connector.lockConn)

	// Releasing again is a safe idempotent no-op
	assert.Nil(t, connector.ReleaseLock(context.Background()))

	assert.Nil(t, mock.ExpectationsWereMet())
}

func TestPostgreSQLAcquireLockRetriesUntilAvailable(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	assert.Nil(t, err)
	defer sqlDB.Close()

	cfg := &config.Config{Driver: "postgres", LockTimeout: "1s"}
	d, err := newDialect(cfg)
	assert.Nil(t, err)
	connector := &baseConnector{
		config:            cfg,
		dialect:           d,
		db:                sqlDB,
		initialised:       true,
		lockRetryInterval: 5 * time.Millisecond,
	}

	mock.ExpectQuery(`select pg_try_advisory_lock\(\$1\)`).
		WithArgs(migratorAdvisoryLockID).
		WillReturnRows(sqlmock.NewRows([]string{"pg_try_advisory_lock"}).AddRow(false))
	mock.ExpectQuery(`select pg_try_advisory_lock\(\$1\)`).
		WithArgs(migratorAdvisoryLockID).
		WillReturnRows(sqlmock.NewRows([]string{"pg_try_advisory_lock"}).AddRow(true))
	mock.ExpectQuery(`select pg_advisory_unlock\(\$1\)`).
		WithArgs(migratorAdvisoryLockID).
		WillReturnRows(sqlmock.NewRows([]string{"pg_advisory_unlock"}).AddRow(true))

	assert.Nil(t, connector.AcquireLock(context.Background()))
	assert.Nil(t, connector.ReleaseLock(context.Background()))
	assert.Nil(t, mock.ExpectationsWereMet())
}

func TestPostgreSQLAcquireLockTimeout(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	assert.Nil(t, err)
	defer sqlDB.Close()

	cfg := &config.Config{Driver: "postgres", LockTimeout: "25ms"}
	d, err := newDialect(cfg)
	assert.Nil(t, err)
	connector := &baseConnector{
		config:            cfg,
		dialect:           d,
		db:                sqlDB,
		initialised:       true,
		lockRetryInterval: 10 * time.Millisecond,
	}

	// Allow multiple busy responses until deadline expires
	for i := 0; i < 10; i++ {
		mock.ExpectQuery(`select pg_try_advisory_lock\(\$1\)`).
			WithArgs(migratorAdvisoryLockID).
			WillReturnRows(sqlmock.NewRows([]string{"pg_try_advisory_lock"}).AddRow(false))
	}

	err = connector.AcquireLock(context.Background())
	assert.NotNil(t, err)
	assert.ErrorIs(t, err, types.ErrLockTimeout)
	assert.Contains(t, err.Error(), "timed out after 25ms waiting for database lock")
	assert.Nil(t, connector.lockConn)
}

func TestPostgreSQLAcquireLockContextCanceled(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	assert.Nil(t, err)
	defer sqlDB.Close()

	ctx, cancel := context.WithCancel(newTestContext())
	cfg := &config.Config{Driver: "postgres", LockTimeout: "5s"}
	d, err := newDialect(cfg)
	assert.Nil(t, err)
	connector := &baseConnector{
		config:            cfg,
		dialect:           d,
		db:                sqlDB,
		initialised:       true,
		lockRetryInterval: 200 * time.Millisecond,
	}

	mock.ExpectQuery(`select pg_try_advisory_lock\(\$1\)`).
		WithArgs(migratorAdvisoryLockID).
		WillReturnRows(sqlmock.NewRows([]string{"pg_try_advisory_lock"}).AddRow(false))

	go func() {
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()

	err = connector.AcquireLock(ctx)
	assert.NotNil(t, err)
	assert.ErrorIs(t, err, context.Canceled)
	assert.Contains(t, err.Error(), "context canceled while waiting for database lock")
	assert.Nil(t, connector.lockConn)
	assert.Nil(t, mock.ExpectationsWereMet())
}

func TestPostgreSQLAcquireLockDBError(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	assert.Nil(t, err)
	defer sqlDB.Close()

	cfg := &config.Config{Driver: "postgres", LockTimeout: "1s"}
	d, err := newDialect(cfg)
	assert.Nil(t, err)
	connector := &baseConnector{config: cfg, dialect: d, db: sqlDB, initialised: true}

	mock.ExpectQuery(`select pg_try_advisory_lock\(\$1\)`).
		WithArgs(migratorAdvisoryLockID).
		WillReturnError(errors.New("connection lost"))

	err = connector.AcquireLock(context.Background())
	assert.NotNil(t, err)
	assert.Contains(t, err.Error(), "failed to acquire database lock: connection lost")
	assert.Nil(t, connector.lockConn)
	assert.Nil(t, mock.ExpectationsWereMet())
}

func TestPostgreSQLAcquireLockAlreadyHeld(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	assert.Nil(t, err)
	defer sqlDB.Close()

	cfg := &config.Config{Driver: "postgres", LockTimeout: "1s"}
	d, err := newDialect(cfg)
	assert.Nil(t, err)
	connector := &baseConnector{config: cfg, dialect: d, db: sqlDB, initialised: true}

	mock.ExpectQuery(`select pg_try_advisory_lock\(\$1\)`).
		WithArgs(migratorAdvisoryLockID).
		WillReturnRows(sqlmock.NewRows([]string{"pg_try_advisory_lock"}).AddRow(true))
	mock.ExpectQuery(`select pg_advisory_unlock\(\$1\)`).
		WithArgs(migratorAdvisoryLockID).
		WillReturnRows(sqlmock.NewRows([]string{"pg_advisory_unlock"}).AddRow(true))

	assert.Nil(t, connector.AcquireLock(context.Background()))

	err = connector.AcquireLock(context.Background())
	assert.NotNil(t, err)
	assert.ErrorIs(t, err, types.ErrLockAlreadyHeld)
	assert.Contains(t, err.Error(), "lock is already held by this connector")

	assert.Nil(t, connector.ReleaseLock(context.Background()))
	assert.Nil(t, mock.ExpectationsWereMet())
}

func TestPostgreSQLReleaseLockNotHeldError(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	assert.Nil(t, err)
	defer sqlDB.Close()

	cfg := &config.Config{Driver: "postgres", LockTimeout: "1s"}
	d, err := newDialect(cfg)
	assert.Nil(t, err)
	connector := &baseConnector{config: cfg, dialect: d, db: sqlDB, initialised: true}

	mock.ExpectQuery(`select pg_try_advisory_lock\(\$1\)`).
		WithArgs(migratorAdvisoryLockID).
		WillReturnRows(sqlmock.NewRows([]string{"pg_try_advisory_lock"}).AddRow(true))
	mock.ExpectQuery(`select pg_advisory_unlock\(\$1\)`).
		WithArgs(migratorAdvisoryLockID).
		WillReturnRows(sqlmock.NewRows([]string{"pg_advisory_unlock"}).AddRow(false))

	assert.Nil(t, connector.AcquireLock(context.Background()))
	err = connector.ReleaseLock(context.Background())
	assert.NotNil(t, err)
	assert.Contains(t, err.Error(), "was not held by this session")
	assert.Nil(t, connector.lockConn)
	assert.Nil(t, mock.ExpectationsWereMet())
}

func TestPostgreSQLDisposeReleasesHeldLock(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	assert.Nil(t, err)

	cfg := &config.Config{Driver: "postgres", LockTimeout: "1s"}
	d, err := newDialect(cfg)
	assert.Nil(t, err)
	connector := &baseConnector{config: cfg, dialect: d, db: sqlDB, initialised: true}

	mock.ExpectQuery(`select pg_try_advisory_lock\(\$1\)`).
		WithArgs(migratorAdvisoryLockID).
		WillReturnRows(sqlmock.NewRows([]string{"pg_try_advisory_lock"}).AddRow(true))
	mock.ExpectQuery(`select pg_advisory_unlock\(\$1\)`).
		WithArgs(migratorAdvisoryLockID).
		WillReturnRows(sqlmock.NewRows([]string{"pg_advisory_unlock"}).AddRow(true))
	mock.ExpectClose()

	assert.Nil(t, connector.AcquireLock(context.Background()))
	connector.Dispose()
	assert.Nil(t, connector.lockConn)
	assert.Nil(t, mock.ExpectationsWereMet())
}

func TestMySQLAcquireAndReleaseLock(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	assert.Nil(t, err)
	defer sqlDB.Close()

	cfg := &config.Config{Driver: "mysql", LockTimeout: "1s"}
	d, err := newDialect(cfg)
	assert.Nil(t, err)
	connector := &baseConnector{config: cfg, dialect: d, db: sqlDB, initialised: true}

	mock.ExpectQuery(`select get_lock\(\?, 0\)`).
		WithArgs(migratorLockName).
		WillReturnRows(sqlmock.NewRows([]string{"get_lock"}).AddRow(1))
	mock.ExpectQuery(`select release_lock\(\?\)`).
		WithArgs(migratorLockName).
		WillReturnRows(sqlmock.NewRows([]string{"release_lock"}).AddRow(1))

	assert.Nil(t, connector.AcquireLock(context.Background()))
	assert.Nil(t, connector.ReleaseLock(context.Background()))
	assert.Nil(t, mock.ExpectationsWereMet())
}

func TestMySQLLockBusyNullAndReleaseErrors(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	assert.Nil(t, err)
	defer sqlDB.Close()

	d := &mySQLDialect{}
	conn, err := sqlDB.Conn(context.Background())
	assert.Nil(t, err)
	defer conn.Close()

	mock.ExpectQuery(`select get_lock\(\?, 0\)`).
		WithArgs(migratorLockName).
		WillReturnRows(sqlmock.NewRows([]string{"get_lock"}).AddRow(0))
	acquired, err := d.TryAcquireLock(context.Background(), conn)
	assert.Nil(t, err)
	assert.False(t, acquired)

	mock.ExpectQuery(`select get_lock\(\?, 0\)`).
		WithArgs(migratorLockName).
		WillReturnRows(sqlmock.NewRows([]string{"get_lock"}).AddRow(nil))
	acquired, err = d.TryAcquireLock(context.Background(), conn)
	assert.False(t, acquired)
	assert.NotNil(t, err)
	assert.Contains(t, err.Error(), "MySQL GET_LOCK returned NULL")

	mock.ExpectQuery(`select release_lock\(\?\)`).
		WithArgs(migratorLockName).
		WillReturnRows(sqlmock.NewRows([]string{"release_lock"}).AddRow(0))
	err = d.ReleaseLock(context.Background(), conn)
	assert.NotNil(t, err)
	assert.Contains(t, err.Error(), "was not held by this session")

	mock.ExpectQuery(`select release_lock\(\?\)`).
		WithArgs(migratorLockName).
		WillReturnRows(sqlmock.NewRows([]string{"release_lock"}).AddRow(nil))
	err = d.ReleaseLock(context.Background(), conn)
	assert.NotNil(t, err)
	assert.Contains(t, err.Error(), "does not exist")

	assert.Nil(t, mock.ExpectationsWereMet())
}

func TestMSSQLAcquireAndReleaseLock(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	assert.Nil(t, err)
	defer sqlDB.Close()

	cfg := &config.Config{Driver: "sqlserver", LockTimeout: "1s"}
	d, err := newDialect(cfg)
	assert.Nil(t, err)
	connector := &baseConnector{config: cfg, dialect: d, db: sqlDB, initialised: true}

	mock.ExpectQuery(`sp_getapplock`).
		WithArgs(migratorLockName).
		WillReturnRows(sqlmock.NewRows([]string{"result"}).AddRow(0))
	mock.ExpectQuery(`sp_releaseapplock`).
		WithArgs(migratorLockName).
		WillReturnRows(sqlmock.NewRows([]string{"result"}).AddRow(0))

	assert.Nil(t, connector.AcquireLock(context.Background()))
	assert.Nil(t, connector.ReleaseLock(context.Background()))
	assert.Nil(t, mock.ExpectationsWereMet())
}

func TestMSSQLLockBusyAndErrorCodes(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	assert.Nil(t, err)
	defer sqlDB.Close()

	d := &msSQLDialect{}
	conn, err := sqlDB.Conn(context.Background())
	assert.Nil(t, err)
	defer conn.Close()

	// 1 = granted after waiting (success)
	mock.ExpectQuery(`sp_getapplock`).
		WithArgs(migratorLockName).
		WillReturnRows(sqlmock.NewRows([]string{"result"}).AddRow(1))
	acquired, err := d.TryAcquireLock(context.Background(), conn)
	assert.Nil(t, err)
	assert.True(t, acquired)

	// -1 = timed out / busy
	mock.ExpectQuery(`sp_getapplock`).
		WithArgs(migratorLockName).
		WillReturnRows(sqlmock.NewRows([]string{"result"}).AddRow(-1))
	acquired, err = d.TryAcquireLock(context.Background(), conn)
	assert.Nil(t, err)
	assert.False(t, acquired)

	// -999 = call error
	mock.ExpectQuery(`sp_getapplock`).
		WithArgs(migratorLockName).
		WillReturnRows(sqlmock.NewRows([]string{"result"}).AddRow(-999))
	acquired, err = d.TryAcquireLock(context.Background(), conn)
	assert.False(t, acquired)
	assert.NotNil(t, err)
	assert.Contains(t, err.Error(), "sp_getapplock failed with code -999")

	mock.ExpectQuery(`sp_releaseapplock`).
		WithArgs(migratorLockName).
		WillReturnRows(sqlmock.NewRows([]string{"result"}).AddRow(-999))
	err = d.ReleaseLock(context.Background(), conn)
	assert.NotNil(t, err)
	assert.Contains(t, err.Error(), "sp_releaseapplock failed with code -999")

	assert.Nil(t, mock.ExpectationsWereMet())
}

func TestNewDialectPostgreSQLDoesNotMutateSharedConfig(t *testing.T) {
	cfg := &config.Config{Driver: "postgres"}

	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			d, err := newDialect(cfg)
			assert.Nil(t, err)
			assert.IsType(t, &postgreSQLDialect{}, d)
			assert.Equal(t, "pgx", d.GetDriverName())
		}()
	}
	wg.Wait()

	assert.Equal(t, "postgres", cfg.Driver)
}

func TestMongoDBLockUnitHelpers(t *testing.T) {
	cfg := &config.Config{Driver: "mongodb", DataSource: "mongodb://localhost:27017"}
	mc := newMongoDBConnector(context.Background(), cfg).(*mongoDBConnector)

	assert.Equal(t, defaultMongoLockTTL, mc.getLockTTL())
	assert.Equal(t, defaultLockRetryInterval, mc.getLockRetryInterval())

	mc.lockTTL = 5 * time.Second
	mc.lockRetryInterval = 15 * time.Millisecond
	assert.Equal(t, 5*time.Second, mc.getLockTTL())
	assert.Equal(t, 15*time.Millisecond, mc.getLockRetryInterval())

	// ReleaseLock when not holding lock is an idempotent no-op
	assert.Nil(t, mc.ReleaseLock(context.Background()))

	// AcquireLock when already holding lock fails immediately without contacting MongoDB
	mc.lockOwner = "existing-owner"
	err := mc.AcquireLock(context.Background())
	assert.NotNil(t, err)
	assert.ErrorIs(t, err, types.ErrLockAlreadyHeld)
	assert.Contains(t, err.Error(), "lock is already held by this connector")
	mc.lockOwner = ""

	id1, err := generateLockOwnerID()
	assert.Nil(t, err)
	id2, err := generateLockOwnerID()
	assert.Nil(t, err)
	assert.Len(t, id1, 32)
	assert.NotEqual(t, id1, id2)
}

func TestMongoDBLockErrorWrapping(t *testing.T) {
	cfg := &config.Config{Driver: "mongodb", DataSource: "mongodb://127.0.0.1:1"}
	mc := newMongoDBConnector(context.Background(), cfg).(*mongoDBConnector)

	// Already held wraps ErrLockAlreadyHeld
	mc.lockOwner = "existing-owner"
	err := mc.AcquireLock(context.Background())
	assert.ErrorIs(t, err, types.ErrLockAlreadyHeld)
	mc.lockOwner = ""

	// Canceled context wraps context.Canceled in init and AcquireLock
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	_, _, err = mc.init(canceledCtx)
	assert.ErrorIs(t, err, context.Canceled)

	err = mc.AcquireLock(canceledCtx)
	assert.ErrorIs(t, err, context.Canceled)

	err = mc.HealthCheck(canceledCtx)
	assert.ErrorIs(t, err, context.Canceled)
}
