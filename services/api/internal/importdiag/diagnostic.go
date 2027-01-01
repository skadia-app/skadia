// Package importdiag defines the diagnostic vocabulary shared by importers,
// storage, and import jobs. Never forward provider or user input as a reason.
package importdiag

import (
	"archive/zip"
	"context"
	"encoding/csv"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/url"
	"os"
	"regexp"
	"strings"
)

// These are also exposed by the packages implementing the limits.
var (
	ErrQuotaExceeded              = errors.New("shadowfs: storage quota exceeded")
	ErrStorageMaintenance         = errors.New("shadowfs: storage maintenance active")
	ErrActivityPhotoLimitExceeded = errors.New("activity photo limit exceeded")
	ErrFileTooLarge               = errors.New("file too large")
	// ErrSomeRecordsFailed marks an import that stored only a part of its file.
	ErrSomeRecordsFailed = errors.New("some records failed")
	// ErrNotTrimmed marks a whole recording stored for an activity whose listed
	// period does not fit it.
	ErrNotTrimmed = errors.New("recording not trimmed")
	// ErrIDTaken marks an activity stored without the ID of its service, which
	// another activity has.
	ErrIDTaken = errors.New("activity id taken")
	// ErrNetworkRequest marks a failed request whose error no longer has the
	// type of the HTTP client, because its address was removed.
	ErrNetworkRequest = errors.New("network request failed")
)

const fallback = "processing failed"

// Fixed reasons may arrive as plain strings from an ImportResult or tracker.
func knownReason(s string) bool {
	switch s {
	case "invalid segment course: coordinates", "invalid segment course: too_few_points",
		"invalid segment course: too_short", "invalid segment course: too_many_points",
		"canceled", "timeout", "file not found", "permission denied", "unexpected end of file",
		"invalid JSON", "unexpected JSON format", "network request failed", "network error", "rate limited",
		"file access failed", "file too large", "invalid archive", "invalid path", "invalid format",
		"privacy zones not recognized", "database error", "storage quota exceeded", "storage maintenance active", "unsupported format", "unsupported export language",
		"missing track data", "activity photo limit exceeded", "invalid timestamp format",
		"some records failed", "recording not trimmed", "activity id taken", "interrupted", "document processing failed", fallback:
		return true
	}
	return false
}

type someRecordsFailed struct{ cause error }

// SomeRecordsFailed wraps the cause for an import that stored only a part of
// its file.
func SomeRecordsFailed(cause error) error { return someRecordsFailed{cause} }

func (e someRecordsFailed) Error() string        { return ErrSomeRecordsFailed.Error() }
func (e someRecordsFailed) Unwrap() error        { return e.cause }
func (e someRecordsFailed) Is(target error) bool { return target == ErrSomeRecordsFailed }

type sqlStateError interface {
	error
	SQLState() string
}

// LogReason adds the cause of a partial failure and the database's error code to
// SafeErrorReason. It is meant for operator logs only.
func LogReason(err error) string {
	reason := SafeErrorReason(err)
	if partial, ok := errors.AsType[someRecordsFailed](err); ok && reason == ErrSomeRecordsFailed.Error() {
		reason += ": " + SafeErrorReason(partial.cause)
	}
	if dbErr, ok := errors.AsType[sqlStateError](err); ok {
		reason += " (SQLSTATE " + dbErr.SQLState() + ")"
	}
	return reason
}

// SafeErrorReason never returns a free-form error, including for errors which
// lost their original type when formatted by a caller.
func SafeErrorReason(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, ErrQuotaExceeded):
		return "storage quota exceeded"
	case errors.Is(err, ErrStorageMaintenance):
		return "storage maintenance active"
	case errors.Is(err, ErrActivityPhotoLimitExceeded):
		return "activity photo limit exceeded"
	case errors.Is(err, ErrFileTooLarge):
		return "file too large"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, ErrSomeRecordsFailed):
		return "some records failed"
	case errors.Is(err, fs.ErrNotExist):
		return "file not found"
	case errors.Is(err, fs.ErrPermission):
		return "permission denied"
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "unexpected end of file"
	case errors.Is(err, zip.ErrFormat), errors.Is(err, zip.ErrChecksum), errors.Is(err, zip.ErrAlgorithm):
		return "invalid archive"
	}
	if _, ok := errors.AsType[*csv.ParseError](err); ok {
		return "invalid format"
	}
	if _, ok := errors.AsType[*xml.SyntaxError](err); ok {
		return "invalid format"
	}
	if _, ok := errors.AsType[*json.SyntaxError](err); ok {
		return "invalid JSON"
	}
	if _, ok := errors.AsType[*json.UnmarshalTypeError](err); ok {
		return "unexpected JSON format"
	}
	if _, ok := errors.AsType[*url.Error](err); ok || errors.Is(err, ErrNetworkRequest) {
		return ErrNetworkRequest.Error()
	}
	// The errors of the operating system inside a file error, such as a full
	// disk, also satisfy net.Error. Look at the file error first.
	_, pathErr := errors.AsType[*fs.PathError](err)
	_, linkErr := errors.AsType[*os.LinkError](err)
	if pathErr || linkErr {
		return "file access failed"
	}
	if _, ok := errors.AsType[net.Error](err); ok {
		return "network error"
	}
	if _, ok := errors.AsType[sqlStateError](err); ok {
		return "database error"
	}
	for cause := err; cause != nil; cause = errors.Unwrap(cause) {
		if reason := cause.Error(); knownReason(reason) {
			return reason
		}
	}
	// Some parsers predate typed errors. Classify them without interpolating
	// any matched text, including filenames and malformed input values.
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "file too large"),
		strings.Contains(msg, "exceeds maximum size"),
		strings.Contains(msg, "exceeds") && strings.Contains(msg, "limit"):
		return "file too large"
	case strings.Contains(msg, "unsupported format"), strings.Contains(msg, "unsupported file"):
		return "unsupported format"
	case strings.Contains(msg, "refusing to replace a stored stream with an empty stream"),
		strings.Contains(msg, "fewer than 2 track points"),
		strings.Contains(msg, "no track points"), strings.Contains(msg, "no tracks found in gpx"), strings.Contains(msg, "no trackpoints found in gpx"), strings.Contains(msg, "no activities found in tcx"),
		strings.Contains(msg, "missing track data"):
		return "missing track data"
	case strings.Contains(msg, "path traversal"), strings.Contains(msg, "outside import root"):
		return "invalid path"
	case strings.Contains(msg, "sqlstate"), strings.Contains(msg, "duplicate key"), strings.Contains(msg, "constraint"):
		return "database error"
	case strings.Contains(msg, "invalid"), strings.Contains(msg, "parse"), strings.Contains(msg, "decode"):
		return "invalid format"
	}
	return fallback
}

