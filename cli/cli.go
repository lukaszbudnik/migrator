package cli

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/lukaszbudnik/migrator/v5/common"
	"github.com/lukaszbudnik/migrator/v5/pkg/migrator"
	"github.com/lukaszbudnik/migrator/v5/types"
)

// DefaultConfigFile defines the default migrator configuration file path.
const DefaultConfigFile = "migrator.yaml"

// Dependencies injects runtime services so CLI commands are cleanly unit and integration testable.
type Dependencies struct {
	VersionInfo *types.VersionInfo
	NewService  func(ctx context.Context, cfg *migrator.Config) (migrator.Service, error)
	Serve       func(ctx context.Context, versionInfo *types.VersionInfo, cfg *migrator.Config) error
	SignalErr   func() error
}

type globalOptions struct {
	configFile string
	output     string
	timeout    time.Duration
	termLog    string
}

func defaultGlobalOptions() globalOptions {
	cfgFile := os.Getenv("MIGRATOR_YAML")
	if strings.TrimSpace(cfgFile) == "" {
		cfgFile = DefaultConfigFile
	}
	out := strings.ToLower(strings.TrimSpace(os.Getenv("MIGRATOR_OUTPUT")))
	if out == "" {
		out = outputFormatText
	}
	return globalOptions{
		configFile: cfgFile,
		output:     out,
		termLog:    strings.TrimSpace(os.Getenv("MIGRATOR_TERMINATION_LOG")),
	}
}

var knownSubcommands = map[string]bool{
	"serve":         true,
	"apply":         true,
	"sync":          true,
	"repair":        true,
	"create-tenant": true,
	"status":        true,
	"pending":       true,
	"validate":      true,
	"health":        true,
	"version":       true,
	"help":          true,
}

func isGlobalValueFlag(arg string) (string, bool) {
	switch arg {
	case "-configFile", "--configFile", "--config-file", "-c":
		return "config", true
	case "-output", "--output", "-o":
		return "output", true
	case "-timeout", "--timeout":
		return "timeout", true
	case "-termination-log", "--termination-log":
		return "termination-log", true
	default:
		return "", false
	}
}

func parseGlobalInlineFlag(arg string, opts *globalOptions) bool {
	for _, prefix := range []string{"-configFile=", "--configFile=", "--config-file=", "-c="} {
		if strings.HasPrefix(arg, prefix) {
			opts.configFile = strings.TrimPrefix(arg, prefix)
			return true
		}
	}
	for _, prefix := range []string{"-output=", "--output=", "-o="} {
		if strings.HasPrefix(arg, prefix) {
			opts.output = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(arg, prefix)))
			return true
		}
	}
	for _, prefix := range []string{"-timeout=", "--timeout="} {
		if strings.HasPrefix(arg, prefix) {
			raw := strings.TrimPrefix(arg, prefix)
			if d, err := time.ParseDuration(raw); err == nil {
				opts.timeout = d
			} else {
				opts.timeout = -1 // sentinel to report invalid duration
			}
			return true
		}
	}
	for _, prefix := range []string{"-termination-log=", "--termination-log="} {
		if strings.HasPrefix(arg, prefix) {
			opts.termLog = strings.TrimSpace(strings.TrimPrefix(arg, prefix))
			return true
		}
	}
	return false
}

