package handler

// activity_edit_ops.go — non-destructive Trim, Split, and Merge operations.
//
// Design principles:
//   - Original stream data is never deleted (edits are logical).
//   - Every operation is recorded in the activity_edits table (audit log).
//   - For trim: update activity metadata to reflect the trimmed window.
//   - For split: create a second activity record with a copy of the stored
//     stream points of its window.
//   - For merge: copy selected stream columns or metadata from source→target.
//   - Every operation also appends a record to the .edits.json sidecar in S3.
//
// Trim and split values: the window values come from editor.WindowMetrics,
// the derivation a reprocess replays (recompute_edit_window.go), so a
// reprocess right after an edit changes nothing. The governed totals of the
// window (distance, elevation, moving time and the speeds) are file values
// with origin edited and go through the value decision write path
// (ApplyActivityTotalsTx); the other window values are written directly.
//
// Lock order of trim and split, outer to inner:
//
//	activity_postprocess:<id>  AcquireActivityPostProcessLock (session lock;
//	                           serializes against a reprocess, which replays
//	                           the recorded windows, and against other edits)
//	  activity_streams:<id>    WithActivityStreamsLock (the one transaction
//	                           that writes window, audit rows and totals)
//	    value transition row   LockValueTransitionTx (split in one step only)
//	      activities row, activity_value_decisions rows
//	                           ApplyActivityTotalsTx in the same transaction
//	                           (it takes the stream lock again, which is
//	                           re-entrant within the transaction)
//
// Every writer of decision rows holds the activity's stream lock, so the
// window update of the activity row before ApplyActivityTotalsTx cannot
// deadlock with another decision writer. Nothing inside the transaction opens
// another pool transaction on the same activity; AfterTotalsChange runs after
// the commit.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/activitytime"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/editor"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/pmc"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// ── Trim ──────────────────────────────────────────────────────────────────────

// TrimActivity logically trims the start and/or end of an activity.
// The original streams are not deleted; the activity metadata is updated to
// reflect the new time window and recalculated metrics (recordTrim).
//
// POST /api/v1/activities/{id}/trim
// Body: { "trim_start": "RFC3339", "trim_end": "RFC3339" }
// 409 split_in_progress while a split in one step of the activity is
// pending or running.
func (h *Handler) TrimActivity(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	activityID := chi.URLParam(r, "id")
	ctx := r.Context()

	// Ownership check.
	activity, err := h.DB.GetActivity(ctx, activityID)
	if err != nil {
		slog.Error("trim: get activity failed", "id", activityID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load activity", r.URL.Path)
		return
	}
	if activity == nil || activity.UserID != userID {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	}

	var req struct {
		TrimStart *string `json:"trim_start"` // RFC3339 timestamp (optional)
		TrimEnd   *string `json:"trim_end"`   // RFC3339 timestamp (optional)
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid JSON body", r.URL.Path)
		return
	}
	if req.TrimStart == nil && req.TrimEnd == nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "at least one of trim_start or trim_end is required", r.URL.Path)
		return
	}

	// Parse timestamps.
	var trimStart, trimEnd *time.Time
	if req.TrimStart != nil {
		t, err := time.Parse(time.RFC3339, *req.TrimStart)
		if err != nil {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "trim_start is not a valid RFC3339 timestamp", r.URL.Path)
			return
		}
		trimStart = &t
	}
	if req.TrimEnd != nil {
		t, err := time.Parse(time.RFC3339, *req.TrimEnd)
		if err != nil {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "trim_end is not a valid RFC3339 timestamp", r.URL.Path)
			return
		}
		trimEnd = &t
	}

	if _, err := h.recordTrim(ctx, activityID, userID, trimStart, trimEnd, trimNarrow); err != nil {
		writeTrimError(w, r, activityID, err)
		return
	}
	h.refreshActivityFilePathBestEffort(ctx, userID, activityID, "")

	// Append trim edits to the S3 sidecar.
	h.appendSidecarEdits(ctx, userID, activityID, []editor.Edit{
		{
			Type:      "trim_start",
			Timestamp: req.TrimStart,
		},
		{
			Type:      "trim_end",
			Timestamp: req.TrimEnd,
		},
	})

	// Return updated activity.
	updated, err := h.DB.GetActivity(ctx, activityID)
	if err != nil || updated == nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to reload activity", r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, updated)
}

// Errors of recordTrim that describe a trim the caller asked for wrongly.
var (
	errTrimBoundsOrder   = errors.New("trim_start must be before trim_end")
	errTrimOutsideWindow = errors.New("trim bounds must lie inside the activity's current time range")
	errTrimOutsideSplit  = errors.New("trim bounds must lie inside the part of the recording this activity covers after its splits")
	errDraftTrimInvalid  = errors.New("edit draft holds an invalid trim")
)

// Machine-readable codes of the trim errors the editor tells apart.
const (
	trimOutsideWindowCode = "trim_outside_window"
	trimOutsideSplitCode  = "trim_outside_split"
	// trimStateChangedCode: the stored altitude or the original file kept
	// changing while the trim ran, through every attempt; the same request
	// can be sent again (409).
	trimStateChangedCode = "trim_state_changed"
)

