package handler

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/dem"
	"github.com/skadia-app/skadia/services/api/internal/httpcache"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/relief"
)

const (
	reliefLifetime   = 24 * time.Hour
	reliefRetryAfter = 5 * time.Second
)

// GetElevationRelief returns a picture of the terrain of an area.
//
// GET /api/v1/elevation/relief?bbox=west,south,east,north&width=800&height=400&theme=light
//
// The picture is the same for every account. It answers 404 no_relief if the
// elevation model lacks more than half of the area, and 503 relief_busy with
// Retry-After if too many pictures are being drawn. The area tells where somebody
// was, so it is in the query, which is not logged, and must not reach a log here.
func (h *Handler) GetElevationRelief(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	view, ok := parseReliefView(r)
	if !ok {
		httputil.WriteProblem(w, http.StatusBadRequest, "Bad Request",
			"bbox must span at most 3 degrees, width at most 2000 and height at most 1000 pixels, theme must be light or dark",
			"invalid_relief", r.URL.Path)
		return
	}
	noRelief := func() {
		httputil.WriteProblem(w, http.StatusNotFound, "Not Found", "no elevation model for this area", "no_relief", r.URL.Path)
	}
	if h.Relief == nil {
		noRelief()
		return
	}
	picture, err := h.Relief.Render(r.Context(), userID, view)
	switch {
	case err == nil:
	case errors.Is(err, relief.ErrNoRelief):
		noRelief()
		return
	case errors.Is(err, relief.ErrBusy):
		httputil.WriteProblemRetryAfter(w, http.StatusServiceUnavailable, "Service Unavailable",
			"too many terrain pictures are being drawn", "relief_busy", r.URL.Path, reliefRetryAfter)
		return
	case middleware.ClientGone(r, err):
		return
	default:
		slog.Error("elevation relief failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "elevation relief failed", r.URL.Path)
		return
	}
	hdr := w.Header()
	hdr.Set("Content-Type", picture.ContentType)
	hdr.Set("X-Content-Type-Options", "nosniff")
	hdr.Set("Content-Length", strconv.Itoa(len(picture.Data)))
	httpcache.Set(hdr, httpcache.PrivateMaxAge(reliefLifetime))
	if _, err := w.Write(picture.Data); err != nil {
		slog.Debug("elevation relief: writing the picture failed", "error", err)
	}
}

func parseReliefView(r *http.Request) (view relief.View, ok bool) {
	view, ok = parsePictureView(r)
	switch r.URL.Query().Get("theme") {
	case "light":
		view.Theme = relief.Light
	case "dark":
		view.Theme = relief.Dark
	default:
		return view, false
	}
	return view, ok
}

// parsePictureView reads the area and the size of a picture, without its theme.
func parsePictureView(r *http.Request) (view relief.View, ok bool) {
	query := r.URL.Query()
	box := parseTargetBBox(query.Get("bbox"))
	if box == nil {
		return view, false
	}
	var errWidth, errHeight error
	view.Width, errWidth = strconv.Atoi(query.Get("width"))
	view.Height, errHeight = strconv.Atoi(query.Get("height"))
	view.Bounds = dem.Bounds{West: box.MinLon, South: box.MinLat, East: box.MaxLon, North: box.MaxLat}
	return view, errWidth == nil && errHeight == nil && view.Valid()
}
