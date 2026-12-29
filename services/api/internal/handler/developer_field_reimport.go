package handler

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sort"
	"strconv"
	"time"

	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/dbutil"
	"github.com/skadia-app/skadia/services/api/internal/fitimport"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

// errNotFITFile reports that an activity's original file is not a FIT file,
// the only format that carries developer fields.
var errNotFITFile = errors.New("original file is not a FIT file")

// Test hooks.
var (
	reimportParseFIT = fitimport.ParseFIT
	// reimportPause paces the job between activities to limit startup load.
	reimportPause = func(ctx context.Context) error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
			return nil
		}
	}
)

const (
	reimportProgressEvery = 25
	// reimportCreatedMargin widens incremental passes so activities created
	// while the previous pass ran are covered.
	reimportCreatedMargin = 10 * time.Minute
)

// Failure reasons of a single activity. Permanent failures do not block the
// pass from completing; transient ones do, so the next start retries.
const (
	reimportReasonNoFile       = "no_original_file"
	reimportReasonFileMissing  = "file_missing_in_storage"
	reimportReasonNotFIT       = "not_fit"
	reimportReasonParse        = "parse_error"
	reimportReasonPanic        = "panic"
	reimportReasonOwnerChanged = "owner_changed"
	reimportReasonLoad         = "load_error"
	reimportReasonFileChanged  = "file_changed"
	reimportReasonDB           = "db_error"
)

// reimportError classifies why an activity was left unchanged.
type reimportError struct {
	reason    string
	permanent bool
	err       error
}

func (e *reimportError) Error() string { return e.reason + ": " + e.err.Error() }
func (e *reimportError) Unwrap() error { return e.err }

func permanentReimportError(reason string, err error) *reimportError {
	return &reimportError{reason: reason, permanent: true, err: err}
}

func transientReimportError(reason string, err error) *reimportError {
	return &reimportError{reason: reason, err: err}
}

// developerFieldReimportResult summarizes the re-import of one activity.
type developerFieldReimportResult struct {
	Rewritten    int  // stream rows whose developer fields were read again
	Unmatched    int  // unmarked rows with developer fields but no file point at the same time
	PowerChanged bool // the "Power" developer field changed
	// Consolidated: the stored stream holds rows sharing a timestamp (or a
	// backward step), so the write-back's lossless consolidation can merge
	// rows and change the per-point check input; the totals are
	// re-evaluated. The rewrite itself changes no position, altitude,
	// speed or distance.
	Consolidated bool
}

// developerFieldReimportStats counts the outcome of a pass.
type developerFieldReimportStats struct {
	candidates, rewritten, noMatch, unmatchedRows int
	failures                                      map[string]int
	transient                                     int
}

func (s developerFieldReimportStats) logAttrs() []any {
	attrs := []any{"candidates", s.candidates, "rewritten", s.rewritten,
		"no_matching_time", s.noMatch, "unmatched_rows", s.unmatchedRows}
	reasons := make([]string, 0, len(s.failures))
	for r := range s.failures {
		reasons = append(reasons, r)
	}
	sort.Strings(reasons)
	for _, r := range reasons {
		attrs = append(attrs, "failed_"+r, s.failures[r])
	}
	return attrs
}

// RunDeveloperFieldReimport re-reads developer field values from the original
// FIT files of activities whose stored values may differ from a fresh import
// (raw integers from before Scale and Offset were applied, or integer fields
// not yet promoted to their stream columns). See runDeveloperFieldReimport.
func (h *Handler) RunDeveloperFieldReimport(ctx context.Context) error {
	return h.runDeveloperFieldReimport(ctx, database.DeveloperFieldReimportFilter{})
}

