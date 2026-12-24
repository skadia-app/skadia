package offlinemap

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/paulmach/orb"
	"github.com/paulmach/orb/encoding/mvt"
	"github.com/paulmach/orb/geojson"

	"github.com/skadia-app/skadia/services/api/internal/offlinemap/pmtiles"
)

// memStore is an in-memory Store that counts opens per key.
type memStore struct {
	mu      sync.Mutex
	objects map[string][]byte
	opens   map[string]int
}

func newMemStore() *memStore {
	return &memStore{objects: map[string][]byte{}, opens: map[string]int{}}
}

func (s *memStore) set(key string, b []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.objects[key] = b
}

func (s *memStore) remove(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.objects, key)
}

func (s *memStore) openCount(key string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.opens[key]
}

func (s *memStore) Kind() string { return StoreKindLocal }

func (s *memStore) Open(_ context.Context, key string) (Object, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.opens[key]++
	b, ok := s.objects[key]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, key)
	}
	return newMemObject(b), nil
}

func (s *memStore) Put(context.Context, string, string) error { return errors.New("not supported") }
func (s *memStore) Delete(_ context.Context, key string) error {
	s.remove(key)
	return nil
}
func (s *memStore) List(context.Context, string) ([]ObjectInfo, error) { return nil, nil }
func (s *memStore) Probe(context.Context) error                        { return nil }

// fakeManifestSource serves the manifest the test sets; rev checks and full
// loads are counted.
type fakeManifestSource struct {
	mu       sync.Mutex
	m        *Manifest
	err      error
	revCalls atomic.Int32
}

func (f *fakeManifestSource) set(m *Manifest) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.m, f.err = m, nil
}

func (f *fakeManifestSource) fail(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err = err
}

func (f *fakeManifestSource) install(s *Server, clock *fakeClock) {
	l := NewManifestLoader(nil, ManifestLoaderOptions{Now: clock.Now, OnChange: s.manifestChanged})
	l.loadRev = func(context.Context) (int64, error) {
		f.revCalls.Add(1)
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.err != nil {
			return 0, f.err
		}
		return f.m.Rev, nil
	}
	l.loadAll = func(context.Context) (*Manifest, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.err != nil {
			return nil, f.err
		}
		return f.m, nil
	}
	s.manifests = l
}

// srcTile is a gzip MVT tile with one feature (property src) of geometry g
// in tile coordinates.
func srcTile(t testing.TB, src string, g orb.Geometry) []byte {
	t.Helper()
	return mvtTile(t, true, map[string][]*geojson.Feature{
		"roads": {feature(7, g, map[string]any{"src": src})},
	})
}

// fullTile is a polygon covering the whole tile.
var fullTile = orb.Polygon{{{0, 0}, {4096, 0}, {4096, 4096}, {0, 4096}, {0, 0}}}

// westQuarter is a polygon over the western quarter of the tile.
var westQuarter = orb.Polygon{{{0, 0}, {1024, 0}, {1024, 4096}, {0, 4096}, {0, 0}}}

func tid(z uint8, x, y uint32) uint64 { return pmtiles.ZxyToID(z, x, y) }

var testMetadata = map[string]any{
	"name":          "overview",
	"vector_layers": []any{map[string]any{"id": "roads", "fields": map[string]any{}}},
	"attribution":   "test attribution",
	"description":   "test description",
	"version":       "4.13.6",
}

// Archive layout of the server tests:
//   - overview: z0 (west quarter), z6 (33,22) (full)
//   - cell 6/33/22: z7 (66,44), z8 (132,88)
//   - legacy: z1 (0,0), z2 (1,1)
func overviewArchive(t testing.TB) []byte {
	return buildTestArchive(t, map[uint64][]byte{
		tid(0, 0, 0):   srcTile(t, "overview-z0", westQuarter),
		tid(6, 33, 22): srcTile(t, "overview-z6", fullTile),
	}, testArchiveOptions{compression: pmtiles.Gzip, metadata: testMetadata})
}

