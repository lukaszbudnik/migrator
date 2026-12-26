package cli

import (
	"errors"

	"github.com/lukaszbudnik/migrator/v5/pkg/migrator"
)

// Deterministic CLI exit codes suitable for CI pipelines, Kubernetes Jobs, init containers, and Operators.
const (
	ExitOK               = 0
	ExitFailure          = 1
	ExitUsageOrConfig    = 2
	ExitValidationFailed = 3
	ExitLockError        = 4
	ExitInterrupted      = 130
)

// Stable error code strings emitted in --output json and --termination-log payloads.
const (
	ErrorCodeUsageOrConfig    = "usage_or_config"
	ErrorCodeChecksumMismatch = "checksum_mismatch"
	ErrorCodeLockConflict     = "lock_conflict"
	ErrorCodeInterrupted      = "interrupted"
	ErrorCodeMigrationFailed  = "migration_failed"
	ErrorCodeStatusNotReady   = "status_not_ready"
	ErrorCodeHealthDown       = "health_down"
	ErrorCodeMissingUndo      = "missing_undo"
	ErrorCodeNotFound         = "not_found"
)

func classifyError(err error, signalErr func() error) (int, string) {
	if signalErr != nil && signalErr() != nil {
		return ExitInterrupted, ErrorCodeInterrupted
	}
	if err == nil {
		return ExitOK, ""
	}
	switch {
	case errors.Is(err, migrator.ErrInvalidConfig),
		errors.Is(err, migrator.ErrUnsupportedDriver),
		errors.Is(err, migrator.ErrInvalidAction),
		errors.Is(err, migrator.ErrInvalidSchemaName):
		return ExitUsageOrConfig, ErrorCodeUsageOrConfig
	case errors.Is(err, migrator.ErrChecksumMismatch):
		return ExitValidationFailed, ErrorCodeChecksumMismatch
	case errors.Is(err, migrator.ErrLockTimeout),
		errors.Is(err, migrator.ErrLockAlreadyHeld):
		return ExitLockError, ErrorCodeLockConflict
	case errors.Is(err, migrator.ErrMissingUndoMigration):
		return ExitFailure, ErrorCodeMissingUndo
	case errors.Is(err, migrator.ErrNotFound):
		return ExitFailure, ErrorCodeNotFound
	default:
		return ExitFailure, ErrorCodeMigrationFailed
	}
}

func hasPartialOrFailedSummary(s *migrator.Summary) bool {
	if s == nil {
		return false
	}
	return s.FailedMigrations > 0 ||
		s.FailedTenants > 0 ||
		s.Status == migrator.VersionStatusFailed ||
		s.Status == migrator.VersionStatusPartial
}
