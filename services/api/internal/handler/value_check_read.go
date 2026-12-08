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
//
// The first returns the same value_check as the activity detail (null for
// a multisport parent). The second is the light read to poll while a value
// transition or the derived recompute runs: it computes neither the check
// nor the elevation model coverage, and a change of it tells the client to
// read the full value check again. A multisport parent has no value check:
// the first returns {"value_check": null}, the second
// {"recompute_pending": false, "metrics": null}.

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