// writeTrimError answers a failed recordTrim: request errors as 400/422, a
// pending split in one step as 409 split_in_progress, a state that kept
// changing through every attempt as 409 trim_state_changed, everything else
// as 500.
func writeTrimError(w http.ResponseWriter, r *http.Request, activityID string, err error) {
	if inProgress, ok := errors.AsType[*database.SplitInProgressError](err); ok {
		writeSplitInProgress(w, r, inProgress.Split)
		return
	}
	switch {
	case errors.Is(err, errTrimOutsideSplit):
		httputil.WriteProblem(w, http.StatusBadRequest, "Bad Request", err.Error(), trimOutsideSplitCode, r.URL.Path)
	case errors.Is(err, errTrimOutsideWindow):
		httputil.WriteProblem(w, http.StatusBadRequest, "Bad Request", err.Error(), trimOutsideWindowCode, r.URL.Path)
	case errors.Is(err, errTrimBoundsOrder), errors.Is(err, errDraftTrimInvalid):
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", err.Error(), r.URL.Path)
	case errors.Is(err, editor.ErrWindowTooFewPoints):
		httputil.WriteError(w, http.StatusUnprocessableEntity, "Unprocessable", "trim window holds fewer than 2 stream points", r.URL.Path)
	case errors.Is(err, errAltitudeStateChanged), errors.Is(err, errOriginalReplaced):
		httputil.WriteProblem(w, http.StatusConflict, "Conflict",
			"the activity's altitude or original file changed while the trim ran; send the request again", trimStateChangedCode, r.URL.Path)
	default:
		slog.Error("trim failed", "id", activityID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to trim activity", r.URL.Path)
	}
}

// trimMode selects how recordTrim relates a trim to the stored edits.
type trimMode int

const (
	// trimNarrow (trim endpoint): the bounds must lie inside the current
	// window (trims and splits), a nil bound keeps the current start or end,
	// and the trim is added to the stored ones.
	trimNarrow trimMode = iota
	// trimReplace (editor draft): the draft is the source of the trim. The
	// bounds must lie inside the split window only, a nil bound is the split
	// window's bound (the recording's edge without a split), and the trim
	// replaces every stored trim. Without any bound the stored trims are
	// removed.
	trimReplace
)

// recordTrim trims an owned activity to [start, end] (see trimMode for the
// bounds). It is the one trim path, used by the trim endpoint (trimNarrow)
// and by the editor's apply step for the trim of the edit draft
// (trimReplace).
//
// The window values come from editor.WindowMetrics, the same derivation a
// reprocess replays. The window columns, the audit record and the governed
// totals (through the value decision write path, origin edited) are written
// in one transaction under the activity's post-process lock and stream lock
// (lock order: see the top of this file). A trim that selects the same
// time window changes nothing and records nothing,
// so applying the same trim again is a no-op. Removing the trims
// (trimReplace without bounds) restores the values from before the first trim
// (discardTrimsTx); the caller refines them with a reprocess. While a split in one step of the activity is
// pending, every trim is refused with *database.SplitInProgressError: the
// split relies on the window it was requested for. recorded reports whether
// anything was written.
//
// The window's file elevation comes from the recorded altitude, as in a
// reprocess. While the stored altitude is elevation model altitude, the
// recorded altitude is read from the parsed original file before the locks
// (loadTrimRecordedAltitude); an attempt that finds the stored altitude or
// the original changed meanwhile writes nothing and is repeated.
func (h *Handler) recordTrim(ctx context.Context, activityID, userID string, start, end *time.Time, mode trimMode) (recorded bool, err error) {
	removeOnly := mode == trimReplace && start == nil && end == nil
	for attempt := 1; ; attempt++ {
		var alt trimRecordedAltitude
		if !removeOnly {
			if alt, err = h.loadTrimRecordedAltitude(ctx, activityID); err != nil {
				return false, err
			}
		}
		recorded, err = h.recordTrimLocked(ctx, activityID, userID, start, end, mode, alt)
		if attempt < trimAltitudeAttempts && (errors.Is(err, errAltitudeStateChanged) || errors.Is(err, errOriginalReplaced)) {
			continue
		}
		return recorded, err
	}
}

// trimAltitudeAttempts bounds the attempts of a trim whose stored altitude
// or original file changes between reading the recorded altitude and taking
// the locks.
const trimAltitudeAttempts = 3

// recordTrimLocked is one attempt of recordTrim under the locks.
func (h *Handler) recordTrimLocked(ctx context.Context, activityID, userID string, start, end *time.Time, mode trimMode, alt trimRecordedAltitude) (bool, error) {
	// Serialize against a reprocess and other edits of this activity, then
	// read the activity and its windows under the locks.
	unlock, err := h.DB.AcquireActivityPostProcessLock(ctx, activityID)
	if err != nil {
		return false, fmt.Errorf("acquire activity lock: %w", err)
	}
	defer unlock()
	if start != nil || end != nil {
		alt.timing, err = h.loadEditTiming(ctx, userID, activityID, true)
		if err != nil {
			return false, err
		}
	}
	var recorded bool
	var ch database.TotalsChange
	err = h.DB.WithActivityStreamsLock(ctx, activityID, func(tx pgx.Tx) error {
		var err error
		recorded, ch, err = h.recordTrimTx(ctx, tx, activityID, userID, start, end, mode, alt)
		return err
	})
	if err != nil {
		return false, err
	}
	if err := h.DB.AfterTotalsChange(ctx, ch); err != nil {
		// Committed; only a follow-up step failed.
		slog.Warn("trim: after totals change failed", "id", activityID, "error", err)
	}
	return recorded, nil
}

// trimRecordedAltitude is what a trim reads before its locks to derive the
// window's file elevation from the recorded altitude.
type trimRecordedAltitude struct {
	// dem reports that the stored altitude was elevation model altitude.
	dem bool
	// orig is the parsed original file while dem; nil when the activity has
	// no original with stream points (no recorded altitude to derive from).
	orig   *switchBackOriginal
	timing *database.RecordingTiming
}

// loadTrimRecordedAltitude reads, while the stored altitude of the activity
// is elevation model altitude, its original file parsed as a reprocess
// parses it. A missing or unparsable original leaves orig nil; a transient
// storage failure fails the trim.
func (h *Handler) loadTrimRecordedAltitude(ctx context.Context, activityID string) (trimRecordedAltitude, error) {
	dem, err := database.StoredAltitudeIsDEMTx(ctx, h.DB.Pool, activityID)
	if err != nil || !dem {
		return trimRecordedAltitude{}, err
	}
	info, raw, err := h.loadOriginalActivityFile(ctx, activityID)
	if err != nil {
		if classifyOriginalFileError(err).permanent {
			slog.Warn("trim: no original file for the recorded altitude", "activity_id", activityID, "error", err)
			return trimRecordedAltitude{dem: true}, nil
		}
		return trimRecordedAltitude{}, fmt.Errorf("load original file: %w", err)
	}
	data, err := parseOriginalStreams(info, raw)
	if err != nil {
		slog.Warn("trim: original file without recorded altitude", "activity_id", activityID, "error", err)
		return trimRecordedAltitude{dem: true}, nil
	}
	return trimRecordedAltitude{dem: true, orig: &switchBackOriginal{fileID: info.FileID, data: data}}, nil
}

// trimElevationPoints returns the points the window's file elevation is
// derived from (windowFileTotals), checked in tx: the stored window points
// while they carry the recorded altitude; while the stored altitude is
// elevation model altitude, the window of the parsed original (the points a
// reprocess derives it from), or nil when there is no recorded altitude,
// which keeps the stored file elevation. errAltitudeStateChanged or
// errOriginalReplaced: alt no longer matches the stored state.
func trimElevationPoints(ctx context.Context, tx pgx.Tx, activityID string, window editor.Window, points []model.StreamPoint, alt trimRecordedAltitude) ([]model.StreamPoint, error) {
	dem, err := database.StoredAltitudeIsDEMTx(ctx, tx, activityID)
	if err != nil {
		return nil, err
	}
	switch {
	case !dem:
		return points, nil
	case !alt.dem:
		return nil, errAltitudeStateChanged
	case alt.orig == nil:
		return nil, nil
	}
	var fileID *string
	if err := tx.QueryRow(ctx, `SELECT file_id::text FROM activities WHERE id = $1`, activityID).Scan(&fileID); err != nil {
		return nil, fmt.Errorf("load activity file: %w", err)
	}
	if fileID == nil || *fileID != alt.orig.fileID {
		return nil, errOriginalReplaced
	}
	return window.Filter(alt.orig.data.Streams), nil
}

// recordTrimTx is recordTrim inside the caller's stream-lock transaction.
func (h *Handler) recordTrimTx(ctx context.Context, tx pgx.Tx, activityID, userID string, start, end *time.Time, mode trimMode, alt trimRecordedAltitude) (bool, database.TotalsChange, error) {
	var none database.TotalsChange
	if ps, err := database.PendingSplitTransition(ctx, tx, activityID); err != nil {
		return false, none, err
	} else if ps != nil {
		return false, none, &database.SplitInProgressError{Split: *ps}
	}
	activity, err := loadEditActivityTx(ctx, tx, activityID)
	if err != nil {
		return false, none, err
	}
	if activity.userID != userID {
		return false, none, fmt.Errorf("activity %s not found", activityID)
	}
	edits, err := database.ListActivityWindowEditsTx(ctx, tx, activityID, userID)
	if err != nil {
		return false, none, err
	}
	current, _, err := editor.ResolveWindow(edits)
	if err != nil {
		return false, none, fmt.Errorf("resolve current window: %w", err)
	}

	if mode == trimReplace && start == nil && end == nil {
		removed, ch, err := h.discardTrimsTx(ctx, tx, activityID, userID)
		return removed, ch, err
	}

	basis, recording, err := editBasisTx(ctx, tx, userID, activityID, alt.timing)
	if err != nil {
		return false, none, err
	}
	original, err := database.StoredTrimOriginal(edits, recording)
	if err != nil {
		return false, none, err
	}
	// Without the recording itself, the values stored before the first trim
	// know the edges and the timer an earlier trim removed.
	parsed := alt.timing != nil && !alt.timing.Window.Start.IsZero()
	bounds := basis.Window
	if !parsed {
		bounds = activitytime.Window{}
		if original != nil {
			bounds = original.Window()
			basis.Window = bounds
		}
	}

	streams, err := h.DB.GetStreamPointsTx(ctx, tx, activityID)
	if err != nil {
		return false, none, fmt.Errorf("load streams: %w", err)
	}

	var trimStart, trimEnd time.Time
	switch mode {
	case trimNarrow:
		trimStart = activity.startedAt
		if start != nil {
			trimStart = *start
		}
		switch {
		case end != nil:
			trimEnd = *end
		case activity.endedAt != nil:
			trimEnd = *activity.endedAt
		default:
			trimEnd = time.Now()
		}
		if !trimStart.Before(trimEnd) {
			return false, none, errTrimBoundsOrder
		}
		if (current.From != nil && trimStart.Before(*current.From)) || (current.To != nil && trimEnd.After(*current.To)) {
			return false, none, errTrimOutsideWindow
		}
	case trimReplace:
		limits, err := splitWindow(edits)
		if err != nil {
			return false, none, fmt.Errorf("resolve split window: %w", err)
		}
		trimStart, trimEnd = windowEdges(limits, streams)
		if !bounds.Start.IsZero() {
			if limits.From == nil {
				trimStart = bounds.Start
			}
			if limits.To == nil {
				trimEnd = bounds.End
			}
		}
		if start != nil {
			trimStart = *start
		}
		if end != nil {
			trimEnd = *end
		}
		if !trimStart.Before(trimEnd) {
			return false, none, errTrimBoundsOrder
		}
		if (limits.From != nil && trimStart.Before(*limits.From)) || (limits.To != nil && trimEnd.After(*limits.To)) {
			return false, none, errTrimOutsideSplit
		}
	}

	trimWindow := editor.Window{From: &trimStart, To: &trimEnd}
	if parsed {
		trimWindow = trimWindow.Within(bounds)
	}
	trimWindow.FillPower(streams, activity.kind)
	points := trimWindow.Filter(streams)
	totals, err := windowTotals(points, activity.sportType, activity.subType)
	if err != nil {
		return false, none, err
	}
	totals.ApplyTiming(trimWindow, basis)
	if activity.endedAt != nil && totals.StartedAt.Equal(activity.startedAt) && totals.EndedAt.Equal(*activity.endedAt) {
		return false, none, nil
	}
	if alt.timing != nil && !alt.timing.Window.Start.IsZero() && alt.timing.SourceID == activityID {
		if err := database.ReplaceTimerEventsTx(ctx, tx, activityID, basis.Events, time.Time{}, time.Time{}); err != nil {
			return false, none, err
		}
	}
	elevationPoints, err := trimElevationPoints(ctx, tx, activityID, trimWindow, points, alt)
	if err != nil {
		return false, none, err
	}

	// A reprocess replays the window from the audit records. Only the first
	// trim sees the values it replaces; later ones pass them on.
	if !slices.ContainsFunc(edits, func(e editor.AuditEdit) bool { return e.Type == editor.AuditEditTrim }) {
		if original, err = database.LoadTrimOriginalTx(ctx, tx, activityID, recording); err != nil {
			return false, none, err
		}
	}
	editData, err := database.TrimAuditData(totals.StartedAt, totals.EndedAt, original)
	if err != nil {
		return false, none, err
	}
	if mode == trimReplace {
		if err := database.DeleteTrimRecordsTx(ctx, tx, activityID, userID); err != nil {
			return false, none, err
		}
	}
	ch, err := h.applyWindowEditTx(ctx, tx, activityID, userID, editor.AuditEditTrim, editData, elevationPoints, totals)
	if err != nil {
		return false, none, err
	}
	return true, ch, nil
}

// editActivity is what trim and split read of the edited activity inside
// their transaction.
type editActivity struct {
	userID             string
	startedAt          time.Time
	endedAt            *time.Time
	title              *string
	sportType, subType string
	kind               model.RecordingKind
}

// loadEditActivityTx reads the edited activity in tx
// (database.ErrActivityNotFound when it is gone).
func loadEditActivityTx(ctx context.Context, q database.Querier, activityID string) (editActivity, error) {
	var a editActivity
	err := q.QueryRow(ctx, `
		SELECT user_id::text, started_at, ended_at, title, COALESCE(sport_type, ''), COALESCE(sub_type, ''),
		       `+database.MergedActivitySQL("activities")+`
		FROM activities WHERE id = $1`, activityID).
		Scan(&a.userID, &a.startedAt, &a.endedAt, &a.title, &a.sportType, &a.subType, &a.kind.Merged)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, database.ErrActivityNotFound
	}
	if err != nil {
		return a, fmt.Errorf("load activity: %w", err)
	}
	a.kind = model.NewRecordingKind(a.kind.Merged, a.sportType)
	return a, nil
}