func cellArchive(t testing.TB, tag string) []byte {
	return buildTestArchive(t, map[uint64][]byte{
		tid(7, 66, 44):  srcTile(t, tag+"-z7", fullTile),
		tid(8, 132, 88): srcTile(t, tag+"-z8", fullTile),
	}, testArchiveOptions{compression: pmtiles.Gzip})
}

func legacyArchive(t testing.TB) []byte {
	return buildTestArchive(t, map[uint64][]byte{
		tid(1, 0, 0): srcTile(t, "legacy-z1", fullTile),
		tid(2, 1, 1): srcTile(t, "legacy-z2", fullTile),
	}, testArchiveOptions{compression: pmtiles.Gzip, metadata: map[string]any{
		"name":          "legacy",
		"vector_layers": []any{map[string]any{"id": "roads"}},
		"attribution":   "legacy attribution",
	}})
}

var testCell = CellID{X: 33, Y: 22}

func overviewKey(rev int64) Key { return Key{Overview: true, Build: "20261207", Rev: rev} }
func cellKey(c CellID, rev int64) Key {
	return Key{Cell: c, Build: "20261207", Rev: rev}
}

func testManifest(rev int64, cells map[CellID]Key) *Manifest {
	m := &Manifest{Rev: rev, Overview: &Entry{Key: overviewKey(1), Build: "20261207", MaxZoom: 6}, Cells: map[CellID]Entry{}}
	for c, k := range cells {
		m.Cells[c] = Entry{Key: k, Build: "20261207", MaxZoom: 8}
	}
	return m
}

type serverFixture struct {
	s      *Server
	store  *memStore
	src    *fakeManifestSource
	clock  *fakeClock
	legacy string
}

// newServerFixture returns a server over a store with the overview and the
// cell 6/33/22 published at manifest revision 1, and a legacy archive in a
// temporary tiles directory.
func newServerFixture(t *testing.T) *serverFixture {
	t.Helper()
	f := &serverFixture{store: newMemStore(), src: &fakeManifestSource{}, clock: &fakeClock{t: time.Unix(1_800_000_000, 0)}}
	f.store.set(overviewKey(1).String(), overviewArchive(t))
	f.store.set(cellKey(testCell, 1).String(), cellArchive(t, "cell"))
	f.src.set(testManifest(1, map[CellID]Key{testCell: cellKey(testCell, 1)}))
	dir := t.TempDir()
	f.legacy = filepath.Join(dir, LegacyFileName)
	if err := os.WriteFile(f.legacy, legacyArchive(t), 0o644); err != nil {
		t.Fatal(err)
	}
	f.s = NewServer(ServerConfig{Store: f.store, LegacyPath: f.legacy, Now: f.clock.Now})
	f.src.install(f.s, f.clock)
	t.Cleanup(func() { _ = f.s.Close() })
	return f
}

// tileSrc returns the src property of the only feature of a tile answer.
func tileSrc(t *testing.T, tile Tile) string {
	t.Helper()
	if tile.Empty {
		t.Fatal("tile is empty")
	}
	var ls mvt.Layers
	var err error
	if tile.Gzip {
		ls, err = mvt.UnmarshalGzipped(tile.Data)
	} else {
		ls, err = mvt.Unmarshal(tile.Data)
	}
	if err != nil {
		t.Fatalf("tile does not decode: %v", err)
	}
	if len(ls) != 1 || len(ls[0].Features) != 1 {
		t.Fatalf("tile has %d layers, want one layer with one feature", len(ls))
	}
	f := ls[0].Features[0]
	if id, _ := f.ID.(float64); id != 7 {
		t.Errorf("feature id = %v, want 7", f.ID)
	}
	src, _ := f.Properties["src"].(string)
	return src
}

