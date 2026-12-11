package handler

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
)

// Value check reads for the activity page:
//
//	GET /api/v1/activities/{id}/value-check         {"value_check": <value_check>|null}
//	GET /api/v1/activities/{id}/value-check/status  {"recompute_pending", "metrics": {<metric>: {"version", "transition"}}|null}
//	GET /api/v1/activities/{id}/value-check/open-parts  {"open_parts": [<part>]}
//
// The first returns the same value_check as the activity detail (null for
// a multisport parent). The second is the light read to poll while a value
// transition or the derived recompute runs: it computes neither the check
// nor the elevation model coverage, and a change of it tells the client to
// read the full value check again. A multisport parent has no value check:
// the first returns {"value_check": null}, the second
// {"recompute_pending": false, "metrics": null}.
//
// The third lists the parts hidden under the activity (multisport parts,
// other devices' recordings of the recording group and their multisport
// parts, sources of a merged activity) that have open value review items:
// the open value review list shows the activity for them, while each part's
// own value check is on its own page. A part is {"activity_id", "kind",
// "display_title", "sport_type", "sub_type", "started_at", "metrics"}; the
// list is empty when no part has an open item.

// GetActivityValueCheck returns the activity's value check.
func (h *Handler) GetActivityValueCheck(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	_, activityID, ok := h.requireActivity(w, r, userID)
	if !ok {
		return
	}
	vc, err := h.activityValueCheck(r.Context(), activityID)
	if err != nil {
		if errors.Is(err, database.ErrActivityNotFound) {
			httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
			return
		}
		slog.Error("value check read failed", "activity_id", activityID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load value check", r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]*database.ActivityValueCheck{"value_check": vc})
}

// GetActivityValueCheckStatus returns the activity's value check status.
func (h *Handler) GetActivityValueCheckStatus(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	_, activityID, ok := h.requireActivity(w, r, userID)
	if !ok {
		return
	}
	st, err := h.DB.GetValueCheckStatus(r.Context(), activityID)
	switch {
	case err == nil:
		httputil.WriteJSON(w, http.StatusOK, st)
	case errors.Is(err, database.ErrValueCheckNotApplicable):
		httputil.WriteJSON(w, http.StatusOK, database.ValueCheckStatus{})
	case errors.Is(err, database.ErrActivityNotFound):
		h.writeValueDecisionError(w, r, activityID, err)
	default:
		slog.Error("value check status read failed", "activity_id", activityID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load value check status", r.URL.Path)
	}
}

// GetActivityValueCheckOpenParts returns the hidden parts of the activity
// with open value review items.
func (h *Handler) GetActivityValueCheckOpenParts(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	_, activityID, ok := h.requireActivity(w, r, userID)
	if !ok {
		return
	}
	parts, err := h.DB.ValueReviewOpenParts(r.Context(), userID, activityID)
	if err != nil {
		slog.Error("value check open parts read failed", "activity_id", activityID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load value check parts", r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, map[string][]database.ValueReviewOpenPart{"open_parts": parts})
}
