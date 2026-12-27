package handler

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"time"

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

	h.requestDistanceDecision(w, r, userID, activityID,
		database.UserDecision{Metric: valuecheck.MetricDistance, Source: valuecheck.SourceGPS})
}

// ResetActivityDistance makes the imported file distance effective again: it
// stores the user's distance decision for the file value. The file is
// re-parsed (streams + metrics scope) first only when the stored file value
// is unknown (a correction carried over from before value decisions): that
// runs as a value transition job and answers 202 { "job_id", "status" }; an
// activity without a readable original file is then refused with 422 and
// nothing changes. A known file value is stored at once and answers 200
// with the value check.
//
// POST /api/v1/activities/{id}/reset-distance
func (h *Handler) ResetActivityDistance(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	_, activityID, ok := h.requireActivity(w, r, userID)
	if !ok {
		return
	}
	h.requestDistanceDecision(w, r, userID, activityID,
		database.UserDecision{Metric: valuecheck.MetricDistance, Source: valuecheck.SourceFile})
}

// refreshActivityMetaCompanion rewrites the activity's .meta companion so it
// reflects the current settings and user value decisions. Best effort: activities without a
// stored file have no companion.
func (h *Handler) refreshActivityMetaCompanion(ctx context.Context, userID, activityID string) {
	if err := h.writeActivityMetaCompanion(ctx, userID, activityID); err != nil {
		slog.Warn("refresh activity companion failed", "activity_id", activityID, "error", err)
	}
}

var errCompanionChanged = errors.New("activity changed while writing companion")

func (h *Handler) writeActivityMetaCompanion(ctx context.Context, userID, activityID string) error {
	if h.ShadowFS == nil {
		return nil
	}
	info, err := h.DB.GetActivityReprocessInfo(ctx, activityID)
	if err != nil || info == nil || info.UserID != userID {
		return err
	}
	act, err := h.DB.GetActivity(ctx, activityID)
	if err != nil {
		return err
	}
	// Storage can be remote. Do not hold a row lock across the write.
	// If a concurrent edit wrote its newer file first, repair our stale
	// write before acknowledging the marker. Defer sustained contention
	// to the job's retry cycle.
	for range 2 {
		if act == nil || act.UserID != userID || act.ParentID != nil {
			return nil
		}
		if info.Merged {
			err = h.writeFusionMeta(ctx, act, true)
		} else if act.FileID != nil {
			err = sidecar.WriteMetaCompanionErr(ctx, h.ShadowFS, h.DB, userID, activityID, *act.FileID, nil, act)
		} else {
			return nil
		}
		if err != nil {
			return err
		}
		latest, err := h.DB.GetActivity(ctx, activityID)
		if err != nil {
			return err
		}
		if latest == nil || (latest.UpdatedAt.Equal(act.UpdatedAt) && maps.Equal(latest.Counting, act.Counting)) {
			return nil
		}
		act = latest
	}
	return errCompanionChanged
}

// refreshReleasedMetaCompanions rewrites the .meta companions of activities that
// have lost their multisport activity and may have taken over its exclusions.
// The change is committed, so it has a budget of its own.
func (h *Handler) refreshReleasedMetaCompanions(ctx context.Context, userID string, activityIDs []string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	for _, id := range activityIDs {
		h.refreshActivityMetaCompanion(ctx, userID, id)
	}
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
