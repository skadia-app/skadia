package handler

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// GetUserMapLayers returns the authenticated user's custom tile-URL layers.
func (h *Handler) GetUserMapLayers(w http.ResponseWriter, r *http.Request) {
	uid, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	list, err := h.DB.ListUserMapLayers(r.Context(), uid)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "database error", r.URL.Path)
		return
	}
	for i := range list {
		h.prepareUserMapLayer(&list[i])
	}
	httputil.WriteJSON(w, http.StatusOK, list)
}

// prepareUserMapLayer completes a layer for an answer to its owner.
func (h *Handler) prepareUserMapLayer(layer *model.UserMapLayer) {
	layer.TileVersion = h.mapLayerTileVersion(model.OwnMapLayer, layer.ID, &layer.MapLayerFields)
}

// CreateUserMapLayer creates a custom layer for the authenticated user.
// Enforces the per-user row limit and all checks of model.MapLayerFields.
func (h *Handler) CreateUserMapLayer(w http.ResponseWriter, r *http.Request) {
	uid, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	body, ok := h.decodeMapLayerBody(w, r, model.OwnMapLayer, uid)
	if !ok {
		return
	}
	fields, err := model.NewMapLayerFields(model.OwnMapLayer, body, h.newLayerAddress(r.Context(), model.OwnMapLayer))
	if err != nil {
		writeMapLayerSaveError(w, r, err)
		return
	}
	m := model.UserMapLayer{UserID: uid, MapLayerFields: fields}

	limit, err := h.Settings.GetInt("library.user_map_layer_limit")
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "settings error", r.URL.Path)
		return
	}

	insertErr := h.DB.InsertUserMapLayer(r.Context(), &m, limit)
	switch {
	case errors.Is(insertErr, database.ErrLimitReached):
		httputil.WriteJSON(w, http.StatusUnprocessableEntity, map[string]any{
			"error":   "limit_reached",
			"message": "Maximum custom layers per user reached",
			"limit":   limit,
		})
	case insertErr != nil:
		writeMapLayerSaveError(w, r, insertErr)
	default:
		h.prepareUserMapLayer(&m)
		httputil.WriteJSON(w, http.StatusCreated, m)
	}
}

// PatchUserMapLayer patches a layer owned by the authenticated user.
// User isolation is enforced at the DB layer via WHERE user_id=$1 AND id=$2.
func (h *Handler) PatchUserMapLayer(w http.ResponseWriter, r *http.Request) {
	uid, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid id", r.URL.Path)
		return
	}
	body, ok := h.decodeMapLayerBody(w, r, model.OwnMapLayer, uid)
	if !ok || !requireKnownMapLayerFields(w, body, model.IsMapLayerField) {
		return
	}
	patch, err := model.PrepareMapLayerPatch(model.OwnMapLayer, body, func() (model.MapLayerFields, error) {
		stored, err := h.DB.GetUserMapLayer(r.Context(), uid, id)
		return stored.MapLayerFields, err
	}, h.newLayerAddress(r.Context(), model.OwnMapLayer))
	if err != nil {
		writeMapLayerSaveError(w, r, err)
		return
	}
	err = h.DB.UpdateUserMapLayer(r.Context(), uid, id, func(m *model.UserMapLayer) error {
		return patch.Apply(&m.MapLayerFields)
	})
	if err != nil {
		writeMapLayerSaveError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// DeleteUserMapLayer deletes a layer owned by the authenticated user.
// User isolation enforced at DB layer via WHERE user_id=$1 AND id=$2.
func (h *Handler) DeleteUserMapLayer(w http.ResponseWriter, r *http.Request) {
	uid, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid id", r.URL.Path)
		return
	}
	delErr := h.DB.DeleteUserMapLayer(r.Context(), uid, id)
	switch {
	case errors.Is(delErr, database.ErrNotFound):
		httputil.WriteJSON(w, http.StatusNotFound, mapLayerErrBody("not_found", "map layer not found"))
	case delErr != nil:
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "database error", r.URL.Path)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

// BulkSortUserMapLayers reorders the authenticated user's layers.
func (h *Handler) BulkSortUserMapLayers(w http.ResponseWriter, r *http.Request) {
	uid, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	bulkSortLayers(w, r, "one or more layer IDs not found or not owned by you",
		func(ctx context.Context, items []database.SortItem) error {
			return h.DB.BulkSortUserMapLayers(ctx, uid, items)
		})
}
