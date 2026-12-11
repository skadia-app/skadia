package offlinemap

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/offlinemap/pmtiles"
)

const (
	// BasemapSource is the tile source name of the basemap.
	BasemapSource = "basemap"
	// RevParam is the cache-busting query parameter of the tile URLs. It is
	// not "v": the frontend overwrites "v" with the geodata version.
	RevParam = "mr"
	// webMercatorMaxLat is the latitude limit of the web-mercator pyramid.
	webMercatorMaxLat = 85.05113
)

// worldBounds are the bounds of the managed map: every tile can be asked for
// (and overzoomed), so the client never skips a region.
var worldBounds = [4]float64{-180, -webMercatorMaxLat, 180, webMercatorMaxLat}

// tileJSON is the TileJSON document of the basemap. Field order is the
// document's order.
type tileJSON struct {
	TileJSON     string          `json:"tilejson"`
	Name         string          `json:"name"`
	Scheme       string          `json:"scheme"`
	Tiles        []string        `json:"tiles"`
	MinZoom      uint8           `json:"minzoom"`
	MaxZoom      uint8           `json:"maxzoom"`
	Bounds       [4]float64      `json:"bounds"`
	VectorLayers json.RawMessage `json:"vector_layers,omitempty"`
	Attribution  json.RawMessage `json:"attribution,omitempty"`
	Description  json.RawMessage `json:"description,omitempty"`
	Version      json.RawMessage `json:"version,omitempty"`
}

// TileJSON returns the TileJSON document of the basemap. tileBase is the
// public base URL of the tile routes ("https://host/api/v1/tiles"); the tile
// URL is tileBase + "/basemap/{z}/{x}/{y}?mr=<rev>", rev being
// "m<manifest_rev>.<OutputVersion>" (managed) or
// "l<mtime unix nanoseconds>-<size>.<OutputVersion>" (legacy).
// vector_layers, attribution, description and version come from the
// metadata of the overview (managed) or the legacy archive. Bounds are the
// world (managed) or the legacy archive's header bounds. Errors:
// ErrNoBasemap, ErrStoreUnavailable, or the context's error.
func (s *Server) TileJSON(ctx context.Context, tileBase string) ([]byte, error) {
	var doc tileJSON
	err := s.serve(ctx, func(st serveState) (string, error) {
		var src archiveSource
		if st.mode == ModeManaged {
			src = s.storeSource(st.manifest.Overview.Key)
		} else {
			src = legacySource(st.legacy)
		}
		a, release, err := s.archives.Acquire(ctx, src.id, src.open)
		if err != nil {
			return src.id, err
		}
		defer release()
		doc = buildTileJSON(st, a.Header(), a.Metadata(), tileBase)
		return "", nil
	})
	if err != nil {
		return nil, err
	}
	return json.Marshal(doc)
}

func buildTileJSON(st serveState, h pmtiles.HeaderV3, md ArchiveMetadata, tileBase string) tileJSON {
	doc := tileJSON{
		TileJSON:     "3.0.0",
		Name:         BasemapSource,
		Scheme:       "xyz",
		Tiles:        []string{strings.TrimRight(tileBase, "/") + "/" + BasemapSource + "/{z}/{x}/{y}?" + RevParam + "=" + url.QueryEscape(st.rev())},
		VectorLayers: md.VectorLayers,
		Attribution:  md.Attribution,
		Description:  md.Description,
		Version:      md.Version,
	}
	if st.mode == ModeManaged {
		doc.MinZoom = 0
		doc.MaxZoom = st.manifest.MaxZoom()
		doc.Bounds = worldBounds
		return doc
	}
	doc.MinZoom = h.MinZoom
	doc.MaxZoom = h.MaxZoom
	doc.Bounds = headerBounds(h)
	return doc
}

// headerBounds returns the bounds of an archive header, or the world when
// the header carries none.
func headerBounds(h pmtiles.HeaderV3) [4]float64 {
	if h.MinLonE7 == 0 && h.MinLatE7 == 0 && h.MaxLonE7 == 0 && h.MaxLatE7 == 0 {
		return worldBounds
	}
	const e7 = 10_000_000
	return [4]float64{
		float64(h.MinLonE7) / e7,
		float64(h.MinLatE7) / e7,
		float64(h.MaxLonE7) / e7,
		float64(h.MaxLatE7) / e7,
	}
}
