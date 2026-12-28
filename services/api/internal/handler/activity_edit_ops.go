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
// The rules and writes of trim and split, with their lock order, are in the
// package activityedit; this file checks the request, takes the locks and runs
// the follow-up steps.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/activityedit"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/editor"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/publicerr"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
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

	if _, err := h.recordTrim(ctx, activityID, userID, trimStart, trimEnd, activityedit.TrimNarrow); err != nil {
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

var errDraftTrimInvalid = errors.New("edit draft holds an invalid trim")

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
	case errors.Is(err, activityedit.ErrTrimOutsideSplit):
		httputil.WriteProblem(w, http.StatusBadRequest, "Bad Request", publicerr.Text(err), trimOutsideSplitCode, r.URL.Path)
	case errors.Is(err, activityedit.ErrTrimOutsideWindow):
		httputil.WriteProblem(w, http.StatusBadRequest, "Bad Request", publicerr.Text(err), trimOutsideWindowCode, r.URL.Path)
	case errors.Is(err, activityedit.ErrTrimBoundsOrder), errors.Is(err, errDraftTrimInvalid):
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", publicerr.Text(err), r.URL.Path)
	case errors.Is(err, editor.ErrWindowTooFewPoints):
		httputil.WriteError(w, http.StatusUnprocessableEntity, "Unprocessable", "trim window holds fewer than 2 stream points", r.URL.Path)
	case errors.Is(err, activityedit.ErrAltitudeStateChanged), errors.Is(err, activityedit.ErrOriginalReplaced):
		httputil.WriteProblem(w, http.StatusConflict, "Conflict",
			"the activity's altitude or original file changed while the trim ran; send the request again", trimStateChangedCode, r.URL.Path)
	default:
		slog.Error("trim failed", "id", activityID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to trim activity", r.URL.Path)
	}
}

