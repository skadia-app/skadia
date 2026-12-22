package handler

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// DiveInfo bundles settings + gases for a single response.
type DiveInfo struct {
	Settings *model.DiveSettings `json:"settings,omitempty"`
	Gases    []model.DiveGas     `json:"gases"`
	Po2Stats *model.DivePo2Stats `json:"po2_stats,omitempty"`
}

// GetActivityDiveInfo returns the dive settings and gas mixes for an activity.
// GET /api/v1/activities/{id}/dive
func (h *Handler) GetActivityDiveInfo(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	activityID, ok := requireActivityID(w, r)
	if !ok {
		return
	}

	result, err := h.DB.GetOwnedActivityDiveInfo(r.Context(), userID, activityID)
	if errors.Is(err, database.ErrActivityNotFound) {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	}
	if err != nil {
		detail := "failed to load activity"
		switch {
		case errors.Is(err, database.ErrDiveSettingsRead):
			detail = "failed to get dive settings"
		case errors.Is(err, database.ErrDiveGasesRead):
			detail = "failed to get dive gases"
		}
		slog.Error(detail, "activity_id", activityID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", detail, r.URL.Path)
		return
	}

	if result.Po2Error != nil {
		slog.Warn("get dive po2 stats failed", "activity_id", activityID, "error", result.Po2Error)
	}
	gases := result.Gases
	if gases == nil {
		gases = []model.DiveGas{}
	}
	httputil.WriteJSON(w, http.StatusOK, DiveInfo{
		Settings: result.Settings,
		Gases:    gases,
		Po2Stats: result.Po2Stats,
	})
}
