package cli

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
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

type runner struct {
	ctx    context.Context
	stdout io.Writer
	stderr io.Writer
	opts   globalOptions
	deps   Dependencies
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
	"undo":          true,
	"create-tenant": true,
	"status":        true,
	"pending":       true,
	"validate":      true,
	"health":        true,
	"version":       true,
	"help":          true,
}

func globalFlagKind(name string) (string, bool) {
	switch name {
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

// extractGlobalFlags strips global flags from anywhere in args (before subcommand,
// after subcommand, or after positional args) while preserving `--` and subcommand arguments.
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
			remaining = append(remaining, a)
			remaining = append(remaining, args[i+1:]...)
			break
		}
		name, inlineVal, hasEq := strings.Cut(a, "=")
		if kind, ok := globalFlagKind(name); ok {
			val := inlineVal
			if !hasEq {
				if i+1 >= len(args) {
					recordErr(fmt.Errorf("flag %s requires a value", name))
					continue
				}
				i++
				val = args[i]
			}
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
				if d < 0 {
					recordErr(fmt.Errorf("invalid --timeout %q: must be non-negative", val))
					continue
				}
				opts.timeout = d
			case "termination-log":
				opts.termLog = strings.TrimSpace(val)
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
	if firstErr != nil {
		return "", nil, opts, false, false, firstErr
	}

	if len(remaining) == 0 {
		return "serve", nil, opts, helpReq, versionReq, nil
	}

	if versionReq {
		return "version", remaining, opts, helpReq, true, nil
	}

	if knownSubcommands[remaining[0]] {
		return remaining[0], remaining[1:], opts, helpReq, false, nil
	}

	if strings.HasPrefix(remaining[0], "-") {
		return "", nil, opts, helpReq, false, fmt.Errorf("unknown flag %q", remaining[0])
	}

	return "", nil, opts, helpReq, false, fmt.Errorf("unknown command %q (run 'migrator help' for usage)", remaining[0])
}

func usageText() string {
	return `migrator — multi-tenant database migration tool and service

Usage:
  migrator [global flags]                           Start HTTP/GraphQL server (default)
  migrator serve [global flags]                     Start HTTP/GraphQL server
  migrator apply --version-name <name> [--dry-run]  Apply pending migrations and scripts
  migrator sync --version-name <name> [--dry-run]   Mark migrations applied without executing
  migrator repair --version-name <name> [--dry-run] Update stored checksums for modified files
  migrator undo --version-name <name> [flags]       Revert latest version (or inclusively down through --target-version)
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

type boolFlagger interface {
	IsBoolFlag() bool
}

// parseFlagSetFlexible moves non-bool flags before positional arguments (deriving value
// flags directly from fs.VisitAll) and preserves `--` end-of-options semantics.
func parseFlagSetFlexible(fs *flag.FlagSet, args []string) error {
	valueFlags := map[string]bool{}
	fs.VisitAll(func(f *flag.Flag) {
		if bf, ok := f.Value.(boolFlagger); ok && bf.IsBoolFlag() {
			return
		}
		valueFlags["-"+f.Name] = true
		valueFlags["--"+f.Name] = true
	})

	var flagsPart, posPart []string
	hasTerminator := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			hasTerminator = true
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
	reordered := append(flagsPart, posPart...)
	if hasTerminator {
		reordered = append(append(flagsPart, "--"), posPart...)
	}
	return fs.Parse(reordered)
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

func withCommandContext(ctx context.Context, cfg *migrator.Config, cmd, outputFormat string, timeout time.Duration) (context.Context, context.CancelFunc) {
	ctx = common.NormalizeContext(ctx)
	logLevel := cfg.LogLevel
	if outputFormat == outputFormatJSON {
		// Suppress stderr log lines so merged log streams (e.g. kubectl logs | jq) stay pure JSON.
		logLevel = common.LogLevelNone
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
	r := &runner{ctx: ctx, stdout: stdout, stderr: stderr, opts: opts, deps: deps}
	if err != nil {
		return r.emitError("cli", ExitUsageOrConfig, ErrorCodeUsageOrConfig, err.Error())
	}

	if helpReq || subcmd == "help" {
		fmt.Fprint(r.stdout, usageText())
		return ExitOK
	}

	if versionReq || subcmd == "version" {
		if len(rest) > 0 {
			return r.emitError("version", ExitUsageOrConfig, ErrorCodeUsageOrConfig, fmt.Sprintf("unexpected argument %q", rest[0]))
		}
		res := jsonResult{
			OK:          true,
			Command:     "version",
			ExitCode:    ExitOK,
			VersionInfo: deps.VersionInfo,
		}
		return emitResult(r.stdout, r.stderr, r.opts.output, r.opts.termLog, "", res, func(w io.Writer) {
			renderVersionText(w, deps.VersionInfo)
		})
	}

	switch subcmd {
	case "serve":
		if len(rest) > 0 {
			return r.emitError("serve", ExitUsageOrConfig, ErrorCodeUsageOrConfig, fmt.Sprintf("unexpected argument %q", rest[0]))
		}
		return r.runServe()
	case "apply", "sync", "repair":
		return r.runApplyLike(subcmd, rest)
	case "undo":
		return r.runUndo(rest)
	case "create-tenant":
		return r.runCreateTenant(rest)
	case "status":
		return r.runStatus(rest)
	case "pending":
		return r.runPending(rest)
	case "validate":
		if len(rest) > 0 {
			return r.emitError("validate", ExitUsageOrConfig, ErrorCodeUsageOrConfig, fmt.Sprintf("unexpected argument %q", rest[0]))
		}
		return r.runValidate()
	case "health":
		if len(rest) > 0 {
			return r.emitError("health", ExitUsageOrConfig, ErrorCodeUsageOrConfig, fmt.Sprintf("unexpected argument %q", rest[0]))
		}
		return r.runHealth()
	default:
		return r.emitError(subcmd, ExitUsageOrConfig, ErrorCodeUsageOrConfig, fmt.Sprintf("unknown command %q", subcmd))
	}
}

func (r *runner) emitError(cmd string, exitCode int, errCode, msg string) int {
	return emitResult(r.stdout, r.stderr, r.opts.output, r.opts.termLog, "", jsonResult{
		OK:        false,
		Command:   cmd,
		ExitCode:  exitCode,
		ErrorCode: errCode,
		Error:     msg,
	}, nil)
}

func (r *runner) loadConfig(subcmd string) (*migrator.Config, bool) {
	cfg, err := migrator.LoadConfigFile(r.opts.configFile)
	if err != nil {
		r.emitError(subcmd, ExitUsageOrConfig, ErrorCodeUsageOrConfig, fmt.Sprintf("error reading config file %q: %v", r.opts.configFile, err))
		return nil, false
	}
	return cfg, true
}

func (r *runner) runServe() int {
	cfg, ok := r.loadConfig("serve")
	if !ok {
		return ExitUsageOrConfig
	}
	if r.deps.Serve == nil {
		return r.emitError("serve", ExitFailure, ErrorCodeMigrationFailed, "serve handler is not configured")
	}
	if err := r.deps.Serve(r.ctx, r.deps.VersionInfo, cfg); err != nil {
		code, errCode := classifyError(err, r.deps.SignalErr)
		return r.emitError("serve", code, errCode, err.Error())
	}
	return ExitOK
}

func (r *runner) withService(subcmd string, fn func(context.Context, migrator.Service) int) int {
	cfg, ok := r.loadConfig(subcmd)
	if !ok {
		return ExitUsageOrConfig
	}
	cmdCtx, cancel := withCommandContext(r.ctx, cfg, subcmd, r.opts.output, r.opts.timeout)
	defer cancel()

	newSvc := r.deps.NewService
	if newSvc == nil {
		newSvc = func(c context.Context, cf *migrator.Config) (migrator.Service, error) {
			return migrator.New(c, cf)
		}
	}
	svc, err := newSvc(cmdCtx, cfg)
	if err != nil {
		code, errCode := classifyError(err, r.deps.SignalErr)
		return r.emitError(subcmd, code, errCode, err.Error())
	}
	defer func() {
		if closeErr := svc.Close(); closeErr != nil {
			fmt.Fprintf(r.stderr, "WARN: error closing migrator service: %v\n", closeErr)
		}
	}()
	return fn(cmdCtx, svc)
}

func (r *runner) finishMutation(subcmd, versionName string, dryRun bool, results *migrator.CreateResults, runErr error) int {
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
		code, errCode := classifyError(runErr, r.deps.SignalErr)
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

	return emitResult(r.stdout, r.stderr, r.opts.output, r.opts.termLog, versionName, res, func(w io.Writer) {
		renderApplyText(w, subcmd, versionName, dryRun, results)
	})
}

func (r *runner) runApplyLike(subcmd string, rest []string) int {
	fs, errBuf := newFlagSet(subcmd)
	var versionName string
	var dryRun bool
	fs.StringVar(&versionName, "version-name", os.Getenv("MIGRATOR_VERSION_NAME"), "version name for audit trail")
	fs.BoolVar(&dryRun, "dry-run", false, "run without committing changes")
	if err := parseFlagSetFlexible(fs, rest); err != nil {
		return r.emitError(subcmd, ExitUsageOrConfig, ErrorCodeUsageOrConfig, strings.TrimSpace(errBuf.String()))
	}
	if fs.NArg() > 0 {
		return r.emitError(subcmd, ExitUsageOrConfig, ErrorCodeUsageOrConfig, fmt.Sprintf("unexpected argument %q", fs.Arg(0)))
	}
	versionName = strings.TrimSpace(versionName)
	if versionName == "" {
		return r.emitError(subcmd, ExitUsageOrConfig, ErrorCodeUsageOrConfig, "--version-name is required (or set MIGRATOR_VERSION_NAME)")
	}
	action := migrator.ActionApply
	if subcmd == "sync" {
		action = migrator.ActionSync
	} else if subcmd == "repair" {
		action = migrator.ActionRepair
	}
	return r.withService(subcmd, func(ctx context.Context, svc migrator.Service) int {
		results, runErr := svc.Apply(ctx, migrator.ApplyOptions{
			VersionName: versionName,
			Action:      action,
			DryRun:      dryRun,
		})
		return r.finishMutation(subcmd, versionName, dryRun, results, runErr)
	})
}

func (r *runner) runUndo(rest []string) int {
	fs, errBuf := newFlagSet("undo")
	var versionName, targetVersionRaw string
	var dryRun, continueOnError bool
	fs.StringVar(&versionName, "version-name", os.Getenv("MIGRATOR_VERSION_NAME"), "version name for audit trail")
	fs.StringVar(&targetVersionRaw, "target-version", "", "optional inclusive target version ID to undo down through (0 undoes all)")
	fs.BoolVar(&continueOnError, "continue-on-error", false, "execute undo statements individually and continue past errors (recovery mode)")
	fs.BoolVar(&dryRun, "dry-run", false, "preview undo plan without executing SQL/JS")
	if err := parseFlagSetFlexible(fs, rest); err != nil {
		return r.emitError("undo", ExitUsageOrConfig, ErrorCodeUsageOrConfig, strings.TrimSpace(errBuf.String()))
	}
	if fs.NArg() > 0 {
		return r.emitError("undo", ExitUsageOrConfig, ErrorCodeUsageOrConfig, fmt.Sprintf("unexpected argument %q", fs.Arg(0)))
	}
	versionName = strings.TrimSpace(versionName)
	if versionName == "" {
		return r.emitError("undo", ExitUsageOrConfig, ErrorCodeUsageOrConfig, "--version-name is required (or set MIGRATOR_VERSION_NAME)")
	}
	var targetVersion *int32
	if strings.TrimSpace(targetVersionRaw) != "" {
		parsed, err := strconv.ParseInt(strings.TrimSpace(targetVersionRaw), 10, 32)
		if err != nil || parsed < 0 {
			return r.emitError("undo", ExitUsageOrConfig, ErrorCodeUsageOrConfig, fmt.Sprintf("invalid --target-version %q: must be a non-negative integer", targetVersionRaw))
		}
		tv := int32(parsed)
		targetVersion = &tv
	}
	return r.withService("undo", func(ctx context.Context, svc migrator.Service) int {
		results, runErr := svc.Undo(ctx, migrator.UndoOptions{
			VersionName:     versionName,
			TargetVersion:   targetVersion,
			ContinueOnError: continueOnError,
			DryRun:          dryRun,
		})
		return r.finishMutation("undo", versionName, dryRun, results, runErr)
	})
}

func (r *runner) runCreateTenant(rest []string) int {
	fs, errBuf := newFlagSet("create-tenant")
	var tenantName, versionName string
	var dryRun, syncMode bool
	fs.StringVar(&tenantName, "tenant", "", "tenant name to create")
	fs.StringVar(&versionName, "version-name", os.Getenv("MIGRATOR_VERSION_NAME"), "version name for audit trail")
	fs.BoolVar(&dryRun, "dry-run", false, "run without committing changes")
	fs.BoolVar(&syncMode, "sync", false, "mark tenant migrations applied without executing")
	if err := parseFlagSetFlexible(fs, rest); err != nil {
		return r.emitError("create-tenant", ExitUsageOrConfig, ErrorCodeUsageOrConfig, strings.TrimSpace(errBuf.String()))
	}
	if fs.NArg() > 1 {
		return r.emitError("create-tenant", ExitUsageOrConfig, ErrorCodeUsageOrConfig, fmt.Sprintf("expected at most 1 tenant argument, got %d", fs.NArg()))
	}
	if fs.NArg() == 1 {
		pos := strings.TrimSpace(fs.Arg(0))
		if tenantName != "" && tenantName != pos {
			return r.emitError("create-tenant", ExitUsageOrConfig, ErrorCodeUsageOrConfig, fmt.Sprintf("conflicting tenant names: %q and %q", tenantName, pos))
		}
		tenantName = pos
	}
	tenantName = strings.TrimSpace(tenantName)
	if tenantName == "" {
		return r.emitError("create-tenant", ExitUsageOrConfig, ErrorCodeUsageOrConfig, "tenant name is required: migrator create-tenant <name>")
	}
	versionName = strings.TrimSpace(versionName)
	if versionName == "" {
		versionName = "create-tenant-" + tenantName
	}
	action := migrator.ActionApply
	if syncMode {
		action = migrator.ActionSync
	}
	return r.withService("create-tenant", func(ctx context.Context, svc migrator.Service) int {
		results, runErr := svc.CreateTenant(ctx, tenantName, migrator.ApplyOptions{
			VersionName: versionName,
			Action:      action,
			DryRun:      dryRun,
		})
		return r.finishMutation("create-tenant", versionName, dryRun, results, runErr)
	})
}

func checkStrictStatus(st migrator.StatusOverview, tenantFilter *string) string {
	if tenantFilter != nil {
		for _, t := range st.Tenants {
			if t.Tenant == *tenantFilter {
				if !t.UpToDate || t.PendingCount > 0 || len(t.ChecksumMismatches) > 0 || t.LastFailure != nil {
					return fmt.Sprintf("status --strict check failed for tenant %q: upToDate=%v pendingCount=%d checksumMismatches=%d hasFailure=%v",
						t.Tenant, t.UpToDate, t.PendingCount, len(t.ChecksumMismatches), t.LastFailure != nil)
				}
				return ""
			}
		}
		return fmt.Sprintf("status --strict check failed: tenant %q not found", *tenantFilter)
	}
	if !st.ChecksumValid || st.OutOfDateTenants > 0 || st.FailedTenants > 0 || st.TotalPendingMigrations > 0 {
		return fmt.Sprintf("status --strict check failed: checksumValid=%v outOfDateTenants=%d failedTenants=%d totalPendingMigrations=%d",
			st.ChecksumValid, st.OutOfDateTenants, st.FailedTenants, st.TotalPendingMigrations)
	}
	return ""
}

func (r *runner) runStatus(rest []string) int {
	fs, errBuf := newFlagSet("status")
	var tenantFilter string
	var strict bool
	fs.StringVar(&tenantFilter, "tenant", "", "optional tenant filter")
	fs.BoolVar(&strict, "strict", false, "exit 1 if checksums are invalid or any migration is pending/failed")
	if err := parseFlagSetFlexible(fs, rest); err != nil {
		return r.emitError("status", ExitUsageOrConfig, ErrorCodeUsageOrConfig, strings.TrimSpace(errBuf.String()))
	}
	if fs.NArg() > 0 {
		return r.emitError("status", ExitUsageOrConfig, ErrorCodeUsageOrConfig, fmt.Sprintf("unexpected argument %q", fs.Arg(0)))
	}
	var tenantPtr *string
	if t := strings.TrimSpace(tenantFilter); t != "" {
		tenantPtr = &t
	}
	return r.withService("status", func(ctx context.Context, svc migrator.Service) int {
		st, runErr := svc.Status(ctx, tenantPtr)
		if runErr != nil {
			code, errCode := classifyError(runErr, r.deps.SignalErr)
			return r.emitError("status", code, errCode, runErr.Error())
		}
		if st.Tenants == nil {
			st.Tenants = []migrator.TenantStatus{}
		}
		res := jsonResult{
			OK:       true,
			Command:  "status",
			ExitCode: ExitOK,
			Status:   &st,
		}
		if strict {
			if msg := checkStrictStatus(st, tenantPtr); msg != "" {
				res.OK = false
				res.ExitCode = ExitFailure
				res.ErrorCode = ErrorCodeStatusNotReady
				res.Error = msg
			}
		}
		return emitResult(r.stdout, r.stderr, r.opts.output, r.opts.termLog, "", res, func(w io.Writer) {
			renderStatusText(w, st)
		})
	})
}

func (r *runner) runPending(rest []string) int {
	fs, errBuf := newFlagSet("pending")
	var tenantFilter, sourceDir, migTypeRaw string
	fs.StringVar(&tenantFilter, "tenant", "", "optional tenant filter")
	fs.StringVar(&sourceDir, "source-dir", "", "optional source directory filter")
	fs.StringVar(&migTypeRaw, "type", "", "optional migration type filter")
	if err := parseFlagSetFlexible(fs, rest); err != nil {
		return r.emitError("pending", ExitUsageOrConfig, ErrorCodeUsageOrConfig, strings.TrimSpace(errBuf.String()))
	}
	if fs.NArg() > 0 {
		return r.emitError("pending", ExitUsageOrConfig, ErrorCodeUsageOrConfig, fmt.Sprintf("unexpected argument %q", fs.Arg(0)))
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
			return r.emitError("pending", ExitUsageOrConfig, ErrorCodeUsageOrConfig, mtErr.Error())
		}
		filters.MigrationType = &mt
		hasFilter = true
	}
	var filterPtr *migrator.PendingMigrationFilters
	if hasFilter {
		filterPtr = &filters
	}
	return r.withService("pending", func(ctx context.Context, svc migrator.Service) int {
		pending, runErr := svc.Pending(ctx, filterPtr)
		if runErr != nil {
			code, errCode := classifyError(runErr, r.deps.SignalErr)
			return r.emitError("pending", code, errCode, runErr.Error())
		}
		if pending == nil {
			pending = []migrator.PendingMigration{}
		}
		res := jsonResult{
			OK:       true,
			Command:  "pending",
			ExitCode: ExitOK,
			Pending:  &pending,
		}
		return emitResult(r.stdout, r.stderr, r.opts.output, r.opts.termLog, "", res, func(w io.Writer) {
			renderPendingText(w, pending)
		})
	})
}

func (r *runner) runValidate() int {
	return r.withService("validate", func(ctx context.Context, svc migrator.Service) int {
		val, runErr := svc.Validate(ctx)
		if runErr != nil {
			code, errCode := classifyError(runErr, r.deps.SignalErr)
			return r.emitError("validate", code, errCode, runErr.Error())
		}
		if val.OffendingMigrations == nil {
			val.OffendingMigrations = []migrator.Migration{}
		}
		res := jsonResult{
			OK:         val.Valid,
			Command:    "validate",
			ExitCode:   ExitOK,
			Validation: &val,
		}
		if !val.Valid {
			res.ExitCode = ExitValidationFailed
			res.ErrorCode = ErrorCodeChecksumMismatch
			res.Error = fmt.Sprintf("checksum validation failed for %d migration(s)", len(val.OffendingMigrations))
		}
		return emitResult(r.stdout, r.stderr, r.opts.output, r.opts.termLog, "", res, func(w io.Writer) {
			renderValidateText(w, val)
		})
	})
}

func (r *runner) runHealth() int {
	return r.withService("health", func(ctx context.Context, svc migrator.Service) int {
		h := svc.HealthCheck(ctx)
		if h.Checks == nil {
			h.Checks = []migrator.HealthChecks{}
		}
		ok := h.Status == migrator.HealthStatusUp
		res := jsonResult{
			OK:       ok,
			Command:  "health",
			ExitCode: ExitOK,
			Health:   &h,
		}
		if !ok {
			if r.deps.SignalErr != nil && r.deps.SignalErr() != nil {
				res.ExitCode = ExitInterrupted
				res.ErrorCode = ErrorCodeInterrupted
				res.Error = r.deps.SignalErr().Error()
			} else {
				res.ExitCode = ExitFailure
				res.ErrorCode = ErrorCodeHealthDown
				res.Error = fmt.Sprintf("health check reported %s", h.Status)
			}
		}
		return emitResult(r.stdout, r.stderr, r.opts.output, r.opts.termLog, "", res, func(w io.Writer) {
			renderHealthText(w, h)
		})
	})
}