// splitWindow returns the part of the recording an activity covers after
// its splits alone (open bounds without a split).
func splitWindow(edits []editor.AuditEdit) (editor.Window, error) {
	var splits []editor.AuditEdit
	for _, e := range edits {
		if e.Type == editor.AuditEditSplit {
			splits = append(splits, e)
		}
	}
	w, _, err := editor.ResolveWindow(splits)
	return w, err
}

// windowEdges returns the closed bounds of w on streams: an open bound is the
// first or last stream point inside w.
func windowEdges(w editor.Window, streams []model.StreamPoint) (from, to time.Time) {
	points := w.Filter(streams)
	if w.From != nil {
		from = *w.From
	} else if len(points) > 0 {
		from = points[0].Time
	}
	if w.To != nil {
		to = *w.To
	} else if len(points) > 0 {
		to = points[len(points)-1].Time
	}
	return from, to
}

// windowTotals returns the values of an edit window. points are the points
// inside it with filled power (activityutil.FillPower).
func windowTotals(points []model.StreamPoint, sportType, subType string) (editor.WindowTotals, error) {
	totals, err := editor.WindowMetrics(points, sportType, subType)
	if err != nil {
		return totals, err
	}
	totals.AerobicDecoupling = enrichment.AerobicDecoupling(points)
	if power, ok := pmc.PowerTotalsOf(points); ok && power.NormalizedW > 0 {
		totals.NormalizedPW = &power.NormalizedW
	}
	return totals, nil
}

