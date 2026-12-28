package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/activityedit"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/editor"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/publicerr"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// GetActivityEdits loads the edit sidecar for an activity from S3.
//
// GET /api/v1/activities/{id}/edits
func (h *Handler) GetActivityEdits(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	activityID := chi.URLParam(r, "id")

	// Verify ownership
	activity, err := h.DB.GetActivity(r.Context(), activityID)
	if err != nil {
		slog.Error("editor: get activity failed", "id", activityID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load activity", r.URL.Path)
		return
	}
	if activity == nil || activity.UserID != userID {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	}

	sidecar, _, _, err := h.loadEditDraft(r.Context(), userID, activityID)
	if err != nil {
		slog.Error("editor: load edit sidecar failed", "id", activityID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load edit sidecar", r.URL.Path)
		return
	}

	resp := editDraftResponse{
		Version:    1,
		ActivityID: activityID,
		CreatedAt:  time.Now(),
		UpdatedAt:  time.Now(),
		Edits:      []editor.Edit{}}
	if sidecar != nil {
		resp.EditSidecar = *sidecar
	}

	edits, err := h.DB.ListActivityWindowEdits(r.Context(), activityID, userID)
	if err != nil {
		slog.Error("editor: list window edits failed", "id", activityID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load activity edits", r.URL.Path)
		return
	}
	split, err := activityedit.SplitWindow(edits)
	if err != nil {
		slog.Error("editor: resolve split window failed", "id", activityID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to resolve activity splits", r.URL.Path)
		return
	}
	if split.From != nil || split.To != nil {
		resp.SplitWindow = &editTimeRange{From: split.From, To: split.To}
	}

	httputil.WriteJSON(w, http.StatusOK, &resp)
}

// editDraftResponse is the edit draft with the part of the recording the
// activity covers after its splits (split_window, absent without a split):
// the editor shows the whole recording and keeps its trim inside that part.
type editDraftResponse struct {
	editor.EditSidecar
	SplitWindow *editTimeRange `json:"split_window,omitempty"`
}

// editTimeRange is a time range with open (absent) bounds.
type editTimeRange struct {
	From *time.Time `json:"from,omitempty"`
	To   *time.Time `json:"to,omitempty"`
}

// PutActivityEdits saves the edit sidecar for an activity to S3.
//
// PUT /api/v1/activities/{id}/edits
func (h *Handler) PutActivityEdits(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	activityID := chi.URLParam(r, "id")

	if h.ShadowFS == nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "storage not configured", r.URL.Path)
		return
	}

	// Verify ownership
	activity, err := h.DB.GetActivity(r.Context(), activityID)
	if err != nil {
		slog.Error("editor: get activity failed", "id", activityID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load activity", r.URL.Path)
		return
	}
	if activity == nil || activity.UserID != userID {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	}

	sidecar, ok := httputil.DecodeJSON[editor.EditSidecar](w, r)
	if !ok {
		return
	}

	// Ensure metadata is consistent
	sidecar.ActivityID = activityID
	sidecar.UpdatedAt = time.Now()
	if sidecar.Version == 0 {
		sidecar.Version = 1
	}
	if sidecar.CreatedAt.IsZero() {
		sidecar.CreatedAt = time.Now()
	}

	raw, err := json.Marshal(&sidecar)
	if err != nil {
		slog.Error("editor: marshal sidecar failed", "id", activityID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to encode sidecar", r.URL.Path)
		return
	}

	// Serialize sidecar updates against concurrent edits, discards, and deletes
	// of the same activity so an upsert cannot race with a pending sidecar delete.
	unlock, lockErr := h.DB.AcquireActivityPostProcessLock(r.Context(), activityID)
	if lockErr != nil {
		slog.Error("editor: acquire activity lock failed", "id", activityID, "error", lockErr)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to lock activity", r.URL.Path)
		return
	}
	defer unlock()

	// Resolve existing owned sidecar_file_id so we only delete this activity's
	// own previous sidecar before writing the new one.
	oldSidecarFileID, err := ownedEditSidecarFileID(r.Context(), h.DB.Pool, userID, activityID)
	if err != nil {
		slog.Error("editor: resolve old sidecar failed", "id", activityID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to store edit sidecar", r.URL.Path)
		return
	}

	// Delete the previous sidecar file to avoid orphans.
	if oldSidecarFileID != "" {
		if delErr := h.ShadowFS.Delete(r.Context(), userID, oldSidecarFileID); delErr != nil {
			slog.Warn("editor: ShadowFS.Delete old sidecar failed", "id", activityID, "file_id", oldSidecarFileID, "error", delErr)
		}
	}
	fileName := fmt.Sprintf("%s.edits.json", activityID)
	rec, putErr := h.ShadowFS.Put(r.Context(), shadowfs.FileEntry{
		UserID:      userID,
		FileType:    "edit",
		ContentType: "application/json",
		FileName:    fileName,
		SizeBytes:   int64(len(raw)),
		ParentType:  new("activity"),
		ParentID:    &activityID,
	}, bytes.NewReader(raw))
	if putErr != nil {
		slog.Error("editor: ShadowFS.Put sidecar failed", "id", activityID, "error", putErr)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to store edit sidecar", r.URL.Path)
		return
	}
	sidecarFileID := rec.ID

	// Mark activity as having edits and link sidecar file.
	_, err = h.DB.Pool.Exec(r.Context(),
		`UPDATE activities SET has_edits = true WHERE id = $1 AND user_id = $2`,
		activityID, userID,
	)
	if err != nil {
		slog.Warn("editor: failed to set has_edits flag", "id", activityID, "error", err)
	}
	if sidecarFileID != "" {
		if _, dbErr := h.DB.Pool.Exec(r.Context(),
			`UPDATE activities SET sidecar_file_id = $1 WHERE id = $2 AND user_id = $3`,
			sidecarFileID, activityID, userID,
		); dbErr != nil {
			slog.Warn("editor: failed to set sidecar_file_id", "id", activityID, "error", dbErr)
		}
	}

	httputil.WriteJSON(w, http.StatusOK, &sidecar)
}

// DeleteActivityEdits discards an activity's edits: it removes the edit
// sidecar and the recorded trims and clears the has_edits flag, then rebuilds
// the metrics of an activity whose trims were removed. Splits stay.
//
// DELETE /api/v1/activities/{id}/edits
// 409 split_in_progress when trims would be removed while a split in one
// step of the activity is pending or running.
func (h *Handler) DeleteActivityEdits(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	activityID := chi.URLParam(r, "id")

	// Verify ownership
	activity, err := h.DB.GetActivity(r.Context(), activityID)
	if err != nil {
		slog.Error("editor: get activity failed", "id", activityID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load activity", r.URL.Path)
		return
	}
	if activity == nil || activity.UserID != userID {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	}

	ctx := r.Context()

	// Discarding edits returns the activity to its original recording, except
	// for splits: a split created a second activity, so its rows stay and a
	// reprocess keeps cutting the recording at the split. The trim rows go
	// with the has_edits flag in one transaction, under the post-process
	// lock and the stream lock like a trim (lock order: package activityedit).
	// While a split in one step is pending, the trims stay: the split relies
	// on the window it was requested for.
	var sidecarFileID string
	var trimsRemoved bool
	var change database.TotalsChange
	unlock, err := h.DB.AcquireActivityPostProcessLock(ctx, activityID)
	if err != nil {
		slog.Error("editor: acquire activity lock failed", "id", activityID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to lock activity", r.URL.Path)
		return
	}
	err = h.DB.WithActivityStreamsLock(ctx, activityID, func(tx pgx.Tx) error {
		sidecarFileID = ""
		trimsRemoved, change = false, database.TotalsChange{}
		var resolveErr error
		sidecarFileID, resolveErr = ownedEditSidecarFileID(ctx, tx, userID, activityID)
		if resolveErr != nil {
			return fmt.Errorf("resolve edit sidecar: %w", resolveErr)
		}
		var discardErr error
		trimsRemoved, change, discardErr = activityedit.DiscardTrimsTx(ctx, h.DB, tx, activityID, userID)
		if discardErr != nil {
			return discardErr
		}
		if trimsRemoved {
			if ps, err := database.PendingSplitTransition(ctx, tx, activityID); err != nil {
				return err
			} else if ps != nil {
				return &database.SplitInProgressError{Split: *ps}
			}
		}
		if _, err := tx.Exec(ctx,
			`UPDATE activities SET has_edits = false, edits_applied_at = NULL, sidecar_file_id = NULL WHERE id = $1 AND user_id = $2`,
			activityID, userID,
		); err != nil {
			return fmt.Errorf("clear edit flags: %w", err)
		}
		return nil
	})
	if err == nil && sidecarFileID != "" && h.ShadowFS != nil {
		// Delete owned sidecar before releasing the activity lock so a
		// concurrent sidecar upsert cannot reuse the same user_files ID and be
		// deleted after commit.
		if delErr := h.ShadowFS.Delete(ctx, userID, sidecarFileID); delErr != nil {
			slog.Warn("editor: ShadowFS.Delete sidecar failed", "id", activityID, "file_id", sidecarFileID, "error", delErr)
		}
	}
	unlock()
	if inProgress, ok := errors.AsType[*database.SplitInProgressError](err); ok {
		writeSplitInProgress(w, r, inProgress.Split)
		return
	}
	if err != nil {
		slog.Error("editor: discard edits failed", "id", activityID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to discard edits", r.URL.Path)
		return
	}

	// The discard committed the values of the whole range
	// (activityedit.DiscardTrimsTx). A metrics reprocess re-reads them from the original file, if there is one,
	// before the response, as the editor's apply step does. A client
	// disconnect must not cut either off halfway, and a failure only leaves
	// the restored values in place, so it is logged.
	if trimsRemoved {
		if err := h.DB.AfterTotalsChange(context.WithoutCancel(ctx), change); err != nil {
			slog.Warn("editor: follow-up of discarded trims failed", "id", activityID, "error", err)
		}
		if err := h.reprocessActivity(context.WithoutCancel(ctx), activityID, userID,
			map[string]bool{"metrics": true}, 0, false, nil); err != nil {
			slog.Warn("editor: rebuild after discarding trims failed", "id", activityID, "error", err)
		} else {
			h.refreshActivityFilePathBestEffort(ctx, userID, activityID, "")
		}
	}

	w.WriteHeader(http.StatusNoContent)
}

// DetectHRSpikesHandler detects heart rate spikes in an activity's stream data.
//
// POST /api/v1/activities/{id}/edits/detect-hr-spikes
func (h *Handler) DetectHRSpikesHandler(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	activityID := chi.URLParam(r, "id")

	// Verify ownership
	activity, err := h.DB.GetActivity(r.Context(), activityID)
	if err != nil {
		slog.Error("editor: get activity failed", "id", activityID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load activity", r.URL.Path)
		return
	}
	if activity == nil || activity.UserID != userID {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	}

	// Parse optional threshold from request body
	var req struct {
		Threshold int `json:"threshold"`
	}
	req.Threshold = 25 // default: 25 bpm jump = spike
	if r.ContentLength > 0 {
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Threshold <= 0 {
			req.Threshold = 25
		}
	}

	// Load streams from DB
	streams, err := h.DB.GetStreams(r.Context(), activityID)
	if err != nil {
		slog.Error("editor: get streams failed", "id", activityID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load streams", r.URL.Path)
		return
	}

	// Convert to editor StreamPoints
	points := make([]editor.StreamPoint, 0, len(streams))
	for _, s := range streams {
		p := editor.StreamPoint{
			Time:      s.Time,
			HeartRate: s.HeartRate,
			Lat:       s.Lat,
			Lng:       s.Lng,
		}
		points = append(points, p)
	}

	spikeTimes := editor.DetectHRSpikes(points, req.Threshold)

	// Format as ISO 8601 strings
	timestamps := make([]string, 0, len(spikeTimes))
	for _, t := range spikeTimes {
		timestamps = append(timestamps, t.Format(time.RFC3339))
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"count":      len(timestamps),
		"timestamps": timestamps,
		"threshold":  req.Threshold,
	})
}

// DetectGPSOutliersHandler detects GPS outliers in an activity's stream data.
//
// POST /api/v1/activities/{id}/edits/detect-gps-outliers
func (h *Handler) DetectGPSOutliersHandler(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	activityID := chi.URLParam(r, "id")

	// Verify ownership
	activity, err := h.DB.GetActivity(r.Context(), activityID)
	if err != nil {
		slog.Error("editor: get activity failed", "id", activityID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load activity", r.URL.Path)
		return
	}
	if activity == nil || activity.UserID != userID {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	}

	// Load streams from DB
	streams, err := h.DB.GetStreams(r.Context(), activityID)
	if err != nil {
		slog.Error("editor: get streams failed", "id", activityID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load streams", r.URL.Path)
		return
	}

	// Convert to editor StreamPoints
	points := make([]editor.StreamPoint, 0, len(streams))
	for _, s := range streams {
		p := editor.StreamPoint{
			Time:      s.Time,
			HeartRate: s.HeartRate,
			Lat:       s.Lat,
			Lng:       s.Lng,
		}
		points = append(points, p)
	}

	maxSpeed := editor.SportMaxSpeed(activity.SportType)
	outlierTimes := editor.DetectGPSOutliers(points, maxSpeed, 3.0)

	// Format as ISO 8601 strings
	timestamps := make([]string, 0, len(outlierTimes))
	for _, t := range outlierTimes {
		timestamps = append(timestamps, t.Format(time.RFC3339))
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"count":        len(timestamps),
		"timestamps":   timestamps,
		"max_speed_ms": maxSpeed,
		"sport_type":   activity.SportType,
	})
}

// ApplyActivityEdits applies the saved edits (HR spike smooth, GPS outlier smooth,
// trim) to the activity streams and triggers a recompute.
//
// POST /api/v1/activities/{id}/edits/apply
// 409 split_in_progress while a split in one step of the activity is
// pending or running.
func (h *Handler) ApplyActivityEdits(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	activityID := chi.URLParam(r, "id")

	// Verify ownership
	activity, err := h.DB.GetActivity(r.Context(), activityID)
	if err != nil {
		slog.Error("editor: get activity failed", "id", activityID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load activity", r.URL.Path)
		return
	}
	if activity == nil || activity.UserID != userID {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	}
	// The re-parse restores the original window and the edits rewrite the
	// stored rows: wait for a pending split in one step.
	if ps, err := database.PendingSplitTransition(r.Context(), h.DB.Pool, activityID); err != nil {
		slog.Error("editor: read pending split failed", "id", activityID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load activity", r.URL.Path)
		return
	} else if ps != nil {
		writeSplitInProgress(w, r, *ps)
		return
	}

	draft, _, err := h.loadEditSidecar(r.Context(), userID, activityID)
	if err != nil {
		slog.Error("editor: load edit sidecar failed", "id", activityID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load edit sidecar", r.URL.Path)
		return
	}
	if draft != nil && len(draft.Edits) == 0 {
		draft = nil
	}

	// Trim from the draft, full recompute from the original file, smoothing
	// edits on the fresh streams.
	if err := h.applyEditDraft(r.Context(), activityID, userID, draft, nil); err != nil {
		var trimErr *draftTrimError
		switch {
		case errors.As(err, &trimErr):
			writeTrimError(w, r, activityID, trimErr.err)
		case errors.Is(err, errDraftRecompute):
			slog.Error("editor: apply recompute failed", "id", activityID, "error", err)
			httputil.WriteError(w, http.StatusInternalServerError, "Recompute Error", publicerr.Text(err), r.URL.Path)
		default:
			slog.Error("editor: apply sidecar edits failed", "id", activityID, "error", err)
			httputil.WriteError(w, http.StatusInternalServerError, "Apply Error", publicerr.Text(err), r.URL.Path)
		}
		return
	}

	// Mark edits as applied
	now := time.Now()
	_, err = h.DB.Pool.Exec(r.Context(),
		`UPDATE activities SET edits_applied_at = $2 WHERE id = $1 AND user_id = $3`,
		activityID, now, userID,
	)
	if err != nil {
		slog.Warn("editor: failed to set edits_applied_at", "id", activityID, "error", err)
	}

	updated, err := h.DB.GetActivity(r.Context(), activityID)
	if err != nil || updated == nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to reload activity", r.URL.Path)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, updated)
}

// draftTrimError wraps a failed trim of the edit draft, so the apply step
// answers it like the trim endpoint.
type draftTrimError struct{ err error }

func (e *draftTrimError) Error() string { return "trim from edit draft: " + e.err.Error() }
func (e *draftTrimError) Unwrap() error { return e.err }

// errDraftRecompute marks a failed recompute in applyEditDraft.
var errDraftRecompute = errors.New("recompute from original file failed")

// applyEditDraft applies an edit draft (nil: no draft) to an activity:
//
//  1. The draft is the source of the activity's trim: its trim entries
//     (trim_start, trim_end, crop; editor.DraftTrim) replace the recorded
//     trims through recordTrim (activityedit.TrimReplace), the trim endpoint's path. The
//     draft holds absolute times of the whole recording the editor shows; a
//     bound it leaves open is the edge of the split window, so moving a bound
//     outward widens the trim again, but never past a split. A draft without
//     trim entries removes the recorded trims. Applying the same draft again
//     selects the same points and records nothing. Without a draft (no edit
//     file) the recorded trims stay.
//  2. The activity is recomputed from its original file with scope (nil:
//     everything, as the editor uses it). The recompute replays the trim.
//  3. Smoothing edits are applied to the fresh streams; the values they
//     change are recomputed over the trimmed window.
func (h *Handler) applyEditDraft(ctx context.Context, activityID, userID string, draft *editor.EditSidecar, scope map[string]bool) error {
	if draft != nil {
		points, err := h.DB.GetStreamPoints(ctx, activityID)
		if err == nil && len(points) == 0 {
			// A restored account has the original file, but no streams yet.
			if err := h.reprocessActivity(ctx, activityID, userID, scope, 0, false, nil); err != nil {
				return fmt.Errorf("%w: %w", errDraftRecompute, err)
			}
			points, err = h.DB.GetStreamPoints(ctx, activityID)
		}
		if err != nil {
			return fmt.Errorf("load streams: %w", err)
		}
		start, end, _, err := editor.DraftTrim(draft.Edits, points)
		if err != nil {
			return &draftTrimError{err: fmt.Errorf("%w: %v", errDraftTrimInvalid, err)}
		}
		if _, err := h.recordTrim(ctx, activityID, userID, start, end, activityedit.TrimReplace); err != nil {
			return &draftTrimError{err: err}
		}
	}

	if err := h.reprocessActivity(ctx, activityID, userID, scope, 0, false, nil); err != nil {
		return fmt.Errorf("%w: %w", errDraftRecompute, err)
	}

	if draft != nil {
		if err := h.applySidecarEdits(ctx, activityID, userID, draft); err != nil {
			return err
		}
		h.refreshActivityFilePathBestEffort(ctx, userID, activityID, "")
	}
	return nil
}

// applySidecarEdits reads the activity streams, applies edits from the sidecar,
// writes modified streams back to DB, and recalculates affected metrics. It
// takes the activity's post-process lock.
func (h *Handler) applySidecarEdits(ctx context.Context, activityID, userID string, sidecar *editor.EditSidecar) error {
	// Build a sidecar with only smoothing edits: trim and crop entries are
	// recorded as a trim before the recompute (applyEditDraft)
	hasGPS := false
	hasHR := false
	smoothEdits := make([]editor.Edit, 0, len(sidecar.Edits))
	for _, edit := range sidecar.Edits {
		switch edit.Type {
		case editor.EditTypeGPSOutlierSmooth:
			hasGPS = true
			smoothEdits = append(smoothEdits, edit)
		case editor.EditTypeHRSpikeSmooth:
			hasHR = true
			smoothEdits = append(smoothEdits, edit)
		}
	}

	if !hasGPS && !hasHR {
		return nil
	}

	// A background recompute of the same activity must not store results of the
	// streams before the edit.
	unlock, err := h.DB.AcquireActivityPostProcessLock(ctx, activityID)
	if err != nil {
		return fmt.Errorf("acquire activity lock: %w", err)
	}
	defer unlock()

	// The track has no timestamps. Read the original anchors under the same
	// lock as the stream updates, track splice and privacy masking so a
	// concurrent reprocess cannot change which vertices the edits apply to.
	var gpsChanged, haveStreams bool
	err = h.DB.WithActivityStreamsLock(ctx, activityID, func(tx pgx.Tx) error {
		streams, err := h.DB.GetStreamPointsTx(ctx, tx, activityID)
		if err != nil {
			return fmt.Errorf("load streams: %w", err)
		}
		if len(streams) == 0 {
			return nil
		}
		haveStreams = true
		original := make([]editor.StreamPoint, len(streams))
		for i, s := range streams {
			original[i] = editor.StreamPoint{Time: s.Time, HeartRate: s.HeartRate, Lat: s.Lat, Lng: s.Lng}
		}
		modified := editor.ApplyEdits(original, &editor.EditSidecar{Edits: smoothEdits})
		if hasGPS {
			gpsChanged, err = h.applyGPSEditsToStreams(ctx, tx, activityID, original, modified)
			if err != nil {
				return fmt.Errorf("apply GPS edits: %w", err)
			}
		}
		if hasHR {
			if err := h.applyHREditsToStreams(ctx, tx, activityID, original, modified); err != nil {
				return fmt.Errorf("apply HR edits: %w", err)
			}
		}
		if gpsChanged {
			return h.DB.RebuildEditedActivityTrackTx(ctx, tx, activityID, userID, original, modified)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if gpsChanged {
		h.DB.StartQueuedRecompute(ctx, userID)
		if err := h.DB.RebuildActivityHeatmapAtomic(ctx, userID, activityID); err != nil {
			slog.Error("editor: rebuild heatmap failed", "id", activityID, "error", err)
		}
	}
	if haveStreams && (gpsChanged || hasHR) {
		if err := h.recalcActivityMetricsFromStreams(ctx, activityID, userID); err != nil {
			return fmt.Errorf("recalc metrics: %w", err)
		}
	}
	return nil
}

// applyGPSEditsToStreams writes interpolated or nulled GPS coordinates back to the DB.
// Reports whether any GPS point actually changed.
func (h *Handler) applyGPSEditsToStreams(ctx context.Context, tx pgx.Tx, activityID string, original, modified []editor.StreamPoint) (bool, error) {
	var updates []int
	for i := range modified {
		if i >= len(original) {
			break
		}
		// Only update points that were changed
		origLat := original[i].Lat
		modLat := modified[i].Lat
		origLng := original[i].Lng
		modLng := modified[i].Lng

		latChanged := (origLat == nil) != (modLat == nil) || (origLat != nil && modLat != nil && *origLat != *modLat)
		lngChanged := (origLng == nil) != (modLng == nil) || (origLng != nil && modLng != nil && *origLng != *modLng)

		if !latChanged && !lngChanged {
			continue
		}

		updates = append(updates, i)
	}
	if len(updates) == 0 {
		return false, nil
	}
	if err := database.ConfigureStreamUpdateTx(ctx, tx); err != nil {
		return false, err
	}
	for _, i := range updates {
		if _, err := tx.Exec(ctx,
			`UPDATE activity_streams SET lat = $1, lng = $2 WHERE activity_id = $3 AND time = $4`,
			modified[i].Lat, modified[i].Lng, activityID, modified[i].Time,
		); err != nil {
			return false, fmt.Errorf("update GPS at %v: %w", modified[i].Time, err)
		}
	}
	return true, database.BumpStreamsRevKeepTimesTx(ctx, tx, activityID)
}

// applyHREditsToStreams writes smoothed or nulled HR values back to the DB.
func (h *Handler) applyHREditsToStreams(ctx context.Context, tx pgx.Tx, activityID string, original, modified []editor.StreamPoint) error {
	var updates []int
	for i := range modified {
		if i >= len(original) {
			break
		}
		origHR := original[i].HeartRate
		modHR := modified[i].HeartRate

		hrChanged := (origHR == nil) != (modHR == nil) || (origHR != nil && modHR != nil && *origHR != *modHR)
		if !hrChanged {
			continue
		}

		updates = append(updates, i)
	}
	if len(updates) == 0 {
		return nil
	}
	if err := database.ConfigureStreamUpdateTx(ctx, tx); err != nil {
		return err
	}
	for _, i := range updates {
		if _, err := tx.Exec(ctx,
			`UPDATE activity_streams SET heart_rate = $1 WHERE activity_id = $2 AND time = $3`,
			modified[i].HeartRate, activityID, modified[i].Time,
		); err != nil {
			return fmt.Errorf("update HR at %v: %w", modified[i].Time, err)
		}
	}
	return database.BumpStreamsRevKeepTimesTx(ctx, tx, activityID)
}

// recalcActivityMetricsFromStreams reloads streams from DB and recalculates
// distance, speed, max_speed, avg_hr, max_hr and aerobic decoupling for the
// activity, over the window its trims and splits leave (the stored streams
// keep the whole recording).
func (h *Handler) recalcActivityMetricsFromStreams(ctx context.Context, activityID, userID string) error {
	points, err := h.DB.GetStreamPoints(ctx, activityID)
	if err != nil {
		return fmt.Errorf("get stream points: %w", err)
	}
	window, _, err := database.ActivityEditWindow(ctx, h.DB.Pool, activityID, userID)
	if err != nil {
		return fmt.Errorf("resolve edit window: %w", err)
	}
	kind, err := h.DB.GetRecordingKind(ctx, activityID)
	if err != nil {
		return fmt.Errorf("load recording kind: %w", err)
	}
	window.FillPower(points, kind)
	shown := window.Filter(points)
	if len(shown) == 0 {
		return nil
	}
	metrics := editor.WindowStreamMetrics(points, shown)

	// Distance and speeds are governed totals; elevation and moving time keep
	// their stored file values.
	if metrics.DistanceM != nil {
		ft := database.FileTotals{Only: []valuecheck.Metric{valuecheck.MetricDistance}}
		ft.SetWindowDistance(*metrics.DistanceM, metrics.AvgSpeedMS, metrics.MaxSpeedMS)
		if _, err := h.DB.ApplyActivityTotals(ctx, activityID, database.TotalsOptions{File: &ft}); err != nil {
			return fmt.Errorf("apply totals: %w", err)
		}
	}

	fields := map[string]any{"aerobic_decoupling": enrichment.AerobicDecoupling(shown)}
	if metrics.AvgHR != nil {
		fields["avg_heart_rate"] = int(*metrics.AvgHR)
	}
	if metrics.MaxHR != nil {
		fields["max_heart_rate"] = *metrics.MaxHR
	}
	return h.DB.UpdateEnrichmentFields(ctx, activityID, fields)
}

// loadEditDraft returns the edits the editor starts with: the saved ones or, if
// there are none, the recorded trim. An activity can be trimmed without saved
// edits, for example by an import, and a draft without the trim would remove it
// when it is applied. recorded reports the second case; sidecar is nil without
// either.
func (h *Handler) loadEditDraft(ctx context.Context, userID, activityID string) (sidecar *editor.EditSidecar, fileID string, recorded bool, err error) {
	sidecar, fileID, err = h.loadEditSidecar(ctx, userID, activityID)
	if err != nil || sidecar != nil {
		return sidecar, fileID, false, err
	}
	edits, err := h.DB.ListActivityWindowEdits(ctx, activityID, userID)
	if err != nil {
		return nil, "", false, err
	}
	trim, err := editor.RecordedTrimDraft(edits)
	if err != nil || trim == nil {
		return nil, fileID, false, err
	}
	now := time.Now()
	return &editor.EditSidecar{Version: 1, ActivityID: activityID, CreatedAt: now, UpdatedAt: now, Edits: trim}, fileID, true, nil
}

// loadEditSidecar returns the saved edits of an activity with the ID of their
// file, and nil if there are none or their file is missing. With any other
// error the edits exist, so the caller must not store others in their place.
func (h *Handler) loadEditSidecar(ctx context.Context, userID, activityID string) (*editor.EditSidecar, string, error) {
	fileID, err := ownedEditSidecarFileID(ctx, h.DB.Pool, userID, activityID)
	if err != nil || fileID == "" || h.ShadowFS == nil {
		return nil, "", err
	}
	file, err := h.ShadowFS.Get(ctx, userID, fileID)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fileID, nil
	}
	if err != nil {
		return nil, "", err
	}
	defer file.Close()
	var sidecar editor.EditSidecar
	if err := json.NewDecoder(file).Decode(&sidecar); err != nil {
		return nil, "", fmt.Errorf("read edits: %w", err)
	}
	sidecar.ActivityID = activityID // Restored edits name the activity of the exported account.
	return &sidecar, fileID, nil
}

// ownedEditSidecarFileID returns activityID's edit sidecar file ID only when
// the referenced user_files row is an edit sidecar owned by this activity
// (or a legacy row without parent_id that no other activity references).
// Shared pointers inherited from another activity are ignored so editor
// reads, updates, and deletes never expose or destroy another activity's
// edit sidecar.
func ownedEditSidecarFileID(ctx context.Context, q database.Querier, userID, activityID string) (string, error) {
	var sidecarFileID string
	err := q.QueryRow(ctx, `
		SELECT a.sidecar_file_id::text
		FROM activities a
		JOIN user_files uf ON uf.id = a.sidecar_file_id
		WHERE a.id = $1
		  AND a.user_id = $2
		  AND uf.user_id = $2
		  AND uf.file_type = 'edit'
		  AND (uf.parent_type IS NULL OR uf.parent_type = 'activity')
		  AND (
		      uf.parent_id = a.id
		      OR (
		          uf.parent_id IS NULL
		          AND NOT EXISTS (
		              SELECT 1 FROM activities other
		              WHERE other.user_id = $2
		                AND other.sidecar_file_id = a.sidecar_file_id
		                AND other.id <> a.id
		          )
		      )
		  )`,
		activityID, userID,
	).Scan(&sidecarFileID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return sidecarFileID, nil
}