func TestServer_ResolutionOrderManaged(t *testing.T) {
	f := newServerFixture(t)
	ctx := context.Background()
	cases := []struct {
		name    string
		z, x, y uint32
		want    string // src of the answer; "" = empty
	}{
		{"stored in the cell", 8, 132, 88, "cell-z8"},
		{"overzoomed from the cell's z8", 9, 265, 177, "cell-z8"},
		{"overzoomed from the cell's z7", 8, 133, 89, "cell-z7"},
		{"cell above the manifest max zoom", 15, 132 << 7, 88 << 7, "cell-z8"},
		{"cell without the tile or an ancestor: overview z6", 7, 67, 45, "overview-z6"},
		{"cell not in the manifest: overview z0", 8, 40, 40, "overview-z0"},
		{"overview tile", 6, 33, 22, "overview-z6"},
		{"overview ancestor overzoomed to empty", 1, 1, 0, ""},
		{"legacy archive is not used while managed", 2, 1, 1, "overview-z0"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tile, err := f.s.Tile(ctx, tc.z, tc.x, tc.y, true)
			if err != nil {
				t.Fatalf("Tile: %v", err)
			}
			if tile.Rev != managedRev(1) {
				t.Errorf("Rev = %q, want m1", tile.Rev)
			}
			if tile.ETag == "" {
				t.Error("no ETag")
			}
			if tc.want == "" {
				if !tile.Empty || tile.Data != nil {
					t.Fatalf("tile = %+v, want empty", tile)
				}
				return
			}
			if got := tileSrc(t, tile); got != tc.want {
				t.Fatalf("src = %q, want %q", got, tc.want)
			}
		})
	}
	if mode, err := f.s.Mode(ctx); err != nil || mode != ModeManaged {
		t.Fatalf("Mode = %v, %v", mode, err)
	}
}

func TestServer_StoredTileBytesUnchanged(t *testing.T) {
	f := newServerFixture(t)
	want := srcTile(t, "cell-z8", fullTile)
	tile, err := f.s.Tile(context.Background(), 8, 132, 88, true)
	if err != nil {
		t.Fatal(err)
	}
	if !tile.Gzip || string(tile.Data) != string(want) {
		t.Fatal("a stored tile is not answered with its stored gzip bytes")
	}
}

func TestServer_LegacyMode(t *testing.T) {
	f := newServerFixture(t)
	f.src.set(&Manifest{Rev: 0, Cells: map[CellID]Entry{}}) // nothing published
	ctx := context.Background()
	if mode, err := f.s.Mode(ctx); err != nil || mode != ModeLegacy {
		t.Fatalf("Mode = %v, %v", mode, err)
	}
	info, ok := LegacyArchive(ctx, filepath.Dir(f.legacy))
	if !ok {
		t.Fatal("legacy archive not valid")
	}
	tile, err := f.s.Tile(ctx, 2, 1, 1, true)
	if err != nil {
		t.Fatal(err)
	}
	if got := tileSrc(t, tile); got != "legacy-z2" {
		t.Fatalf("src = %q", got)
	}
	if tile.Rev != info.Rev() || !strings.HasPrefix(tile.Rev, "l") {
		t.Fatalf("Rev = %q, want %q", tile.Rev, info.Rev())
	}
	// Overzoom from z2 and from z1, deep into z15.
	for _, c := range []struct {
		z, x, y uint32
		want    string
	}{{3, 2, 2, "legacy-z2"}, {2, 0, 1, "legacy-z1"}, {15, 1 << 13, 1 << 13, "legacy-z2"}} {
		tile, err := f.s.Tile(ctx, c.z, c.x, c.y, false)
		if err != nil {
			t.Fatal(err)
		}
		if got := tileSrc(t, tile); got != c.want {
			t.Fatalf("%d/%d/%d: src = %q, want %q", c.z, c.x, c.y, got, c.want)
		}
	}
	// No tile and no ancestor (the legacy archive has no z0).
	empty, err := f.s.Tile(ctx, 1, 1, 1, true)
	if err != nil || !empty.Empty || empty.ETag == "" {
		t.Fatalf("no ancestor: %+v, %v", empty, err)
	}
}

