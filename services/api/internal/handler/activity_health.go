package handler

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
)

// GetActivityHealthContext returns health context (sleep, HRV, resting HR)
// for the night/morning before the given activity.
// GET /api/v1/activities/{id}/health-context
func (h *Handler) GetActivityHealthContext(w http.ResponseWriter, r *http.Request) {
	userID, activityID, ok := requireActivityRequestIDs(w, r)
	if !ok {
		return
	}

	// The reader checks the activity in the snapshot of its health values.
	hc, err := h.DB.GetHealthContextForActivity(r.Context(), userID, activityID)
	if errors.Is(err, database.ErrActivityNotFound) {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	}
	if err != nil {
		slog.Error("get health context failed", "activity_id", activityID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get health context", r.URL.Path)
		return
	}

	if hc == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, hc)
}
