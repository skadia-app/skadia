package handler

import (
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
)

func (h *Handler) GetChainRotation(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	gearID := chi.URLParam(r, "id")
	if err := h.DB.VerifyGearOwnership(r.Context(), gearID, userID); err != nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "gear not found", r.URL.Path)
		return
	}

	group, err := h.DB.WorkshopChainRotation(r.Context(), userID, gearID)
	if writeRotationPosition(w, err) {
		return
	}
	if err != nil {
		slog.Error("get chain rotation failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get chain rotation", r.URL.Path)
		return
	}
	if group == nil {
		httputil.WriteJSON(w, http.StatusOK, nil)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, group)
}

// writeRotationPosition answers a request that names only the gear when the
// gear has several rotations.
func writeRotationPosition(w http.ResponseWriter, err error) bool {
	if !errors.Is(err, database.ErrWorkshopRotationPreview) {
		return false
	}
	httputil.WriteMachineError(w, http.StatusConflict, "workshop_rotation_position", "select a drive position in the workshop", nil)
	return true
}

func (h *Handler) CreateChainRotation(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	gearID := chi.URLParam(r, "id")
	if err := h.DB.VerifyGearOwnership(r.Context(), gearID, userID); err != nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "gear not found", r.URL.Path)
		return
	}

	create, ok := httputil.DecodeJSON[database.ChainRotationGroupCreate](w, r)
	if !ok {
		return
	}
	if create.Name == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "name is required", r.URL.Path)
		return
	}
	if len(create.ComponentIDs) < 2 {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "at least 2 components required", r.URL.Path)
		return
	}

	group, err := h.DB.CreateChainRotation(r.Context(), userID, gearID, &create)
	if err != nil {
		if writeWorkshopConflict(w, r, err) {
			return
		}
		if errors.Is(err, database.ErrGearNotFound) || errors.Is(err, database.ErrComponentNotFound) {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "chain rotation members must belong to this gear", r.URL.Path)
			return
		}
		if errors.Is(err, database.ErrRotationMetric) {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", err.Error(), r.URL.Path)
			return
		}
		slog.Error("create chain rotation failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to create chain rotation", r.URL.Path)
		return
	}

	httputil.WriteJSON(w, http.StatusCreated, group)
}

func (h *Handler) SwapChain(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	gearID := chi.URLParam(r, "id")
	if err := h.DB.VerifyGearOwnership(r.Context(), gearID, userID); err != nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "gear not found", r.URL.Path)
		return
	}

	group, err := h.DB.SwapGearChain(r.Context(), userID, gearID)
	if err != nil {
		if writeRotationPosition(w, err) || writeWorkshopConflict(w, r, err) {
			return
		}
		if errors.Is(err, database.ErrChainRotationNotFound) {
			httputil.WriteError(w, http.StatusNotFound, "Not Found", "chain rotation not found for this gear", r.URL.Path)
			return
		}
		slog.Error("swap chain failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to swap chain", r.URL.Path)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, group)
}

func (h *Handler) UpdateChainRotation(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	groupID := chi.URLParam(r, "id")
	req, ok := httputil.DecodeJSON[struct {
		Name                  *string  `json:"name,omitempty"`
		SwapIntervalKM        *float64 `json:"swap_interval_km"`
		SwapIntervalHM        *float64 `json:"swap_interval_hm"`
		SwapIntervalMetricKey *string  `json:"swap_interval_metric_key"`
		SwapIntervalValue     *float64 `json:"swap_interval_value"`
	}](w, r)
	if !ok {
		return
	}

	// Trim + length-validate name when present. An empty trimmed name is
	// rejected because the column is NOT NULL and an empty UI value is almost
	// certainly a mistake on the client side.
	if req.Name != nil {
		trimmed := strings.TrimSpace(*req.Name)
		if trimmed == "" {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "name must not be empty", r.URL.Path)
			return
		}
		if len(trimmed) > 100 {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "name too long (max 100 characters)", r.URL.Path)
			return
		}
		req.Name = &trimmed
	}

	if err := h.DB.UpdateChainRotation(r.Context(), userID, groupID, req.Name, req.SwapIntervalKM, req.SwapIntervalHM, req.SwapIntervalMetricKey, req.SwapIntervalValue); err != nil {
		if writeWorkshopConflict(w, r, err) {
			return
		}
		if errors.Is(err, database.ErrRotationMetric) {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", err.Error(), r.URL.Path)
			return
		}
		if errors.Is(err, database.ErrChainRotationNotFound) {
			httputil.WriteError(w, http.StatusNotFound, "Not Found", "chain rotation not found", r.URL.Path)
			return
		}
		slog.Error("update chain rotation failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to update chain rotation", r.URL.Path)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) DeleteChainRotation(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	groupID := chi.URLParam(r, "id")
	if err := h.DB.DeleteChainRotation(r.Context(), userID, groupID); err != nil {
		if writeWorkshopConflict(w, r, err) {
			return
		}
		if errors.Is(err, database.ErrChainRotationNotFound) {
			httputil.WriteError(w, http.StatusNotFound, "Not Found", "chain rotation not found", r.URL.Path)
			return
		}
		slog.Error("delete chain rotation failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to delete chain rotation", r.URL.Path)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}
