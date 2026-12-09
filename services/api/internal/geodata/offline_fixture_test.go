package geodata

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/offlinemap"
	"github.com/skadia-app/skadia/services/api/internal/offlinemap/pmtiles"
)

// synthOfflineArchive returns a synthetic upstream build: every tile of
// zoom 0-6 plus the tiles of cells up to maxZoom, with few distinct
// contents (stored once, run-length entries where consecutive), metadata
// carrying the schema version.
func synthOfflineArchive(t testing.TB, cells []offlinemap.CellID, maxZoom uint8, version string) []byte {
	t.Helper()
	ids := offlinemap.OverviewRelevance().ToArray()
	for _, c := range cells {
		ids = append(ids, offlinemap.CellBitmap(c, maxZoom).ToArray()...)
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)

	var data bytes.Buffer
	offsets := map[string]uint64{}
	lengths := map[string]uint32{}
	var entries []pmtiles.EntryV3
	for _, id := range ids {
		z, x, y := pmtiles.IDToZxy(id)
		content := fmt.Sprintf("synthetic tile z%d %d/%d", z, x%3, y%3)
		off, ok := offsets[content]
		if !ok {
			var b bytes.Buffer
			w := gzip.NewWriter(&b)
			_, _ = w.Write([]byte(content + strings.Repeat(".", 64)))
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			off = uint64(data.Len())
			offsets[content], lengths[content] = off, uint32(b.Len())
			data.Write(b.Bytes())
		}
		if n := len(entries); n > 0 && entries[n-1].Offset == off && entries[n-1].TileID+uint64(entries[n-1].RunLength) == id {
			entries[n-1].RunLength++
			continue
		}
		entries = append(entries, pmtiles.EntryV3{TileID: id, Offset: off, Length: lengths[content], RunLength: 1})
	}
	var leaves []byte
	var root []pmtiles.EntryV3
	const leafSize = 200
	for i := 0; i < len(entries); i += leafSize {
		chunk := entries[i:min(i+leafSize, len(entries))]
		b, err := pmtiles.SerializeEntries(chunk, pmtiles.Gzip)
		if err != nil {
			t.Fatal(err)
		}
		root = append(root, pmtiles.EntryV3{TileID: chunk[0].TileID, Offset: uint64(len(leaves)), Length: uint32(len(b))})
		leaves = append(leaves, b...)
	}
	rootBytes, err := pmtiles.SerializeEntries(root, pmtiles.Gzip)
	if err != nil {
		t.Fatal(err)
	}
	meta, err := pmtiles.SerializeMetadata(map[string]any{
		"name": "synthetic", "version": version, "attribution": "synthetic test data",
		"vector_layers": []any{map[string]any{"id": "earth"}},
	}, pmtiles.Gzip)
	if err != nil {
		t.Fatal(err)
	}
	var addressed uint64
	for _, e := range entries {
		addressed += uint64(e.RunLength)
	}
	h := pmtiles.HeaderV3{
		SpecVersion: 3, Clustered: true,
		InternalCompression: pmtiles.Gzip, TileCompression: pmtiles.Gzip, TileType: pmtiles.Mvt,
		MinZoom: 0, MaxZoom: maxZoom,
		AddressedTilesCount: addressed, TileEntriesCount: uint64(len(entries)), TileContentsCount: uint64(len(offsets)),
	}
	off := uint64(pmtiles.HeaderV3LenBytes)
	h.RootOffset, h.RootLength = off, uint64(len(rootBytes))
	off += h.RootLength
	h.MetadataOffset, h.MetadataLength = off, uint64(len(meta))
	off += h.MetadataLength
	h.LeafDirectoryOffset, h.LeafDirectoryLength = off, uint64(len(leaves))
	off += h.LeafDirectoryLength
	h.TileDataOffset, h.TileDataLength = off, uint64(data.Len())
	var out bytes.Buffer
	out.Write(pmtiles.SerializeHeader(h))
	out.Write(rootBytes)
	out.Write(meta)
	out.Write(leaves)
	out.Write(data.Bytes())
	return out.Bytes()
}

// offlineHost is a synthetic upstream build host: HEAD and ranged GET of
// /<YYYYMMDD>.pmtiles. It counts requests and bytes; status forces an
// answer for every request while set.
type offlineHost struct {
	srv *httptest.Server

	mu     sync.Mutex
	builds map[string][]byte
	gets   int
	heads  int
	bytes  int64
	status int
	// onGet runs before a ranged GET is answered (outside the lock).
	onGet func(build string)
}

func newOfflineHost(t testing.TB) *offlineHost {
	h := &offlineHost{builds: map[string][]byte{}}
	h.srv = httptest.NewServer(http.HandlerFunc(h.serve))
	t.Cleanup(h.srv.Close)
	return h
}

func (h *offlineHost) set(build string, data []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if data == nil {
		delete(h.builds, build)
		return
	}
	h.builds[build] = data
}

func (h *offlineHost) counts() (gets, heads int, n int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.gets, h.heads, h.bytes
}

func (h *offlineHost) setStatus(code int) {
	h.mu.Lock()
	h.status = code
	h.mu.Unlock()
}

func (h *offlineHost) serve(w http.ResponseWriter, r *http.Request) {
	build, ok := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, "/"), ".pmtiles")
	h.mu.Lock()
	data, exists := h.builds[build]
	status := h.status
	onGet := h.onGet
	if r.Method == http.MethodHead {
		h.heads++
	} else {
		h.gets++
	}
	h.mu.Unlock()
	if status != 0 {
		w.WriteHeader(status)
		return
	}
	if !ok || !exists {
		http.NotFound(w, r)
		return
	}
	if r.Method == http.MethodGet && onGet != nil {
		onGet(build)
	}
	w.Header().Set("ETag", `"`+build+`"`)
	cw := &countingResponse{ResponseWriter: w}
	http.ServeContent(cw, r, build+".pmtiles", time.Time{}, bytes.NewReader(data))
	h.mu.Lock()
	h.bytes += cw.n
	h.mu.Unlock()
}

type countingResponse struct {
	http.ResponseWriter
	n int64
}

func (c *countingResponse) Write(p []byte) (int, error) {
	n, err := c.ResponseWriter.Write(p)
	c.n += int64(n)
	return n, err
}
