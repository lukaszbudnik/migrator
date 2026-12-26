package migrator

import "github.com/lukaszbudnik/migrator/v5/types"

// Sentinel errors returned by migrator operations. Match them with errors.Is.
var (
	ErrLockTimeout          = types.ErrLockTimeout
	ErrLockAlreadyHeld      = types.ErrLockAlreadyHeld
	ErrChecksumMismatch     = types.ErrChecksumMismatch
	ErrInvalidConfig        = types.ErrInvalidConfig
	ErrUnsupportedDriver    = types.ErrUnsupportedDriver
	ErrInvalidSchemaName    = types.ErrInvalidSchemaName
	ErrNotFound             = types.ErrNotFound
	ErrInvalidAction        = types.ErrInvalidAction
	ErrClosed               = types.ErrClosed
	ErrMissingUndoMigration = types.ErrMissingUndoMigration
)
