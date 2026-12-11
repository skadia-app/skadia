package offlinemap

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/offlinemap/pmtiles"
)

// testArchiveOptions shapes a synthetic archive written by buildTestArchive.
type testArchiveOptions struct {
	leafSize      int // entries per leaf directory; 0 keeps every entry in the root
	metadata      map[string]any
	metadataAtEnd bool // place the metadata after the tile data (outside the first block)
	compression   pmtiles.Compression
	runs          map[uint64]uint32 // run length per tile id (default 1)
}

// buildTestArchive writes an archive holding tiles (by tile id) laid out as
// header, root, metadata, leaves, tile data.
func buildTestArchive(t testing.TB, tiles map[uint64][]byte, o testArchiveOptions) []byte {
	t.Helper()
	if o.compression == 0 {
		o.compression = pmtiles.NoCompression
	}
	ids := make([]uint64, 0, len(tiles))
	for id := range tiles {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	var data bytes.Buffer
	entries := make([]pmtiles.EntryV3, 0, len(ids))
	minZ, maxZ := uint8(255), uint8(0)
	for _, id := range ids {
		run := uint32(1)
		if r, ok := o.runs[id]; ok {
			run = r
		}
		entries = append(entries, pmtiles.EntryV3{TileID: id, Offset: uint64(data.Len()), Length: uint32(len(tiles[id])), RunLength: run})
		data.Write(tiles[id])
		z, _, _ := pmtiles.IDToZxy(id)
		minZ, maxZ = min(minZ, z), max(maxZ, z)
		if run > 1 {
			z, _, _ := pmtiles.IDToZxy(id + uint64(run) - 1)
			maxZ = max(maxZ, z)
		}
	}
	if len(ids) == 0 {
		minZ = 0
	}
	var root, leaves []byte
	var err error
	if o.leafSize > 0 {
		var rootEntries []pmtiles.EntryV3
		for i := 0; i < len(entries); i += o.leafSize {
			chunk := entries[i:min(i+o.leafSize, len(entries))]
			b, err := pmtiles.SerializeEntries(chunk, o.compression)
			if err != nil {
				t.Fatal(err)
			}
			rootEntries = append(rootEntries, pmtiles.EntryV3{TileID: chunk[0].TileID, Offset: uint64(len(leaves)), Length: uint32(len(b))})
			leaves = append(leaves, b...)
		}
		root, err = pmtiles.SerializeEntries(rootEntries, o.compression)
	} else {
		root, err = pmtiles.SerializeEntries(entries, o.compression)
	}
	if err != nil {
		t.Fatal(err)
	}
	md := o.metadata
	if md == nil {
		md = map[string]any{"name": "test"}
	}
	meta, err := pmtiles.SerializeMetadata(md, o.compression)
	if err != nil {
		t.Fatal(err)
	}
	h := pmtiles.HeaderV3{
		SpecVersion:         3,
		InternalCompression: o.compression,
		TileCompression:     pmtiles.Gzip,
		TileType:            pmtiles.Mvt,
		MinZoom:             minZ,
		MaxZoom:             maxZ,
		AddressedTilesCount: uint64(len(entries)),
		TileEntriesCount:    uint64(len(entries)),
		TileContentsCount:   uint64(len(entries)),
	}
	off := uint64(pmtiles.HeaderV3LenBytes)
	h.RootOffset, h.RootLength = off, uint64(len(root))
	off += h.RootLength
	if !o.metadataAtEnd {
		h.MetadataOffset, h.MetadataLength = off, uint64(len(meta))
		off += h.MetadataLength
	}
	h.LeafDirectoryOffset, h.LeafDirectoryLength = off, uint64(len(leaves))
	off += h.LeafDirectoryLength
	h.TileDataOffset, h.TileDataLength = off, uint64(data.Len())
	off += h.TileDataLength
	if o.metadataAtEnd {
		h.MetadataOffset, h.MetadataLength = off, uint64(len(meta))
	}
	var out bytes.Buffer
	out.Write(pmtiles.SerializeHeader(h))
	out.Write(root)
	if !o.metadataAtEnd {
		out.Write(meta)
	}
	out.Write(leaves)
	out.Write(data.Bytes())
	if o.metadataAtEnd {
		out.Write(meta)
	}
	return out.Bytes()
}

// tileBody returns distinct bytes for a tile id.
func tileBody(id uint64) []byte { return fmt.Appendf(nil, "tile-%d", id) }

// zoomTiles returns every tile of zoom z inside the tile (pz, px, py).
func zoomTiles(z, pz uint8, px, py uint32) map[uint64][]byte {
	out := map[uint64][]byte{}
	d := z - pz
	for x := px << d; x < (px+1)<<d; x++ {
		for y := py << d; y < (py+1)<<d; y++ {
			id := pmtiles.ZxyToID(z, x, y)
			out[id] = tileBody(id)
		}
	}
	return out
}

// memObject is an in-memory Object that counts its reads.
type memObject struct {
	data   []byte
	reads  atomic.Int64
	closed atomic.Bool
	mu     sync.Mutex
	ranges [][2]int64
}

func newMemObject(b []byte) *memObject { return &memObject{data: b} }

func (o *memObject) Size() int64 { return int64(len(o.data)) }

func (o *memObject) Close() error {
	o.closed.Store(true)
	return nil
}

func (o *memObject) ReadAt(p []byte, off int64) (int, error) {
	return o.ReadAtContext(context.Background(), p, off)
}

func (o *memObject) ReadAtContext(ctx context.Context, p []byte, off int64) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if o.closed.Load() {
		return 0, errors.New("read after close")
	}
	o.reads.Add(1)
	o.mu.Lock()
	o.ranges = append(o.ranges, [2]int64{off, int64(len(p))})
	o.mu.Unlock()
	if off >= int64(len(o.data)) {
		return 0, io.EOF
	}
	n := copy(p, o.data[off:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func openTestArchive(t *testing.T, b []byte) (*Archive, *memObject) {
	t.Helper()
	obj := newMemObject(b)
	a, err := OpenArchive(context.Background(), "test", obj)
	if err != nil {
		t.Fatalf("OpenArchive: %v", err)
	}
	return a, obj
}

func TestOpenArchive_RootOnly(t *testing.T) {
	tiles := zoomTiles(3, 0, 0, 0)
	b := buildTestArchive(t, tiles, testArchiveOptions{metadata: map[string]any{"name": "x", "vector_layers": []any{}}})
	a, obj := openTestArchive(t, b)
	if n := obj.reads.Load(); n != 1 {
		t.Fatalf("open used %d reads, want 1", n)
	}
	if a.Header().MaxZoom != 3 || a.Header().TileType != pmtiles.Mvt {
		t.Fatalf("header = %+v", a.Header())
	}
	if string(a.Metadata().Name) != `"x"` {
		t.Fatalf("metadata = %v", a.Metadata())
	}
	for id, want := range tiles {
		got, ok, err := a.Tile(context.Background(), id, nil)
		if err != nil || !ok || !bytes.Equal(got, want) {
			t.Fatalf("tile %d = %q, %v, %v", id, got, ok, err)
		}
	}
	if _, ok, err := a.Tile(context.Background(), pmtiles.ZxyToID(4, 0, 0), nil); ok || err != nil {
		t.Fatalf("missing tile: ok=%v err=%v", ok, err)
	}
}

func TestOpenArchive_MetadataOutsideFirstBlock(t *testing.T) {
	tiles := map[uint64][]byte{0: bytes.Repeat([]byte{1}, 20000)}
	b := buildTestArchive(t, tiles, testArchiveOptions{metadataAtEnd: true, metadata: map[string]any{"attribution": "a"}})
	a, obj := openTestArchive(t, b)
	if n := obj.reads.Load(); n != 2 {
		t.Fatalf("open used %d reads, want 2", n)
	}
	if string(a.Metadata().Attribution) != `"a"` {
		t.Fatalf("metadata = %v", a.Metadata())
	}
}

// headCachingObject is a memObject that reports a kept first block, like
// the bucket store's objects.
type headCachingObject struct {
	*memObject
	cached int64
}

func (o headCachingObject) CachedBytes() int64 { return o.cached }

func TestOpenArchive_CountsHeldBytes(t *testing.T) {
	big := strings.Repeat("x", 50_000)
	md := map[string]any{
		"name":          "n",
		"vector_layers": []any{map[string]any{"id": "roads"}},
		"attribution":   nil,
		"tilestats":     big, // not passed on, so not kept
	}
	b := buildTestArchive(t, zoomTiles(2, 0, 0, 0), testArchiveOptions{metadata: md})

	a, err := OpenArchive(context.Background(), "plain", newMemObject(b))
	if err != nil {
		t.Fatal(err)
	}
	m := a.Metadata()
	if string(m.Name) != `"n"` || string(m.VectorLayers) != `[{"id":"roads"}]` || m.Attribution != nil || m.Description != nil {
		t.Fatalf("metadata = %+v", m)
	}
	want := int64(archiveOverheadBytes) + int64(len(a.root))*entryBytes + int64(len(`"n"`)+len(`[{"id":"roads"}]`))
	if a.size != want {
		t.Fatalf("size = %d, want %d (the unused metadata must not count)", a.size, want)
	}

	held, err := OpenArchive(context.Background(), "head", headCachingObject{memObject: newMemObject(b), cached: 16 << 10})
	if err != nil {
		t.Fatal(err)
	}
	if held.size != want+16<<10 {
		t.Fatalf("size with a kept first block = %d, want %d", held.size, want+16<<10)
	}
}

func TestDecodeArchiveMetadata(t *testing.T) {
	big := []byte(`{"name":"a","version":"4.1","attribution":null,"other":"` + strings.Repeat("y", 1000) + `"}`)
	m, err := decodeArchiveMetadata(big)
	if err != nil {
		t.Fatal(err)
	}
	if string(m.Name) != `"a"` || string(m.Version) != `"4.1"` || m.Attribution != nil {
		t.Fatalf("metadata = %+v", m)
	}
	// The kept fields are copies: the document can go.
	for i := range big {
		big[i] = 'z'
	}
	if string(m.Name) != `"a"` {
		t.Fatalf("kept field shares the document: %s", m.Name)
	}
	for _, bad := range []string{`[]`, `"x"`, `{"name":`, `{"name":"a"} trailing`} {
		if _, err := decodeArchiveMetadata([]byte(bad)); err == nil {
			t.Errorf("metadata %q accepted", bad)
		}
	}
	if m, err := decodeArchiveMetadata([]byte(`null`)); err != nil || m.bytes() != 0 {
		t.Fatalf("null metadata: %+v %v", m, err)
	}
}

func TestArchive_LeafDirectoriesAndRuns(t *testing.T) {
	for _, comp := range []pmtiles.Compression{pmtiles.NoCompression, pmtiles.Gzip} {
		t.Run(fmt.Sprint(comp), func(t *testing.T) {
			tiles := zoomTiles(5, 0, 0, 0) // 1024 tiles
			// One run: the tile after the first of zoom 5 repeats 3 times.
			first := pmtiles.ZxyToID(5, 0, 0)
			delete(tiles, first+1)
			delete(tiles, first+2)
			b := buildTestArchive(t, tiles, testArchiveOptions{leafSize: 100, compression: comp, runs: map[uint64]uint32{first: 3}})
			a, obj := openTestArchive(t, b)
			dirs := NewDirCache(0)
			for id, want := range tiles {
				got, ok, err := a.Tile(context.Background(), id, dirs)
				if err != nil || !ok || !bytes.Equal(got, want) {
					t.Fatalf("tile %d = %q, %v, %v", id, got, ok, err)
				}
			}
			for _, id := range []uint64{first + 1, first + 2} {
				got, ok, err := a.Tile(context.Background(), id, dirs)
				if err != nil || !ok || !bytes.Equal(got, tiles[first]) {
					t.Fatalf("run tile %d = %q, %v, %v", id, got, ok, err)
				}
			}
			// Leaf directories are read once each: 11 leaves for 1022 entries.
			n, _ := dirs.Stats()
			if n != 11 {
				t.Fatalf("cached leaves = %d, want 11", n)
			}
			before := obj.reads.Load()
			for id := range tiles {
				if _, _, err := a.Tile(context.Background(), id, dirs); err != nil {
					t.Fatal(err)
				}
			}
			if got := obj.reads.Load() - before; got != int64(len(tiles)) {
				t.Fatalf("second pass used %d reads for %d tiles; want one read per tile", got, len(tiles))
			}
		})
	}
}

func TestArchive_Resolve(t *testing.T) {
	tiles := map[uint64][]byte{}
	maps := []map[uint64][]byte{zoomTiles(0, 0, 0, 0), zoomTiles(2, 0, 0, 0), {pmtiles.ZxyToID(4, 5, 6): []byte("z4")}}
	for _, m := range maps {
		for k, v := range m {
			tiles[k] = v
		}
	}
	a, _ := openTestArchive(t, buildTestArchive(t, tiles, testArchiveOptions{}))
	ctx := context.Background()
	cases := []struct {
		z       uint8
		x, y    uint32
		minZoom uint8
		wantZ   uint8
		found   bool
	}{
		{4, 5, 6, 0, 4, true},           // the tile itself
		{9, 5 << 5, 6 << 5, 0, 4, true}, // below the z4 tile
		{4, 5, 7, 0, 2, true},           // sibling missing → z2 ancestor
		{4, 5, 7, 3, 0, false},          // ancestors below minZoom are not used
		{15, 100, 100, 0, 2, true},
		{1, 0, 1, 0, 0, true}, // z1 missing → z0
	}
	for _, c := range cases {
		ref, ok, err := a.Resolve(ctx, c.z, c.x, c.y, c.minZoom, nil)
		if err != nil || ok != c.found || (ok && ref.Z != c.wantZ) {
			t.Fatalf("Resolve(%d/%d/%d, min %d) = %+v, %v, %v", c.z, c.x, c.y, c.minZoom, ref, ok, err)
		}
		if ok {
			shift := c.z - ref.Z
			if ref.X != c.x>>shift || ref.Y != c.y>>shift {
				t.Fatalf("ancestor coords %+v for %d/%d/%d", ref, c.z, c.x, c.y)
			}
		}
	}
}

func TestOpenArchive_Corrupt(t *testing.T) {
	good := buildTestArchive(t, zoomTiles(2, 0, 0, 0), testArchiveOptions{})
	mutate := func(f func(h *pmtiles.HeaderV3)) []byte {
		h, err := pmtiles.DeserializeHeader(good)
		if err != nil {
			t.Fatal(err)
		}
		f(&h)
		b := append([]byte(nil), good...)
		copy(b, pmtiles.SerializeHeader(h))
		return b
	}
	cases := map[string][]byte{
		"empty":            {},
		"short":            good[:100],
		"truncated":        good[:len(good)-3],
		"bad magic":        append([]byte("PMTilez"), good[7:]...),
		"version 2":        append(append([]byte("PMTiles"), 2), good[8:]...),
		"root outside":     mutate(func(h *pmtiles.HeaderV3) { h.RootLength = 1 << 40 }),
		"root overflow":    mutate(func(h *pmtiles.HeaderV3) { h.RootOffset = ^uint64(0) - 2 }),
		"no root":          mutate(func(h *pmtiles.HeaderV3) { h.RootLength = 0 }),
		"metadata outside": mutate(func(h *pmtiles.HeaderV3) { h.MetadataOffset = uint64(len(good)) }),
		"bad root bytes":   mutate(func(h *pmtiles.HeaderV3) { h.InternalCompression = pmtiles.Gzip }),
	}
	for name, b := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := OpenArchive(context.Background(), "x", newMemObject(b))
			if err == nil {
				t.Fatal("want an error")
			}
		})
	}
}

