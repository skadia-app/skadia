package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/paulmach/orb"
	"github.com/paulmach/orb/encoding/mvt"
	"github.com/paulmach/orb/geojson"

	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/offlinemap"
	"github.com/skadia-app/skadia/services/api/internal/offlinemap/pmtiles"
)

const basemapTestUser = "00000000-0000-0000-0000-0000000000a1"

// basemapTestArchive returns an archive with one gzip vector tile at z1
// (0,0) holding a polygon over the whole tile, and nothing else.
func basemapTestArchive(t *testing.T) []byte {
	t.Helper()
	f := geojson.NewFeature(orb.Polygon{{{0, 0}, {4096, 0}, {4096, 4096}, {0, 4096}, {0, 0}}})
	f.ID = uint64(1)
	f.Properties = map[string]any{"kind": "land"}
	tile, err := mvt.MarshalGzipped(mvt.Layers{{Name: "earth", Version: 2, Extent: mvt.DefaultExtent, Features: []*geojson.Feature{f}}})
	if err != nil {
		t.Fatal(err)
	}
	root, err := pmtiles.SerializeEntries([]pmtiles.EntryV3{{TileID: pmtiles.ZxyToID(1, 0, 0), Length: uint32(len(tile)), RunLength: 1}}, pmtiles.Gzip)
	if err != nil {
		t.Fatal(err)
	}
	meta, err := pmtiles.SerializeMetadata(map[string]any{
		"vector_layers": []any{map[string]any{"id": "earth"}},
		"attribution":   "test attribution",
	}, pmtiles.Gzip)
	if err != nil {
		t.Fatal(err)
	}
	h := pmtiles.HeaderV3{
		SpecVersion:         3,
		InternalCompression: pmtiles.Gzip,
		TileCompression:     pmtiles.Gzip,
		TileType:            pmtiles.Mvt,
		MinZoom:             1,
		MaxZoom:             1,
		MinLonE7:            -1_800_000_000,
		MinLatE7:            0,
		MaxLonE7:            0,
		MaxLatE7:            850_511_300,
		AddressedTilesCount: 1,
		TileEntriesCount:    1,
		TileContentsCount:   1,
	}
	off := uint64(pmtiles.HeaderV3LenBytes)
	h.RootOffset, h.RootLength = off, uint64(len(root))
	off += h.RootLength
	h.MetadataOffset, h.MetadataLength = off, uint64(len(meta))
	off += h.MetadataLength
	h.LeafDirectoryOffset = off
	h.TileDataOffset, h.TileDataLength = off, uint64(len(tile))
	var out bytes.Buffer
	out.Write(pmtiles.SerializeHeader(h))
	out.Write(root)
	out.Write(meta)
	out.Write(tile)
	return out.Bytes()
}

// failingTileServer fails the test on any request.
func failingTileServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("tile server reached: %s %s", r.Method, r.URL)
		http.Error(w, "unexpected", http.StatusTeapot)
	}))
	t.Cleanup(srv.Close)
	return srv
}

type basemapFixture struct {
	h      *Handler
	router http.Handler
	legacy string
}

// newBasemapFixture serves the tile routes with a tile router over a legacy
// archive (when data is non-nil) and a tile server that fails the test when
// reached.
func newBasemapFixture(t *testing.T, data []byte, upstream string) *basemapFixture {
	t.Helper()
	dir := t.TempDir()
	path := offlinemap.LegacyPath(dir)
	if data != nil {
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if upstream == "" {
		upstream = failingTileServer(t).URL
	}
	srv := offlinemap.NewServer(offlinemap.ServerConfig{LegacyPath: path})
	t.Cleanup(func() { _ = srv.Close() })
	h := &Handler{MartinBaseURL: upstream, OfflineMap: srv}
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			next.ServeHTTP(w, req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, basemapTestUser)))
		})
	})
	r.Get("/api/v1/tiles/*", h.ProxyMartinTile)
	return &basemapFixture{h: h, router: r, legacy: path}
}

func (f *basemapFixture) get(t *testing.T, target string, header http.Header) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	req.Host = "skadia.local"
	for k, v := range header {
		req.Header[k] = v
	}
	rec := httptest.NewRecorder()
	f.router.ServeHTTP(rec, req)
	return rec
}

