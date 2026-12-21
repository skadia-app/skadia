package handler

import (
	"net/http"

	"github.com/skadia-app/skadia/services/api/internal/httputil"
)

// GetActivityIntervals returns detected training intervals for an activity.
// GET /api/v1/activities/{id}/intervals
func (h *Handler) GetActivityIntervals(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	activityID, ok := requireActivityID(w, r)
	if !ok {
		return
	}

	intervals, err := h.DB.GetOwnedActivityIntervals(r.Context(), userID, activityID)
	if handleActivityDetailReadError(w, r, err, "failed to get activity intervals") {
		return
	}

	httputil.WriteJSON(w, http.StatusOK, intervals)
}
