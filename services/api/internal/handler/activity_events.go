package handler

import (
	"net/http"

	"github.com/skadia-app/skadia/services/api/internal/httputil"
)

// HandleGetActivityEvents returns all events for an activity.
// GET /api/v1/activities/{id}/events
func (h *Handler) HandleGetActivityEvents(w http.ResponseWriter, r *http.Request) {
	userID, activityID, ok := requireActivityRequestIDs(w, r)
	if !ok {
		return
	}
	limit, offset := httputil.ParsePagination(r, 100, 500)
	events, err := h.DB.GetOwnedActivityEvents(r.Context(), userID, activityID, limit, offset)
	if handleActivityObservationError(w, r, err) {
		return
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]any{"events": events})
}
