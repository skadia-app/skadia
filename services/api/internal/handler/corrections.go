package handler

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/sidecar"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// CorrectActivityDistance makes the cleaned GPS distance of the activity's
// track the effective distance: it stores the user's distance decision
// (source gps) through the totals write path, which also derives the speeds
// and the distance_source mirror. The decision survives every reprocess.
// Runs as a background job.
//
// POST /api/v1/activities/{id}/correct-distance
//
// Response: 202 Accepted  { "job_id": "<uuid>", "status": "started" }
func (h *Handler) CorrectActivityDistance(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	activityID := chi.URLParam(r, "id")

	activity, err := h.DB.GetActivity(r.Context(), activityID)
	if err != nil || activity == nil || activity.UserID != userID {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	}

	if !activity.HasGPS {
		httputil.WriteError(w, http.StatusUnprocessableEntity, "No GPS", "activity has no GPS track", r.URL.Path)
		return
	}

	h.startResetJob(w, r, userID, activityID, activity.Title, "distance_correction", 1, h.runDistanceCorrectionJob)
}

func (h *Handler) runDistanceCorrectionJob(jobID, activityID, userID string) {
	ctx := context.Background()

	defer func() {
		if rec := recover(); rec != nil {
			slog.Error("distance correction job panicked", "panic", rec, "job_id", jobID)
			h.DB.CompleteBackgroundJob(ctx, jobID, true, "")
		}
	}()

	slog.Info("distance correction: starting", "job_id", jobID, "activity_id", activityID)

	ch, err := h.DB.ApplyActivityTotals(ctx, activityID, database.TotalsOptions{
		UserDecision: &database.UserDecision{Metric: valuecheck.MetricDistance, Source: valuecheck.SourceGPS},
	})
	if err != nil {
		slog.Error("distance correction: apply gps distance failed", "error", err, "activity_id", activityID)
		h.DB.CompleteBackgroundJob(ctx, jobID, true, valueDecisionJobError(err))
		return
	}
	h.refreshActivityMetaCompanion(ctx, userID, activityID)

	h.DB.UpdateBackgroundJobProgress(ctx, jobID, 1)
	slog.Info("distance correction: complete", "job_id", jobID, "activity_id", activityID,
		"changed", ch.EffectiveChanged)
	h.DB.CompleteBackgroundJob(ctx, jobID, false, "")
}

