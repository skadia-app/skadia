package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/publicerr"
)

// invalidSportTupleCode marks a resolve request whose sport tuple is unknown
// or not selectable, so clients can tell it apart from other 400 responses.
const invalidSportTupleCode = "invalid_sport_tuple"

type resolveSportConflictRequest struct {
	SportType  string `json:"sport_type"`
	SubType    string `json:"sub_type,omitempty"`
	IsElectric *bool  `json:"is_electric,omitempty"`
	IsIndoor   *bool  `json:"is_indoor,omitempty"`
	IsVirtual  *bool  `json:"is_virtual,omitempty"`
}

// ResolveSportConflict handles PATCH /api/v1/activities/{id}/resolve-sport-conflict
func (h *Handler) ResolveSportConflict(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	activity, activityID, ok := h.requireActivity(w, r, userID)
	if !ok {
		return
	}

	var req resolveSportConflictRequest
	if r.Body != nil {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil && err != io.EOF {
			slog.Warn("sport conflict resolve: invalid request body", "error", err)
		}
	}

	var resolution *database.SportConflictResolution
	if req.SportType != "" || req.IsElectric != nil || req.IsIndoor != nil || req.IsVirtual != nil {
		resolution = &database.SportConflictResolution{
			SportType: req.SportType, SubType: req.SubType,
			IsElectric: req.IsElectric, IsIndoor: req.IsIndoor, IsVirtual: req.IsVirtual,
		}
	}
	result, err := h.DB.ResolveSportConflictWithResult(r.Context(), activityID, userID, resolution)
	if errors.Is(err, database.ErrInvalidSportConflictResolution) {
		httputil.WriteProblem(w, http.StatusBadRequest, "Bad Request", publicerr.Text(err), invalidSportTupleCode, r.URL.Path)
		return
	}
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to resolve conflict", r.URL.Path)
		return
	}
	if !result.Resolved {
		// Another request resolved first (TOCTOU)
		httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "already_resolved"})
		return
	}

	// Reprocess the activity if its sport changed.
	if result.Changed {
		// Create background_jobs entry so ActiveJobsIndicator shows progress
		entityID := activityID
		activityTitle := activityID
		if activity.Title != nil && *activity.Title != "" {
			activityTitle = *activity.Title
		} else if activity.TitleAuto != nil && *activity.TitleAuto != "" {
			activityTitle = *activity.TitleAuto
		}
		entityName := fmt.Sprintf("Sport-Konflikt: %s", activityTitle)
		jobID, jobErr := h.registerJob(r.Context(), userID, "activity_recompute", &entityID, &entityName, 1)
		if jobErr != nil {
			slog.Warn("sport conflict: failed to create background job", "error", jobErr)
		}

		h.goDetachedJob(r.Context(), jobID, "activity_recompute", userID, func(ctx context.Context) {
			failed := false
			defer func() {
				if rec := recover(); rec != nil {
					slog.Error("sport conflict resolve: recompute panicked", "id", activityID, "panic", rec)
					failed = true
				}
				if jobID != "" {
					_ = h.DB.CompleteBackgroundJob(dbaccount.System(ctx, dbaccount.Jobs), jobID, failed, "")
				}
			}()
			if reErr := h.reprocessActivity(ctx, activityID, userID, nil, 0, false, nil); reErr != nil {
				slog.Warn("sport conflict resolve: recompute failed", "id", activityID, "error", reErr)
				failed = true
			}
		})
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "resolved"})
}
