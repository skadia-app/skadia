package handler

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/httpcache"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/offlinemap"
)

// basemapRetryAfter is the Retry-After of a 503 from the basemap routes,
// in seconds (the manifest check interval).
const basemapRetryAfter = "10"

var (
	// basemapImmutableCache is the Cache-Control of a tile answered for the
	// current revision: its URL changes with every new revision.
	basemapImmutableCache = httpcache.PrivateImmutable
	basemapRevalidate     = httpcache.PrivateRevalidate
)

// serveBasemap answers the basemap TileJSON and tiles from the API's own
// tile router (Handler.OfflineMap) instead of the tile server. The route is
// authenticated; the answer does not depend on the user, so no user_id is
// involved.
func (h *Handler) serveBasemap(w http.ResponseWriter, r *http.Request, p parsedTileProxyPath) {
	if !p.hasCoords {
		h.serveBasemapTileJSON(w, r)
		return
	}
	h.serveBasemapTile(w, r, p)
}

func (h *Handler) serveBasemapTileJSON(w http.ResponseWriter, r *http.Request) {
	base, ok := resolveTileProxyBaseURL(r)
	if !ok {
		http.Error(w, "Bad Request", http.StatusBadRequest)
		return
	}
	body, err := h.OfflineMap.TileJSON(r.Context(), base)
	if err != nil {
		writeBasemapError(w, r, err)
		return
	}
	hdr := w.Header()
	hdr.Set("Content-Type", "application/json; charset=utf-8")
	httpcache.Set(hdr, basemapRevalidate)
	hdr.Set("X-Content-Type-Options", "nosniff")
	hdr.Add("Vary", "Host")
	if middleware.IsFromTrustedProxy(r.Context()) {
		hdr.Add("Vary", "X-Forwarded-Host")
		hdr.Add("Vary", "X-Forwarded-Proto")
	}
	hdr.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write(body); err != nil {
		slog.Debug("basemap: writing the TileJSON failed", "err", err)
	}
}

func (h *Handler) serveBasemapTile(w http.ResponseWriter, r *http.Request, p parsedTileProxyPath) {
	// parseTileProxyPath admitted canonical uint32 values only.
	z, errZ := strconv.ParseUint(p.z, 10, 32)
	x, errX := strconv.ParseUint(p.x, 10, 32)
	y, errY := strconv.ParseUint(p.y, 10, 32)
	if errZ != nil || errX != nil || errY != nil {
		http.Error(w, "Not Found", http.StatusNotFound)
		return
	}
	tile, err := h.OfflineMap.Tile(r.Context(), uint32(z), uint32(x), uint32(y), acceptsGzip(r.Header.Values("Accept-Encoding")))
	if err != nil {
		writeBasemapError(w, r, err)
		return
	}

	hdr := w.Header()
	if r.URL.Query().Get(offlinemap.RevParam) == tile.Rev {
		httpcache.Set(hdr, basemapImmutableCache)
	} else {
		httpcache.Set(hdr, basemapRevalidate)
	}
	hdr.Set("ETag", tile.ETag)
	hdr.Add("Vary", "Accept-Encoding")

	if etagMatches(r.Header.Values("If-None-Match"), tile.ETag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	if tile.Empty {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	hdr.Set("Content-Type", "application/x-protobuf")
	if tile.Gzip {
		hdr.Set("Content-Encoding", "gzip")
	}
	hdr.Set("Content-Length", strconv.Itoa(len(tile.Data)))
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write(tile.Data); err != nil {
		slog.Debug("basemap: writing a tile failed", "err", err)
	}
}

// writeBasemapError maps a router error to its status: 404 for a tile
// outside the pyramid or no basemap, 503 with Retry-After when the store
// could not be read. A request whose own context ended gets no answer; a
// timeout inside a store read is a 503 like any other read failure.
func writeBasemapError(w http.ResponseWriter, r *http.Request, err error) {
	if r.Context().Err() != nil {
		return
	}
	httpcache.Set(w.Header(), basemapRevalidate)
	switch {
	case errors.Is(err, offlinemap.ErrOutOfRange), errors.Is(err, offlinemap.ErrNoBasemap):
		http.Error(w, "Not Found", http.StatusNotFound)
	case errors.Is(err, offlinemap.ErrStoreUnavailable):
		// The router logs store failures itself, at most once per key and
		// minute.
		w.Header().Set("Retry-After", basemapRetryAfter)
		http.Error(w, "Service Unavailable", http.StatusServiceUnavailable)
	default:
		slog.Error("basemap: request failed", "err", err)
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
	}
}

// acceptsGzip reports whether the Accept-Encoding header values admit gzip:
// gzip (or x-gzip) with a non-zero quality, or "*" with a non-zero quality
// when gzip is not listed.
func acceptsGzip(values []string) bool {
	gzipQ, starQ := -1.0, -1.0
	for _, v := range values {
		for part := range strings.SplitSeq(v, ",") {
			name, params, _ := strings.Cut(part, ";")
			name = strings.ToLower(strings.TrimSpace(name))
			q := 1.0
			for param := range strings.SplitSeq(params, ";") {
				k, val, ok := strings.Cut(param, "=")
				if !ok || strings.ToLower(strings.TrimSpace(k)) != "q" {
					continue
				}
				f, err := strconv.ParseFloat(strings.TrimSpace(val), 64)
				if err != nil || f < 0 || f > 1 {
					f = 0
				}
				q = f
			}
			switch name {
			case "gzip", "x-gzip":
				gzipQ = max(gzipQ, q)
			case "*":
				starQ = max(starQ, q)
			}
		}
	}
	if gzipQ >= 0 {
		return gzipQ > 0
	}
	return starQ > 0
}

// etagMatches reports whether an If-None-Match header lists etag (weak
// comparison) or is "*".
func etagMatches(values []string, etag string) bool {
	if etag == "" {
		return false
	}
	for _, v := range values {
		for tag := range strings.SplitSeq(v, ",") {
			tag = strings.TrimSpace(tag)
			if tag == "*" || strings.TrimPrefix(tag, "W/") == etag {
				return true
			}
		}
	}
	return false
}