// extractGlobalFlags strips global flags from anywhere in args (before subcommand,
// after subcommand, or after positional args) while preserving subcommand arguments.
func extractGlobalFlags(args []string) (subcmd string, rest []string, opts globalOptions, helpReq bool, versionReq bool, err error) {
	opts = defaultGlobalOptions()
	var remaining []string
	var firstErr error
	recordErr := func(e error) {
		if firstErr == nil {
			firstErr = e
		}
	}

	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			remaining = append(remaining, args[i+1:]...)
			break
		}
		if kind, ok := isGlobalValueFlag(a); ok {
			if i+1 >= len(args) {
				recordErr(fmt.Errorf("flag %s requires a value", a))
				continue
			}
			val := args[i+1]
			i++
			switch kind {
			case "config":
				opts.configFile = val
			case "output":
				opts.output = strings.ToLower(strings.TrimSpace(val))
			case "timeout":
				d, parseErr := time.ParseDuration(val)
				if parseErr != nil {
					recordErr(fmt.Errorf("invalid --timeout %q: %w", val, parseErr))
					continue
				}
				opts.timeout = d
			case "termination-log":
				opts.termLog = strings.TrimSpace(val)
			}
			continue
		}
		if parseGlobalInlineFlag(a, &opts) {
			if opts.timeout < 0 {
				recordErr(fmt.Errorf("invalid --timeout value in %q", a))
				opts.timeout = 0
			}
			continue
		}
		if a == "-h" || a == "--help" || a == "-help" {
			helpReq = true
			continue
		}
		if (a == "-version" || a == "--version") && len(remaining) == 0 {
			versionReq = true
			continue
		}
		remaining = append(remaining, a)
	}

	if opts.output != outputFormatText && opts.output != outputFormatJSON {
		recordErr(fmt.Errorf("invalid --output %q: must be 'text' or 'json'", opts.output))
		opts.output = outputFormatText
	}
	if opts.timeout < 0 {
		recordErr(fmt.Errorf("invalid --timeout: must be non-negative"))
		opts.timeout = 0
	}
	if firstErr != nil {
		return "", nil, opts, false, false, firstErr
	}

	if len(remaining) == 0 {
		return "serve", nil, opts, helpReq, versionReq, nil
	}

	if knownSubcommands[remaining[0]] {
		return remaining[0], remaining[1:], opts, helpReq, versionReq, nil
	}

	// Preserve legacy behavior: unknown leading flags fail clearly as usage errors.
	if strings.HasPrefix(remaining[0], "-") {
		return "", nil, opts, helpReq, versionReq, fmt.Errorf("unknown flag %q", remaining[0])
	}

	return "", nil, opts, helpReq, versionReq, fmt.Errorf("unknown command %q (run 'migrator help' for usage)", remaining[0])
}

func usageText() string {
	return `migrator — multi-tenant database migration tool and service

Usage:
  migrator [global flags]                           Start HTTP/GraphQL server (default)
  migrator serve [global flags]                     Start HTTP/GraphQL server
  migrator apply --version-name <name> [--dry-run]  Apply pending migrations and scripts
  migrator sync --version-name <name> [--dry-run]   Mark migrations applied without executing
  migrator repair --version-name <name> [--dry-run] Update stored checksums for modified files
  migrator create-tenant <name> [flags]             Create tenant schema and apply tenant migrations
  migrator status [--tenant <name>] [--strict]      Show fleet-wide and per-tenant status
  migrator pending [flags]                          List pending migrations (read-only)
  migrator validate                                 Verify stored checksums against source files
  migrator health                                   Check database and loader connectivity
  migrator version                                  Print version information
  migrator help                                     Show this help message

Global flags (accepted before or after subcommand):
  -configFile, --config-file, -c <path>   YAML config file (env: MIGRATOR_YAML, default: migrator.yaml)
  --output, -o <text|json>                Output format (env: MIGRATOR_OUTPUT, default: text)
  --timeout <duration>                    Optional command timeout (e.g. 5m, 30s)
  --termination-log <path>                Write compact JSON summary (env: MIGRATOR_TERMINATION_LOG)

Environment variables:
  MIGRATOR_YAML              Default config file path
  MIGRATOR_VERSION_NAME      Default --version-name for apply/sync/repair/create-tenant
  MIGRATOR_OUTPUT            Default output format (text|json)
  MIGRATOR_TERMINATION_LOG   Default termination log path (e.g. /dev/termination-log)

Exit codes:
  0    Success (or idempotent no-op)
  1    Runtime error, partial/failed tenant summary, health down, or status --strict drift
  2    Invalid CLI flags, arguments, or configuration error
  3    Checksum validation failed
  4    Database lock timeout or lock already held
  130  Interrupted by SIGINT/SIGTERM
`
}

