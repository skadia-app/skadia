package handler

import (
	"errors"
	"math/rand/v2"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgconn"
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
		layer := &list[i]
		layer.TileVersion = h.mapLayerTileVersion(model.OwnMapLayer, layer.ID, &layer.MapLayerFields)
	}
	httputil.WriteJSON(w, http.StatusOK, list)
}

// CreateUserMapLayer creates a custom layer for the authenticated user.
// Enforces the per-user row limit and all checks of model.MapLayerFields.
func (h *Handler) CreateUserMapLayer(w http.ResponseWriter, r *http.Request) {
	uid, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	body, ok := h.decodeMapLayerBody(w, r)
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
		m.TileVersion = h.mapLayerTileVersion(model.OwnMapLayer, m.ID, &m.MapLayerFields)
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
	body, ok := h.decodeMapLayerBody(w, r)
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
// Retries up to 3× on SERIALIZABLE serialization failure (SQLSTATE 40001).
func (h *Handler) BulkSortUserMapLayers(w http.ResponseWriter, r *http.Request) {
	uid, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	items, ok := httputil.DecodeJSON[[]database.SortItem](w, r)
	if !ok {
		return
	}
	if len(items) == 0 {
		httputil.WriteJSON(w, http.StatusUnprocessableEntity,
			mapLayerErrBody("items_required", "at least one item is required"))
		return
	}
	var lastErr error
	for range 3 {
		// Honor client cancellation: stop retrying if the request context is done.
		if ctxErr := r.Context().Err(); ctxErr != nil {
			return
		}
		err := h.DB.BulkSortUserMapLayers(r.Context(), uid, items)
		if err == nil {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if errors.Is(err, database.ErrBulkSortItemNotFound) {
			httputil.WriteJSON(w, http.StatusUnprocessableEntity,
				mapLayerErrBody("item_not_found", "one or more layer IDs not found or not owned by you"))
			return
		}
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "40001" {
			lastErr = err
			// Jittered backoff: 0–19 ms between retries to spread concurrent conflicts.
			time.Sleep(time.Duration(rand.IntN(20)) * time.Millisecond)
			continue
		}
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", err.Error(), r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusConflict,
		mapLayerErrBody("serialization_retry_exhausted", lastErr.Error()))
}