func TestServer_NoBasemap(t *testing.T) {
	f := newServerFixture(t)
	f.src.set(&Manifest{Rev: 0, Cells: map[CellID]Entry{}})
	if err := os.Remove(f.legacy); err != nil {
		t.Fatal(err)
	}
	s := NewServer(ServerConfig{Store: f.store, LegacyPath: f.legacy, Now: f.clock.Now})
	f.src.install(s, f.clock)
	ctx := context.Background()
	if mode, err := s.Mode(ctx); err != nil || mode != ModeNone {
		t.Fatalf("Mode = %v, %v", mode, err)
	}
	if _, err := s.Tile(ctx, 0, 0, 0, true); !errors.Is(err, ErrNoBasemap) {
		t.Fatalf("Tile: %v, want ErrNoBasemap", err)
	}
	if _, err := s.TileJSON(ctx, "http://h/api/v1/tiles"); !errors.Is(err, ErrNoBasemap) {
		t.Fatalf("TileJSON: %v, want ErrNoBasemap", err)
	}
	// Neither a database nor a legacy path: mode none.
	bare := NewServer(ServerConfig{})
	if mode, err := bare.Mode(ctx); err != nil || mode != ModeNone {
		t.Fatalf("bare Mode = %v, %v", mode, err)
	}
}

func TestServer_OutOfRange(t *testing.T) {
	f := newServerFixture(t)
	for _, c := range [][3]uint32{{16, 0, 0}, {3, 8, 0}, {3, 0, 8}, {0, 1, 0}} {
		if _, err := f.s.Tile(context.Background(), c[0], c[1], c[2], true); !errors.Is(err, ErrOutOfRange) {
			t.Fatalf("%v: %v, want ErrOutOfRange", c, err)
		}
	}
}

func TestServer_GzipNegotiationAndETags(t *testing.T) {
	f := newServerFixture(t)
	ctx := context.Background()
	for _, c := range []struct {
		name    string
		z, x, y uint32
	}{{"stored", 8, 132, 88}, {"overzoomed", 10, 529, 353}} {
		t.Run(c.name, func(t *testing.T) {
			gz, err := f.s.Tile(ctx, c.z, c.x, c.y, true)
			if err != nil {
				t.Fatal(err)
			}
			plain, err := f.s.Tile(ctx, c.z, c.x, c.y, false)
			if err != nil {
				t.Fatal(err)
			}
			if !gz.Gzip || plain.Gzip {
				t.Fatalf("Gzip = %v / %v, want true / false", gz.Gzip, plain.Gzip)
			}
			if !strings.HasSuffix(gz.ETag, `-gz"`) || strings.HasSuffix(plain.ETag, `-gz"`) {
				t.Fatalf("ETags %s / %s: only the gzip one carries -gz", gz.ETag, plain.ETag)
			}
			if strings.TrimSuffix(gz.ETag, `-gz"`) != strings.TrimSuffix(plain.ETag, `"`) {
				t.Fatalf("ETags %s / %s differ in more than the suffix", gz.ETag, plain.ETag)
			}
			if len(plain.ETag) != 18 { // quotes + 16 hex
				t.Fatalf("ETag %s is not 16 hex digits", plain.ETag)
			}
			if tileSrc(t, gz) != tileSrc(t, plain) {
				t.Fatal("representations differ in content")
			}
			again, err := f.s.Tile(ctx, c.z, c.x, c.y, true)
			if err != nil || again.ETag != gz.ETag {
				t.Fatalf("ETag not stable: %s vs %s (%v)", again.ETag, gz.ETag, err)
			}
		})
	}
	a, _ := f.s.Tile(ctx, 9, 264, 176, true)
	b, _ := f.s.Tile(ctx, 9, 265, 176, true)
	if a.ETag == b.ETag {
		t.Fatal("different targets share an ETag")
	}
}