// applyWindowColumns writes the window values of an edit that are not
// governed totals to the activity row: start and end time, elapsed time,
// heart rate, power, cadence, temperature and the start and end position. A
// value the window points cannot provide (heart rate, power, cadence,
// temperature) keeps the stored value; a window without positions is stored
// as no position, one with too little power as no normalized power. The
// governed totals follow through applyWindowTotals.
func applyWindowColumns(ctx context.Context, q database.Querier, activityID string, m editor.WindowTotals, markEdited bool) error {
	_, err := q.Exec(ctx,
		`UPDATE activities SET
			started_at      = $2,
			ended_at        = $3,
			elapsed_time_s  = $4,
			timer_time_s    = $15,
			avg_heart_rate  = COALESCE($5, avg_heart_rate),
			max_heart_rate  = COALESCE($6, max_heart_rate),
			avg_power_w     = COALESCE($7, avg_power_w),
			max_power_w     = COALESCE($8, max_power_w),
			normalized_power_w = CASE WHEN $7::float8 IS NULL THEN normalized_power_w ELSE $18::float8 END,
			avg_cadence     = COALESCE($9, avg_cadence),
			avg_temperature_c = COALESCE($10, avg_temperature_c),
			start_location  = CASE WHEN $11::float8 IS NULL THEN NULL
			                       ELSE ST_SetSRID(ST_MakePoint($12::float8, $11::float8), 4326) END,
			end_location    = CASE WHEN $13::float8 IS NULL THEN NULL
			                       ELSE ST_SetSRID(ST_MakePoint($14::float8, $13::float8), 4326) END,
			has_edits       = has_edits OR $16,
			aerobic_decoupling = $17
		WHERE id = $1`,
		activityID,
		m.StartedAt,
		m.EndedAt,
		m.ElapsedS,
		m.AvgHR,
		m.MaxHR,
		m.AvgPW,
		m.MaxPW,
		m.AvgCad,
		m.AvgTemp,
		m.StartLat, m.StartLng,
		m.EndLat, m.EndLng, m.TimerS, markEdited, m.AerobicDecoupling, m.NormalizedPW,
	)
	if err != nil {
		return fmt.Errorf("update window values: %w", err)
	}
	return nil
}

// insertWindowEdit records a trim or split in the activity_edits audit log.
func insertWindowEdit(ctx context.Context, q database.Querier, activityID, userID, editType string, editData []byte) error {
	if _, err := q.Exec(ctx,
		`INSERT INTO activity_edits (activity_id, user_id, edit_type, edit_data)
		 VALUES ($1, $2, $3, $4)`,
		activityID, userID, editType, editData,
	); err != nil {
		return fmt.Errorf("insert %s audit record: %w", editType, err)
	}
	return nil
}

// windowFileTotals builds the file totals of a trimmed or split window with
// origin edited: moving time, distance and speeds from m, gain and loss from
// the window's recorded altitude in elevationPoints (the stored window
// points, or the parsed original's while the stored altitude is elevation
// model altitude; see trimElevationPoints). Distance and speeds apply only
// for a positive window distance, elevation only when elevationPoints have
// altitude;
// the other metrics keep their stored file values. A window's moving time,
// gain and loss are values even when zero; a reprocess that replays the
// window (applyEditWindow, database.FileTotalsFromData) stores the same file
// values.
func windowFileTotals(elevationPoints []model.StreamPoint, m editor.WindowTotals) database.FileTotals {
	ft := database.FileTotals{
		MovingTimeS: new(float64(m.MovingS)),
		Origins: model.TotalsOrigins{
			Distance:   model.OriginEdited,
			Elevation:  model.OriginEdited,
			MovingTime: model.OriginEdited,
		},
		Only: []valuecheck.Metric{valuecheck.MetricMovingTime},
	}
	if m.DistanceM > 0 {
		ft.Only = append(ft.Only, valuecheck.MetricDistance)
		ft.DistanceM = new(m.DistanceM)
		if m.AvgSpeedMS > 0 {
			ft.AvgSpeedMS = new(m.AvgSpeedMS)
		}
		if m.MaxSpeedMS > 0 {
			ft.MaxSpeedMS = new(m.MaxSpeedMS)
		}
	}
	if gain, loss, ok := windowElevationTotals(elevationPoints); ok {
		ft.Only = append(ft.Only, valuecheck.MetricElevation)
		ft.ElevationGainM, ft.ElevationLossM = gain, loss
	}
	return ft
}

// windowElevationTotals derives the elevation gain and loss of a window from
// the stored altitude of its points (raw haversine distances, as the check
// derives its elevation candidate); ok is false when the window has no
// usable altitude.
func windowElevationTotals(points []model.StreamPoint) (gain, loss *float64, ok bool) {
	el := valuecheck.DeriveElevation(valuecheck.Input{Points: points}, false)
	if !el.Available {
		return nil, nil, false
	}
	return new(el.GainM), new(el.LossM), true
}

// applyWindowTotals writes the governed totals of an edit window (distance,
// elevation, moving time, speeds; windowFileTotals) through the value
// decision write path inside tx: they become the activity's file values with
// origin edited, and its decisions are re-evaluated against them. It is the
// only writer of the governed totals of trim and split. elevationPoints are
// the window points the file elevation is derived from (windowFileTotals).
func (h *Handler) applyWindowTotals(ctx context.Context, tx pgx.Tx, activityID string, elevationPoints []model.StreamPoint, m editor.WindowTotals) (database.TotalsChange, error) {
	ft := windowFileTotals(elevationPoints, m)
	ch, err := h.DB.ApplyActivityTotalsTx(ctx, tx, activityID, database.TotalsOptions{File: &ft})
	if err != nil {
		return ch, err
	}
	return database.QueueWindowChangeTx(ctx, tx, ch)
}

// applyWindowEditTx applies a trim window to an activity in tx: the window
// columns, the audit row (before the totals, so the check sees the edited
// window) and the governed totals.
func (h *Handler) applyWindowEditTx(ctx context.Context, tx pgx.Tx, activityID, userID, editType string, editData []byte, elevationPoints []model.StreamPoint, m editor.WindowTotals) (database.TotalsChange, error) {
	if err := applyWindowColumns(ctx, tx, activityID, m, true); err != nil {
		return database.TotalsChange{}, err
	}
	if err := insertWindowEdit(ctx, tx, activityID, userID, editType, editData); err != nil {
		return database.TotalsChange{}, err
	}
	return h.applyWindowTotals(ctx, tx, activityID, elevationPoints, m)
}

// currentEditWindow returns the window the activity covers after its stored
// trims and splits (open bounds for an unedited side), the same resolution a
// reprocess replays.
func (h *Handler) currentEditWindow(ctx context.Context, activityID, userID string) (editor.Window, error) {
	edits, err := h.DB.ListActivityWindowEdits(ctx, activityID, userID)
	if err != nil {
		return editor.Window{}, err
	}
	window, _, err := editor.ResolveWindow(edits)
	return window, err
}

// ── Split ─────────────────────────────────────────────────────────────────────

// Problem code of a split refused while the stored altitude is elevation
// model altitude: the second part would have no original file and could
// never get its recorded altitude back.
const splitCodeRequiresRecordedAltitude = "split_requires_recorded_altitude"

// splitRequest is the body of POST /activities/{id}/split.
type splitRequest struct {
	SplitAt string `json:"split_at"` // RFC3339
	// ReapplyElevationModel asks for the split in one step while the
	// stored altitude is elevation model altitude: restore the recorded
	// altitude, split, apply the elevation model to the first part again.
	ReapplyElevationModel bool `json:"reapply_elevation_model"`
}

// splitOneStepAvailability is the problem member reapply_elevation_model of
// a refused split: whether the split in one step can run, else its reason.
type splitOneStepAvailability struct {
	Available bool   `json:"available"`
	Reason    string `json:"reason,omitempty"`
}

// splitRequiresRecordedAltitudeProblem is the 422 body of a refused split.
type splitRequiresRecordedAltitudeProblem struct {
	model.ProblemDetail
	ReapplyElevationModel splitOneStepAvailability `json:"reapply_elevation_model"`
}