// recordTrim trims an owned activity to [start, end] (activityedit.RecordTrimTx)
// under the activity's post-process lock and stream lock. It is the one trim
// path of the API, used by the trim endpoint (activityedit.TrimNarrow) and by
// the editor's apply step for the trim of the edit draft
// (activityedit.TrimReplace). After removing the trims the caller refines the
// restored values with a reprocess. recorded reports whether anything was
// written.
//
// While the stored altitude is elevation model altitude, the recorded altitude
// is read from the parsed original file before the locks
// (loadTrimRecordedAltitude); an attempt that finds the stored altitude or
// the original changed meanwhile writes nothing and is repeated.
func (h *Handler) recordTrim(ctx context.Context, activityID, userID string, start, end *time.Time, mode activityedit.TrimMode) (recorded bool, err error) {
	removeOnly := mode == activityedit.TrimReplace && start == nil && end == nil
	for attempt := 1; ; attempt++ {
		var alt activityedit.RecordedAltitude
		if !removeOnly {
			if alt, err = h.loadTrimRecordedAltitude(ctx, activityID); err != nil {
				return false, err
			}
		}
		recorded, err = h.recordTrimLocked(ctx, activityID, userID, start, end, mode, alt)
		if attempt < trimAltitudeAttempts && (errors.Is(err, activityedit.ErrAltitudeStateChanged) || errors.Is(err, activityedit.ErrOriginalReplaced)) {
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
func (h *Handler) recordTrimLocked(ctx context.Context, activityID, userID string, start, end *time.Time, mode activityedit.TrimMode, alt activityedit.RecordedAltitude) (bool, error) {
	// Serialize against a reprocess and other edits of this activity, then
	// read the activity and its windows under the locks.
	unlock, err := h.DB.AcquireActivityPostProcessLock(ctx, activityID)
	if err != nil {
		return false, fmt.Errorf("acquire activity lock: %w", err)
	}
	defer unlock()
	trim := activityedit.Trim{ActivityID: activityID, UserID: userID, Start: start, End: end, Mode: mode, Altitude: alt}
	if start != nil || end != nil {
		trim.Timing, err = h.loadEditTiming(ctx, userID, activityID, true)
		if err != nil {
			return false, err
		}
	}
	var recorded bool
	var ch database.TotalsChange
	err = h.DB.WithActivityStreamsLock(ctx, activityID, func(tx pgx.Tx) error {
		var err error
		recorded, ch, err = activityedit.RecordTrimTx(ctx, h.DB, tx, trim)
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

// loadTrimRecordedAltitude reads, while the stored altitude of the activity
// is elevation model altitude, its original file parsed as a reprocess
// parses it. A missing or unparsable original leaves orig nil; a transient
// storage failure fails the trim.
func (h *Handler) loadTrimRecordedAltitude(ctx context.Context, activityID string) (activityedit.RecordedAltitude, error) {
	dem, err := database.StoredAltitudeIsDEMTx(ctx, h.DB.Pool, activityID)
	if err != nil || !dem {
		return activityedit.RecordedAltitude{}, err
	}
	info, raw, err := h.loadOriginalActivityFile(ctx, activityID)
	if err != nil {
		if classifyOriginalFileError(err).permanent {
			slog.Warn("trim: no original file for the recorded altitude", "activity_id", activityID, "error", err)
			return activityedit.RecordedAltitude{DEM: true}, nil
		}
		return activityedit.RecordedAltitude{}, fmt.Errorf("load original file: %w", err)
	}
	data, err := parseOriginalStreams(info, raw)
	if err != nil {
		slog.Warn("trim: original file without recorded altitude", "activity_id", activityID, "error", err)
		return activityedit.RecordedAltitude{DEM: true}, nil
	}
	return activityedit.RecordedAltitude{DEM: true, FileID: info.FileID, Points: data.Streams}, nil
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

// errAlreadySplit: the activity was already split at this point.
var errAlreadySplit = errors.New("already split at this point")

// afterSplit runs the follow-up steps of a committed split (best effort):
// the background recompute of both parts (also of the heatmap), the library
// path and the edit sidecar of part 1.
func (h *Handler) afterSplit(ctx context.Context, s activityedit.Split, ch1, ch2 database.TotalsChange) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	for _, ch := range []database.TotalsChange{ch1, ch2} {
		if err := h.DB.AfterTotalsChange(ctx, ch); err != nil {
			slog.Warn("split: after totals change failed", "id", ch.ActivityID, "error", err)
		}
	}
	h.DB.StartQueuedRecompute(ctx, s.UserID)
	h.refreshActivityFilePathBestEffort(ctx, s.UserID, s.ActivityID, "")
	splitAtStr := s.AtText
	h.appendSidecarEdits(ctx, s.UserID, s.ActivityID, []editor.Edit{
		{Type: "trim_end", Timestamp: &splitAtStr},
	})
}

// errSplitWaitsForElevationChange refuses a split while a switch-back from
// the elevation model is pending (SplitAltitudeState.PendingSwitchBack).
var errSplitWaitsForElevationChange = errors.New("split waits for a pending elevation change")

// SplitActivity splits an activity at a given timestamp.
// A new activity record is created for the second part with a copy of the
// stored stream points of its window. Both parts are cut from the activity's
// current window (activityedit.SplitTx), under the activity's post-process lock and
// stream lock (lock order: package activityedit).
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
// 409 split_in_progress; 409 fusion_busy while activities of the user are
// being merged or grouped; 409 value_transition_pending while the stored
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

	s := activityedit.Split{ActivityID: activityID, UserID: userID, NewID: uuid.New().String(), At: splitAt, AtText: req.SplitAt}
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
	s.Timing, err = h.loadEditTiming(ctx, userID, activityID, true)
	if err != nil {
		unlock()
		httputil.WriteError(w, http.StatusConflict, "Conflict", "recording changed during split", r.URL.Path)
		return
	}
	err = h.DB.WithFusionAndActivityStreamsLock(ctx, userID, activityID, func(tx pgx.Tx) error {
		ch1, ch2, queued = database.TotalsChange{}, database.TotalsChange{}, false
		if err := database.LockWorkshopAssignmentsTx(ctx, tx, userID); err != nil {
			return err
		}
		// Idempotency guard: a retried request does not split twice.
		if done, err := activityedit.SplitAlreadyAppliedTx(ctx, tx, s); err != nil {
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
				s.NewID, queued = ps.NewActivityID, true
				return nil
			}
			if err := activityedit.CheckSplitTx(ctx, h.DB, tx, s); err != nil {
				return err
			}
			queued = true
			return database.EnqueueSplitTransitionTx(ctx, tx, activityID, userID,
				database.ValueTransitionSplit{At: splitAt, NewActivityID: s.NewID})
		}
		ch1, ch2, err = activityedit.SplitTx(ctx, h.DB, tx, s)
		return err
	})
	unlock()
	var rejected *activityedit.SplitRejection
	var needsRecorded *errSplitRequiresRecordedAltitude
	var inProgress *database.SplitInProgressError
	switch {
	case err == nil:
	case errors.Is(err, errAlreadySplit):
		httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "already_split"})
		return
	case errors.As(err, &rejected):
		status, title := http.StatusBadRequest, "Bad Request"
		if rejected.TooFewPoints {
			status, title = http.StatusUnprocessableEntity, "Unprocessable"
		}
		httputil.WriteError(w, status, title, rejected.Error(), r.URL.Path)
		return
	case errors.As(err, &needsRecorded):
		writeSplitRequiresRecordedAltitude(w, r, needsRecorded.oneStep)
		return
	case errors.As(err, &inProgress):
		writeSplitInProgress(w, r, inProgress.Split)
		return
	case errors.Is(err, database.ErrFusionOperationInProgress):
		httputil.WriteProblem(w, http.StatusConflict, "Conflict", publicerr.Text(err), fusionCodeBusy, r.URL.Path)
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
		slog.Error("split failed", "id", activityID, "new_id", s.NewID, "error", err)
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
			"new_activity_id": s.NewID,
			"split_at":        splitAt.UTC().Format(time.RFC3339),
		}))
		return
	}
	h.afterSplit(ctx, s, ch1, ch2)

	httputil.WriteJSON(w, http.StatusCreated, map[string]string{
		"activity_id":     activityID,
		"new_activity_id": s.NewID,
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
	httputil.WriteProblemBody(w, http.StatusUnprocessableEntity, body)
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

// appendSidecarEdits appends the given trim or split, which is already recorded,
// to the saved edits. Errors are logged as warnings (best-effort); saved edits
// that cannot be read stay as they are.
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

	sidecar, sidecarFileID, recorded, err := h.loadEditDraft(ctx, userID, activityID)
	if err != nil {
		slog.Warn("edit-ops: load edit sidecar failed", "activity_id", activityID, "error", err)
		return
	}
	if sidecar == nil {
		sidecar = &editor.EditSidecar{ActivityID: activityID}
	}
	if !recorded { // otherwise the draft has them already
		sidecar.Edits = append(sidecar.Edits, edits...)
	}
	sidecar.UpdatedAt = time.Now()
	if sidecar.CreatedAt.IsZero() {
		sidecar.CreatedAt = time.Now()
	}
	if sidecar.Version == 0 {
		sidecar.Version = 1
	}

	data, _ := json.Marshal(sidecar)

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