func TestArchive_CorruptEntries(t *testing.T) {
	tiles := zoomTiles(5, 0, 0, 0)
	b := buildTestArchive(t, tiles, testArchiveOptions{leafSize: 100})
	h, _ := pmtiles.DeserializeHeader(b)
	// Shrink the leaf section so the last leaves point outside it.
	h.LeafDirectoryLength /= 2
	bad := append([]byte(nil), b...)
	copy(bad, pmtiles.SerializeHeader(h))
	a, _ := openTestArchive(t, bad)
	var sawErr bool
	for id := range tiles {
		if _, _, err := a.Tile(context.Background(), id, nil); err != nil {
			if !errors.Is(err, ErrInvalidArchive) {
				t.Fatalf("err = %v, want ErrInvalidArchive", err)
			}
			sawErr = true
		}
	}
	if !sawErr {
		t.Fatal("leaf outside its section went unnoticed")
	}
	// Tile data shorter than an entry claims.
	b2 := buildTestArchive(t, zoomTiles(2, 0, 0, 0), testArchiveOptions{})
	h2, _ := pmtiles.DeserializeHeader(b2)
	h2.TileDataLength = 3
	bad2 := append([]byte(nil), b2...)
	copy(bad2, pmtiles.SerializeHeader(h2))
	a2, _ := openTestArchive(t, bad2)
	if _, _, err := a2.Tile(context.Background(), pmtiles.ZxyToID(2, 3, 3), nil); !errors.Is(err, ErrInvalidArchive) {
		t.Fatalf("tile outside data: err = %v", err)
	}
}

