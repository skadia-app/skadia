package handler

import (
	"net/http"

	"github.com/skadia-app/skadia/services/api/internal/httputil"
)

// HandleGetActivityJumps returns all jump records for an activity.
// GET /api/v1/activities/{id}/jumps
func (h *Handler) HandleGetActivityJumps(w http.ResponseWriter, r *http.Request) {
	userID, activityID, ok := requireActivityRequestIDs(w, r)
	if !ok {
		return
	}
	limit, offset := httputil.ParsePagination(r, 50, 200)
	jumps, err := h.DB.GetOwnedActivityJumps(r.Context(), userID, activityID, limit, offset)
	if handleActivityObservationError(w, r, err) {
		return
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]any{"jumps": jumps})
}
