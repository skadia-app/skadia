package handler

import (
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/areamap"
	"github.com/skadia-app/skadia/services/api/internal/httpcache"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

const (
	areaMapLifetime   = 24 * time.Hour
	areaMapRetryAfter = 5 * time.Second
)

// GetAreaMap returns a small map of an area from the imported map data.
//
// GET /api/v1/geo/area-map?bbox=west,south,east,north&width=800&height=400
//
// The area and the size have the limits of a relief, and both show the same
// area. The answer is the same for every account. It is 404 no_map if there are
// no map data, and 503 area_map_busy with Retry-After if too many maps are being
// read or the map data are being replaced. As for the relief, the area must not
// reach a log.
func (h *Handler) GetAreaMap(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	view, ok := parsePictureView(r)
	if !ok {
		httputil.WriteProblem(w, http.StatusBadRequest, "Bad Request",
			"bbox must span at most 3 degrees, width at most 2000 and height at most 1000 pixels",
			"invalid_area_map", r.URL.Path)
		return
	}
	noMap := func() {
		httputil.WriteProblem(w, http.StatusNotFound, "Not Found", "no map data for this area", "no_map", r.URL.Path)
	}
	if h.AreaMap == nil {
		noMap()
		return
	}
	result, err := h.AreaMap.Read(r.Context(), userID, view)
	switch {
	case err == nil:
	case errors.Is(err, areamap.ErrNoMap):
		noMap()
		return
	case errors.Is(err, areamap.ErrBusy):
		httputil.WriteProblemRetryAfter(w, http.StatusServiceUnavailable, "Service Unavailable",
			"the map data are busy", "area_map_busy", r.URL.Path, areaMapRetryAfter)
		return
	case middleware.ClientGone(r, err):
		return
	default:
		slog.Error("area map failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "area map failed", r.URL.Path)
		return
	}
	httpcache.Set(w.Header(), httpcache.PrivateMaxAge(areaMapLifetime))
	httputil.WriteJSON(w, http.StatusOK, result)
}
