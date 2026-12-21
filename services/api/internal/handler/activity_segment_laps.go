package handler

import (
	"errors"
	"net/http"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
)

// HandleGetActivitySegmentLaps returns segment lap data for an activity.
// GET /api/v1/activities/{id}/segment-laps
func (h *Handler) HandleGetActivitySegmentLaps(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	activityID, ok := requireActivityID(w, r)
	if !ok {
		return
	}
	limit, offset := httputil.ParsePagination(r, 50, 100)
	// The adjusted values are not part of the body: model.SegmentLapRecord
	// marks every value field json:"-". X-Derived-Fields names only fields
	// a client receives, so it is not set here.
	segmentLaps, _, err := h.DB.GetOwnedEffectiveSegmentLaps(r.Context(), userID, activityID, limit, offset)
	if errors.Is(err, database.ErrActivityDetailRead) {
		httputil.HandleDBErr(w, r, err, "segment laps not found")
		return
	}
	if handleActivityDetailReadError(w, r, err, "segment laps not found") {
		return
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]any{"segment_laps": segmentLaps})
}
