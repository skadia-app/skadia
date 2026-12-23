package handler

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
)

// GetGearCosts returns the cost summary for a gear item.
func (h *Handler) GetGearCosts(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	if err := h.DB.VerifyGearOwnership(r.Context(), id, userID); err != nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "gear not found", r.URL.Path)
		return
	}

	summary, err := h.DB.WorkshopGearCostSummary(r.Context(), userID, id)
	if errors.Is(err, database.ErrWorkshopMixedCurrencies) {
		httputil.WriteMachineError(w, http.StatusConflict, "workshop_mixed_currencies", "amounts in several currencies have no common total", nil)
		return
	}
	if err != nil {
		slog.Error("get gear costs failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get gear costs", r.URL.Path)
		return
	}
	if summary == nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "gear not found", r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, summary)
}

// --- Gear summary endpoint ---

// GetGearSummary returns aggregated usage statistics across a user's gear.
func (h *Handler) GetGearSummary(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	filter := database.GearSummaryFilter{}
	if scope := q.Get("scope"); scope != "" {
		filter.Scope = &scope
	}
	if typeKey := q.Get("type_key"); typeKey != "" {
		filter.TypeKey = &typeKey
	}
	if since := q.Get("since"); since != "" {
		filter.Since = &since
	}
	if until := q.Get("until"); until != "" {
		filter.Until = &until
	}
	if raw := q.Get("include_retired"); raw != "" {
		parsed, parseErr := strconv.ParseBool(raw)
		if parseErr != nil {
			httputil.WriteMachineError(w, http.StatusBadRequest, "gear.invalid_param",
				"include_retired must be a boolean (true/false/1/0)",
				map[string]any{"param": "include_retired", "value": raw})
			return
		}
		filter.IncludeRetired = parsed
	}

	summary, err := h.DB.GetGearSummary(r.Context(), userID, filter)
	if err != nil {
		slog.Error("get gear summary failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get gear summary", r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, summary)
}