// ResetActivityDistance makes the imported file distance effective again: it
// stores the user's distance decision for the file value. The file is
// re-parsed (streams + metrics scope) first only when the stored file value
// is unknown (a correction carried over from before value decisions); then
// an activity without a readable original file is refused with 422 and
// nothing changes.
//
// POST /api/v1/activities/{id}/reset-distance
//
// Response: 202 Accepted  { "job_id": "<uuid>", "status": "started" }
func (h *Handler) ResetActivityDistance(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	activity, activityID, ok := h.requireActivity(w, r, userID)
	if !ok {
		return
	}
	unknown, err := h.DB.ValueFileUnknown(r.Context(), activityID, valuecheck.MetricDistance)
	if err != nil {
		slog.Error("reset-distance: read file value failed", "activity_id", activityID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load activity", r.URL.Path)
		return
	}
	if unknown && !h.requireReadableOriginalFile(w, r, activityID,
		"the imported distance is not stored and the original file cannot be read, so it cannot be restored") {
		return
	}
	h.startResetJob(w, r, userID, activityID, activity.Title, "distance_reset", 1, h.runDistanceResetJob)
}

func (h *Handler) runDistanceResetJob(jobID, activityID, userID string) {
	h.runDistanceFileJob(jobID, activityID, userID, false)
}

// runDistanceClearJob removes the distance decision (the policy decides
// again) after making sure the file distance is stored, like
// runDistanceResetJob.
func (h *Handler) runDistanceClearJob(jobID, activityID, userID string) {
	h.runDistanceFileJob(jobID, activityID, userID, true)
}

// runDistanceFileJob re-parses the original file when the stored file
// distance is unknown, then stores the user's file decision for the
// distance or, with clear, removes the distance decision.
func (h *Handler) runDistanceFileJob(jobID, activityID, userID string, clear bool) {
	ctx := context.Background()

	defer func() {
		if rec := recover(); rec != nil {
			slog.Error("distance reset job panicked", "panic", rec, "job_id", jobID)
			h.DB.CompleteBackgroundJob(ctx, jobID, true, "")
		}
	}()

	slog.Info("distance reset: starting", "job_id", jobID, "activity_id", activityID)

	unknown, err := h.DB.ValueFileUnknown(ctx, activityID, valuecheck.MetricDistance)
	if err != nil {
		slog.Error("distance reset: read file value failed", "error", err, "activity_id", activityID)
		h.DB.CompleteBackgroundJob(ctx, jobID, true, "")
		return
	}
	if unknown {
		// The file distance is not stored yet: re-parse the original file,
		// which records it, before the file value is chosen.
		scope := map[string]bool{"streams": true, "metrics": true}
		if err := h.reprocessActivity(ctx, activityID, userID, scope, 0, false, nil); err != nil {
			slog.Error("distance reset: reprocess failed", "error", err, "activity_id", activityID)
			h.DB.CompleteBackgroundJob(ctx, jobID, true, "")
			return
		}
	}

	ud := database.UserDecision{Metric: valuecheck.MetricDistance, Source: valuecheck.SourceFile}
	if clear {
		ud = database.UserDecision{Metric: valuecheck.MetricDistance, Clear: true}
	}
	if _, err := h.DB.ApplyActivityTotals(ctx, activityID, database.TotalsOptions{UserDecision: &ud}); err != nil {
		slog.Error("distance reset: apply file distance failed", "error", err, "activity_id", activityID, "clear", clear)
		h.DB.CompleteBackgroundJob(ctx, jobID, true, valueDecisionJobError(err))
		return
	}
	h.refreshActivityMetaCompanion(ctx, userID, activityID)

	h.DB.UpdateBackgroundJobProgress(ctx, jobID, 1)
	slog.Info("distance reset: complete", "job_id", jobID, "activity_id", activityID)
	h.DB.CompleteBackgroundJob(ctx, jobID, false, "")
}

// valueDecisionJobError returns the job error text for a refused value
// decision; other errors keep the generic failure without text.
func valueDecisionJobError(err error) string {
	switch {
	case errors.Is(err, database.ErrValueSourceUnavailable):
		return "the requested value source is not available for this activity"
	case errors.Is(err, database.ErrInvalidValueDecision):
		return "the requested value source is not valid for this activity"
	}
	return ""
}

// refreshActivityMetaCompanion rewrites the activity's .meta companion so it
// lists the current user value decisions. Best effort: activities without a
// stored file have no companion.
func (h *Handler) refreshActivityMetaCompanion(ctx context.Context, userID, activityID string) {
	if h.ShadowFS == nil {
		return
	}
	act, err := h.DB.GetActivity(ctx, activityID)
	if err != nil {
		slog.Warn("value decision: load activity for meta failed", "activity_id", activityID, "error", err)
		return
	}
	if act == nil || act.FileID == nil || *act.FileID == "" {
		return
	}
	sidecar.WriteMetaCompanion(ctx, h.ShadowFS, h.DB, userID, activityID, *act.FileID, nil, act)
}

// originalFileReadable reports whether the activity's original file is
// stored, in a format the reprocess parses, and can be opened. A storage
// error counts as unreadable; only a database error is returned.
func (h *Handler) originalFileReadable(ctx context.Context, activityID string) (bool, error) {
	info, err := h.DB.GetActivityReprocessInfo(ctx, activityID)
	if err != nil {
		return false, err
	}
	if info == nil || info.FileID == "" || h.ShadowFS == nil {
		return false, nil
	}
	switch info.FileFormat {
	case "fit", "gpx", "tcx", "manual", "strava_csv":
	default:
		return false, nil
	}
	rc, err := h.ShadowFS.Get(ctx, info.UserID, info.FileID)
	if err != nil {
		slog.Warn("original file not readable", "activity_id", activityID, "file_id", info.FileID, "error", err)
		return false, nil
	}
	_ = rc.Close()
	return true, nil
}

// requireReadableOriginalFile writes 422 with msg when the activity's
// original file cannot be read (500 on a database error) and reports
// whether the caller may go on.
func (h *Handler) requireReadableOriginalFile(w http.ResponseWriter, r *http.Request, activityID, msg string) bool {
	ok, err := h.originalFileReadable(r.Context(), activityID)
	if err != nil {
		slog.Error("check original file failed", "activity_id", activityID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load activity", r.URL.Path)
		return false
	}
	if !ok {
		httputil.WriteError(w, http.StatusUnprocessableEntity, "No Original File", msg, r.URL.Path)
		return false
	}
	return true
}
