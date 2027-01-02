package handler

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/gate"
	"github.com/skadia-app/skadia/services/api/internal/httpcache"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

const (
	// sharedMapMaxZoom is the deepest zoom of the owner's map, too.
	sharedMapMaxZoom = 16
	sharedMapTimeout = 20 * time.Second
	sharedMapRetry   = 3 * time.Second
)

// sharedMapTurns keeps the tiles and counts of this view from holding up other requests.
// A tile takes up to two seconds of computing and a screen asks for a dozen.
var sharedMapTurns = gate.NewShared(gate.SharedLimits{
	AtOnce: 6, PerUser: 4, Waiting: 200, WaitingPerUser: 60, Timeout: sharedMapTimeout,
})

// GetSharedMapSummary counts the trips on the own map and those that others
// may see, with the filters of the map.
//
// GET /api/v1/shared-map/summary
func (h *Handler) GetSharedMapSummary(w http.ResponseWriter, r *http.Request) {
	httpcache.Set(w.Header(), httpcache.NoStore)
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	summary, ok := readSharedMap(w, r, userID, func(ctx context.Context, filters map[string]string) (model.SharedMapSummary, error) {
		return h.DB.SharedMapSummary(ctx, userID, filters)
	})
	if !ok {
		return
	}
	httputil.WriteJSON(w, http.StatusOK, summary)
}

// GetSharedMapTile answers a vector tile of the own map as others may see it.
//
// GET /api/v1/shared-map/tiles/{z}/{x}/{y}
func (h *Handler) GetSharedMapTile(w http.ResponseWriter, r *http.Request) {
	httpcache.Set(w.Header(), httpcache.NoStore)
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	z, errZ := strconv.ParseUint(chi.URLParam(r, "z"), 10, 32)
	x, errX := strconv.ParseUint(chi.URLParam(r, "x"), 10, 32)
	y, errY := strconv.ParseUint(chi.URLParam(r, "y"), 10, 32)
	if errors.Join(errZ, errX, errY) != nil || z > sharedMapMaxZoom || x >= 1<<z || y >= 1<<z {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "no such tile", "/api/v1/shared-map/tiles")
		return
	}
	tile, ok := readSharedMap(w, r, userID, func(ctx context.Context, filters map[string]string) ([]byte, error) {
		return h.DB.SharedMapTile(ctx, userID, uint32(z), uint32(x), uint32(y), filters)
	})
	if !ok {
		return
	}
	if len(tile) == 0 {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.Header().Set("Content-Type", "application/x-protobuf")
	w.Header().Set("Content-Length", strconv.Itoa(len(tile)))
	if _, err := w.Write(tile); err != nil {
		slog.Debug("shared map: writing a tile failed", "err", err)
	}
}

// readSharedMap reads with the filters of the request when it is its turn. It
// answers the request itself if that fails.
func readSharedMap[T any](w http.ResponseWriter, r *http.Request, userID string, read func(context.Context, map[string]string) (T, error)) (result T, ok bool) {
	filters, ok := sharedMapFilters(r.URL.Query())
	if !ok {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid map filters", r.URL.Path)
		return result, false
	}
	ctx, cancel := context.WithTimeout(r.Context(), sharedMapTimeout)
	defer cancel()
	leave, err := sharedMapTurns.Enter(ctx, userID)
	if err != nil {
		writeSharedMapError(w, r, err)
		return result, false
	}
	defer leave()
	if result, err = read(ctx, filters); err != nil {
		writeSharedMapError(w, r, err)
		return result, false
	}
	return result, true
}

// sharedMapFilters reads the filters of the map, each at most once. The account
// is always the one that is signed in, so a user_id is not a filter.
func sharedMapFilters(query url.Values) (map[string]string, bool) {
	filters := make(map[string]string, len(query))
	for key, values := range query {
		if len(values) != 1 {
			return nil, false
		}
		filters[key] = values[0]
	}
	return filters, validMapFilters(filters)
}

func writeSharedMapError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case middleware.ClientGone(r, err):
	case errors.Is(err, gate.ErrBusy):
		httputil.WriteProblemRetryAfter(w, http.StatusTooManyRequests, "Too Many Requests",
			"too many requests for this map are waiting", "shared_map_busy", "/api/v1/shared-map", sharedMapRetry)
	case errors.Is(err, context.DeadlineExceeded):
		httputil.WriteProblemRetryAfter(w, http.StatusGatewayTimeout, "Gateway Timeout",
			"reading the map took too long", "shared_map_timeout", "/api/v1/shared-map", sharedMapRetry)
	default:
		// The text of a geometry error can name a place at the edge of a zone.
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok {
			slog.Error("shared map failed in the database", "sqlstate", pgErr.Code)
		} else {
			slog.Error("shared map failed", "error", err)
		}
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "the map could not be read", "/api/v1/shared-map")
	}
}