func FuzzOpenArchive(f *testing.F) {
	f.Add(buildTestArchive(f, zoomTiles(2, 0, 0, 0), testArchiveOptions{}))
	f.Add(buildTestArchive(f, zoomTiles(4, 0, 0, 0), testArchiveOptions{leafSize: 50, compression: pmtiles.Gzip}))
	f.Fuzz(func(t *testing.T, b []byte) {
		a, err := OpenArchive(context.Background(), "f", newMemObject(b))
		if err != nil {
			return
		}
		for z := range uint8(5) {
			_, _, _ = a.Resolve(context.Background(), z, 0, 0, 0, NewDirCache(1<<20))
		}
	})
}

func TestDirCache_StaysWithinBound(t *testing.T) {
	tiles := zoomTiles(6, 0, 0, 0) // 4096 tiles
	b := buildTestArchive(t, tiles, testArchiveOptions{leafSize: 64})
	a, _ := openTestArchive(t, b)
	// Each leaf of 64 entries counts 64 + 64*24 bytes; allow three.
	limit := int64(3 * (64 + 64*entryBytes))
	dirs := NewDirCache(limit)
	for id, want := range tiles {
		got, ok, err := a.Tile(context.Background(), id, dirs)
		if err != nil || !ok || !bytes.Equal(got, want) {
			t.Fatalf("tile %d: %v %v", id, ok, err)
		}
		if _, n := dirs.Stats(); n > limit {
			t.Fatalf("dir cache holds %d bytes > %d", n, limit)
		}
	}
}

