package handler

import (
	"net/http"

	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// GetLatestTour returns what the dashboard shows at the top:
// {"tour": {...}, "activity": null} for a tour outside with at most 800 points
// of its track, {"tour": null, "activity": {...}} for the newest activity if it
// is none, with at most 400 values of its heart rate, and both null without one.
//
// GET /api/v1/activities/latest-tour
func (h *Handler) GetLatestTour(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	tour, activity, err := h.DB.GetLatestActivity(r.Context(), userID)
	if httputil.HandleDBErr(w, r, err, "latest activity not found", "op", "get_latest_activity") {
		return
	}
	httputil.WriteJSON(w, http.StatusOK, struct {
		Tour     *model.LatestTour     `json:"tour"`
		Activity *model.LatestActivity `json:"activity"`
	}{tour, activity})
}