func TestServer_ManifestReloadOnChangedRevision(t *testing.T) {
	f := newServerFixture(t)
	ctx := context.Background()
	if tile, err := f.s.Tile(ctx, 8, 132, 88, true); err != nil || tileSrc(t, tile) != "cell-z8" {
		t.Fatalf("before: %v", err)
	}
	// A new cell archive is published at revision 2.
	f.store.set(cellKey(testCell, 2).String(), cellArchive(t, "cell2"))
	f.src.set(testManifest(2, map[CellID]Key{testCell: cellKey(testCell, 2)}))

	// Within the check interval the old manifest is served.
	f.clock.Advance(5 * time.Second)
	if tile, err := f.s.Tile(ctx, 8, 132, 88, true); err != nil || tileSrc(t, tile) != "cell-z8" || tile.Rev != managedRev(1) {
		t.Fatalf("within interval: %+v %v", tile, err)
	}
	f.clock.Advance(6 * time.Second)
	tile, err := f.s.Tile(ctx, 8, 132, 88, true)
	if err != nil {
		t.Fatal(err)
	}
	if got := tileSrc(t, tile); got != "cell2-z8" || tile.Rev != managedRev(2) {
		t.Fatalf("after interval: src %q rev %q", got, tile.Rev)
	}
}

func TestServer_VanishedKeyReloadsManifestOnce(t *testing.T) {
	f := newServerFixture(t)
	ctx := context.Background()
	// Load revision 1 without opening the cell archive.
	if _, err := f.s.Tile(ctx, 0, 0, 0, true); err != nil {
		t.Fatal(err)
	}
	// Revision 2 replaces the cell archive and the old key is deleted; this
	// instance still holds revision 1 (no interval passed).
	f.store.set(cellKey(testCell, 2).String(), cellArchive(t, "cell2"))
	f.store.remove(cellKey(testCell, 1).String())
	f.src.set(testManifest(2, map[CellID]Key{testCell: cellKey(testCell, 2)}))
	// Time moves on, but less than the check interval: only the reload
	// triggered by the vanished key sees revision 2.
	f.clock.Advance(time.Second)
	before := f.src.revCalls.Load()
	tile, err := f.s.Tile(ctx, 8, 132, 88, true)
	if err != nil {
		t.Fatalf("Tile after a superseded key: %v", err)
	}
	if got := tileSrc(t, tile); got != "cell2-z8" || tile.Rev != managedRev(2) {
		t.Fatalf("src %q rev %q", got, tile.Rev)
	}
	if n := f.src.revCalls.Load() - before; n != 1 {
		t.Fatalf("%d revision checks, want 1 reload", n)
	}

	// A key missing without a newer manifest: one reload, then 503.
	missing := CellID{X: 40, Y: 22}
	f.src.set(testManifest(3, map[CellID]Key{testCell: cellKey(testCell, 2), missing: cellKey(missing, 3)}))
	f.clock.Advance(11 * time.Second)
	if _, err := f.s.Tile(ctx, 0, 0, 0, true); err != nil { // picks up revision 3
		t.Fatal(err)
	}
	f.clock.Advance(time.Second)
	before = f.src.revCalls.Load()
	_, err = f.s.Tile(ctx, 7, 80, 44, true)
	if !errors.Is(err, ErrStoreUnavailable) || !errors.Is(err, ErrNotFound) {
		t.Fatalf("Tile of a missing key: %v, want ErrStoreUnavailable", err)
	}
	if n := f.src.revCalls.Load() - before; n != 1 {
		t.Fatalf("%d revision checks, want 1 reload", n)
	}
	if n := f.store.openCount(cellKey(missing, 3).String()); n != 2 {
		t.Fatalf("missing key opened %d times, want 2 (try and retry)", n)
	}
	// Other cells are still served.
	if _, err := f.s.Tile(ctx, 8, 132, 88, true); err != nil {
		t.Fatal(err)
	}
}

