package handler

import (
	"errors"
	"io"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/httpcache"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func requireMapViewportUserID(w http.ResponseWriter, r *http.Request) (string, bool) {
	httpcache.Set(w.Header(), httpcache.NoStore)
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return "", false
	}
	if middleware.GetAuthMethod(r.Context()) != "jwt" {
		httputil.WriteJSONNoCache(w, http.StatusForbidden, map[string]string{"error": "session_auth_required"})
		return "", false
	}
	return userID, true
}

// GetMapViewport returns only the current session user's saved main-map view.
func (h *Handler) GetMapViewport(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireMapViewportUserID(w, r)
	if !ok {
		return
	}
	viewport, err := h.DB.GetUserMapViewport(r.Context(), userID)
	if err != nil {
		writeMapViewportError(w, err)
		return
	}
	httputil.WriteJSONNoCache(w, http.StatusOK, viewport)
}

// PutMapViewport replaces the complete preference; a JSON null resets it.
func (h *Handler) PutMapViewport(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireMapViewportUserID(w, r)
	if !ok {
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, model.MapViewportMaxBytes))
	if err != nil {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "invalid_map_viewport"})
		return
	}
	viewport, err := model.ParseMapViewport(raw)
	if err != nil {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "invalid_map_viewport"})
		return
	}
	if err := h.DB.SetUserMapViewport(r.Context(), userID, viewport); err != nil {
		writeMapViewportError(w, err)
		return
	}
	httputil.WriteJSONNoCache(w, http.StatusOK, viewport)
}

func writeMapViewportError(w http.ResponseWriter, err error) {
	status, code := http.StatusInternalServerError, "internal_error"
	if errors.Is(err, pgx.ErrNoRows) {
		status, code = http.StatusUnauthorized, "unauthorized"
	}
	// Do not put stored coordinates or database row details into logs or errors.
	httputil.WriteJSONNoCache(w, status, map[string]string{"error": code})
}
