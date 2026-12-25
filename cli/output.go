package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"unicode/utf8"

	"github.com/lukaszbudnik/migrator/v5/pkg/migrator"
	"github.com/lukaszbudnik/migrator/v5/types"
)

const (
	outputFormatText  = "text"
	outputFormatJSON  = "json"
	maxTermLogBytes   = 4096
	maxTermErrLen     = 1024
	maxTermVersionLen = 256
)

type jsonResult struct {
	OK          bool                         `json:"ok"`
	Command     string                       `json:"command"`
	ExitCode    int                          `json:"exitCode"`
	ErrorCode   string                       `json:"errorCode,omitempty"`
	Error       string                       `json:"error,omitempty"`
	VersionInfo *types.VersionInfo           `json:"versionInfo,omitempty"`
	Summary     *migrator.Summary            `json:"summary,omitempty"`
	Version     *migrator.Version            `json:"version,omitempty"`
	Status      *migrator.StatusOverview     `json:"status,omitempty"`
	Pending     *[]migrator.PendingMigration `json:"pending,omitempty"`
	Validation  *migrator.ValidationResult   `json:"validation,omitempty"`
	Health      *migrator.HealthResponse     `json:"health,omitempty"`
}

type terminationSummary struct {
	Command           string `json:"command"`
	OK                bool   `json:"ok"`
	ExitCode          int    `json:"exitCode"`
	VersionID         *int32 `json:"versionId,omitempty"`
	VersionName       string `json:"versionName,omitempty"`
	Status            string `json:"status,omitempty"`
	MigrationsApplied *int32 `json:"migrationsApplied,omitempty"`
	ScriptsApplied    *int32 `json:"scriptsApplied,omitempty"`
	FailedTenants     *int32 `json:"failedTenants,omitempty"`
	FailedMigrations  *int32 `json:"failedMigrations,omitempty"`
	ErrorCode         string `json:"errorCode,omitempty"`
	Error             string `json:"error,omitempty"`
}

func truncateString(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	cut := maxLen - 3
	if cut < 0 {
		cut = 0
	}
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "..."
}

func writeJSON(w io.Writer, res jsonResult) {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(res)
}