func TestArchiveCache_ReusesAndBounds(t *testing.T) {
	b := buildTestArchive(t, zoomTiles(2, 0, 0, 0), testArchiveOptions{})
	var opens atomic.Int32
	objs := map[string]*memObject{}
	var mu sync.Mutex
	open := func(id string) func(context.Context) (Object, error) {
		return func(context.Context) (Object, error) {
			opens.Add(1)
			o := newMemObject(b)
			mu.Lock()
			objs[id] = o
			mu.Unlock()
			return o, nil
		}
	}
	probe, _ := openTestArchive(t, b)
	// Room for two archives.
	c := NewArchiveCache(2*probe.size + probe.size/2)
	ctx := context.Background()
	for range 3 {
		a, release, err := c.Acquire(ctx, "a", open("a"))
		if err != nil || a.ID() != "a" {
			t.Fatalf("acquire: %v", err)
		}
		release()
		release() // idempotent
	}
	if n := opens.Load(); n != 1 {
		t.Fatalf("opens = %d, want 1", n)
	}
	// Hold "a" while it is evicted: it must stay readable until released.
	a, releaseA, err := c.Acquire(ctx, "a", open("a"))
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"b", "c", "d"} {
		_, r, err := c.Acquire(ctx, id, open(id))
		if err != nil {
			t.Fatal(err)
		}
		r()
		if _, n := c.Stats(); n > 2*probe.size+probe.size/2 {
			t.Fatalf("archive cache holds %d bytes", n)
		}
	}
	if objs["a"].closed.Load() {
		t.Fatal("evicted archive closed while in use")
	}
	if _, ok, err := a.Tile(ctx, 0, nil); err != nil || ok {
		// tile 0 (z0) is not in a z2-only archive; the read must still work.
		t.Fatalf("read of evicted archive: %v %v", ok, err)
	}
	if _, ok, err := a.Tile(ctx, pmtiles.ZxyToID(2, 1, 1), nil); err != nil || !ok {
		t.Fatalf("read of evicted archive: %v %v", ok, err)
	}
	releaseA()
	if !objs["a"].closed.Load() {
		t.Fatal("evicted archive not closed after its last release")
	}
	if !objs["b"].closed.Load() {
		t.Fatal("evicted idle archive not closed")
	}
	if objs["d"].closed.Load() {
		t.Fatal("cached archive closed")
	}
}