func (f *basemapFixture) rev(t *testing.T) string {
	t.Helper()
	info, ok := offlinemap.LegacyArchive(context.Background(), filepath.Dir(f.legacy))
	if !ok {
		t.Fatal("legacy archive invalid")
	}
	return info.Rev()
}

func TestServeBasemap_TileJSON(t *testing.T) {
	f := newBasemapFixture(t, basemapTestArchive(t), "")
	rec := f.get(t, "/api/v1/tiles/basemap?v=12", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	for k, want := range map[string]string{
		"Content-Type":           "application/json; charset=utf-8",
		"Cache-Control":          "private, no-cache",
		"X-Content-Type-Options": "nosniff",
	} {
		if got := rec.Header().Get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	if got := rec.Header().Values("Vary"); len(got) != 1 || got[0] != "Host" {
		t.Errorf("Vary = %v, want [Host]", got)
	}
	var doc map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	wantTiles := "http://skadia.local/api/v1/tiles/basemap/{z}/{x}/{y}?mr=" + f.rev(t)
	if got := doc["tiles"].([]any)[0]; got != wantTiles {
		t.Fatalf("tiles = %v, want %s", got, wantTiles)
	}
	if doc["name"] != "basemap" || doc["attribution"] != "test attribution" || doc["maxzoom"] != float64(1) {
		t.Fatalf("TileJSON = %v", doc)
	}
}

func TestServeBasemap_TileJSONBehindTrustedProxy(t *testing.T) {
	f := newBasemapFixture(t, basemapTestArchive(t), "")
	req := httptest.NewRequest(http.MethodGet, "/api/v1/tiles/basemap", nil)
	req.Host = "internal:8080"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-Forwarded-Host", "maps.example.test")
	untrusted := httptest.NewRecorder()
	f.router.ServeHTTP(untrusted, req)
	trustedReq := req.WithContext(middleware.WithTrustedProxyContext(req.Context(), true))
	trusted := httptest.NewRecorder()
	f.router.ServeHTTP(trusted, trustedReq)

	tilesOf := func(rec *httptest.ResponseRecorder) string {
		t.Helper()
		var doc struct {
			Tiles []string `json:"tiles"`
		}
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d", rec.Code)
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil || len(doc.Tiles) != 1 {
			t.Fatalf("TileJSON: %v %s", err, rec.Body)
		}
		return doc.Tiles[0]
	}
	if got := tilesOf(untrusted); !strings.HasPrefix(got, "http://internal:8080/api/v1/tiles/basemap/") {
		t.Fatalf("untrusted peer: tiles = %s", got)
	}
	if got := tilesOf(trusted); !strings.HasPrefix(got, "https://maps.example.test/api/v1/tiles/basemap/") {
		t.Fatalf("trusted proxy: tiles = %s", got)
	}
	if got := strings.Join(trusted.Header().Values("Vary"), ","); got != "Host,X-Forwarded-Host,X-Forwarded-Proto" {
		t.Fatalf("trusted proxy Vary = %s", got)
	}
}

func TestServeBasemap_Tiles(t *testing.T) {
	f := newBasemapFixture(t, basemapTestArchive(t), "")
	rev := f.rev(t)
	gzipOK := http.Header{"Accept-Encoding": {"gzip, deflate, br"}}

	t.Run("stored tile, gzip, current revision", func(t *testing.T) {
		rec := f.get(t, "/api/v1/tiles/basemap/1/0/0?mr="+rev+"&v=99", gzipOK)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d", rec.Code)
		}
		for k, want := range map[string]string{
			"Content-Type":     "application/x-protobuf",
			"Content-Encoding": "gzip",
			"Cache-Control":    "private, max-age=31536000, immutable",
			"Vary":             "Accept-Encoding",
		} {
			if got := rec.Header().Get(k); got != want {
				t.Errorf("%s = %q, want %q", k, got, want)
			}
		}
		if etag := rec.Header().Get("ETag"); !strings.HasSuffix(etag, `-gz"`) {
			t.Errorf("ETag = %q, want a -gz suffix", etag)
		}
		if _, err := mvt.UnmarshalGzipped(rec.Body.Bytes()); err != nil {
			t.Fatalf("body: %v", err)
		}
	})

	t.Run("decompressed without gzip", func(t *testing.T) {
		rec := f.get(t, "/api/v1/tiles/basemap/1/0/0?mr="+rev, http.Header{"Accept-Encoding": {"gzip;q=0, identity"}})
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Encoding") != "" {
			t.Fatalf("status = %d, Content-Encoding = %q", rec.Code, rec.Header().Get("Content-Encoding"))
		}
		if strings.HasSuffix(rec.Header().Get("ETag"), `-gz"`) {
			t.Fatal("plain representation carries the gzip ETag")
		}
		if _, err := mvt.Unmarshal(rec.Body.Bytes()); err != nil {
			t.Fatalf("body: %v", err)
		}
	})

	t.Run("stale or missing revision revalidates", func(t *testing.T) {
		for _, q := range []string{"", "?mr=m3", "?v=" + rev} {
			rec := f.get(t, "/api/v1/tiles/basemap/1/0/0"+q, gzipOK)
			if got := rec.Header().Get("Cache-Control"); rec.Code != http.StatusOK || got != "private, no-cache" {
				t.Errorf("%q: status %d, Cache-Control %q", q, rec.Code, got)
			}
		}
	})

	t.Run("overzoomed above the archive", func(t *testing.T) {
		rec := f.get(t, "/api/v1/tiles/basemap/15/100/100?mr="+rev, gzipOK)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d", rec.Code)
		}
		ls, err := mvt.UnmarshalGzipped(rec.Body.Bytes())
		if err != nil || len(ls) != 1 || len(ls[0].Features) != 1 {
			t.Fatalf("overzoomed tile: %v %v", ls, err)
		}
	})

	t.Run("no tile and no ancestor", func(t *testing.T) {
		rec := f.get(t, "/api/v1/tiles/basemap/1/1/1?mr="+rev, gzipOK)
		if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
			t.Fatalf("status = %d, body %d bytes", rec.Code, rec.Body.Len())
		}
		if rec.Header().Get("ETag") == "" || rec.Header().Get("Content-Type") != "" || rec.Header().Get("Content-Encoding") != "" {
			t.Fatalf("204 headers = %v", rec.Header())
		}
		if got := rec.Header().Get("Cache-Control"); got != "private, max-age=31536000, immutable" {
			t.Fatalf("Cache-Control = %q", got)
		}
	})

	t.Run("If-None-Match", func(t *testing.T) {
		first := f.get(t, "/api/v1/tiles/basemap/1/0/0?mr="+rev, gzipOK)
		etag := first.Header().Get("ETag")
		rec := f.get(t, "/api/v1/tiles/basemap/1/0/0?mr="+rev, http.Header{
			"Accept-Encoding": {"gzip"},
			"If-None-Match":   {`"0000000000000000", W/` + etag},
		})
		if rec.Code != http.StatusNotModified || rec.Body.Len() != 0 {
			t.Fatalf("status = %d", rec.Code)
		}
		if rec.Header().Get("ETag") != etag || rec.Header().Get("Cache-Control") == "" || rec.Header().Get("Vary") != "Accept-Encoding" {
			t.Fatalf("304 headers = %v", rec.Header())
		}
		// The gzip ETag does not match the plain representation.
		plain := f.get(t, "/api/v1/tiles/basemap/1/0/0?mr="+rev, http.Header{"If-None-Match": {etag}})
		if plain.Code != http.StatusOK {
			t.Fatalf("plain with the gzip ETag: status = %d", plain.Code)
		}
	})

	t.Run("outside the pyramid", func(t *testing.T) {
		for _, p := range []string{"16/0/0", "3/8/0", "3/0/8"} {
			if rec := f.get(t, "/api/v1/tiles/basemap/"+p, gzipOK); rec.Code != http.StatusNotFound {
				t.Errorf("%s: status = %d, want 404", p, rec.Code)
			}
		}
	})
}