// runDeveloperFieldReimport runs one pass.
//
// The first pass searches all activities. Its start time is recorded in
// server_settings once it completes; later starts only search activities
// created since then (minus a margin), which covers imports by instances that
// still ran older code during a rolling update. Recomputes of older activities
// by such instances after the pass are not covered.
//
// Only one instance runs a pass (session advisory lock). The lock only avoids
// duplicate work: correctness comes from the per-activity stream lock in
// RewriteStreams and from the format marker, which excludes rewritten rows.
//
// A pass is recorded as completed unless an activity failed for a transient
// reason (storage, database, concurrent change) or every candidate failed for
// the same reason, which points to a systemic problem. Permanently failing
// activities (no or missing file, not FIT, parse error, panic, owner change)
// stay unchanged and are logged with their IDs.
func (h *Handler) runDeveloperFieldReimport(ctx context.Context, filter database.DeveloperFieldReimportFilter) error {
	if h.ShadowFS == nil {
		return errors.New("developer field reimport: no file storage configured")
	}
	passStart := time.Now()

	ctx = dbaccount.System(ctx, dbaccount.Upkeep)
	lock, err := dbutil.TrySessionLock(ctx, h.DB.Pool, database.LockDeveloperFieldReimport, "developer field reimport")
	if err != nil {
		return err
	}
	if lock == nil {
		slog.Info("developer field reimport skipped: another instance holds the lock")
		return nil
	}
	defer lock.Unlock()

	completedAt, err := h.DB.DeveloperFieldReimportCompletedAt(ctx)
	if err != nil {
		return err
	}
	if completedAt != nil {
		since := completedAt.Add(-reimportCreatedMargin)
		filter.CreatedSince = &since
	}
	candidates, err := h.DB.ListDeveloperFieldReimportCandidates(ctx, filter)
	if err != nil {
		return err
	}
	if len(candidates) > 0 || completedAt == nil {
		slog.Info("developer field reimport starting", "activities", len(candidates), "incremental", completedAt != nil)
	}

	stats := developerFieldReimportStats{candidates: len(candidates), failures: map[string]int{}}
	var users []string // users with rewritten activities, in candidate order
	for i, c := range candidates {
		if i > 0 {
			if err := reimportPause(ctx); err != nil {
				return err // interrupted: not recorded, the next start runs again
			}
		}
		account, err := h.DB.Accounts.WorkAccount(ctx, c.UserID)
		if err != nil {
			return err
		}
		res, err := h.reimportActivityDeveloperFields(account, c)
		var rerr *reimportError
		switch {
		case errors.As(err, &rerr):
			stats.failures[rerr.reason]++
			if !rerr.permanent {
				stats.transient++
			}
			slog.Warn("developer field reimport: activity left unchanged",
				"activity_id", c.ActivityID, "user_id", c.UserID, "reason", rerr.reason,
				"permanent", rerr.permanent, "error", rerr.err)
		case err != nil:
			return err
		case res.Rewritten == 0:
			stats.noMatch++
			slog.Warn("developer field reimport: no stream row matches a point of the original file",
				"activity_id", c.ActivityID, "user_id", c.UserID, "unmatched_rows", res.Unmatched)
		default:
			stats.rewritten++
			stats.unmatchedRows += res.Unmatched
			if res.Unmatched > 0 {
				slog.Warn("developer field reimport: rows without a point in the original file left unchanged",
					"activity_id", c.ActivityID, "user_id", c.UserID, "rows", res.Unmatched)
			}
			if len(users) == 0 || users[len(users)-1] != c.UserID {
				users = append(users, c.UserID) // candidates are ordered by user
			}
			if res.Consolidated {
				if _, err := h.DB.ApplyActivityTotals(account, c.ActivityID, database.TotalsOptions{ExistingOnly: true, Bulk: true}); err != nil {
					slog.Warn("developer field reimport: apply totals failed",
						"activity_id", c.ActivityID, "user_id", c.UserID, "error", err)
				}
			}
			if res.PowerChanged {
				h.recomputeReimportedPower(account, c)
			}
		}
		if (i+1)%reimportProgressEvery == 0 {
			slog.Info("developer field reimport progress", "done", i+1, "of", len(candidates))
		}
	}

	columnFailures, err := h.backfillReimportColumns(ctx, users)
	if err != nil {
		return err
	}

	failed := len(candidates) - stats.rewritten - stats.noMatch
	systemic := len(stats.failures) == 1 && failed == len(candidates) && failed >= 2
	if stats.transient > 0 || systemic {
		slog.Warn("developer field reimport incomplete; it runs again on the next start",
			append(stats.logAttrs(), "systemic", systemic)...)
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// The session lock lives on an otherwise idle connection; confirm it is
	// still held before recording the pass.
	if held, err := lock.Held(ctx); err != nil || !held {
		slog.Warn("developer field reimport: lock lost before completion; it runs again on the next start", "error", err)
		return nil
	}
	if err := h.DB.MarkDeveloperFieldReimportCompleted(ctx, passStart); err != nil {
		return err
	}
	if columnFailures == 0 && (len(candidates) > 0 || completedAt == nil) {
		slog.Info("developer field reimport complete", stats.logAttrs()...)
	}
	return nil
}

func (h *Handler) backfillReimportColumns(ctx context.Context, users []string) (int, error) {
	var columnFailures int
	completed, err := h.DB.RunUserWork(ctx, users, func(account context.Context, uid string) (bool, error) {
		userCtx, cancel := context.WithTimeout(account, 5*time.Minute)
		_, columnErr := backfillSuuntoColumnsForUser(userCtx, h, uid)
		if columnErr != nil {
			columnFailures++
		}
		cancel()
		if h.AnalyticsInvalidator != nil {
			if err := h.AnalyticsInvalidator.PublishAnalyticsInvalidate(uid); err != nil {
				slog.Warn("developer field reimport: analytics invalidate failed", "user_id", uid, "error", err)
			}
		}
		return columnErr == nil, columnErr
	})
	if err != nil {
		if completed+columnFailures != len(users) || ctx.Err() != nil {
			return columnFailures, err
		}
		// Column repairs are independent of the file format marker.
		slog.Warn("developer field reimport: column backfill incomplete", "failed_users", columnFailures, "error", err)
	}
	return columnFailures, nil
}

// recomputeReimportedPower queues the derived results of an activity whose
// "Power" developer field changed.
func (h *Handler) recomputeReimportedPower(ctx context.Context, c database.DeveloperFieldReimportCandidate) {
	if err := h.DB.QueueDerivedRecompute(ctx, c.UserID, []string{c.ActivityID}); err != nil {
		slog.Warn("developer field reimport: recompute of the power not queued", "activity_id", c.ActivityID, "error", err)
	}
}

// classifyOriginalFileError maps an error from loadOriginalActivityFile.
func classifyOriginalFileError(err error) *reimportError {
	var noSuchKey *s3types.NoSuchKey
	switch {
	case errors.Is(err, errNoOriginalFile), errors.Is(err, errMultisportParentOriginal):
		return permanentReimportError(reimportReasonNoFile, err)
	case errors.Is(err, pgx.ErrNoRows), errors.Is(err, os.ErrNotExist),
		errors.Is(err, shadowfs.ErrNotFound), errors.As(err, &noSuchKey):
		return permanentReimportError(reimportReasonFileMissing, err)
	default:
		return transientReimportError(reimportReasonLoad, err)
	}
}

// reimportActivityDeveloperFields re-reads one activity's developer fields
// from its original FIT file, so they hold what a fresh import stores. Only
// stream rows without the format marker that hold developer fields change:
// each gets the file point at the same time (all rows sharing a timestamp
// get the same point), limited to the fields the row already holds (numeric
// keys of older imports become field names, as on a fresh import; fields that
// a fresh import skips, such as invalid values, are dropped), plus the
// stream columns derived from them. Every other column and row stays as
// stored, so edits and corrections are kept. The activity's Suunto columns
// take the values a fresh import extracts. Everything runs in one transaction
// under the activity's stream lock (RewriteStreams). Failures are returned as
// *reimportError; a panic counts as a permanent failure.
func (h *Handler) reimportActivityDeveloperFields(ctx context.Context, c database.DeveloperFieldReimportCandidate) (res developerFieldReimportResult, err error) {
	defer func() {
		if r := recover(); r != nil {
			res = developerFieldReimportResult{}
			err = permanentReimportError(reimportReasonPanic, fmt.Errorf("panic: %v", r))
		}
	}()

	info, fileBytes, err := h.loadOriginalActivityFile(ctx, c.ActivityID)
	if err != nil {
		return res, classifyOriginalFileError(err)
	}
	if info.UserID != c.UserID {
		return res, permanentReimportError(reimportReasonOwnerChanged,
			fmt.Errorf("activity owner changed from %s to %s", c.UserID, info.UserID))
	}
	if info.FileFormat != "fit" {
		return res, permanentReimportError(reimportReasonNotFIT, fmt.Errorf("%w (format %q)", errNotFITFile, info.FileFormat))
	}
	data, err := reimportParseFIT(bytes.NewReader(fileBytes), info.OriginalFilename)
	if err != nil {
		return res, permanentReimportError(reimportReasonParse, err)
	}

	// File points by time; the first point with developer fields wins.
	parsed := make(map[int64]*model.StreamPoint, len(data.Streams))
	for i := range data.Streams {
		p := &data.Streams[i]
		k := p.Time.UTC().UnixMicro()
		if prev, ok := parsed[k]; !ok || (len(prev.DeveloperFields) == 0 && len(p.DeveloperFields) > 0) {
			parsed[k] = p
		}
	}
	// Field numbers per field name, to match numeric keys of older imports.
	numbers := make(map[string][]string, len(data.DeveloperFieldDefs))
	for _, d := range data.DeveloperFieldDefs {
		if d.FieldName != "" {
			numbers[d.FieldName] = append(numbers[d.FieldName], strconv.Itoa(int(d.FieldDefinitionNumber)))
		}
	}

	err = h.DB.RewriteStreams(ctx, c.ActivityID, func(tx pgx.Tx, streams []model.StreamPoint) (bool, error) {
		res = developerFieldReimportResult{}
		var fileID, owner string
		if err := tx.QueryRow(ctx,
			`SELECT COALESCE(file_id::text, ''), user_id::text FROM activities WHERE id = $1`,
			c.ActivityID).Scan(&fileID, &owner); err != nil {
			return false, transientReimportError(reimportReasonDB, err)
		}
		if owner != c.UserID {
			return false, permanentReimportError(reimportReasonOwnerChanged,
				fmt.Errorf("activity owner changed from %s to %s", c.UserID, owner))
		}
		if fileID != info.FileID {
			return false, transientReimportError(reimportReasonFileChanged,
				fmt.Errorf("original file changed from %s to %s", info.FileID, fileID))
		}

		// Streams may hold several rows per timestamp (duplicated streams,
		// see issue #189). The file point is not consumed: every unmarked
		// copy with developer fields gets it, copies without developer
		// fields stay without. On write-back, copyStreams collapses
		// lossless duplicates/complements while keeping genuine conflicts
		// untouched.
		for i := range streams {
			s := &streams[i]
			if s.DeveloperFieldsFormat != 0 || len(s.DeveloperFields) == 0 {
				continue
			}
			p, ok := parsed[s.Time.UTC().UnixMicro()]
			if !ok {
				res.Unmatched++
				continue
			}
			fields := reimportedDeveloperFields(s.DeveloperFields, p.DeveloperFields, numbers)
			if !sameDeveloperFieldNumber(s.DeveloperFields["Power"], fields["Power"]) {
				res.PowerChanged = true
			}
			applyReimportedDeveloperFields(s, fields, p)
			res.Rewritten++
		}
		if res.Rewritten == 0 {
			return false, nil
		}
		res.Consolidated = !activityutil.IsStrictlyMonotonicUnique(streams)
		if _, err := tx.Exec(ctx, `
			UPDATE activities SET
				suunto_vo2max          = COALESCE($3, suunto_vo2max),
				suunto_peak_epoc       = COALESCE($4, suunto_peak_epoc),
				suunto_recovery_time_h = COALESCE($5, suunto_recovery_time_h)
			WHERE id = $1 AND user_id = $2`,
			c.ActivityID, c.UserID, data.SuuntoVO2max, data.SuuntoPeakEPOC, data.SuuntoRecoveryTimeH); err != nil {
			return false, transientReimportError(reimportReasonDB, err)
		}
		return true, nil
	})
	if err != nil {
		if rerr, ok := errors.AsType[*reimportError](err); ok {
			return developerFieldReimportResult{}, rerr
		}
		return developerFieldReimportResult{}, transientReimportError(reimportReasonDB, err)
	}
	return res, nil
}

// reimportedDeveloperFields returns the file point's developer fields that
// correspond to a field the stored row holds: same key, or the stored numeric
// key of an older import matching the field's number.
func reimportedDeveloperFields(stored, file map[string]any, numbers map[string][]string) map[string]any {
	out := make(map[string]any, len(stored))
	for k, v := range file {
		if _, ok := stored[k]; ok {
			out[k] = v
			continue
		}
		for _, n := range numbers[k] {
			if _, ok := stored[n]; ok {
				out[k] = v
				break
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// applyReimportedDeveloperFields stores fields on s with the file point's
// format and sets the promoted columns as a fresh import would: from the file
// point when the field is kept, empty otherwise.
func applyReimportedDeveloperFields(s *model.StreamPoint, fields map[string]any, p *model.StreamPoint) {
	s.DeveloperFields = fields
	s.DeveloperFieldsFormat = 0
	if len(fields) > 0 {
		s.DeveloperFieldsFormat = p.DeveloperFieldsFormat
	}
	has := func(k string) bool { _, ok := fields[k]; return ok }
	s.RunningSmoothnessPct = nil
	if has("running_smoothness") {
		s.RunningSmoothnessPct = p.RunningSmoothnessPct
	}
	s.GlucoseMgDl = nil
	if has("glucose") {
		s.GlucoseMgDl = p.GlucoseMgDl
	}
	s.RadarVehicleCount = nil
	if has("radar_current") {
		s.RadarVehicleCount = p.RadarVehicleCount
	}
	s.RadarTotalCount = nil
	if has("radar_total") {
		s.RadarTotalCount = p.RadarTotalCount
	}
	s.RadarNearestRangeM = nil
	if has("radar_ranges") {
		s.RadarNearestRangeM = p.RadarNearestRangeM
	}
}

// sameDeveloperFieldNumber compares two developer field values numerically,
// whatever numeric type decoding produced; non-numeric values compare by
// their text.
func sameDeveloperFieldNumber(a, b any) bool {
	fa, okA := activityutil.DeveloperFieldNumber(a)
	fb, okB := activityutil.DeveloperFieldNumber(b)
	if okA && okB {
		return fa == fb
	}
	return okA == okB && fmt.Sprint(a) == fmt.Sprint(b)
}