func TestArchiveCache_ConcurrentAcquire(t *testing.T) {
	b := buildTestArchive(t, zoomTiles(3, 0, 0, 0), testArchiveOptions{leafSize: 16})
	probe, _ := openTestArchive(t, b)
	c := NewArchiveCache(3 * probe.size) // smaller than the working set: constant churn
	dirs := NewDirCache(4 << 10)
	var opens atomic.Int32
	var objsMu sync.Mutex
	var objs []*memObject
	ctx := context.Background()
	var wg sync.WaitGroup
	for w := range 16 {
		wg.Go(func() {
			for i := range 200 {
				id := fmt.Sprintf("k%d", (w+i)%6)
				a, release, err := c.Acquire(ctx, id, func(context.Context) (Object, error) {
					opens.Add(1)
					o := newMemObject(b)
					objsMu.Lock()
					objs = append(objs, o)
					objsMu.Unlock()
					return o, nil
				})
				if err != nil {
					t.Error(err)
					return
				}
				tid := pmtiles.ZxyToID(3, uint32(i%8), uint32(w%8))
				got, ok, err := a.Tile(ctx, tid, dirs)
				if err != nil || !ok || !bytes.Equal(got, tileBody(tid)) {
					t.Errorf("tile %d: %v %v", tid, ok, err)
				}
				release()
			}
		})
	}
	wg.Wait()
	if _, n := c.Stats(); n > 3*probe.size {
		t.Fatalf("archive cache holds %d bytes", n)
	}
	// Every archive that left the cache was closed; the cached ones not.
	cached, _ := c.Stats()
	open := 0
	for _, o := range objs {
		if !o.closed.Load() {
			open++
		}
	}
	if open != cached {
		t.Fatalf("%d objects open, %d archives cached (opens %d)", open, cached, opens.Load())
	}
}

func TestArchiveCache_OpenError(t *testing.T) {
	c := NewArchiveCache(0)
	if _, _, err := c.Acquire(context.Background(), "x", func(context.Context) (Object, error) { return nil, ErrNotFound }); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
	bad := newMemObject([]byte("not an archive at all, but long enough to hold a header of one hundred and twenty-seven bytes......................."))
	if _, _, err := c.Acquire(context.Background(), "y", func(context.Context) (Object, error) { return bad, nil }); !errors.Is(err, ErrInvalidArchive) {
		t.Fatalf("err = %v", err)
	}
	if !bad.closed.Load() {
		t.Fatal("object of an invalid archive not closed")
	}
}
