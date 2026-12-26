package types

import "errors"

var (
	// ErrLockTimeout is returned when acquiring the database migration lock exceeds lockTimeout.
	ErrLockTimeout = errors.New("lock timeout")
	// ErrLockAlreadyHeld is returned when AcquireLock is called on a connector that already holds the lock.
	ErrLockAlreadyHeld = errors.New("lock already held")
	// ErrChecksumMismatch is returned when one or more applied non-script migrations differ from source checksums.
	ErrChecksumMismatch = errors.New("checksum mismatch")
	// ErrInvalidConfig is returned when configuration is nil, incomplete, or invalid.
	ErrInvalidConfig = errors.New("invalid configuration")
	// ErrUnsupportedDriver is returned when config.Driver is not supported.
	ErrUnsupportedDriver = errors.New("unsupported driver")
	// ErrInvalidSchemaName is returned when a schema or tenant name contains invalid characters.
	ErrInvalidSchemaName = errors.New("invalid schema name")
	// ErrNotFound is returned when a requested version, DB migration, or source migration does not exist.
	ErrNotFound = errors.New("not found")
	// ErrInvalidAction is returned when an action is unknown or unsupported for the operation.
	ErrInvalidAction = errors.New("invalid action")
	// ErrClosed is returned when a method is invoked on a closed Migrator instance.
	ErrClosed = errors.New("migrator closed")
	// ErrMissingUndoMigration is returned when one or more migrations targeted for undo lack a paired {name}.undo.{ext} file.
	ErrMissingUndoMigration = errors.New("missing undo migration")
)