func newFlagSet(name string) (*flag.FlagSet, *bytes.Buffer) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	buf := new(bytes.Buffer)
	fs.SetOutput(buf)
	return fs, buf
}

// reorderFlagsBeforePositionals moves flag tokens before positional args so Go's
// stdlib flag package accepts `create-tenant acme --version-name v1`.
func reorderFlagsBeforePositionals(args []string, valueFlags map[string]bool) []string {
	var flagsPart, posPart []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			posPart = append(posPart, args[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "-") && a != "-" {
			flagsPart = append(flagsPart, a)
			if !strings.Contains(a, "=") && valueFlags[a] && i+1 < len(args) {
				i++
				flagsPart = append(flagsPart, args[i])
			}
			continue
		}
		posPart = append(posPart, a)
	}
	return append(flagsPart, posPart...)
}

func parseMigrationType(raw string) (migrator.MigrationType, error) {
	norm := strings.ToLower(strings.ReplaceAll(strings.ReplaceAll(strings.TrimSpace(raw), "-", ""), "_", ""))
	switch norm {
	case "singlemigration":
		return migrator.MigrationTypeSingleMigration, nil
	case "tenantmigration":
		return migrator.MigrationTypeTenantMigration, nil
	case "singlescript":
		return migrator.MigrationTypeSingleScript, nil
	case "tenantscript":
		return migrator.MigrationTypeTenantScript, nil
	default:
		return 0, fmt.Errorf("invalid --type %q: must be one of SingleMigration, TenantMigration, SingleScript, TenantScript", raw)
	}
}

func emitSimpleError(stdout, stderr io.Writer, opts globalOptions, cmd string, exitCode int, errCode, msg string) int {
	res := jsonResult{
		OK:        false,
		Command:   cmd,
		ExitCode:  exitCode,
		ErrorCode: errCode,
		Error:     msg,
	}
	return emitResult(stdout, stderr, opts.output, opts.termLog, "", res, nil)
}

func withCommandContext(ctx context.Context, cfg *migrator.Config, cmd string, outputFormat string, timeout time.Duration) (context.Context, context.CancelFunc) {
	ctx = common.NormalizeContext(ctx)
	logLevel := cfg.LogLevel
	if outputFormat == outputFormatJSON {
		// Suppress stderr log lines so merged log streams (e.g. kubectl logs | jq) stay pure JSON.
		logLevel = "NONE"
	}
	ctx = context.WithValue(ctx, common.LogLevelKey{}, logLevel)
	ctx = context.WithValue(ctx, common.RequestIDKey{}, fmt.Sprintf("cli-%s-%d", cmd, time.Now().UnixNano()))
	if timeout > 0 {
		return context.WithTimeout(ctx, timeout)
	}
	return context.WithCancel(ctx)
}

