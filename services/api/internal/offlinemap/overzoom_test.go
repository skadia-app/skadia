package offlinemap

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/paulmach/orb"
	"github.com/paulmach/orb/encoding/mvt"
	"github.com/paulmach/orb/geojson"

	"github.com/skadia-app/skadia/services/api/internal/offlinemap/pmtiles"
)

// mvtTile encodes layers of features given in tile coordinates (extent 4096).
func mvtTile(t testing.TB, gz bool, layers map[string][]*geojson.Feature) []byte {
	t.Helper()
	var ls mvt.Layers
	for _, name := range []string{"roads", "water", "places", "empty"} {
		fs, ok := layers[name]
		if !ok {
			continue
		}
		ls = append(ls, &mvt.Layer{Name: name, Version: 2, Extent: mvt.DefaultExtent, Features: fs})
	}
	var b []byte
	var err error
	if gz {
		b, err = mvt.MarshalGzipped(ls)
	} else {
		b, err = mvt.Marshal(ls)
	}
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func feature(id uint64, g orb.Geometry, props map[string]any) *geojson.Feature {
	f := geojson.NewFeature(g)
	f.ID = id
	f.Properties = props
	return f
}

func decodeResult(t *testing.T, r OverzoomResult) map[string]*mvt.Layer {
	t.Helper()
	if r.Empty {
		t.Fatal("unexpected empty result")
	}
	var ls mvt.Layers
	var err error
	if r.Gzip {
		ls, err = mvt.UnmarshalGzipped(r.Data)
	} else {
		ls, err = mvt.Unmarshal(r.Data)
	}
	if err != nil {
		t.Fatalf("result does not decode: %v", err)
	}
	out := map[string]*mvt.Layer{}
	for _, l := range ls {
		out[l.Name] = l
	}
	return out
}

func zxy(z uint8, x, y uint32) pmtiles.Zxy { return pmtiles.Zxy{Z: z, X: x, Y: y} }

func TestCheckTile(t *testing.T) {
	ok := [][3]uint32{{0, 0, 0}, {15, 32767, 32767}, {7, 127, 0}}
	for _, c := range ok {
		if err := CheckTile(c[0], c[1], c[2]); err != nil {
			t.Fatalf("%v: %v", c, err)
		}
	}
	bad := [][3]uint32{{16, 0, 0}, {0, 1, 0}, {0, 0, 1}, {7, 128, 0}, {15, 0, 32768}, {40, 0, 0}}
	for _, c := range bad {
		if err := CheckTile(c[0], c[1], c[2]); !errors.Is(err, ErrOutOfRange) {
			t.Fatalf("%v: %v", c, err)
		}
	}
}

func TestOverzoomBytes_Geometry(t *testing.T) {
	// Ancestor 10/500/300; target 11/1001/600 is its top-right quarter
	// (x offset 1 → ancestor x 2048..4096, y offset 0 → ancestor y 0..2048).
	anc, target := zxy(10, 500, 300), zxy(11, 1001, 600)
	props := map[string]any{"kind": "path", "name": "Synthetic Way", "rank": 3.0}
	data := mvtTile(t, true, map[string][]*geojson.Feature{
		"roads": {
			// Horizontal line across the whole ancestor at y=1000.
			feature(42, orb.LineString{{0, 1000}, {4096, 1000}}, props),
		},
		"water": {
			// Square covering the whole ancestor and beyond.
			feature(7, orb.Polygon{{{-100, -100}, {4196, -100}, {4196, 4196}, {-100, 4196}, {-100, -100}}}, map[string]any{"kind": "lake"}),
		},
		"places": {
			feature(1, orb.Point{3000, 500}, map[string]any{"name": "inside"}),
			feature(2, orb.Point{100, 100}, map[string]any{"name": "outside"}),
			feature(3, orb.Point{2040, 1000}, map[string]any{"name": "in buffer"}), // → x = 4080-4096 = -16
		},
	})
	for _, gz := range []bool{true, false} {
		res, err := OverzoomBytes(data, pmtiles.Gzip, anc, target, gz)
		if err != nil {
			t.Fatal(err)
		}
		if res.Gzip != gz {
			t.Fatalf("gzip flag = %v", res.Gzip)
		}
		if gz && (len(res.Data) < 2 || res.Data[0] != 0x1f || res.Data[1] != 0x8b) {
			t.Fatal("gzip output is not gzip")
		}
		layers := decodeResult(t, res)

		road := layers["roads"].Features
		if len(road) != 1 {
			t.Fatalf("roads = %d features", len(road))
		}
		if road[0].ID != float64(42) || road[0].Properties["name"] != "Synthetic Way" || road[0].Properties["rank"] != 3.0 {
			t.Fatalf("road id/properties lost: %v %v", road[0].ID, road[0].Properties)
		}
		ls, ok := road[0].Geometry.(orb.LineString)
		if !ok {
			t.Fatalf("road geometry %T", road[0].Geometry)
		}
		// y = 1000*2 = 2000; x from -4096 clipped to the buffer edge -64,
		// the end at ancestor x 4096 maps to 2*4096-4096 = 4096.
		want := orb.LineString{{-64, 2000}, {4096, 2000}}
		if !lineEqual(ls, want) {
			t.Fatalf("road = %v, want %v", ls, want)
		}

		water := layers["water"].Features
		if len(water) != 1 {
			t.Fatalf("water = %d", len(water))
		}
		poly, ok := water[0].Geometry.(orb.Polygon)
		if !ok || len(poly) != 1 {
			t.Fatalf("water geometry %#v", water[0].Geometry)
		}
		if b := poly.Bound(); b.Min != (orb.Point{-64, -64}) || b.Max != (orb.Point{4160, 4160}) {
			t.Fatalf("covering polygon bound = %v", b)
		}
		if a := math.Abs(ringArea2(poly[0])) / 2; a != 4224*4224 {
			t.Fatalf("covering polygon area = %v", a)
		}

		places := layers["places"].Features
		names := map[string]orb.Point{}
		for _, f := range places {
			names[f.Properties["name"].(string)] = f.Geometry.(orb.Point)
		}
		if _, ok := names["outside"]; ok {
			t.Fatal("point outside the target kept")
		}
		if p := names["inside"]; p != (orb.Point{3000*2 - 4096, 1000}) {
			t.Fatalf("inside point = %v", p)
		}
		if p := names["in buffer"]; p != (orb.Point{-16, 2000}) {
			t.Fatalf("buffer point = %v", p)
		}
	}
}

func lineEqual(a, b orb.LineString) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// Exactness over many levels: the overview's z0 tile overzoomed to z15 at
// the top-left corner of the world (the pole row) places points exactly.
func TestOverzoomBytes_DeepAndPoleRow(t *testing.T) {
	// A point at ancestor (1, 1) lands at (1*2^15 - 0, ...) in target 15/0/0
	// = (32768, 32768): outside. A point at (0, 0) lands at (0, 0).
	data := mvtTile(t, false, map[string][]*geojson.Feature{
		"places": {
			feature(1, orb.Point{0, 0}, map[string]any{"name": "corner"}),
			feature(2, orb.Point{1, 1}, map[string]any{"name": "far"}),
		},
		"roads": {
			// Diagonal through the corner tile: from (0,0) to (1,1) in z0
			// coordinates spans 32768 target units.
			feature(3, orb.LineString{{0, 0}, {1, 1}}, nil),
		},
	})
	res, err := OverzoomBytes(data, pmtiles.NoCompression, zxy(0, 0, 0), zxy(15, 0, 0), false)
	if err != nil {
		t.Fatal(err)
	}
	layers := decodeResult(t, res)
	if n := len(layers["places"].Features); n != 1 || layers["places"].Features[0].Geometry.(orb.Point) != (orb.Point{0, 0}) {
		t.Fatalf("places = %v", layers["places"].Features)
	}
	ls := layers["roads"].Features[0].Geometry.(orb.LineString)
	if !lineEqual(ls, orb.LineString{{0, 0}, {4160, 4160}}) {
		t.Fatalf("diagonal = %v", ls)
	}
	// Bottom-right corner of the world (the southern pole row).
	res, err = OverzoomBytes(data, pmtiles.NoCompression, zxy(0, 0, 0), zxy(15, 32767, 32767), false)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Empty {
		t.Fatalf("far corner should be empty: %v", decodeResult(t, res))
	}
}

func TestOverzoomBytes_EmptyAndDegenerate(t *testing.T) {
	data := mvtTile(t, true, map[string][]*geojson.Feature{
		"roads": {feature(1, orb.LineString{{0, 0}, {100, 0}}, nil)},
		// A thin polygon that touches the target only along the buffer edge
		// collapses to no area.
		"water": {feature(2, orb.Polygon{{{0, 0}, {2016, 0}, {2016, 4096}, {0, 4096}, {0, 0}}}, nil)},
	})
	// Target 1/1/1 of ancestor 0/0/0 covers ancestor x, y 2048..4096; the
	// buffer reaches down to 2016 (64/2).
	res, err := OverzoomBytes(data, pmtiles.Gzip, zxy(0, 0, 0), zxy(1, 1, 1), true)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Empty || res.Data != nil {
		t.Fatalf("want empty, got %+v", res)
	}
}

func TestOverzoomBytes_HoleAndMultiPolygon(t *testing.T) {
	// The decoder starts a new polygon at every counter-clockwise ring and
	// treats clockwise rings as holes.
	outer := orb.Ring{{0, 0}, {4096, 0}, {4096, 4096}, {0, 4096}, {0, 0}}
	hole := orb.Ring{{2100, 100}, {2100, 300}, {2300, 300}, {2300, 100}, {2100, 100}}
	if outer.Orientation() != orb.CCW {
		t.Fatal("fixture: outer ring must be counter-clockwise")
	}
	if outer.Orientation() == hole.Orientation() {
		t.Fatal("fixture: hole must wind opposite to the outer ring")
	}
	data := mvtTile(t, false, map[string][]*geojson.Feature{
		"water": {feature(9, orb.MultiPolygon{{outer, hole}, {{{100, 3000}, {200, 3000}, {200, 3100}, {100, 3100}, {100, 3000}}}}, nil)},
	})
	res, err := OverzoomBytes(data, pmtiles.NoCompression, zxy(5, 3, 4), zxy(6, 7, 8), false)
	if err != nil {
		t.Fatal(err)
	}
	water := decodeResult(t, res)["water"].Features
	if len(water) != 1 {
		t.Fatalf("water = %d", len(water))
	}
	// The second polygon lies in the left half and is gone; the hole stays.
	poly, ok := water[0].Geometry.(orb.Polygon)
	if !ok || len(poly) != 2 {
		t.Fatalf("water = %#v", water[0].Geometry)
	}
	if poly[0].Orientation() == poly[1].Orientation() {
		t.Fatal("hole orientation lost")
	}
	if b := poly[1].Bound(); b.Min != (orb.Point{2*2100 - 4096, 200}) || b.Max != (orb.Point{2*2300 - 4096, 600}) {
		t.Fatalf("hole bound = %v", b)
	}
}

func TestOverzoomBytes_Errors(t *testing.T) {
	data := mvtTile(t, false, map[string][]*geojson.Feature{"roads": {feature(1, orb.LineString{{0, 0}, {10, 10}}, nil)}})
	if _, err := OverzoomBytes(data, pmtiles.NoCompression, zxy(5, 1, 1), zxy(6, 0, 0), false); err == nil {
		t.Fatal("non-descendant accepted")
	}
	if _, err := OverzoomBytes(data, pmtiles.NoCompression, zxy(6, 0, 0), zxy(5, 0, 0), false); err == nil {
		t.Fatal("target above the ancestor accepted")
	}
	if _, err := OverzoomBytes(data, pmtiles.NoCompression, zxy(15, 0, 0), zxy(16, 0, 0), false); !errors.Is(err, ErrOutOfRange) {
		t.Fatalf("z16: %v", err)
	}
	// An unsupported compression is a property of the archive, not of one
	// tile.
	if _, err := OverzoomBytes(data, pmtiles.Brotli, zxy(5, 0, 0), zxy(6, 0, 0), false); !errors.Is(err, pmtiles.ErrUnsupportedCompression) || errors.Is(err, ErrUndecodableTile) {
		t.Fatalf("brotli: %v", err)
	}
	if _, err := OverzoomBytes(data, pmtiles.Gzip, zxy(5, 0, 0), zxy(6, 0, 0), false); !errors.Is(err, ErrUndecodableTile) {
		t.Fatalf("raw bytes declared gzip: %v, want ErrUndecodableTile", err)
	}
	if _, err := OverzoomBytes([]byte{0xff, 0xff, 0xff}, pmtiles.NoCompression, zxy(5, 0, 0), zxy(6, 0, 0), false); !errors.Is(err, ErrUndecodableTile) {
		t.Fatalf("garbage: %v, want ErrUndecodableTile", err)
	}
}

func FuzzOverzoomBytes(f *testing.F) {
	f.Add(mvtTile(f, false, map[string][]*geojson.Feature{"roads": {feature(1, orb.LineString{{0, 0}, {4096, 4096}}, map[string]any{"a": "b"})}}), uint8(3), uint32(5), uint32(2))
	f.Fuzz(func(t *testing.T, data []byte, dz uint8, x, y uint32) {
		dz = dz%10 + 1
		n := uint32(1) << dz
		_, _ = OverzoomBytes(data, pmtiles.NoCompression, zxy(5, 3, 3), zxy(5+dz, 3*n+x%n, 3*n+y%n), false)
	})
}

// gunzip is a test helper for comparing gzip and raw results.
func gunzip(t *testing.T, b []byte) []byte {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestOverzoomBytes_Deterministic(t *testing.T) {
	data := mvtTile(t, true, map[string][]*geojson.Feature{
		"roads": {feature(1, orb.LineString{{0, 0}, {4096, 4096}}, map[string]any{"z": 1.0, "a": "x", "m": true})},
	})
	a, err := OverzoomBytes(data, pmtiles.Gzip, zxy(8, 1, 1), zxy(10, 5, 5), true)
	if err != nil {
		t.Fatal(err)
	}
	for range 5 {
		b, _ := OverzoomBytes(data, pmtiles.Gzip, zxy(8, 1, 1), zxy(10, 5, 5), true)
		if !bytes.Equal(a.Data, b.Data) {
			t.Fatal("overzoom output is not deterministic")
		}
	}
	raw, _ := OverzoomBytes(data, pmtiles.Gzip, zxy(8, 1, 1), zxy(10, 5, 5), false)
	if !bytes.Equal(gunzip(t, a.Data), raw.Data) {
		t.Fatal("gzip and raw representations differ")
	}
}

func TestOverzoomer_FromArchiveAndCaches(t *testing.T) {
	anc := zxy(7, 66, 44)
	ancID := pmtiles.ZxyToID(anc.Z, anc.X, anc.Y)
	tileData := mvtTile(t, true, map[string][]*geojson.Feature{
		"roads": {feature(5, orb.LineString{{0, 2048}, {4096, 2048}}, map[string]any{"kind": "track"})},
	})
	archive := buildTestArchive(t, map[uint64][]byte{ancID: tileData}, testArchiveOptions{})
	obj := newMemObject(archive)
	a, err := OpenArchive(context.Background(), "cells/6-33-22/20261207-1.pmtiles", obj)
	if err != nil {
		t.Fatal(err)
	}
	o := NewOverzoomer(OverzoomOptions{})
	ctx := context.Background()
	target := zxy(12, 66<<5+3, 44<<5+16) // crosses y = 2048 of the ancestor
	ref, ok, err := a.Resolve(ctx, target.Z, target.X, target.Y, 7, nil)
	if err != nil || !ok || ref.Z != 7 {
		t.Fatalf("resolve: %+v %v %v", ref, ok, err)
	}
	readsBefore := obj.reads.Load()
	res, err := o.Overzoom(ctx, a, ref, target, true)
	if err != nil {
		t.Fatal(err)
	}
	if ls := decodeResult(t, res)["roads"].Features; len(ls) != 1 || ls[0].Properties["kind"] != "track" {
		t.Fatalf("roads = %v", ls)
	}
	if n := obj.reads.Load() - readsBefore; n != 1 {
		t.Fatalf("ancestor read %d times", n)
	}
	// Same tile again: finished-tile cache, no read.
	if _, err := o.Overzoom(ctx, a, ref, target, true); err != nil {
		t.Fatal(err)
	}
	// Sibling target: decoded-ancestor cache, no read.
	if _, err := o.Overzoom(ctx, a, ref, zxy(12, target.X+1, target.Y), true); err != nil {
		t.Fatal(err)
	}
	// Other representation: its own cache entry, still no read.
	raw, err := o.Overzoom(ctx, a, ref, target, false)
	if err != nil || raw.Gzip {
		t.Fatalf("raw: %+v %v", raw, err)
	}
	if n := obj.reads.Load() - readsBefore; n != 1 {
		t.Fatalf("ancestor read %d times after cached requests", n)
	}
	anc2, ab, tiles, tb := o.Stats()
	if anc2 != 1 || tiles != 3 || ab <= 0 || tb <= 0 {
		t.Fatalf("stats: %d ancestors (%d B), %d tiles (%d B)", anc2, ab, tiles, tb)
	}
}

func TestOverzoomer_LoadErrorsAreNotCached(t *testing.T) {
	o := NewOverzoomer(OverzoomOptions{})
	boom := errors.New("store down")
	data := mvtTile(t, false, map[string][]*geojson.Feature{"roads": {feature(1, orb.LineString{{0, 0}, {4096, 4096}}, nil)}})
	fail := true
	src := OverzoomSource{ArchiveID: "k", Ancestor: zxy(3, 1, 1), Compression: pmtiles.NoCompression, Load: func(context.Context) ([]byte, error) {
		if fail {
			return nil, boom
		}
		return data, nil
	}}
	if _, err := o.OverzoomSource(context.Background(), src, zxy(4, 2, 2), false); !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	fail = false
	if res, err := o.OverzoomSource(context.Background(), src, zxy(4, 2, 2), false); err != nil || res.Empty {
		t.Fatalf("retry: %+v %v", res, err)
	}
}

// The semaphore bounds concurrent decodes and clips; a request waits for a
// slot with its own context.
func TestOverzoomer_SemaphoreBoundsWork(t *testing.T) {
	o := NewOverzoomer(OverzoomOptions{Slots: 2})
	if cap(o.sem) != 2 {
		t.Fatalf("slots = %d", cap(o.sem))
	}
	if def := NewOverzoomer(OverzoomOptions{}); cap(def.sem) < 1 {
		t.Fatal("default slots < 1")
	}
	data := mvtTile(t, false, map[string][]*geojson.Feature{"roads": {feature(1, orb.LineString{{0, 0}, {4096, 4096}}, nil)}})
	src := OverzoomSource{ArchiveID: "k", Ancestor: zxy(3, 1, 1), Compression: pmtiles.NoCompression, Load: func(context.Context) ([]byte, error) { return data, nil }}
	// Occupy every slot.
	o.sem <- struct{}{}
	o.sem <- struct{}{}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, err := o.OverzoomSource(ctx, src, zxy(4, 2, 2), false); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("with all slots taken: %v", err)
	}
	// The failed wait is not cached: once a slot frees, the tile is cut.
	<-o.sem
	if res, err := o.OverzoomSource(context.Background(), src, zxy(4, 2, 2), false); err != nil || res.Empty {
		t.Fatalf("after a slot freed: %+v %v", res, err)
	}
	<-o.sem
}

func TestOverzoomer_ConcurrentWithinBounds(t *testing.T) {
	// Distinct ancestors with enough features that a few fill the caches.
	var feats []*geojson.Feature
	for i := range 200 {
		feats = append(feats, feature(uint64(i), orb.LineString{{0, float64(i * 20)}, {4096, float64(4096 - i*20)}}, map[string]any{"i": float64(i), "name": fmt.Sprintf("way %d", i)}))
	}
	data := mvtTile(t, true, map[string][]*geojson.Feature{"roads": feats})
	const ancBound, tileBound = 64 << 10, 32 << 10
	o := NewOverzoomer(OverzoomOptions{AncestorCacheBytes: ancBound, TileCacheBytes: tileBound, Slots: 3})
	var loads atomic.Int64
	var active, peak atomic.Int64
	var wg sync.WaitGroup
	for w := range 12 {
		wg.Go(func() {
			for i := range 40 {
				anc := zxy(8, uint32(w%4), uint32(i%3))
				src := OverzoomSource{ArchiveID: "k", Ancestor: anc, Compression: pmtiles.Gzip, Load: func(context.Context) ([]byte, error) {
					loads.Add(1)
					return data, nil
				}}
				target := zxy(10, anc.X<<2+uint32(i%4), anc.Y<<2+uint32(w%4))
				res, err := o.OverzoomSource(context.Background(), src, target, i%2 == 0)
				if err != nil {
					t.Error(err)
					return
				}
				if !res.Empty && len(res.Data) == 0 {
					t.Errorf("non-empty overzoom of %v without data", target)
				}
				n := len(o.sem)
				active.Store(int64(n))
				peak.Store(max(peak.Load(), int64(n)))
				_, ab, _, tb := o.Stats()
				if ab > ancBound || tb > tileBound {
					t.Errorf("caches over their bounds: %d, %d", ab, tb)
				}
			}
		})
	}
	wg.Wait()
	if p := peak.Load(); p > 3 {
		t.Fatalf("semaphore held by %d", p)
	}
	if len(o.sem) != 0 {
		t.Fatalf("%d slots leaked", len(o.sem))
	}
}

// Concurrent requests for one tile decode the ancestor once.
func TestOverzoomer_DedupesConcurrentRequests(t *testing.T) {
	o := NewOverzoomer(OverzoomOptions{})
	data := mvtTile(t, false, map[string][]*geojson.Feature{"roads": {feature(1, orb.LineString{{0, 0}, {4096, 4096}}, nil)}})
	var loads atomic.Int32
	gate := make(chan struct{})
	src := OverzoomSource{ArchiveID: "k", Ancestor: zxy(3, 1, 1), Compression: pmtiles.NoCompression, Load: func(context.Context) ([]byte, error) {
		loads.Add(1)
		<-gate
		return data, nil
	}}
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			if _, err := o.OverzoomSource(context.Background(), src, zxy(5, 5, 5), true); err != nil {
				t.Error(err)
			}
		})
	}
	time.Sleep(20 * time.Millisecond)
	close(gate)
	wg.Wait()
	if n := loads.Load(); n != 1 {
		t.Fatalf("ancestor loaded %d times", n)
	}
}

func TestGuardTile(t *testing.T) {
	v, err := guardTile(func() (int, error) { panic("broken geometry") })
	if v != 0 || !errors.Is(err, ErrUndecodableTile) {
		t.Fatalf("panic: %v, %v; want ErrUndecodableTile", v, err)
	}
	if v, err := guardTile(func() (int, error) { return 3, nil }); v != 3 || err != nil {
		t.Fatalf("no panic: %v, %v", v, err)
	}
}
