package handler

import (
	"net/http"

	"github.com/skadia-app/skadia/services/api/internal/httputil"
)

// HandleGetActivityHrData returns high-resolution HR data for an activity.
// GET /api/v1/activities/{id}/hr-data
func (h *Handler) HandleGetActivityHrData(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	activityID, ok := requireActivityID(w, r)
	if !ok {
		return
	}
	limit, offset := httputil.ParsePagination(r, 100, 500)
	hrData, err := h.DB.GetOwnedActivityHrData(r.Context(), userID, activityID, limit, offset)
	if handleActivityDetailReadError(w, r, err, "database error") {
		return
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]any{"hr_data": hrData})
}
