package handler

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httpcache"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/mapproxy"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// GetMapLayerTile loads one tile of an enabled layer of the instance that has
// proxy_through_backend set. z, x and y count from the north-west corner,
// whatever the address of the layer needs.
//
// GET /api/v1/map-layers/{id}/tiles/{z}/{x}/{y}
func (h *Handler) GetMapLayerTile(w http.ResponseWriter, r *http.Request) {
	uid, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		writeTileNotFound(w, r)
		return
	}
	layer, err := h.DB.GetMapLayer(r.Context(), id)
	// The content is the same for all users, so no Vary header.
	h.serveMapLayerTile(w, r, uid, storedTileLayer{model.InstanceMapLayer, id, &layer.MapLayerFields}, err)
}

// GetUserMapLayerTile is GetMapLayerTile for a layer of the signed-in user.
//
// GET /api/v1/map-layers/user/{id}/tiles/{z}/{x}/{y}
func (h *Handler) GetUserMapLayerTile(w http.ResponseWriter, r *http.Request) {
	uid, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		writeTileNotFound(w, r)
		return
	}
	layer, err := h.DB.GetUserMapLayer(r.Context(), uid, id)
	// A browser that several people use must not show one the tiles of another.
	w.Header().Add("Vary", "Authorization")
	w.Header().Add("Vary", "X-API-Key")
	h.serveMapLayerTile(w, r, uid, storedTileLayer{model.OwnMapLayer, id, &layer.MapLayerFields}, err)
}

// mapLayerTileVersion returns the tile_version of a layer that is loaded
// through the Skadia server, and nothing for others.
func (h *Handler) mapLayerTileVersion(scope model.MapLayerScope, id int64, layer *model.MapLayerFields) string {
	if !layer.ProxyThroughBackend || h.MapProxy == nil {
		return ""
	}
	return h.MapProxy.Version(scope, id, layer)
}

// storedTileLayer is a layer whose tiles are asked for.
type storedTileLayer struct {
	scope model.MapLayerScope
	id    int64
	*model.MapLayerFields
}

// serveMapLayerTile answers a tile request for a layer the user may see, or for
// the error of reading it.
func (h *Handler) serveMapLayerTile(w http.ResponseWriter, r *http.Request, userID string, layer storedTileLayer, err error) {
	if r.Context().Err() != nil {
		return // moving the map gives up many tiles
	}
	if err != nil && !errors.Is(err, database.ErrNotFound) {
		httputil.HandleDBErr(w, r, err, "map layer not found")
		return
	}
	tile, ok := tileFromPath(r)
	if err != nil || !ok || !layer.Enabled || !layer.ProxyThroughBackend || h.MapProxy == nil {
		writeTileNotFound(w, r)
		return
	}
	var loaded *mapproxy.Tile
	done, err := h.MapProxy.Admit(r.Context(), userID)
	if err == nil {
		defer done()
		loaded, err = h.MapProxy.Fetch(r.Context(), layer.scope, userID, layer.MapLayerFields, tile)
	}
	if err != nil {
		if r.Context().Err() == nil {
			writeTileError(w, r, layer, err)
		}
		return
	}
	httpcache.Set(w.Header(), loaded.CacheControl)
	if loaded.Image == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.Header().Set("Content-Type", loaded.ContentType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Length", strconv.Itoa(len(loaded.Image)))
	_, _ = w.Write(loaded.Image)
}

func tileFromPath(r *http.Request) (model.TileCoordinate, bool) {
	var numbers [3]int
	for i, name := range []string{"z", "x", "y"} {
		value := chi.URLParam(r, name)
		number, err := strconv.ParseInt(value, 10, 32)
		if err != nil || !isCanonicalNonNegativeInt(value) {
			return model.TileCoordinate{}, false
		}
		numbers[i] = int(number)
	}
	return model.TileCoordinate{Z: numbers[0], X: numbers[1], Y: numbers[2]}, true
}

func writeTileNotFound(w http.ResponseWriter, r *http.Request) {
	writeTileProblem(w, r, http.StatusNotFound, mapproxy.CodeNotFound, "no such tile")
}

func writeTileProblem(w http.ResponseWriter, r *http.Request, status int, code, detail string) {
	httpcache.Set(w.Header(), httpcache.NoStore)
	httputil.WriteProblem(w, status, http.StatusText(status), detail, code, r.URL.Path)
}

// writeTileError answers with the reason why a tile could not be loaded. It
// names neither server nor address, which only administrators may see.
func writeTileError(w http.ResponseWriter, r *http.Request, layer storedTileLayer, err error) {
	failure, ok := errors.AsType[*mapproxy.Error](err)
	if !ok {
		failure = &mapproxy.Error{Err: err}
	}
	if failure.Code != mapproxy.CodeNotFound && !failure.Repeated {
		slog.Warn("map tile proxy: no tile", "scope", layer.scope.String(), "layer_id", layer.id, "server", failure.Server, "error", failure)
	}
	httpcache.Set(w.Header(), httpcache.NoStore)
	switch failure.Code {
	case mapproxy.CodeNotFound:
		writeTileNotFound(w, r)
	case mapproxy.CodeNotAllowed, mapproxy.CodeBlocked:
		writeTileProblem(w, r, http.StatusForbidden, failure.Code, "the Skadia server may not load this map")
	case mapproxy.CodeBusy:
		httputil.WriteProblemRetryAfter(w, http.StatusTooManyRequests, http.StatusText(http.StatusTooManyRequests),
			"the Skadia server is loading too many tiles", failure.Code, r.URL.Path, failure.RetryAfter)
	case mapproxy.CodeTimeout:
		httputil.WriteProblemRetryAfter(w, http.StatusGatewayTimeout, http.StatusText(http.StatusGatewayTimeout),
			"the map server does not answer", failure.Code, r.URL.Path, failure.RetryAfter)
	case mapproxy.CodeCertificate:
		writeTileProblem(w, r, http.StatusBadGateway, failure.Code, "the certificate of the map server is not trusted")
	case mapproxy.CodeNoHTTPS:
		writeTileProblem(w, r, http.StatusBadGateway, failure.Code, "the map server does not offer https")
	case mapproxy.CodeRedirect, mapproxy.CodeStatus:
		httputil.WriteUpstreamProblem(w, "the map server did not send a tile", failure.Code, failure.UpstreamStatus, r.URL.Path)
	case mapproxy.CodeNoImage:
		httputil.WriteUpstreamProblem(w, "the map server did not send an image a map can show", failure.Code, failure.UpstreamStatus, r.URL.Path)
	case mapproxy.CodeTooLarge:
		httputil.WriteUpstreamProblem(w, "the image of the map server is too large", failure.Code, failure.UpstreamStatus, r.URL.Path)
	case mapproxy.CodeSecretMissing:
		writeTileProblem(w, r, http.StatusBadGateway, failure.Code, "the map layer has no key for its server")
	case mapproxy.CodeSecretUnreadable:
		writeTileProblem(w, r, http.StatusBadGateway, failure.Code, "the key of the map layer cannot be decrypted")
	default:
		writeTileProblem(w, r, http.StatusBadGateway, failure.Code, "the address of the map layer cannot be used")
	}
}