func TestServeBasemap_NoBasemap(t *testing.T) {
	f := newBasemapFixture(t, nil, "")
	for _, p := range []string{"/api/v1/tiles/basemap", "/api/v1/tiles/basemap/0/0/0"} {
		if rec := f.get(t, p, nil); rec.Code != http.StatusNotFound {
			t.Errorf("%s: status = %d, want 404", p, rec.Code)
		}
	}
}

func TestServeBasemap_StoreUnavailable(t *testing.T) {
	f := newBasemapFixture(t, basemapTestArchive(t), "")
	// The router saw a valid file; it vanishes before its archive is opened.
	if mode, err := f.h.OfflineMap.Mode(context.Background()); err != nil || mode != offlinemap.ModeLegacy {
		t.Fatalf("Mode = %v, %v", mode, err)
	}
	if err := os.Remove(f.legacy); err != nil {
		t.Fatal(err)
	}
	rec := f.get(t, "/api/v1/tiles/basemap/1/0/0", nil)
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != "10" {
		t.Fatalf("status = %d, Retry-After = %q", rec.Code, rec.Header().Get("Retry-After"))
	}
}

func TestProxyMartinTile_OtherSourcesStillProxiedWithOfflineMap(t *testing.T) {
	var gotUser string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/catalog" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"tiles":{"summits":{},"basemap":{}}}`))
			return
		}
		if strings.HasPrefix(r.URL.Path, "/basemap") {
			t.Errorf("basemap reached the tile server: %s", r.URL)
		}
		gotUser = r.URL.Query().Get("user_id")
		w.Header().Set("Content-Type", "application/x-protobuf")
		_, _ = w.Write([]byte("tile"))
	}))
	defer upstream.Close()
	f := newBasemapFixture(t, basemapTestArchive(t), upstream.URL)

	if rec := f.get(t, "/api/v1/tiles/summits/14/8647/5761?user_id=someone-else", nil); rec.Code != http.StatusOK || gotUser != basemapTestUser {
		t.Fatalf("summits: status %d, upstream user_id %q", rec.Code, gotUser)
	}
	if rec := f.get(t, "/api/v1/tiles/basemap/1/0/0", nil); rec.Code != http.StatusOK {
		t.Fatalf("basemap: status %d", rec.Code)
	}
}