func TestServer_ManifestUnreadable(t *testing.T) {
	f := newServerFixture(t)
	ctx := context.Background()
	f.src.fail(errors.New("database down"))
	if _, err := f.s.Tile(ctx, 0, 0, 0, true); !errors.Is(err, ErrStoreUnavailable) {
		t.Fatalf("first load failing: %v, want ErrStoreUnavailable", err)
	}
	// Once a manifest was read, a failing check keeps serving it.
	f.src.set(testManifest(1, map[CellID]Key{testCell: cellKey(testCell, 1)}))
	f.clock.Advance(11 * time.Second)
	if _, err := f.s.Tile(ctx, 0, 0, 0, true); err != nil {
		t.Fatal(err)
	}
	f.src.fail(errors.New("database down"))
	f.clock.Advance(11 * time.Second)
	if tile, err := f.s.Tile(ctx, 8, 132, 88, true); err != nil || tile.Rev != managedRev(1) {
		t.Fatalf("stale manifest: %+v %v", tile, err)
	}
	// No state row: nothing is published, the legacy archive serves.
	s := NewServer(ServerConfig{Store: f.store, LegacyPath: f.legacy, Now: f.clock.Now})
	f.src.fail(ErrNoState)
	f.src.install(s, f.clock)
	if mode, err := s.Mode(ctx); err != nil || mode != ModeLegacy {
		t.Fatalf("Mode without state row = %v, %v", mode, err)
	}
}

func TestServer_CorruptArchiveIsUnavailable(t *testing.T) {
	f := newServerFixture(t)
	f.store.set(cellKey(testCell, 1).String(), []byte("not an archive at all, but long enough to have a header of 127 bytes ......................................................................"))
	_, err := f.s.Tile(context.Background(), 8, 132, 88, true)
	if !errors.Is(err, ErrStoreUnavailable) || !errors.Is(err, ErrInvalidArchive) {
		t.Fatalf("corrupt archive: %v", err)
	}
	// The overview still serves its own tiles.
	if _, err := f.s.Tile(context.Background(), 0, 0, 0, true); err != nil {
		t.Fatal(err)
	}
}

func TestServer_LegacyFileReplacedAndRemoved(t *testing.T) {
	f := newServerFixture(t)
	f.src.set(&Manifest{Rev: 0, Cells: map[CellID]Entry{}})
	ctx := context.Background()
	first, err := f.s.Tile(ctx, 2, 1, 1, true)
	if err != nil {
		t.Fatal(err)
	}
	// Replace the file with an archive whose z2 tile differs.
	replacement := buildTestArchive(t, map[uint64][]byte{
		tid(2, 1, 1): srcTile(t, "legacy-new", fullTile),
	}, testArchiveOptions{compression: pmtiles.Gzip})
	tmp := f.legacy + ".tmp"
	if err := os.WriteFile(tmp, replacement, 0o644); err != nil {
		t.Fatal(err)
	}
	later := time.Unix(1_800_000_100, 0)
	if err := os.Chtimes(tmp, later, later); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, f.legacy); err != nil {
		t.Fatal(err)
	}
	// Within the check interval the old file is still served.
	f.clock.Advance(5 * time.Second)
	if tile, err := f.s.Tile(ctx, 2, 1, 1, true); err != nil || tileSrc(t, tile) != "legacy-z2" {
		t.Fatalf("within interval: %v", err)
	}
	f.clock.Advance(6 * time.Second)
	tile, err := f.s.Tile(ctx, 2, 1, 1, true)
	if err != nil {
		t.Fatal(err)
	}
	if got := tileSrc(t, tile); got != "legacy-new" {
		t.Fatalf("after replacement: src %q", got)
	}
	if tile.Rev == first.Rev || tile.ETag == first.ETag {
		t.Fatalf("replacement kept Rev %q / ETag %s", tile.Rev, tile.ETag)
	}
	if n, _ := f.s.archives.Stats(); n != 1 {
		t.Fatalf("%d archives cached, want only the new legacy archive", n)
	}
	// A truncated file is no basemap.
	if err := os.WriteFile(f.legacy, replacement[:len(replacement)/2], 0o644); err != nil {
		t.Fatal(err)
	}
	f.clock.Advance(11 * time.Second)
	if _, err := f.s.Tile(ctx, 2, 1, 1, true); !errors.Is(err, ErrNoBasemap) {
		t.Fatalf("truncated legacy file: %v, want ErrNoBasemap", err)
	}
}

