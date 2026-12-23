package handler

import (
	"log/slog"
	"net/http"

	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// GetImportSettings godoc
// GET /api/v1/settings/import
func (h *Handler) GetImportSettings(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	s, err := h.DB.GetImportSettings(r.Context(), userID)
	if err != nil {
		slog.Error("get import settings", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed", r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, s)
}

// UpdateImportSettings godoc
// PUT /api/v1/settings/import
func (h *Handler) UpdateImportSettings(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	s, ok := httputil.DecodeJSON[model.ImportSettings](w, r)
	if !ok {
		return
	}
	s.Normalize()
	if err := h.DB.UpdateImportSettings(r.Context(), userID, &s); err != nil {
		slog.Error("update import settings", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed", r.URL.Path)
		return
	}
	if err := h.DB.InvalidateFusionCache(r.Context(), userID); err != nil {
		slog.Warn("invalidate fusion cache after import settings update", "error", err)
	}
	httputil.WriteJSON(w, http.StatusOK, s)
}