func TestProxyMartinTile_BasemapRequiresAuthentication(t *testing.T) {
	srv := offlinemap.NewServer(offlinemap.ServerConfig{})
	h := &Handler{MartinBaseURL: failingTileServer(t).URL, OfflineMap: srv}
	r := chi.NewRouter()
	r.Get("/api/v1/tiles/*", h.ProxyMartinTile)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/tiles/basemap/0/0/0", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
}

func TestAcceptsGzip(t *testing.T) {
	cases := map[string]bool{
		"":                      false,
		"gzip":                  true,
		"GZIP":                  true,
		"deflate, gzip;q=0.5":   true,
		"gzip;q=0":              false,
		"gzip;q=0.000":          false,
		"identity":              false,
		"*":                     true,
		"*;q=0":                 false,
		"gzip;q=0, *":           false,
		"br, x-gzip":            true,
		"gzip;q=bogus":          false,
		"identity;q=1, *;q=0.1": true,
	}
	for header, want := range cases {
		var values []string
		if header != "" {
			values = []string{header}
		}
		if got := acceptsGzip(values); got != want {
			t.Errorf("acceptsGzip(%q) = %v, want %v", header, got, want)
		}
	}
	if !acceptsGzip([]string{"br", "gzip"}) {
		t.Error("gzip in a second header line not seen")
	}
}

func TestETagMatches(t *testing.T) {
	const etag = `"0123456789abcdef-gz"`
	cases := []struct {
		header []string
		want   bool
	}{
		{nil, false},
		{[]string{etag}, true},
		{[]string{`W/` + etag}, true},
		{[]string{`"x", ` + etag}, true},
		{[]string{`"0123456789abcdef"`}, false},
		{[]string{"*"}, true},
	}
	for _, c := range cases {
		if got := etagMatches(c.header, etag); got != c.want {
			t.Errorf("etagMatches(%v) = %v, want %v", c.header, got, c.want)
		}
	}
	if etagMatches([]string{"*"}, "") {
		t.Error("empty ETag matched")
	}
}