// Run executes the migrator CLI or HTTP server and returns a deterministic exit code.
func Run(ctx context.Context, args []string, stdout, stderr io.Writer, deps Dependencies) int {
	if stdout == nil {
		stdout = os.Stdout
	}
	if stderr == nil {
		stderr = os.Stderr
	}
	ctx = common.NormalizeContext(ctx)

	subcmd, rest, opts, helpReq, versionReq, err := extractGlobalFlags(args)
	if err != nil {
		if opts.output != outputFormatJSON {
			opts.output = outputFormatText
		}
		return emitSimpleError(stdout, stderr, opts, "cli", ExitUsageOrConfig, ErrorCodeUsageOrConfig, err.Error())
	}

	if helpReq || subcmd == "help" {
		fmt.Fprint(stdout, usageText())
		return ExitOK
	}

	if versionReq || subcmd == "version" {
		if !versionReq && len(rest) > 0 {
			return emitSimpleError(stdout, stderr, opts, "version", ExitUsageOrConfig, ErrorCodeUsageOrConfig, fmt.Sprintf("unexpected argument %q", rest[0]))
		}
		res := jsonResult{
			OK:          true,
			Command:     "version",
			ExitCode:    ExitOK,
			VersionInfo: deps.VersionInfo,
		}
		return emitResult(stdout, stderr, opts.output, opts.termLog, "", res, func(w io.Writer) {
			renderVersionText(w, deps.VersionInfo)
		})
	}

	if subcmd == "serve" && len(rest) > 0 {
		return emitSimpleError(stdout, stderr, opts, "serve", ExitUsageOrConfig, ErrorCodeUsageOrConfig, fmt.Sprintf("unexpected argument %q", rest[0]))
	}
	if (subcmd == "validate" || subcmd == "health") && len(rest) > 0 {
		return emitSimpleError(stdout, stderr, opts, subcmd, ExitUsageOrConfig, ErrorCodeUsageOrConfig, fmt.Sprintf("unexpected argument %q", rest[0]))
	}

	cfg, err := migrator.LoadConfigFile(opts.configFile)
	if err != nil {
		return emitSimpleError(stdout, stderr, opts, subcmd, ExitUsageOrConfig, ErrorCodeUsageOrConfig, fmt.Sprintf("error reading config file %q: %v", opts.configFile, err))
	}

	if subcmd == "serve" {
		if deps.Serve == nil {
			return emitSimpleError(stdout, stderr, opts, "serve", ExitFailure, ErrorCodeMigrationFailed, "serve handler is not configured")
		}
		if err := deps.Serve(ctx, deps.VersionInfo, cfg); err != nil {
			code, errCode := classifyError(err, deps.SignalErr)
			return emitSimpleError(stdout, stderr, opts, "serve", code, errCode, err.Error())
		}
		return ExitOK
	}

	cmdCtx, cancel := withCommandContext(ctx, cfg, subcmd, opts.output, opts.timeout)
	defer cancel()

	// Parse subcommand flags before opening any DB connections so invalid flags fail fast with exit 2.
	switch subcmd {
	case "apply", "sync", "repair":
		fs, errBuf := newFlagSet(subcmd)
		var versionName string
		var dryRun bool
		fs.StringVar(&versionName, "version-name", os.Getenv("MIGRATOR_VERSION_NAME"), "version name for audit trail")
		fs.BoolVar(&dryRun, "dry-run", false, "run without committing changes")
		reordered := reorderFlagsBeforePositionals(rest, map[string]bool{"-version-name": true, "--version-name": true})
		if err := fs.Parse(reordered); err != nil {
			return emitSimpleError(stdout, stderr, opts, subcmd, ExitUsageOrConfig, ErrorCodeUsageOrConfig, strings.TrimSpace(errBuf.String()))
		}
		if fs.NArg() > 0 {
			return emitSimpleError(stdout, stderr, opts, subcmd, ExitUsageOrConfig, ErrorCodeUsageOrConfig, fmt.Sprintf("unexpected argument %q", fs.Arg(0)))
		}
		versionName = strings.TrimSpace(versionName)
		if versionName == "" {
			return emitSimpleError(stdout, stderr, opts, subcmd, ExitUsageOrConfig, ErrorCodeUsageOrConfig, "--version-name is required (or set MIGRATOR_VERSION_NAME)")
		}
		action := migrator.ActionApply
		if subcmd == "sync" {
			action = migrator.ActionSync
		} else if subcmd == "repair" {
			action = migrator.ActionRepair
		}
		return runWithService(cmdCtx, cfg, stdout, stderr, opts, subcmd, deps, func(svc migrator.Service) int {
			results, runErr := svc.Apply(cmdCtx, migrator.ApplyOptions{
				VersionName: versionName,
				Action:      action,
				DryRun:      dryRun,
			})
			return finishMutation(stdout, stderr, opts, subcmd, versionName, dryRun, results, runErr, deps.SignalErr)
		})

	case "create-tenant":
		fs, errBuf := newFlagSet(subcmd)
		var tenantName, versionName string
		var dryRun, syncMode bool
		fs.StringVar(&tenantName, "tenant", "", "tenant name to create")
		fs.StringVar(&versionName, "version-name", os.Getenv("MIGRATOR_VERSION_NAME"), "version name for audit trail")
		fs.BoolVar(&dryRun, "dry-run", false, "run without committing changes")
		fs.BoolVar(&syncMode, "sync", false, "mark tenant migrations applied without executing")
		reordered := reorderFlagsBeforePositionals(rest, map[string]bool{
			"-tenant": true, "--tenant": true,
			"-version-name": true, "--version-name": true,
		})
		if err := fs.Parse(reordered); err != nil {
			return emitSimpleError(stdout, stderr, opts, subcmd, ExitUsageOrConfig, ErrorCodeUsageOrConfig, strings.TrimSpace(errBuf.String()))
		}
		if fs.NArg() > 1 {
			return emitSimpleError(stdout, stderr, opts, subcmd, ExitUsageOrConfig, ErrorCodeUsageOrConfig, fmt.Sprintf("expected at most 1 tenant argument, got %d", fs.NArg()))
		}
		if fs.NArg() == 1 {
			pos := strings.TrimSpace(fs.Arg(0))
			if tenantName != "" && tenantName != pos {
				return emitSimpleError(stdout, stderr, opts, subcmd, ExitUsageOrConfig, ErrorCodeUsageOrConfig, fmt.Sprintf("conflicting tenant names: %q and %q", tenantName, pos))
			}
			tenantName = pos
		}
		tenantName = strings.TrimSpace(tenantName)
		if tenantName == "" {
			return emitSimpleError(stdout, stderr, opts, subcmd, ExitUsageOrConfig, ErrorCodeUsageOrConfig, "tenant name is required: migrator create-tenant <name>")
		}
		versionName = strings.TrimSpace(versionName)
		if versionName == "" {
			versionName = "create-tenant-" + tenantName
		}
		action := migrator.ActionApply
		if syncMode {
			action = migrator.ActionSync
		}
		return runWithService(cmdCtx, cfg, stdout, stderr, opts, subcmd, deps, func(svc migrator.Service) int {
			results, runErr := svc.CreateTenant(cmdCtx, tenantName, migrator.ApplyOptions{
				VersionName: versionName,
				Action:      action,
				DryRun:      dryRun,
			})
			return finishMutation(stdout, stderr, opts, subcmd, versionName, dryRun, results, runErr, deps.SignalErr)
		})

	case "status":
		fs, errBuf := newFlagSet(subcmd)
		var tenantFilter string
		var strict bool
		fs.StringVar(&tenantFilter, "tenant", "", "optional tenant filter")
		fs.BoolVar(&strict, "strict", false, "exit 1 if checksums are invalid or any tenant is out-of-date or failed")
		reordered := reorderFlagsBeforePositionals(rest, map[string]bool{"-tenant": true, "--tenant": true})
		if err := fs.Parse(reordered); err != nil {
			return emitSimpleError(stdout, stderr, opts, subcmd, ExitUsageOrConfig, ErrorCodeUsageOrConfig, strings.TrimSpace(errBuf.String()))
		}
		if fs.NArg() > 0 {
			return emitSimpleError(stdout, stderr, opts, subcmd, ExitUsageOrConfig, ErrorCodeUsageOrConfig, fmt.Sprintf("unexpected argument %q", fs.Arg(0)))
		}
		var tenantPtr *string
		if strings.TrimSpace(tenantFilter) != "" {
			t := strings.TrimSpace(tenantFilter)
			tenantPtr = &t
		}
		return runWithService(cmdCtx, cfg, stdout, stderr, opts, subcmd, deps, func(svc migrator.Service) int {
			st, runErr := svc.Status(cmdCtx, tenantPtr)
			if runErr != nil {
				code, errCode := classifyError(runErr, deps.SignalErr)
				return emitSimpleError(stdout, stderr, opts, subcmd, code, errCode, runErr.Error())
			}
			if st.Tenants == nil {
				st.Tenants = []migrator.TenantStatus{}
			}
			res := jsonResult{
				OK:       true,
				Command:  subcmd,
				ExitCode: ExitOK,
				Status:   &st,
			}
			if strict && (!st.ChecksumValid || st.OutOfDateTenants > 0 || st.FailedTenants > 0) {
				res.OK = false
				res.ExitCode = ExitFailure
				res.ErrorCode = ErrorCodeStatusNotReady
				res.Error = fmt.Sprintf("status --strict check failed: outOfDateTenants=%d failedTenants=%d checksumValid=%v", st.OutOfDateTenants, st.FailedTenants, st.ChecksumValid)
			}
			return emitResult(stdout, stderr, opts.output, opts.termLog, "", res, func(w io.Writer) {
				renderStatusText(w, st)
			})
		})

	case "pending":
		fs, errBuf := newFlagSet(subcmd)
		var tenantFilter, sourceDir, migTypeRaw string
		fs.StringVar(&tenantFilter, "tenant", "", "optional tenant filter")
		fs.StringVar(&sourceDir, "source-dir", "", "optional source directory filter")
		fs.StringVar(&migTypeRaw, "type", "", "optional migration type filter")
		reordered := reorderFlagsBeforePositionals(rest, map[string]bool{
			"-tenant": true, "--tenant": true,
			"-source-dir": true, "--source-dir": true,
			"-type": true, "--type": true,
		})
		if err := fs.Parse(reordered); err != nil {
			return emitSimpleError(stdout, stderr, opts, subcmd, ExitUsageOrConfig, ErrorCodeUsageOrConfig, strings.TrimSpace(errBuf.String()))
		}
		if fs.NArg() > 0 {
			return emitSimpleError(stdout, stderr, opts, subcmd, ExitUsageOrConfig, ErrorCodeUsageOrConfig, fmt.Sprintf("unexpected argument %q", fs.Arg(0)))
		}
		var filters migrator.PendingMigrationFilters
		hasFilter := false
		if t := strings.TrimSpace(tenantFilter); t != "" {
			filters.Tenant = &t
			hasFilter = true
		}
		if d := strings.TrimSpace(sourceDir); d != "" {
			filters.SourceDir = &d
			hasFilter = true
		}
		if strings.TrimSpace(migTypeRaw) != "" {
			mt, mtErr := parseMigrationType(migTypeRaw)
			if mtErr != nil {
				return emitSimpleError(stdout, stderr, opts, subcmd, ExitUsageOrConfig, ErrorCodeUsageOrConfig, mtErr.Error())
			}
			filters.MigrationType = &mt
			hasFilter = true
		}
		var filterPtr *migrator.PendingMigrationFilters
		if hasFilter {
			filterPtr = &filters
		}
		return runWithService(cmdCtx, cfg, stdout, stderr, opts, subcmd, deps, func(svc migrator.Service) int {
			pending, runErr := svc.Pending(cmdCtx, filterPtr)
			if runErr != nil {
				code, errCode := classifyError(runErr, deps.SignalErr)
				return emitSimpleError(stdout, stderr, opts, subcmd, code, errCode, runErr.Error())
			}
			if pending == nil {
				pending = []migrator.PendingMigration{}
			}
			res := jsonResult{
				OK:       true,
				Command:  subcmd,
				ExitCode: ExitOK,
				Pending:  &pending,
			}
			return emitResult(stdout, stderr, opts.output, opts.termLog, "", res, func(w io.Writer) {
				renderPendingText(w, pending)
			})
		})

	case "validate":
		return runWithService(cmdCtx, cfg, stdout, stderr, opts, subcmd, deps, func(svc migrator.Service) int {
			val, runErr := svc.Validate(cmdCtx)
			if runErr != nil {
				code, errCode := classifyError(runErr, deps.SignalErr)
				return emitSimpleError(stdout, stderr, opts, subcmd, code, errCode, runErr.Error())
			}
			if val.OffendingMigrations == nil {
				val.OffendingMigrations = []migrator.Migration{}
			}
			res := jsonResult{
				OK:         val.Valid,
				Command:    subcmd,
				ExitCode:   ExitOK,
				Validation: &val,
			}
			if !val.Valid {
				res.ExitCode = ExitValidationFailed
				res.ErrorCode = ErrorCodeChecksumMismatch
				res.Error = fmt.Sprintf("checksum validation failed for %d migration(s)", len(val.OffendingMigrations))
			}
			return emitResult(stdout, stderr, opts.output, opts.termLog, "", res, func(w io.Writer) {
				renderValidateText(w, val)
			})
		})

	case "health":
		return runWithService(cmdCtx, cfg, stdout, stderr, opts, subcmd, deps, func(svc migrator.Service) int {
			h := svc.HealthCheck(cmdCtx)
			if h.Checks == nil {
				h.Checks = []migrator.HealthChecks{}
			}
			ok := h.Status == migrator.HealthStatusUp
			res := jsonResult{
				OK:       ok,
				Command:  subcmd,
				ExitCode: ExitOK,
				Health:   &h,
			}
			if !ok {
				if deps.SignalErr != nil && deps.SignalErr() != nil {
					res.ExitCode = ExitInterrupted
					res.ErrorCode = ErrorCodeInterrupted
					res.Error = deps.SignalErr().Error()
				} else {
					res.ExitCode = ExitFailure
					res.ErrorCode = ErrorCodeHealthDown
					res.Error = fmt.Sprintf("health check reported %s", h.Status)
				}
			}
			return emitResult(stdout, stderr, opts.output, opts.termLog, "", res, func(w io.Writer) {
				renderHealthText(w, h)
			})
		})

	default:
		return emitSimpleError(stdout, stderr, opts, subcmd, ExitUsageOrConfig, ErrorCodeUsageOrConfig, fmt.Sprintf("unknown command %q", subcmd))
	}
}

