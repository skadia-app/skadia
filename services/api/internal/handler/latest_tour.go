package handler

import (
	"net/http"

	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// GetLatestTour returns the newest activity with a track that was covered
// outside, with at most 800 points of it: {"tour": {...}}, or {"tour": null}
// without one.
//
// GET /api/v1/activities/latest-tour
func (h *Handler) GetLatestTour(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	tour, err := h.DB.GetLatestTour(r.Context(), userID)
	if httputil.HandleDBErr(w, r, err, "latest tour not found", "op", "get_latest_tour") {
		return
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]*model.LatestTour{"tour": tour})
}