func TestServer_ConcurrentWithinCacheBounds(t *testing.T) {
	f := newServerFixture(t)
	s := NewServer(ServerConfig{
		Store:             f.store,
		Now:               f.clock.Now,
		ArchiveCacheBytes: 1, // every archive is larger: at most one cached
		Overzoom:          OverzoomOptions{AncestorCacheBytes: 4 << 10, TileCacheBytes: 4 << 10, Slots: 2},
	})
	f.src.install(s, f.clock)
	defer s.Close()
	ctx := context.Background()
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Go(func() {
			for i := range 60 {
				z := uint32(8 + (g+i)%8)
				d := z - 8
				x, y := uint32(132)<<d+uint32(i%3), uint32(88)<<d+uint32(g%3)
				if _, err := s.Tile(ctx, z, x, y, i%2 == 0); err != nil {
					t.Errorf("Tile %d/%d/%d: %v", z, x, y, err)
					return
				}
				if _, err := s.Tile(ctx, uint32(i%7), 0, 0, true); err != nil {
					t.Errorf("Tile %d/0/0: %v", i%7, err)
					return
				}
			}
		})
	}
	wg.Wait()
	if n, b := s.archives.Stats(); n > 1 || b > 1 {
		t.Fatalf("archive cache holds %d archives / %d bytes", n, b)
	}
	_, ab, _, tb := s.overzoom.Stats()
	if ab > 4<<10 || tb > 4<<10 {
		t.Fatalf("overzoom caches hold %d / %d bytes", ab, tb)
	}
}

func TestServer_CloseReleasesArchives(t *testing.T) {
	f := newServerFixture(t)
	if _, err := f.s.Tile(context.Background(), 8, 132, 88, true); err != nil {
		t.Fatal(err)
	}
	if n, _ := f.s.archives.Stats(); n == 0 {
		t.Fatal("no archive cached")
	}
	if err := f.s.Close(); err != nil {
		t.Fatal(err)
	}
	if n, _ := f.s.archives.Stats(); n != 0 {
		t.Fatalf("%d archives cached after Close", n)
	}
}

func TestServer_CancelledRequest(t *testing.T) {
	f := newServerFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := f.s.Tile(ctx, 8, 132, 88, true); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled: %v", err)
	}
	// The cancellation did not poison anything.
	if _, err := f.s.Tile(context.Background(), 8, 132, 88, true); err != nil {
		t.Fatal(err)
	}
}

func TestOutputVersionInRevAndETag(t *testing.T) {
	v := strconv.Itoa(OutputVersion)
	if got := managedRev(17); got != "m17."+v {
		t.Fatalf("managedRev(17) = %q, want m17.%s", got, v)
	}
	sec := time.Unix(1_800_000_000, 0)
	a := LegacyInfo{Size: 100, ModTime: sec.Add(100 * time.Millisecond)}
	b := LegacyInfo{Size: 100, ModTime: sec.Add(200 * time.Millisecond)}
	if a.Rev() == b.Rev() {
		t.Fatalf("files replaced within one second share the revision %q", a.Rev())
	}
	if !strings.HasSuffix(a.Rev(), "."+v) {
		t.Fatalf("legacy revision %q lacks the output version", a.Rev())
	}

	const id = "overview/20261207-1.pmtiles"
	if tileETag(id, 1, 2, true) != versionedTileETag(OutputVersion, id, 1, 2, true) {
		t.Fatal("tileETag does not use the output version")
	}
	if versionedTileETag(OutputVersion, id, 1, 2, true) == versionedTileETag(OutputVersion+1, id, 1, 2, true) {
		t.Fatal("a new output version keeps the ETag")
	}
}