func encodeJSONNoEscape(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func writeTerminationLog(path string, stderr io.Writer, term terminationSummary) {
	if strings.TrimSpace(path) == "" {
		return
	}
	if term.Error != "" {
		term.Error = truncateString(term.Error, maxTermErrLen)
	}
	if term.VersionName != "" {
		term.VersionName = truncateString(term.VersionName, maxTermVersionLen)
	}
	data, err := encodeJSONNoEscape(term)
	if err != nil {
		fmt.Fprintf(stderr, "WARN: failed to marshal termination log: %v\n", err)
		return
	}
	// Guarantee final JSON stays strictly within Kubernetes's 4096-byte /dev/termination-log cap.
	for len(data) > maxTermLogBytes && (len(term.Error) > 16 || len(term.VersionName) > 16) {
		if len(term.Error) > 16 {
			term.Error = truncateString(term.Error, len(term.Error)/2)
		} else {
			term.VersionName = truncateString(term.VersionName, len(term.VersionName)/2)
		}
		if next, encErr := encodeJSONNoEscape(term); encErr == nil {
			data = next
		} else {
			break
		}
	}
	if err := os.WriteFile(path, data, 0644); err != nil {
		fmt.Fprintf(stderr, "WARN: failed to write termination log %q: %v\n", path, err)
	}
}

func buildTerminationSummary(res jsonResult, versionName string) terminationSummary {
	term := terminationSummary{
		Command:     res.Command,
		OK:          res.OK,
		ExitCode:    res.ExitCode,
		VersionName: versionName,
		ErrorCode:   res.ErrorCode,
		Error:       res.Error,
	}
	if res.Summary != nil {
		vid := res.Summary.VersionID
		migs := res.Summary.MigrationsGrandTotal
		scripts := res.Summary.ScriptsGrandTotal
		ft := res.Summary.FailedTenants
		fm := res.Summary.FailedMigrations
		term.VersionID = &vid
		term.Status = string(res.Summary.Status)
		term.MigrationsApplied = &migs
		term.ScriptsApplied = &scripts
		term.FailedTenants = &ft
		term.FailedMigrations = &fm
	}
	if res.Version != nil && term.VersionName == "" {
		term.VersionName = res.Version.Name
	}
	if res.Status != nil {
		ft := res.Status.FailedTenants
		term.FailedTenants = &ft
		if res.Status.LastVersionStatus != nil && term.Status == "" {
			term.Status = string(*res.Status.LastVersionStatus)
		}
	}
	if res.Health != nil && term.Status == "" {
		term.Status = string(res.Health.Status)
	}
	return term
}

func emitResult(stdout, stderr io.Writer, format, termLog, versionName string, res jsonResult, renderText func(io.Writer)) int {
	if format == outputFormatJSON {
		writeJSON(stdout, res)
	} else {
		if renderText != nil {
			renderText(stdout)
		}
		if res.Error != "" {
			fmt.Fprintf(stderr, "ERROR: %s\n", res.Error)
		}
	}
	writeTerminationLog(termLog, stderr, buildTerminationSummary(res, versionName))
	return res.ExitCode
}

func renderApplyText(w io.Writer, cmd, versionName string, dryRun bool, res *migrator.CreateResults) {
	if res == nil || res.Summary == nil {
		return
	}
	s := res.Summary
	mode := ""
	if dryRun {
		mode = " (dry-run)"
	}
	fmt.Fprintf(w, "%s%s: version=%s id=%d status=%s duration=%.3fs tenants=%d migrations=%d scripts=%d failedTenants=%d failedMigrations=%d\n",
		cmd, mode, versionName, s.VersionID, s.Status, s.Duration,
		s.Tenants, s.MigrationsGrandTotal, s.ScriptsGrandTotal,
		s.FailedTenants, s.FailedMigrations)
}

func renderStatusText(w io.Writer, st migrator.StatusOverview) {
	lastStatus := "none"
	if st.LastVersionStatus != nil {
		lastStatus = string(*st.LastVersionStatus)
	}
	fmt.Fprintf(w, "Tenants: %d total, %d up-to-date, %d out-of-date, %d failed | Pending: %d | Checksum valid: %v | Last version: %s\n",
		st.TotalTenants, st.UpToDateTenants, st.OutOfDateTenants, st.FailedTenants,
		st.TotalPendingMigrations, st.ChecksumValid, lastStatus)
	if len(st.Tenants) == 0 {
		return
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "TENANT\tAPPLIED\tPENDING\tUP_TO_DATE\tCHECKSUM_MISMATCHES\tLAST_FAILURE")
	for _, t := range st.Tenants {
		failure := "-"
		if t.LastFailure != nil {
			failure = t.LastFailure.File
		}
		fmt.Fprintf(tw, "%s\t%d\t%d\t%v\t%d\t%s\n",
			t.Tenant, t.AppliedCount, t.PendingCount, t.UpToDate, len(t.ChecksumMismatches), failure)
	}
	_ = tw.Flush()
}

func renderPendingText(w io.Writer, pending []migrator.PendingMigration) {
	if len(pending) == 0 {
		fmt.Fprintln(w, "No pending migrations.")
		return
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "SCHEMA\tTYPE\tFILE\tCHECKSUM")
	for _, p := range pending {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", p.Schema, p.MigrationType, p.File, p.CheckSum)
	}
	_ = tw.Flush()
}

func renderValidateText(w io.Writer, val migrator.ValidationResult) {
	if val.Valid {
		fmt.Fprintln(w, "Checksums valid.")
		return
	}
	fmt.Fprintf(w, "Checksum validation failed (%d offending file(s)):\n", len(val.OffendingMigrations))
	for _, m := range val.OffendingMigrations {
		fmt.Fprintf(w, "  - %s (checksum %s)\n", m.File, m.CheckSum)
	}
}

func renderHealthText(w io.Writer, h migrator.HealthResponse) {
	fmt.Fprintf(w, "Status: %s\n", h.Status)
	for _, c := range h.Checks {
		details := ""
		if c.Data != nil && c.Data.Details != "" {
			details = " (" + c.Data.Details + ")"
		}
		fmt.Fprintf(w, "  - %s: %s%s\n", c.Name, c.Status, details)
	}
}

func renderVersionText(w io.Writer, info *types.VersionInfo) {
	if info == nil {
		fmt.Fprintln(w, "migrator (version unknown)")
		return
	}
	release := info.Release
	if release == "" {
		release = "dev"
	}
	sha := info.Sha
	if sha == "" {
		sha = "unknown"
	}
	fmt.Fprintf(w, "migrator %s (%s)\n", release, sha)
}