// errSplitRequiresRecordedAltitude refuses a plain split while the stored
// altitude is elevation model altitude (or a transition to it is pending);
// oneStep says whether the split in one step is available.
type errSplitRequiresRecordedAltitude struct {
	oneStep splitOneStepAvailability
}

func (e *errSplitRequiresRecordedAltitude) Error() string {
	return "the split needs the recorded altitude"
}

// splitRejection is a split point the activity's window or stream points do
// not allow; status is the HTTP status of the request path.
type splitRejection struct {
	status int
	msg    string
}

func (e *splitRejection) Error() string { return e.msg }

// errAlreadySplit: the activity was already split at this point.
var errAlreadySplit = errors.New("already split at this point")

// activitySplit is one split: activityID keeps part 1, newID becomes part 2.
// splitAtText is stored in the audit rows (the idempotency guard compares it).
type activitySplit struct {
	activityID, userID, newID string
	splitAt                   time.Time
	splitAtText               string
	timing                    *database.RecordingTiming
}

// splitParts are the stream points and window values of both parts.
type splitParts struct {
	part1, part2       []model.StreamPoint
	metrics1, metrics2 editor.WindowTotals
	title              *string
	events             []model.EventRecord
}

// prepareSplitTx validates the split against the activity's window and its
// stored points inside the caller's stream-lock transaction and returns the
// parts (*splitRejection when the point is not allowed,
// database.ErrActivityNotFound when the activity is gone). The stored streams
// keep the whole recording (trims are logical), so both parts are cut from
// the activity's current window, resolved from its stored edits exactly as a
// reprocess replays them: a trimmed-off start or end stays off, an untrimmed
// side stays open.
func (h *Handler) prepareSplitTx(ctx context.Context, tx pgx.Tx, s activitySplit) (splitParts, error) {
	var p splitParts
	act, err := loadEditActivityTx(ctx, tx, s.activityID)
	if err != nil {
		return p, err
	}
	if act.userID != s.userID {
		return p, database.ErrActivityNotFound
	}
	p.title = act.title
	if !s.splitAt.After(act.startedAt) {
		return p, &splitRejection{http.StatusBadRequest, "split_at must be after activity start"}
	}
	if act.endedAt != nil && !s.splitAt.Before(*act.endedAt) {
		return p, &splitRejection{http.StatusBadRequest, "split_at must be before activity end"}
	}
	streams, err := h.DB.GetStreamPointsTx(ctx, tx, s.activityID)
	if err != nil {
		return p, fmt.Errorf("load streams: %w", err)
	}
	edits, err := database.ListActivityWindowEditsTx(ctx, tx, s.activityID, s.userID)
	if err != nil {
		return p, err
	}
	current, _, err := editor.ResolveWindow(edits)
	if err != nil {
		return p, fmt.Errorf("resolve current window: %w", err)
	}
	basis, _, err := editBasisTx(ctx, tx, s.userID, s.activityID, s.timing)
	if err != nil {
		return p, err
	}
	current = current.Within(basis.Window)
	if (current.From != nil && !s.splitAt.After(*current.From)) || (current.To != nil && !s.splitAt.Before(*current.To)) {
		return p, &splitRejection{http.StatusBadRequest, "split_at must be within the recording window"}
	}
	window1, window2 := editor.Window{From: current.From, To: &s.splitAt}, editor.Window{From: &s.splitAt, To: current.To}
	p.part1, p.part2 = window1.Filter(streams), window2.Filter(streams)
	// The parts keep the stored power: part 2 is stored as it is.
	filled := func(window editor.Window) []model.StreamPoint {
		points := slices.Clone(streams)
		window.FillPower(points, act.kind)
		return window.Filter(points)
	}
	if p.metrics1, err = windowTotals(filled(window1), act.sportType, act.subType); err != nil {
		return p, &splitRejection{http.StatusUnprocessableEntity, "split point too close to activity start (fewer than 2 stream points in part 1)"}
	}
	if p.metrics2, err = windowTotals(filled(window2), act.sportType, act.subType); err != nil {
		return p, &splitRejection{http.StatusUnprocessableEntity, "split point too close to activity end (fewer than 2 stream points in part 2)"}
	}
	p.events = basis.Events
	p.metrics1.ApplyTiming(window1, basis)
	p.metrics2.ApplyTiming(window2, basis)
	return p, nil
}

