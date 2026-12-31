package handler

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/geonotice"
	"github.com/skadia-app/skadia/services/api/internal/httpcache"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

// The notices are the same for every signed-in account.

// GetGeoNoticeStatus answers how current the notices are, whom they come from
// and the state that belongs into the address of their tiles.
//
// GET /api/v1/geo-notices/status
func (h *Handler) GetGeoNoticeStatus(w http.ResponseWriter, r *http.Request) {
	status, err := h.GeoNotices.Status(r.Context(), time.Now())
	if err != nil {
		writeGeoNoticeError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, status)
}

// GetGeoNotice answers everything about one notice.
//
// GET /api/v1/geo-notices/{id}
func (h *Handler) GetGeoNotice(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		writeGeoNoticeError(w, r, geonotice.ErrNotFound)
		return
	}
	detail, err := h.GeoNotices.Detail(r.Context(), id, time.Now())
	if err != nil {
		writeGeoNoticeError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, detail)
}

// GetGeoNoticeTile answers a vector tile. A browser may keep it for good only
// under the state it was made for; otherwise it asks again each time.
//
// GET /api/v1/geo-notices/tiles/{z}/{x}/{y}?state=…
func (h *Handler) GetGeoNoticeTile(w http.ResponseWriter, r *http.Request) {
	z, errZ := strconv.ParseUint(chi.URLParam(r, "z"), 10, 32)
	x, errX := strconv.ParseUint(chi.URLParam(r, "x"), 10, 32)
	y, errY := strconv.ParseUint(chi.URLParam(r, "y"), 10, 32)
	if errors.Join(errZ, errX, errY) != nil || z > geonotice.MaxTileZoom || x >= 1<<z || y >= 1<<z {
		writeGeoNoticeError(w, r, geonotice.ErrNotFound)
		return
	}
	data, state, err := h.GeoNotices.Tile(r.Context(), uint32(z), uint32(x), uint32(y))
	if err != nil {
		writeGeoNoticeError(w, r, err)
		return
	}
	policy := httpcache.PrivateRevalidate
	if r.URL.Query().Get("state") == state {
		policy = httpcache.PrivateImmutable
	}
	hdr := w.Header()
	httpcache.Set(hdr, policy)
	etag := `"` + state + `"`
	hdr.Set("ETag", etag)
	if etagMatches(r.Header.Values("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	if len(data) == 0 {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	hdr.Set("Content-Type", "application/x-protobuf")
	hdr.Set("Content-Length", strconv.Itoa(len(data)))
	if _, err := w.Write(data); err != nil {
		slog.Debug("geo notices: writing a tile failed", "err", err)
	}
}

func writeGeoNoticeError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case r.Context().Err() != nil: // moving the map gives up many tiles
	case errors.Is(err, geonotice.ErrNotFound):
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "no such notice or tile", r.URL.Path)
	default:
		slog.Error("geo notices: request failed", "path", middleware.LoggedPath(r), "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "the notices could not be read", r.URL.Path)
	}
}