func runWithService(
	ctx context.Context,
	cfg *migrator.Config,
	stdout, stderr io.Writer,
	opts globalOptions,
	subcmd string,
	deps Dependencies,
	fn func(migrator.Service) int,
) int {
	newSvc := deps.NewService
	if newSvc == nil {
		newSvc = func(c context.Context, cf *migrator.Config) (migrator.Service, error) {
			return migrator.New(c, cf)
		}
	}
	svc, err := newSvc(ctx, cfg)
	if err != nil {
		code, errCode := classifyError(err, deps.SignalErr)
		return emitSimpleError(stdout, stderr, opts, subcmd, code, errCode, err.Error())
	}
	defer func() {
		if closeErr := svc.Close(); closeErr != nil {
			fmt.Fprintf(stderr, "WARN: error closing migrator service: %v\n", closeErr)
		}
	}()
	return fn(svc)
}

func finishMutation(
	stdout, stderr io.Writer,
	opts globalOptions,
	subcmd, versionName string,
	dryRun bool,
	results *migrator.CreateResults,
	runErr error,
	signalErr func() error,
) int {
	res := jsonResult{
		OK:       true,
		Command:  subcmd,
		ExitCode: ExitOK,
	}
	if results != nil {
		res.Summary = results.Summary
		res.Version = results.Version
	}

	if runErr != nil {
		code, errCode := classifyError(runErr, signalErr)
		if errors.Is(runErr, context.Canceled) && signalErr != nil && signalErr() != nil {
			code, errCode = ExitInterrupted, ErrorCodeInterrupted
		}
		res.OK = false
		res.ExitCode = code
		res.ErrorCode = errCode
		res.Error = runErr.Error()
	} else if results != nil && hasPartialOrFailedSummary(results.Summary) {
		res.OK = false
		res.ExitCode = ExitFailure
		res.ErrorCode = ErrorCodeMigrationFailed
		res.Error = fmt.Sprintf("%s completed with failures: status=%s failedTenants=%d failedMigrations=%d",
			subcmd, results.Summary.Status, results.Summary.FailedTenants, results.Summary.FailedMigrations)
	}

	return emitResult(stdout, stderr, opts.output, opts.termLog, versionName, res, func(w io.Writer) {
		renderApplyText(w, subcmd, versionName, dryRun, results)
	})
}