const (
	modules = "(?:activities|gear|profile|privacy_zones|media|health|monitoring|courses|routes)"
	formats = "(?:fit|gpx|tcx|csv|json|zip|jpg|jpeg|png|gif|webp|tiff|tif|heic|heif|avif|jxl|mp4|m4v|mov|avi|mkv|webm)"
	index   = "[1-9][0-9]{0,8}"
)

var (
	formatPattern = regexp.MustCompile("^" + formats + "$")
	modulePattern = regexp.MustCompile("^" + modules + "$")
	// The entire label must match. A known reason after an untrusted
	// filename or a field value must never make that text displayable.
	itemPattern = regexp.MustCompile(
		"^(?:activity(?: gear| summary)?|monitoring|gear(?: bike| shoes| component)?|profile|courses?|route|media|privacy zone|" +
			"health(?: uds| sleep| weight| hrv| stress| spo2| blood_pressure| readiness| training_load| fitness_age| hydration)?)" +
			"(?: file " + index + ")?(?:(?: row| record)? " + index + ")?" +
			`(?: \((?:` + formats + `|unknown|sleep_start|sleep_end|start_time|measured_at)\))?$`)
	progressPattern = regexp.MustCompile("^(?:" + modules + ": )?" + index + "/" + index + "$")
)

// FileFormat returns a normalized, recognized extension only.
func FileFormat(ext string) string {
	if formatPattern.MatchString(ext) {
		return ext
	}
	return "unknown"
}

// Module returns only registered export module identifiers.
func Module(name string) string {
	if modulePattern.MatchString(name) {
		return name
	}
	return ""
}

// Progress discards any free-form text and rebuilds counters from numbers.
func Progress(current, total int, msg string) string {
	name, _, _ := strings.Cut(msg, ":")
	module := Module(name)
	if current <= 0 || total <= 0 {
		return module
	}
	if module != "" {
		module += ": "
	}
	return fmt.Sprintf("%s%d/%d", module, current, total)
}

func SafeProgress(msg string) string {
	if progressPattern.MatchString(msg) {
		return msg
	}
	return Module(msg)
}

// ModuleError accepts an approved reason with or without item context.
// Rebuild the message from validated components, dropping arbitrary text.
func ModuleError(module, detail string) string {
	if Module(module) == "" {
		return fallback
	}
	if knownReason(detail) {
		return module + ": " + detail
	}
	item, reason, ok := strings.Cut(detail, ": ")
	if !ok || !itemPattern.MatchString(item) || !knownReason(reason) {
		return module + ": " + fallback
	}
	return module + "/" + item + ": " + reason
}

// JobError revalidates the full message at the persistence boundary.
func JobError(msg string) string {
	// Rows written by earlier versions.
	if msg == "Import durch Server-Neustart unterbrochen. Bitte erneut starten." {
		return "interrupted"
	}
	if knownReason(msg) {
		return msg
	}
	if module, detail, ok := strings.Cut(msg, "/"); ok {
		return ModuleError(module, detail)
	}
	module, reason, ok := strings.Cut(msg, ": ")
	if ok && Module(module) != "" && knownReason(reason) {
		return msg
	}
	return fallback
}

func JobErrors(errs []string) []string {
	result := make([]string, len(errs))
	for i, msg := range errs {
		result[i] = JobError(msg)
	}
	return result
}

// HistoryReason keeps SQL NULL distinct from an error with an unknown reason.
func HistoryReason(reason *string) *string {
	if reason == nil || knownReason(*reason) {
		return reason
	}
	if *reason == "processing timeout — server may have restarted" {
		return new("timeout")
	}
	return new(fallback)
}

func SkipReason(reason string) string {
	switch reason {
	case "", "duplicate", "duplicate_corrected", "deleted", "recording_deleted", "edits_kept", "shared_recording", "date_filtered", "date_parse_error", "format_unsupported", "not_activity_type", "sport_type_error", "limit_reached", "no_geometry", "no_data", "disabled", "workshop_preview_required":
		return reason
	}
	return "unknown"
}