// failingReadStore opens objects of its store whose reads past the first
// byte fail, like a store that went away after the archive was opened.
type failingReadStore struct{ *memStore }

func (s failingReadStore) Open(ctx context.Context, key string) (Object, error) {
	obj, err := s.memStore.Open(ctx, key)
	if err != nil {
		return nil, err
	}
	return failingReadObject{obj}, nil
}

type failingReadObject struct{ Object }

func (o failingReadObject) ReadAtContext(ctx context.Context, p []byte, off int64) (int, error) {
	if off > 0 {
		return 0, errors.New("connection reset")
	}
	return o.Object.ReadAtContext(ctx, p, off)
}

func TestServer_UndecodableTileIsEmpty(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	f := newServerFixture(t)
	ctx := context.Background()
	// Cell archive with an undecodable z7 tile; its z8 tile is fine.
	key := cellKey(testCell, 1).String()
	f.store.set(key, buildTestArchive(t, map[uint64][]byte{
		tid(7, 66, 44):  []byte("not a gzip tile"),
		tid(8, 132, 88): srcTile(t, "cell-z8", fullTile),
	}, testArchiveOptions{compression: pmtiles.Gzip}))

	for _, c := range []struct {
		name    string
		z, x, y uint32
		gzip    bool
	}{
		{"cut from the defective ancestor", 8, 133, 88, true},
		{"deeper cut from the defective ancestor", 10, 533, 354, false},
		{"stored tile decompressed for the client", 7, 66, 44, false},
	} {
		tile, err := f.s.Tile(ctx, c.z, c.x, c.y, c.gzip)
		if err != nil {
			t.Fatalf("%s: %v, want an empty tile", c.name, err)
		}
		if !tile.Empty || tile.Data != nil || tile.ETag == "" || tile.Rev != managedRev(1) {
			t.Fatalf("%s: %+v, want an empty tile with ETag and revision", c.name, tile)
		}
	}
	// A client that takes gzip gets the stored bytes as they are.
	if tile, err := f.s.Tile(ctx, 7, 66, 44, true); err != nil || tile.Empty || string(tile.Data) != "not a gzip tile" {
		t.Fatalf("stored bytes for a gzip client: %+v %v", tile, err)
	}
	// The archive stayed open, and its intact tiles are served.
	if n := f.store.openCount(key); n != 1 {
		t.Fatalf("archive opened %d times, want 1 (no forget)", n)
	}
	if tile, err := f.s.Tile(ctx, 8, 132, 88, true); err != nil || tileSrc(t, tile) != "cell-z8" {
		t.Fatalf("intact tile: %v", err)
	}
	// One log line per archive and minute, without the tile.
	if text := logs.String(); strings.Count(text, "cannot be decoded") != 1 || !strings.Contains(text, key) || strings.Contains(text, "tile=") {
		t.Fatalf("logged %s", text)
	}
}

func TestServer_TileReadFailureIsUnavailable(t *testing.T) {
	f := newServerFixture(t)
	s := NewServer(ServerConfig{Store: failingReadStore{f.store}, Now: f.clock.Now})
	f.src.install(s, f.clock)
	defer s.Close()
	ctx := context.Background()
	for _, c := range []struct {
		name    string
		z, x, y uint32
	}{
		{"stored tile", 8, 132, 88},
		{"cut from an ancestor", 9, 265, 176},
	} {
		_, err := s.Tile(ctx, c.z, c.x, c.y, true)
		if !errors.Is(err, ErrStoreUnavailable) || errors.Is(err, ErrUndecodableTile) {
			t.Fatalf("%s: %v, want ErrStoreUnavailable", c.name, err)
		}
	}
	// The failing archive is forgotten and opened again.
	if n := f.store.openCount(cellKey(testCell, 1).String()); n != 2 {
		t.Fatalf("archive opened %d times, want 2", n)
	}
}
