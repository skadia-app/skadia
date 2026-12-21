package handler

import (
	"net/http"

	"github.com/skadia-app/skadia/services/api/internal/httputil"
)

// HandleGetActivitySets returns all exercise sets for an activity.
// GET /api/v1/activities/{id}/sets
func (h *Handler) HandleGetActivitySets(w http.ResponseWriter, r *http.Request) {
	userID, activityID, ok := requireActivityRequestIDs(w, r)
	if !ok {
		return
	}
	limit, offset := httputil.ParsePagination(r, 50, 200)
	sets, err := h.DB.GetOwnedActivitySets(r.Context(), userID, activityID, limit, offset)
	if handleActivityObservationError(w, r, err) {
		return
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]any{"sets": sets})
}