// splitAlreadyAppliedTx reports whether a split at this point was recorded
// for the activity by the user (the request text or its UTC form).
func splitAlreadyAppliedTx(ctx context.Context, tx pgx.Tx, s activitySplit) (bool, error) {
	var n int
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*) FROM activity_edits
		WHERE activity_id = $1 AND user_id = $2 AND edit_type = 'split'
		  AND edit_data->>'split_at' IN ($3, $4)`,
		s.activityID, s.userID, s.splitAtText, s.splitAt.UTC().Format(time.RFC3339)).Scan(&n); err != nil {
		return false, fmt.Errorf("read split audit rows: %w", err)
	}
	return n > 0, nil
}

// splitActivityTx splits the activity inside the caller's stream-lock
// transaction, which holds the activity's post-process lock outside (lock
// order: see the top of this file): part 1 keeps the activity (window and
// totals up to the split point), part 2 is created as s.newID with a copy
// of the stored rows of its window, its track, the primary gear and no value
// decisions. Both parts get their audit row and their totals
// (applyWindowTotals). The caller makes sure the stored altitude is not
// elevation model altitude.
func (h *Handler) splitActivityTx(ctx context.Context, tx pgx.Tx, s activitySplit) (ch1, ch2 database.TotalsChange, err error) {
	p, err := h.prepareSplitTx(ctx, tx, s)
	if err != nil {
		return ch1, ch2, err
	}
	editData1, _ := json.Marshal(map[string]any{
		"split_at":        s.splitAtText,
		"new_activity_id": s.newID,
		"part":            1,
	})
	part2 := map[string]any{
		"split_at":             s.splitAtText,
		"original_activity_id": s.activityID,
		"part":                 2,
		"part_end":             p.metrics2.EndedAt,
		"source_file_id":       "",
	}
	if s.timing != nil {
		fileID := s.timing.Identity.FileID
		if fileID == "" {
			fileID = s.timing.Identity.ParentFileID
		}
		part2["source_file_id"] = fileID
		part2["source_hash"] = s.timing.Identity.FileHash
		part2["source_activity_id"] = s.timing.SourceID
		if s.timing.SourceID == s.activityID && !s.timing.Window.Start.IsZero() {
			if err := database.ReplaceTimerEventsTx(ctx, tx, s.activityID, p.events, time.Time{}, time.Time{}); err != nil {
				return ch1, ch2, err
			}
		}
	}
	editData2, _ := json.Marshal(part2)

	// Determine suffix for the new activity title.
	origTitle := "(Teil 2)"
	if p.title != nil && *p.title != "" {
		origTitle = *p.title + " (Teil 2)"
	}

	// Both parts, their streams, audit rows and totals commit together. The
	// part 2 stream copy is half of one activity's stream, which one
	// transaction holds without trouble. Part 1: window first, its audit
	// row and totals follow below once part 2 exists.
	if err := applyWindowColumns(ctx, tx, s.activityID, p.metrics1, true); err != nil {
		return ch1, ch2, fmt.Errorf("update part 1 window: %w", err)
	}

	var trackPts []model.TrackPoint
	for _, pt := range p.part2 {
		if pt.Lat != nil && pt.Lng != nil {
			trackPts = append(trackPts, model.TrackPoint{Lat: *pt.Lat, Lng: *pt.Lng})
		}
	}

	// Create the new activity for part 2 by copying the original's
	// properties, including the check inputs that come from the recording
	// (flags, recording device and, below, its sensors), so both parts are
	// checked alike, and all settings that limit where and to whom it is
	// shown. The governed totals of the INSERT are its initial values;
	// applyWindowTotals stores them as file values below.
	_, err = tx.Exec(ctx, `
		INSERT INTO activities (
			id, user_id,
			sport_type, sub_type, parsed_sport_type, parsed_sub_type, sport_type_is_manual, sport_conflict_pending,
			fit_sport_id, fit_sub_sport_id,
			title, description,
			is_indoor, is_electric, is_virtual, is_manual_entry,
			recording_device_id,
			visibility, hide_map, data_visibility, exclude_from_heatmap, exclude_from_stats,
			enrichment_status,
			source, source_device,
			original_filename, original_file_format,
			started_at, ended_at, elapsed_time_s, timer_time_s, moving_time_s,
			distance_m,
			avg_speed_ms, max_speed_ms,
			avg_heart_rate, max_heart_rate,
			avg_power_w, max_power_w,
			avg_cadence, avg_temperature_c,
			has_gps, start_location, end_location,
			has_edits, aerobic_decoupling, normalized_power_w
		)
		SELECT
			$2, user_id,
			sport_type, sub_type, parsed_sport_type, parsed_sub_type, sport_type_is_manual, sport_conflict_pending,
			fit_sport_id, fit_sub_sport_id,
			$3, description,
			is_indoor, is_electric, is_virtual, is_manual_entry,
			recording_device_id,
			visibility, hide_map, data_visibility, exclude_from_heatmap, exclude_from_stats,
			'pending',
			source, source_device,
			original_filename, original_file_format,
			$4, $5, $6, $21, $7,
			$8,
			$9, $10,
			$11, $12,
			$13, $14,
			$15, $16,
			$24,
			CASE WHEN $17::float8 IS NULL THEN NULL
			     ELSE ST_SetSRID(ST_MakePoint($18::float8, $17::float8), 4326) END,
			CASE WHEN $19::float8 IS NULL THEN NULL
			     ELSE ST_SetSRID(ST_MakePoint($20::float8, $19::float8), 4326) END,
			true, $22, $23
		FROM activities WHERE id = $1`,
		s.activityID, s.newID, origTitle,
		p.metrics2.StartedAt,
		p.metrics2.EndedAt,
		p.metrics2.ElapsedS,
		nilIfZero(p.metrics2.MovingS),
		nilIfZero(p.metrics2.DistanceM),
		nilIfZero(p.metrics2.AvgSpeedMS),
		nilIfZero(p.metrics2.MaxSpeedMS),
		p.metrics2.AvgHR, p.metrics2.MaxHR,
		p.metrics2.AvgPW, p.metrics2.MaxPW,
		p.metrics2.AvgCad, p.metrics2.AvgTemp,
		p.metrics2.StartLat, p.metrics2.StartLng,
		p.metrics2.EndLat, p.metrics2.EndLng, p.metrics2.TimerS, p.metrics2.AerobicDecoupling, p.metrics2.NormalizedPW,
		len(trackPts) >= 2,
	)
	if err != nil {
		return ch1, ch2, fmt.Errorf("create split activity: %w", err)
	}
	if err := database.CopySportQuestionTx(ctx, tx, s.userID, s.activityID, s.newID); err != nil {
		return ch1, ch2, err
	}

	// Mirror the source activity's primary gear assignment onto the new
	// activity. Best-effort inside a savepoint: split should not fail if
	// no gear was assigned. Source value 'split' is informational; the row
	// remains semantically a primary assignment.
	if err := pgx.BeginFunc(ctx, tx, func(sp pgx.Tx) error {
		_, err := sp.Exec(ctx, `
				INSERT INTO activity_gear_assignments
					(id, user_id, activity_id, gear_id, role_key, source, quantity)
				SELECT gen_random_uuid(), aga.user_id, $2::uuid, aga.gear_id, 'primary', 'split', 1
				FROM activity_gear_assignments aga
				WHERE aga.activity_id = $1::uuid AND aga.role_key = 'primary'
				ON CONFLICT (activity_id) WHERE role_key = 'primary' DO NOTHING`, s.activityID, s.newID)
		return err
	}); err != nil {
		slog.Warn("split: copy gear assignment to new activity failed", "id", s.activityID, "new_id", s.newID, "error", err)
	}

	if err := database.ReplaceTimerEventsTx(ctx, tx, s.newID, p.events, p.metrics2.StartedAt, p.metrics2.EndedAt); err != nil {
		return ch1, ch2, err
	}

	// Part 2 was recorded with the same sensors.
	if _, err := tx.Exec(ctx, `
		INSERT INTO activity_sensors (
			activity_id, device_index, serial_number, source_type,
			antplus_device_type, all_device_types, manufacturer, manufacturer_id,
			garmin_product, garmin_product_id, product_name,
			software_version, hardware_version, battery_status, battery_voltage,
			ant_device_number, device_id
		)
		SELECT
			$2, device_index, serial_number, source_type,
			antplus_device_type, all_device_types, manufacturer, manufacturer_id,
			garmin_product, garmin_product_id, product_name,
			software_version, hardware_version, battery_status, battery_voltage,
			ant_device_number, device_id
		FROM activity_sensors WHERE activity_id = $1
		ORDER BY device_index, id`, s.activityID, s.newID); err != nil {
		return ch1, ch2, fmt.Errorf("copy part 2 sensors: %w", err)
	}

	// Part 2 is new in this transaction and stores no stream rows yet.
	if err := database.InitNewActivityStreamTimeRangeTx(ctx, tx, s.newID); err != nil {
		return ch1, ch2, fmt.Errorf("init part 2 stream time range: %w", err)
	}
	if err := h.DB.InsertStreamsTx(ctx, tx, s.newID, p.part2); err != nil {
		return ch1, ch2, fmt.Errorf("insert part 2 streams: %w", err)
	}
	if err := h.DB.InsertTrackTx(ctx, tx, s.newID, trackPts); err != nil {
		return ch1, ch2, fmt.Errorf("insert part 2 track: %w", err)
	}

	// Audit rows precede the totals: the check reads them as "window
	// edited", and a reprocess replays each part's window from its row.
	// Part 2 starts without decisions.
	if err := insertWindowEdit(ctx, tx, s.activityID, s.userID, editor.AuditEditSplit, editData1); err != nil {
		return ch1, ch2, err
	}
	if err := insertWindowEdit(ctx, tx, s.newID, s.userID, editor.AuditEditSplit, editData2); err != nil {
		return ch1, ch2, err
	}
	if ch1, err = h.applyWindowTotals(ctx, tx, s.activityID, p.part1, p.metrics1); err != nil {
		return ch1, ch2, fmt.Errorf("apply part 1 totals: %w", err)
	}
	if ch2, err = h.applyWindowTotals(ctx, tx, s.newID, p.part2, p.metrics2); err != nil {
		return ch1, ch2, fmt.Errorf("apply part 2 totals: %w", err)
	}
	return ch1, ch2, nil
}

// afterSplit runs the follow-up steps of a committed split (best effort):
// the derived recompute of both parts, the heatmap of part 2, the library
// path and the edit sidecar of part 1.
func (h *Handler) afterSplit(ctx context.Context, s activitySplit, ch1, ch2 database.TotalsChange) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	for _, ch := range []database.TotalsChange{ch1, ch2} {
		if err := h.DB.AfterTotalsChange(ctx, ch); err != nil {
			slog.Warn("split: after totals change failed", "id", ch.ActivityID, "error", err)
		}
	}
	h.rebuildPart2Heatmap(ctx, s.userID, s.newID)
	h.refreshActivityFilePathBestEffort(ctx, s.userID, s.activityID, "")
	splitAtStr := s.splitAtText
	h.appendSidecarEdits(ctx, s.userID, s.activityID, []editor.Edit{
		{Type: "trim_end", Timestamp: &splitAtStr},
	})
}

func (h *Handler) rebuildPart2Heatmap(ctx context.Context, userID, newID string) {
	if err := h.DB.RebuildActivityHeatmapAtomic(ctx, userID, newID); err != nil {
		slog.Warn("split: rebuild part 2 heatmap failed", "id", newID, "error", err)
	}
}

// errSplitWaitsForElevationChange refuses a split while a switch-back from
// the elevation model is pending (SplitAltitudeState.PendingSwitchBack).
var errSplitWaitsForElevationChange = errors.New("split waits for a pending elevation change")

// SplitActivity splits an activity at a given timestamp.
// A new activity record is created for the second part with a copy of the
// stored stream points of its window. Both parts are cut from the activity's
// current window (prepareSplitTx), under the activity's post-process lock and
// stream lock (lock order: see the top of this file).
//
// While the stored altitude is elevation model altitude (or a transition to
// it is pending) a plain split is refused with 422
// split_requires_recorded_altitude: the second part would have no original
// file to restore the recorded altitude from. The problem member
// reapply_elevation_model {available, reason} says whether the split in one
// step can run; it needs an original file with stream points (reason
// no_original_file otherwise). With "reapply_elevation_model": true the
// split in one step is recorded as the activity's elevation transition and
// the user's value_transition job restores the recorded altitude, splits
// and applies the elevation model to part 1 again (202 with the job and the
// id part 2 gets); value_check.elevation.transition reports it until done.
// Without elevation model altitude the flag changes nothing. While a split
// in one step is pending or running, the same request (same split_at, with
// the flag) returns 202 with the same part 2 id and a split at another point
// is refused with 409 split_in_progress (member split of the pending one).
//
// POST /api/v1/activities/{id}/split
// Body: { "split_at": "RFC3339", "reapply_elevation_model": false }
// Response: 201 {activity_id, new_activity_id}; 200 {status: already_split};
// 202 {job_id, status: "started", activity_id, new_activity_id, split_at};
// 409 split_in_progress; 409 value_transition_pending while the stored
// altitude is elevation model altitude and a switch-back from the model is
// pending.
func (h *Handler) SplitActivity(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	activityID := chi.URLParam(r, "id")

	// Ownership check.
	activity, err := h.DB.GetActivity(r.Context(), activityID)
	if err != nil {
		slog.Error("split: get activity failed", "id", activityID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load activity", r.URL.Path)
		return
	}
	if activity == nil || activity.UserID != userID {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	}

	var req splitRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid JSON body", r.URL.Path)
		return
	}
	splitAt, err := time.Parse(time.RFC3339, req.SplitAt)
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "split_at is not a valid RFC3339 timestamp", r.URL.Path)
		return
	}

	s := activitySplit{activityID: activityID, userID: userID, newID: uuid.New().String(), splitAt: splitAt, splitAtText: req.SplitAt}
	var ch1, ch2 database.TotalsChange
	queued := false
	ctx := r.Context()
	// Serialize against a reprocess and other edits of this activity.
	unlock, err := h.DB.AcquireActivityPostProcessLock(ctx, activityID)
	if err != nil {
		slog.Error("split: acquire activity lock failed", "id", activityID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to lock activity", r.URL.Path)
		return
	}
	s.timing, err = h.loadEditTiming(ctx, userID, activityID, true)
	if err != nil {
		unlock()
		httputil.WriteError(w, http.StatusConflict, "Conflict", "recording changed during split", r.URL.Path)
		return
	}
	err = h.DB.WithActivityStreamsLock(ctx, activityID, func(tx pgx.Tx) error {
		ch1, ch2, queued = database.TotalsChange{}, database.TotalsChange{}, false
		// Idempotency guard: a retried request does not split twice.
		if done, err := splitAlreadyAppliedTx(ctx, tx, s); err != nil {
			return err
		} else if done {
			return errAlreadySplit
		}
		st, err := database.SplitAltitudeStateTx(ctx, tx, activityID)
		if err != nil {
			return err
		}
		// A split at another point waits for the pending split.
		if ps := st.PendingSplit; ps != nil && !ps.At.Equal(splitAt) {
			return &database.SplitInProgressError{Split: *ps}
		}
		if st.ModelAltitude {
			// The user's latest elevation request leaves the model: the
			// split waits for it rather than applying the model again.
			if st.PendingSwitchBack {
				return errSplitWaitsForElevationChange
			}
			oneStep := splitOneStepAvailability{Available: st.HasOriginal}
			if !st.HasOriginal {
				oneStep.Reason = valueTransitionCodeNoOriginal
			}
			if !req.ReapplyElevationModel || !oneStep.Available {
				return &errSplitRequiresRecordedAltitude{oneStep: oneStep}
			}
			// A retried request for the pending split keeps it (and the
			// id of part 2).
			if ps := st.PendingSplit; ps != nil {
				s.newID, queued = ps.NewActivityID, true
				return nil
			}
			if _, err := h.prepareSplitTx(ctx, tx, s); err != nil {
				return err
			}
			queued = true
			return database.EnqueueSplitTransitionTx(ctx, tx, activityID, userID,
				database.ValueTransitionSplit{At: splitAt, NewActivityID: s.newID})
		}
		ch1, ch2, err = h.splitActivityTx(ctx, tx, s)
		return err
	})
	unlock()
	var rejected *splitRejection
	var needsRecorded *errSplitRequiresRecordedAltitude
	var inProgress *database.SplitInProgressError
	switch {
	case err == nil:
	case errors.Is(err, errAlreadySplit):
		httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "already_split"})
		return
	case errors.As(err, &rejected):
		title := "Bad Request"
		if rejected.status == http.StatusUnprocessableEntity {
			title = "Unprocessable"
		}
		httputil.WriteError(w, rejected.status, title, rejected.msg, r.URL.Path)
		return
	case errors.As(err, &needsRecorded):
		writeSplitRequiresRecordedAltitude(w, r, needsRecorded.oneStep)
		return
	case errors.As(err, &inProgress):
		writeSplitInProgress(w, r, inProgress.Split)
		return
	case errors.Is(err, errSplitWaitsForElevationChange):
		httputil.WriteProblem(w, http.StatusConflict, "Conflict",
			"an elevation change of the activity is pending; split it once the change is done",
			valueCodeTransitionPending, r.URL.Path)
		return
	case errors.Is(err, database.ErrActivityNotFound):
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	default:
		slog.Error("split failed", "id", activityID, "new_id", s.newID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to split activity", r.URL.Path)
		return
	}
	if queued {
		jobID, err := h.startValueTransitionJob(ctx, userID)
		if err != nil {
			// The transition is committed; the runner's sweep starts the job.
			slog.Error("split: start value transition job failed", "activity_id", activityID, "error", err)
		}
		httputil.WriteJSON(w, http.StatusAccepted, valueTransitionStarted(jobID, map[string]string{
			"activity_id":     activityID,
			"new_activity_id": s.newID,
			"split_at":        splitAt.UTC().Format(time.RFC3339),
		}))
		return
	}
	h.afterSplit(ctx, s, ch1, ch2)

	httputil.WriteJSON(w, http.StatusCreated, map[string]string{
		"activity_id":     activityID,
		"new_activity_id": s.newID,
	})
}

// writeSplitRequiresRecordedAltitude writes 422
// split_requires_recorded_altitude with the availability of the split in
// one step.
func writeSplitRequiresRecordedAltitude(w http.ResponseWriter, r *http.Request, oneStep splitOneStepAvailability) {
	detail := "the activity's elevation comes from the elevation model; split it with reapply_elevation_model to keep the model on the first part"
	if !oneStep.Available {
		detail = "the activity's elevation comes from the elevation model and no original file with recorded points is stored, so it cannot be split"
	}
	body := splitRequiresRecordedAltitudeProblem{
		Type:                  "https://skadia.io/errors/" + splitCodeRequiresRecordedAltitude,
		Title:                 "Split Requires Recorded Elevation",
		Status:                http.StatusUnprocessableEntity,
		Detail:                detail,
		Code:                  splitCodeRequiresRecordedAltitude,
		Instance:              r.URL.Path,
		ReapplyElevationModel: oneStep,
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(http.StatusUnprocessableEntity)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		slog.Error("failed to encode JSON response", "error", err)
	}
}

// nilIfZero returns nil for a zero value, for columns that store no value
// instead of zero.
func nilIfZero[T int | float64](v T) any {
	if v == 0 {
		return nil
	}
	return v
}

func mergeStreamFieldsTx(ctx context.Context, tx pgx.Tx, targetID, sourceID string, fields []string) error {
	if err := database.ConfigureStreamUpdateTx(ctx, tx); err != nil {
		return err
	}

	// Keep lat/lng paired atomically when both are requested so duplicate
	// source timestamps never synthesize a mismatched (lat, lng) coordinate.
	hasLat, hasLng := false, false
	wrote := false
	for _, field := range fields {
		switch field {
		case "lat":
			hasLat = true
		case "lng":
			hasLng = true
		}
	}
	if hasLat && hasLng {
		if _, err := tx.Exec(ctx, `
			UPDATE activity_streams t
			SET lat = s.lat,
			    lng = s.lng
			FROM (
				SELECT DISTINCT ON (time) time, lat, lng
				FROM activity_streams
				WHERE activity_id = $2
				  AND lat IS NOT NULL
				  AND lng IS NOT NULL
				ORDER BY time, lat DESC, lng DESC
			) s
			WHERE t.activity_id = $1
			  AND t.time = s.time`,
			targetID, sourceID,
		); err != nil {
			return err
		}
		wrote = true
	}

	for _, field := range fields {
		var col string
		switch field {
		case "hr":
			col = "heart_rate"
		case "power":
			col = "power_w"
		case "cadence":
			col = "cadence"
		case "temperature":
			col = "temperature_c"
		case "lat":
			if hasLat && hasLng {
				continue
			}
			col = "lat"
		case "lng":
			if hasLat && hasLng {
				continue
			}
			col = "lng"
		case "altitude":
			col = "altitude_m"
		case "speed":
			col = "speed_ms"
		default:
			continue
		}
		_, err := tx.Exec(ctx, `
			UPDATE activity_streams t
			SET `+col+` = s.`+col+`
			FROM (
				SELECT DISTINCT ON (time) time, `+col+`
				FROM activity_streams
				WHERE activity_id = $2
				  AND `+col+` IS NOT NULL
				ORDER BY time, `+col+` DESC
			) s
			WHERE t.activity_id = $1
			  AND t.time = s.time`,
			targetID, sourceID,
		)
		if err != nil {
			return err
		}
		wrote = true
	}
	if !wrote {
		return nil
	}
	return database.BumpStreamsRevKeepTimesTx(ctx, tx, targetID)
}

// ── Sidecar helpers ───────────────────────────────────────────────────────────

// appendSidecarEdits loads the existing sidecar (ShadowFS preferred, legacy S3 as fallback),
// appends the given edits, and saves it back. Errors are logged as warnings (best-effort).
func (h *Handler) appendSidecarEdits(ctx context.Context, userID, activityID string, edits []editor.Edit) {
	if h.ShadowFS == nil {
		return
	}

	// Serialize concurrent sidecar read-modify-write and discard operations on
	// the same activity using the shared per-activity postprocess lock.
	unlock, lockErr := h.DB.AcquireActivityPostProcessLock(ctx, activityID)
	if lockErr != nil {
		slog.Warn("edit-ops: acquire activity lock failed", "activity_id", activityID, "error", lockErr)
		return
	}
	defer unlock()

	// ── Load existing sidecar ──────────────────────────────────────────────
	var rawData []byte

	// Try ShadowFS first (via owned sidecar_file_id on the activity).
	sidecarFileID, resolveErr := ownedEditSidecarFileID(ctx, h.DB.Pool, userID, activityID)
	if resolveErr != nil {
		slog.Warn("edit-ops: resolve edit sidecar failed", "activity_id", activityID, "error", resolveErr)
		return
	}

	if sidecarFileID != "" {
		rc, getErr := h.ShadowFS.Get(ctx, userID, sidecarFileID)
		if getErr == nil {
			rawData, _ = io.ReadAll(rc)
			rc.Close()
		}
	}

	var sidecar editor.EditSidecar
	if rawData != nil {
		if jsonErr := json.Unmarshal(rawData, &sidecar); jsonErr != nil {
			sidecar = editor.EditSidecar{Version: 1, ActivityID: activityID}
		}
	} else {
		sidecar = editor.EditSidecar{Version: 1, ActivityID: activityID}
	}
	if sidecar.Edits == nil {
		sidecar.Edits = []editor.Edit{}
	}
	sidecar.Edits = append(sidecar.Edits, edits...)
	sidecar.UpdatedAt = time.Now()
	if sidecar.CreatedAt.IsZero() {
		sidecar.CreatedAt = time.Now()
	}
	if sidecar.Version == 0 {
		sidecar.Version = 1
	}

	data, _ := json.Marshal(&sidecar)

	// ── Save sidecar via ShadowFS ────────────────────────────────────────
	// Delete the previous sidecar file to avoid orphans.
	if sidecarFileID != "" {
		if delErr := h.ShadowFS.Delete(ctx, userID, sidecarFileID); delErr != nil {
			slog.Warn("edit-ops: ShadowFS.Delete old sidecar failed", "activity_id", activityID, "file_id", sidecarFileID, "error", delErr)
		}
	}
	fileName := fmt.Sprintf("%s.edits.json", activityID)
	rec, putErr := h.ShadowFS.Put(ctx, shadowfs.FileEntry{
		UserID:      userID,
		FileType:    "edit",
		ContentType: "application/json",
		FileName:    fileName,
		SizeBytes:   int64(len(data)),
		ParentType:  new("activity"),
		ParentID:    &activityID,
	}, bytes.NewReader(data))
	if putErr != nil {
		slog.Warn("edit-ops: ShadowFS.Put sidecar failed", "activity_id", activityID, "error", putErr)
		return
	}
	if _, dbErr := h.DB.Pool.Exec(ctx,
		`UPDATE activities SET has_edits = true, sidecar_file_id = $1 WHERE id = $2 AND user_id = $3`,
		rec.ID, activityID, userID,
	); dbErr != nil {
		slog.Warn("edit-ops: failed to set sidecar_file_id", "activity_id", activityID, "error", dbErr)
	}
}
