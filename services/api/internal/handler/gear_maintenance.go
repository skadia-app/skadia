package handler

import (
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/skadia-app/skadia/services/api/internal/database"
	gearpkg "github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func (h *Handler) ListServiceEvents(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	componentID := chi.URLParam(r, "id")
	if err := h.DB.VerifyComponentOwnership(r.Context(), componentID, userID); err != nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "component not found", r.URL.Path)
		return
	}

	events, err := h.DB.ListServiceEvents(r.Context(), userID, componentID)
	if err != nil {
		slog.Error("list service events failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to list service events", r.URL.Path)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, events)
}

func (h *Handler) CreateServiceEvent(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	componentID := chi.URLParam(r, "id")
	if err := h.DB.VerifyComponentOwnership(r.Context(), componentID, userID); err != nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "component not found", r.URL.Path)
		return
	}

	create, ok := httputil.DecodeJSON[database.ServiceEventCreate](w, r)
	if !ok {
		return
	}
	if create.PerformedAt == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "performed_at is required", r.URL.Path)
		return
	}

	event, err := h.DB.CreateServiceEvent(r.Context(), componentID, &create)
	if err != nil {
		slog.Error("create service event failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to create service event", r.URL.Path)
		return
	}

	httputil.WriteJSON(w, http.StatusCreated, event)
}

func (h *Handler) DeleteServiceEvent(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	eventID := chi.URLParam(r, "id")
	if err := h.DB.VerifyServiceEventOwnership(r.Context(), eventID, userID); err != nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "service event not found", r.URL.Path)
		return
	}

	// Clean up document files linked to this service event before DB delete
	// (ON DELETE CASCADE removes gear_documents rows; files must be removed first).
	docEntries, listErr := h.DB.ListGearDocumentFileIDsByServiceEventID(r.Context(), eventID)
	if listErr != nil {
		slog.Warn("delete service event: list document file ids failed", "event_id", eventID, "error", listErr)
	}
	for _, e := range docEntries {
		if h.ShadowFS != nil && e.FileID != "" {
			if delErr := h.ShadowFS.Delete(r.Context(), userID, e.FileID); delErr != nil {
				slog.Warn("delete service event: shadowfs delete document failed",
					"event_id", eventID, "file_id", e.FileID, "error", delErr)
			}
		}
	}

	if err := h.DB.DeleteServiceEvent(r.Context(), eventID); err != nil {
		if errors.Is(err, database.ErrServiceEventNotFound) {
			httputil.WriteError(w, http.StatusNotFound, "Not Found", "service event not found", r.URL.Path)
			return
		}
		slog.Error("delete service event failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to delete service event", r.URL.Path)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) ListServiceIntervals(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	componentID := chi.URLParam(r, "id")
	if err := h.DB.VerifyComponentOwnership(r.Context(), componentID, userID); err != nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "component not found", r.URL.Path)
		return
	}
	intervals, err := h.DB.ListServiceIntervals(r.Context(), userID, componentID)
	if err != nil {
		slog.Error("list service intervals failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to list service intervals", r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, intervals)
}

func (h *Handler) CreateServiceInterval(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	componentID := chi.URLParam(r, "id")
	if err := h.DB.VerifyComponentOwnership(r.Context(), componentID, userID); err != nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "component not found", r.URL.Path)
		return
	}
	create, ok := httputil.DecodeJSON[model.GearServiceIntervalCreate](w, r)
	if !ok {
		return
	}
	if create.Name == "" || create.MetricKey == "" || create.IntervalValue <= 0 {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "name, metric_key, and positive interval_value are required", r.URL.Path)
		return
	}
	interval, err := h.DB.CreateServiceInterval(r.Context(), componentID, &create)
	if err != nil {
		slog.Error("create service interval failed", "error", err)
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "failed to create service interval", r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusCreated, interval)
}

func (h *Handler) UpdateServiceInterval(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	intervalID := chi.URLParam(r, "id")
	if err := h.DB.VerifyServiceIntervalOwnership(r.Context(), intervalID, userID); err != nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "service interval not found", r.URL.Path)
		return
	}
	update, ok := httputil.DecodeJSON[model.GearServiceIntervalUpdate](w, r)
	if !ok {
		return
	}
	interval, err := h.DB.UpdateServiceInterval(r.Context(), intervalID, &update)
	if err != nil {
		slog.Error("update service interval failed", "error", err)
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "failed to update service interval", r.URL.Path)
		return
	}
	if interval == nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "service interval not found", r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, interval)
}

func (h *Handler) DeleteServiceInterval(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	intervalID := chi.URLParam(r, "id")
	if err := h.DB.VerifyServiceIntervalOwnership(r.Context(), intervalID, userID); err != nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "service interval not found", r.URL.Path)
		return
	}
	if err := h.DB.DeleteServiceInterval(r.Context(), intervalID); err != nil {
		slog.Error("delete service interval failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to delete service interval", r.URL.Path)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) GetMaintenanceAlerts(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	scope := strings.TrimSpace(r.URL.Query().Get("scope"))
	if scope != "" {
		if verr := gearpkg.ValidateScope(scope); verr != nil {
			httputil.WriteMachineError(w, http.StatusBadRequest, verr.Code, verr.Message,
				map[string]any{"field": "scope", "reason": verr.Message})
			return
		}
	}

	alerts, err := h.DB.GetMaintenanceAlerts(r.Context(), userID, scope)
	if err != nil {
		slog.Error("get maintenance alerts failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get maintenance alerts", r.URL.Path)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, alerts)
}
