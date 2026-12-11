package offlinemap

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/RoaringBitmap/roaring/roaring64"
	"github.com/paulmach/orb"
	"github.com/paulmach/orb/maptile"

	"github.com/skadia-app/skadia/services/api/internal/offlinemap/pmtiles"
)

func mustArea(t testing.TB, id string, mp orb.MultiPolygon, maxZoom int) AreaSpec {
	t.Helper()
	a, err := NewAreaSpec(id, mp, maxZoom)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func mustBbox(t testing.TB, minLon, minLat, maxLon, maxLat float64) orb.MultiPolygon {
	t.Helper()
	mp, err := BboxGeometry(minLon, minLat, maxLon, maxLat)
	if err != nil {
		t.Fatal(err)
	}
	return mp
}

func readArea(t testing.TB, name string) orb.MultiPolygon {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	mp, err := ParseAreaGeoJSON(b)
	if err != nil {
		t.Fatal(err)
	}
	return mp
}

// referenceCover is the textbook B_a: the cover at maxZoom generalised with
// every ancestor down to zoom 7.
func referenceCover(t testing.TB, mp orb.MultiPolygon, maxZoom uint8) *roaring64.Bitmap {
	t.Helper()
	b, i, err := pmtiles.BitmapMultiPolygon(maxZoom, coverableGeometry(mp))
	if err != nil {
		t.Fatal(err)
	}
	b.Or(i)
	pmtiles.GeneralizeOr(b, MinCellTileZoom)
	return b
}

// cellsOfBitmap returns the cells of every id of zoom >= 7 in b.
func cellsOfBitmap(b *roaring64.Bitmap) []CellID {
	seen := map[CellID]bool{}
	it := b.Iterator()
	for it.HasNext() {
		z, x, y := pmtiles.IDToZxy(it.Next())
		if c, ok := CellOfTile(z, x, y); ok {
			seen[c] = true
		}
	}
	out := make([]CellID, 0, len(seen))
	for c := range seen {
		out = append(out, c)
	}
	SortCells(out)
	return out
}

func TestCellRangePerZoom(t *testing.T) {
	for _, c := range []CellID{{0, 0}, {33, 22}, {63, 63}, {5, 60}} {
		for z := uint8(7); z <= 11; z++ {
			lo, hi := CellRange(c, z)
			if hi-lo != uint64(1)<<(2*(z-6)) {
				t.Fatalf("cell %v z%d: %d ids", c, z, hi-lo)
			}
			shift := z - 6
			n := uint32(1) << shift
			minID, maxID := ^uint64(0), uint64(0)
			for dx := range n {
				for dy := range n {
					id := pmtiles.ZxyToID(z, c.X<<shift+dx, c.Y<<shift+dy)
					minID, maxID = min(minID, id), max(maxID, id)
				}
			}
			if minID != lo || maxID != hi-1 {
				t.Fatalf("cell %v z%d: range [%d,%d), descendants [%d,%d]", c, z, lo, hi, minID, maxID)
			}
		}
	}
	all := CellBitmap(CellID{33, 22}, 15)
	var want uint64
	for z := 7; z <= 15; z++ {
		want += 1 << (2 * (z - 6))
	}
	if all.GetCardinality() != want {
		t.Fatalf("cell bitmap holds %d ids, want %d", all.GetCardinality(), want)
	}
	ov := OverviewRelevance()
	if ov.GetCardinality() != zoomStart(7) || !ov.Contains(pmtiles.ZxyToID(6, 63, 63)) || ov.Contains(pmtiles.ZxyToID(7, 0, 0)) {
		t.Fatalf("overview relevance: %d ids", ov.GetCardinality())
	}
}

var coverTestPolygons = map[string]orb.MultiPolygon{
	"concave": {{{{10.5, 47.25}, {14.75, 47.25}, {14.75, 50.125}, {12, 51}, {12.6, 49}, {10.5, 50.125}, {10.5, 47.25}},
		{{11.1, 48}, {12.3, 48}, {12.3, 48.5}, {11.1, 48.5}, {11.1, 48}}}},
	"thin":      {{{{-3.3, 40.01}, {-3.2, 40.01}, {-3.2, 46.3}, {-3.3, 46.3}, {-3.3, 40.01}}}},
	"two parts": {{{{0.2, 0.2}, {1.7, 0.2}, {1.7, 1.1}, {0.2, 0.2}}}, {{{170.1, -20.3}, {179.4, -20.3}, {179.4, -15.2}, {170.1, -20.3}}}},
}

func TestCoverGeneralizedEqualsGeneralizedCover(t *testing.T) {
	for name, mp := range coverTestPolygons {
		for _, z := range []uint8{7, 10, 12} {
			got := coverGeneralized(mustArea(t, name, mp, int(z)).Geometry, z)
			want := referenceCover(t, mp, z)
			if !got.Equals(want) {
				extra := roaring64.AndNot(got, want)
				missing := roaring64.AndNot(want, got)
				t.Fatalf("%s z%d: %d extra, %d missing ids", name, z, extra.GetCardinality(), missing.GetCardinality())
			}
		}
	}
}

func TestCoverNestedByZoom(t *testing.T) {
	a := mustArea(t, "a", coverTestPolygons["concave"], 15)
	b15 := AreaCover(a, 15)
	for m := 7; m < 15; m++ {
		bm := AreaCover(a, m)
		capped := roaring64.And(b15, idsBelowZoom(uint8(m)+1))
		if !capped.Equals(bm) {
			t.Fatalf("B_a(15) up to z%d differs from B_a(%d): %d vs %d ids", m, m, capped.GetCardinality(), bm.GetCardinality())
		}
	}
}

func idsBelowZoom(z uint8) *roaring64.Bitmap {
	b := roaring64.New()
	b.AddRange(0, zoomStart(z))
	return b
}

func TestCellsOfEqualsCellsOfTileSetAtZ15(t *testing.T) {
	for name, mp := range coverTestPolygons {
		a := mustArea(t, name, mp, 15)
		got := CellsOf(a)
		want := cellsOfBitmap(AreaCover(a, 15))
		if !slices.Equal(got, want) {
			t.Fatalf("%s: CellsOf %v, cells of B_a at z15 %v", name, got, want)
		}
		if len(got) == 0 {
			t.Fatalf("%s: no cells", name)
		}
	}
}

func TestRelevanceUnionHoldsEachTileOnce(t *testing.T) {
	country := mustArea(t, "country", readArea(t, "area_compact.geojson"), 13)
	sub := mustArea(t, "subdivision", mustBbox(t, 11.0, 47.5, 12.5, 48.9), 15)
	neighbour := mustArea(t, "neighbour", mustBbox(t, 14.0, 47.0, 16.0, 49.0), 13)
	for _, c := range CellsOf(country) {
		spec := CellSpec{Cell: c, Inputs: []AreaSpec{country, sub, neighbour}}
		r := spec.Relevance()
		cell := CellBitmap(c, 15)
		want := roaring64.New()
		for _, a := range spec.Inputs {
			want.Or(roaring64.And(referenceCover(t, a.Geometry, uint8(a.MaxZoom)), cell))
		}
		if !r.Equals(want) {
			t.Fatalf("cell %v: R_c has %d ids, reference %d", c, r.GetCardinality(), want.GetCardinality())
		}
		if !roaring64.AndNot(r, cell).IsEmpty() {
			t.Fatalf("cell %v: R_c holds tiles of other cells", c)
		}
		// z15 tiles come only from the subdivision.
		lo, hi := CellRange(c, 15)
		z15 := roaring64.New()
		z15.AddRange(lo, hi)
		if got, want := roaring64.And(r, z15), roaring64.And(roaring64.And(AreaCover(sub, 15), z15), cell); !got.Equals(want) {
			t.Fatalf("cell %v: z15 tiles %d, want %d", c, got.GetCardinality(), want.GetCardinality())
		}
	}
}

func TestRelevanceAtZ13AndZ15(t *testing.T) {
	mp := readArea(t, "area_compact.geojson")
	for _, z := range []int{13, 15} {
		a := mustArea(t, "a", mp, z)
		for _, c := range CellsOf(a) {
			r := CellSpec{Cell: c, Inputs: []AreaSpec{a}}.Relevance()
			if r.IsEmpty() {
				t.Fatalf("z%d cell %v: empty relevance", z, c)
			}
			maxZ, _, _ := pmtiles.IDToZxy(r.Maximum())
			minZ, _, _ := pmtiles.IDToZxy(r.Minimum())
			if int(maxZ) != z || minZ != MinCellTileZoom {
				t.Fatalf("z%d cell %v: zooms %d-%d", z, c, minZ, maxZ)
			}
		}
	}
}

func TestAntarcticaClampedWithoutPanic(t *testing.T) {
	mp := orb.MultiPolygon{{{{-180, -90}, {180, -90}, {180, -60}, {-180, -60}, {-180, -90}}}}
	a := mustArea(t, "antarctica", mp, 15)
	for _, ring := range a.Geometry[0] {
		for _, p := range ring {
			if p[1] < -MaxLatitude {
				t.Fatalf("latitude %v not clamped", p[1])
			}
		}
	}
	cells := CellsOf(a)
	top := maptile.At(orb.Point{0, -60}, CellZoom).Y
	for _, c := range cells {
		if !c.Valid() {
			t.Fatalf("invalid cell %v", c)
		}
		if c.Y < top {
			t.Fatalf("cell %v north of -60°", c)
		}
	}
	want := int(CellsPerAxis) * int(CellsPerAxis-top)
	if len(cells) != want {
		t.Fatalf("%d cells, want %d", len(cells), want)
	}
	// Every id of the cover at z7 is a valid tile of the expected rows.
	z7 := coverAtZoom(a.Geometry, 7)
	topZ7 := maptile.At(orb.Point{0, -60}, 7).Y
	if z7.GetCardinality() != uint64(128*(128-topZ7)) {
		t.Fatalf("z7 cover %d tiles, want %d", z7.GetCardinality(), 128*(128-topZ7))
	}
	// A cell at the south-east corner: relevance at z15 stays inside the cell.
	corner := CellID{X: 63, Y: 63}
	r := CellSpec{Cell: corner, Inputs: []AreaSpec{a}}.Relevance()
	if !r.Equals(CellBitmap(corner, 15)) {
		t.Fatalf("corner cell: %d of %d ids", r.GetCardinality(), CellBitmap(corner, 15).GetCardinality())
	}
	if _, err := NewAreaSpec("pole", orb.MultiPolygon{{{{-10, -89}, {10, -89}, {10, -88}, {-10, -88}, {-10, -89}}}}, 13); !errors.Is(err, ErrInvalidArea) {
		t.Fatalf("polygon beyond the limit: err = %v, want ErrInvalidArea (no cells)", err)
	}
}

func TestAntimeridianAreas(t *testing.T) {
	box := mustArea(t, "box", mustBbox(t, 170, 10, -170, 20), 9)
	cells := CellsOf(box)
	west, east := false, false
	for _, c := range cells {
		west = west || c.X == 0
		east = east || c.X == CellsPerAxis-1
		if c.X > 1 && c.X < CellsPerAxis-2 {
			t.Fatalf("cell %v far from the antimeridian", c)
		}
	}
	if !west || !east {
		t.Fatalf("cells %v", cells)
	}
	// A polygon reaching past 180° (catalogue polygons may) is wrapped.
	beyond := mustArea(t, "beyond", orb.MultiPolygon{{{{175, 60}, {190, 60}, {190, 65}, {175, 65}, {175, 60}}}}, 9)
	got := CellsOf(beyond)
	ref := CellsOf(mustArea(t, "split", orb.MultiPolygon{
		{{{175, 60}, {180, 60}, {180, 65}, {175, 65}, {175, 60}}},
		{{{-180, 60}, {-170, 60}, {-170, 65}, {-180, 65}, {-180, 60}}},
	}, 9))
	if !slices.Equal(got, ref) {
		t.Fatalf("wrapped %v, split %v", got, ref)
	}
	for _, c := range got {
		if !c.Valid() {
			t.Fatalf("invalid cell %v", c)
		}
	}
}

func TestGeomHashCanonical(t *testing.T) {
	a := mustArea(t, "a", readArea(t, "area_compact.geojson"), 13)
	b := mustArea(t, "a", readArea(t, "area_reformatted.geojson"), 13)
	c := mustArea(t, "a", readArea(t, "area_moved.geojson"), 13)
	if a.GeomHash != b.GeomHash {
		t.Fatalf("reformatting changed the hash: %s vs %s", a.GeomHash, b.GeomHash)
	}
	if a.GeomHash == c.GeomHash {
		t.Fatal("a moved vertex kept the hash")
	}
	if len(a.GeomHash) != 32 {
		t.Fatalf("hash %q", a.GeomHash)
	}
	// Rectangles hash their corners the same way.
	r1 := mustArea(t, "r", mustBbox(t, 1, 2, 3, 4), 13)
	r2 := mustArea(t, "r", mustBbox(t, 1.00000000004, 2, 3, 4), 13)
	r3 := mustArea(t, "r", mustBbox(t, 1.0001, 2, 3, 4), 13)
	if r1.GeomHash != r2.GeomHash || r1.GeomHash == r3.GeomHash {
		t.Fatalf("rectangle hashes %s %s %s", r1.GeomHash, r2.GeomHash, r3.GeomHash)
	}
	// Clamping is part of the canonical form.
	s1 := mustArea(t, "s", mustBbox(t, 0, -90, 10, -70), 13)
	s2 := mustArea(t, "s", mustBbox(t, 0, -89, 10, -70), 13)
	if s1.GeomHash != s2.GeomHash {
		t.Fatal("latitudes beyond the limit should clamp to the same geometry")
	}
}

func TestFingerprint(t *testing.T) {
	a := mustArea(t, "area-a", readArea(t, "area_compact.geojson"), 13)
	b := mustArea(t, "area-b", mustBbox(t, 11, 47.5, 12.5, 48.9), 15)
	cell := CellID{X: 34, Y: 22}
	base := CellSpec{Cell: cell, Inputs: []AreaSpec{a, b}}.Fingerprint(SchemaMajor)
	if got := (CellSpec{Cell: cell, Inputs: []AreaSpec{b, a}}).Fingerprint(SchemaMajor); got != base {
		t.Fatal("input order changed the fingerprint")
	}
	// Name, auto-update and other area settings are not inputs: an area
	// rebuilt from the same geometry and detail has the same fingerprint.
	renamed := mustArea(t, "area-a", readArea(t, "area_reformatted.geojson"), 13)
	if got := (CellSpec{Cell: cell, Inputs: []AreaSpec{renamed, b}}).Fingerprint(SchemaMajor); got != base {
		t.Fatal("same geometry and detail changed the fingerprint")
	}
	for name, spec := range map[string]CellSpec{
		"polygon": {Cell: cell, Inputs: []AreaSpec{mustArea(t, "area-a", readArea(t, "area_moved.geojson"), 13), b}},
		"zoom":    {Cell: cell, Inputs: []AreaSpec{mustArea(t, "area-a", readArea(t, "area_compact.geojson"), 14), b}},
		"removed": {Cell: cell, Inputs: []AreaSpec{a}},
	} {
		if spec.Fingerprint(SchemaMajor) == base {
			t.Fatalf("%s change kept the fingerprint", name)
		}
	}
	if (CellSpec{Cell: cell, Inputs: []AreaSpec{a, b}}).Fingerprint(SchemaMajor+1) == base {
		t.Fatal("schema major change kept the fingerprint")
	}
	if FingerprintOf(nil, SchemaMajor) != FingerprintOf([]InputRef{}, SchemaMajor) {
		t.Fatal("nil and empty inputs differ")
	}
}

func TestShrinkableFrom(t *testing.T) {
	ref := func(id, hash string, z int) InputRef { return InputRef{AreaID: id, GeomHash: hash, MaxZoom: z} }
	old := []InputRef{ref("a", "h1", 13), ref("b", "h2", 15)}
	for _, tc := range []struct {
		name string
		new  []InputRef
		want bool
	}{
		{"unchanged", old, true},
		{"area removed", []InputRef{ref("b", "h2", 15)}, true},
		{"detail lowered", []InputRef{ref("a", "h1", 12), ref("b", "h2", 10)}, true},
		{"detail raised", []InputRef{ref("a", "h1", 14), ref("b", "h2", 15)}, false},
		{"area added", []InputRef{ref("a", "h1", 13), ref("b", "h2", 15), ref("c", "h3", 10)}, false},
		{"geometry changed", []InputRef{ref("a", "h9", 13)}, false},
		{"hash of another area", []InputRef{ref("a", "h2", 13)}, false},
		{"empty", nil, true},
	} {
		if got := ShrinkableFrom(tc.new, old); got != tc.want {
			t.Fatalf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
	if ShrinkableFrom([]InputRef{ref("a", "h1", 13)}, nil) {
		t.Fatal("nothing is shrinkable from an empty cell")
	}
}

func TestNewAreaSpecRejects(t *testing.T) {
	ok := mustBbox(t, 1, 2, 3, 4)
	for name, tc := range map[string]struct {
		mp   orb.MultiPolygon
		zoom int
	}{
		"zoom low":    {ok, 6},
		"zoom high":   {ok, 16},
		"empty":       {orb.MultiPolygon{}, 13},
		"no area":     {orb.MultiPolygon{{{{1, 1}, {2, 2}, {3, 3}, {1, 1}}}}, 13},
		"far east":    {orb.MultiPolygon{{{{600, 1}, {601, 1}, {601, 2}, {600, 1}}}}, 13},
		"short ring":  {orb.MultiPolygon{{{{1, 1}, {2, 2}, {1, 1}}}}, 13},
		"outer empty": {orb.MultiPolygon{{{{1, 1}, {2, 2}, {3, 3}, {1, 1}}, {{1, 1}, {2, 1}, {2, 2}, {1, 1}}}}, 13},
	} {
		if _, err := NewAreaSpec("x", tc.mp, tc.zoom); !errors.Is(err, ErrInvalidArea) {
			t.Fatalf("%s: err = %v", name, err)
		}
	}
	for _, bb := range [][4]float64{{0, 0, 0, 1}, {0, 1, 1, 1}, {-181, 0, 1, 1}, {0, -91, 1, 1}} {
		if _, err := BboxGeometry(bb[0], bb[1], bb[2], bb[3]); !errors.Is(err, ErrInvalidArea) {
			t.Fatalf("bbox %v: err = %v", bb, err)
		}
	}
}
