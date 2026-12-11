package geodata

import (
	"math"
	"slices"
	"testing"
)

func TestCellsFor(t *testing.T) {
	cases := []struct {
		name string
		kind CellKind
		bbox BBox
		want []string
	}{
		{"whole-degree box yields exactly the enclosed cells", KindDEMCell,
			BBox{MinLon: 10, MinLat: 47, MaxLon: 12, MaxLat: 49},
			[]string{"N47E010", "N47E011", "N48E010", "N48E011"}},
		{"fractional box", KindRoutingTile,
			BBox{MinLon: 10.2, MinLat: 47.9, MaxLon: 11.5, MaxLat: 48.1},
			[]string{"47_10", "47_11", "48_10", "48_11"}},
		{"negative coordinates", KindCoverageTile,
			BBox{MinLon: -1.5, MinLat: -2.5, MaxLon: 0.5, MaxLat: -0.5},
			[]string{"-3_-2", "-3_-1", "-3_0", "-2_-2", "-2_-1", "-2_0", "-1_-2", "-1_-1", "-1_0"}},
		{"negative whole degrees", KindDEMCell,
			BBox{MinLon: -2, MinLat: -2, MaxLon: -1, MaxLat: -1},
			[]string{"S02W002"}},
		{"antimeridian east edge is clamped", KindRoutingTile,
			BBox{MinLon: 179.5, MinLat: 10, MaxLon: 180, MaxLat: 11},
			[]string{"10_179"}},
		{"south-west corner of the world", KindDEMCell,
			BBox{MinLon: -180, MinLat: -90, MaxLon: -179, MaxLat: -89},
			[]string{"S90W180"}},
		{"north pole is clamped", KindCoverageTile,
			BBox{MinLon: 0, MinLat: 89.2, MaxLon: 1, MaxLat: 90},
			[]string{"89_0"}},
		{"out-of-range box is clamped", KindRoutingTile,
			BBox{MinLon: 178.5, MinLat: 88.5, MaxLon: 181, MaxLat: 91},
			[]string{"88_178", "88_179", "89_178", "89_179"}},
		{"5° cells", KindBRouterSegment,
			BBox{MinLon: 9.53, MinLat: 46.37, MaxLon: 17.16, MaxLat: 49.02},
			[]string{"E5_N45", "E10_N45", "E15_N45"}},
		{"5° cells negative and whole", KindBRouterSegment,
			BBox{MinLon: -10, MinLat: -5, MaxLon: 0, MaxLat: 5},
			[]string{"W10_S5", "W5_S5", "W10_N0", "W5_N0"}},
		{"5° cells at the antimeridian and pole", KindBRouterSegment,
			BBox{MinLon: 176, MinLat: 86, MaxLon: 180, MaxLat: 90},
			[]string{"E175_N85"}},
		{"landmarks", KindRoutingLandmarks,
			BBox{MinLon: 1, MinLat: 1, MaxLon: 2, MaxLat: 2},
			[]string{"global"}},
		{"empty box", KindDEMCell,
			BBox{MinLon: 10, MinLat: 47, MaxLon: 10, MaxLat: 48},
			[]string{}},
		{"unknown kind", CellKind("x"),
			BBox{MinLon: 10, MinLat: 47, MaxLon: 11, MaxLat: 48},
			[]string{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := CellIDsFor(tc.kind, tc.bbox)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("CellIDsFor = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestCellAt(t *testing.T) {
	cases := []struct {
		name     string
		kind     CellKind
		lon, lat float64
		want     string
		ok       bool
	}{
		{"routing tile, interior", KindRoutingTile, 12.1, 48.99, "48_12", true},
		{"routing tile, negative coordinates round down", KindRoutingTile, -0.5, -2.5, "-3_-1", true},
		{"routing tile, border belongs to the cell north-east of it", KindRoutingTile, 12, 49, "49_12", true},
		{"elevation cell", KindDEMCell, -1.5, -1.5, "S02W002", true},
		{"coverage tile", KindCoverageTile, 7.9, 46.2, "46_7", true},
		{"segment, interior", KindBRouterSegment, 7.25, 47.5, "E5_N45", true},
		{"segment, west and south", KindBRouterSegment, -3, -2, "W5_S5", true},
		{"segment, border belongs to the cell north-east of it", KindBRouterSegment, 5, 45, "E5_N45", true},
		{"segment, just below a border", KindBRouterSegment, 4.999999, 44.999999, "E0_N40", true},
		{"north pole and antimeridian fall into the last cell", KindRoutingTile, 180, 90, "89_179", true},
		{"segment at the north pole and antimeridian", KindBRouterSegment, 180, 90, "E175_N85", true},
		{"south-west corner of the world", KindBRouterSegment, -180, -90, "W180_S90", true},
		{"longitude out of range", KindRoutingTile, 180.5, 0, "", false},
		{"latitude out of range", KindDEMCell, 0, -90.1, "", false},
		{"NaN", KindBRouterSegment, math.NaN(), 0, "", false},
		{"landmarks have no grid", KindRoutingLandmarks, 0, 0, "", false},
		{"unknown kind", CellKind("other"), 0, 0, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, ok := CellAt(tc.kind, tc.lon, tc.lat)
			if ok != tc.ok {
				t.Fatalf("ok = %v, want %v", ok, tc.ok)
			}
			if !ok {
				return
			}
			if got := c.ID(); got != tc.want {
				t.Fatalf("cell = %s, want %s", got, tc.want)
			}
			if _, err := ParseCell(tc.kind, c.ID()); err != nil {
				t.Fatalf("cell %s does not parse: %v", c.ID(), err)
			}
			b := c.BBox()
			if tc.lon < b.MinLon || tc.lon > b.MaxLon || tc.lat < b.MinLat || tc.lat > b.MaxLat {
				t.Fatalf("point (%v, %v) outside the cell's box %+v", tc.lon, tc.lat, b)
			}
		})
	}
}

func TestCellsForCountsOfLargeBoxes(t *testing.T) {
	// A box of 9.53..17.16 E, 46.37..49.02 N spans 9 × 4 one-degree cells.
	b := BBox{MinLon: 9.53, MinLat: 46.37, MaxLon: 17.16, MaxLat: 49.02}
	if n := len(CellsFor(KindDEMCell, b)); n != 36 {
		t.Fatalf("cells = %d, want 36", n)
	}
	world := BBox{MinLon: -180, MinLat: -90, MaxLon: 180, MaxLat: 90}
	if n := len(CellsFor(KindRoutingTile, world)); n != 360*180 {
		t.Fatalf("world tiles = %d", n)
	}
	if n := len(CellsFor(KindBRouterSegment, world)); n != 72*36 {
		t.Fatalf("world segments = %d", n)
	}
	inf := BBox{MinLon: math.Inf(-1), MinLat: 0, MaxLon: math.Inf(1), MaxLat: 1}
	if n := len(CellsFor(KindRoutingTile, inf)); n != 360 {
		t.Fatalf("infinite box = %d cells, want 360", n)
	}
	nan := BBox{MinLon: math.NaN(), MinLat: 0, MaxLon: 1, MaxLat: 1}
	if n := len(CellsFor(KindRoutingTile, nan)); n != 0 {
		t.Fatalf("NaN box = %d cells, want 0", n)
	}
}

func TestParseCell(t *testing.T) {
	valid := map[CellKind][]string{
		KindDEMCell:          {"N47E011", "S03W002", "N00E000", "S90W180", "N89E179"},
		KindRoutingTile:      {"47_11", "-3_-2", "0_0", "-90_-180", "89_179"},
		KindCoverageTile:     {"47_11", "-1_0"},
		KindBRouterSegment:   {"E10_N45", "W5_S5", "E0_N0", "W180_S90", "E175_N85"},
		KindRoutingLandmarks: {"global"},
	}
	for kind, ids := range valid {
		for _, id := range ids {
			c, err := ParseCell(kind, id)
			if err != nil {
				t.Errorf("ParseCell(%s, %q): %v", kind, id, err)
				continue
			}
			if c.ID() != id {
				t.Errorf("round trip %s %q = %q", kind, id, c.ID())
			}
		}
	}
	invalid := map[CellKind][]string{
		KindDEMCell:          {"", "N47E11", "S00E000", "N00W000", "N90E000", "N00E180", "n47e011", "N47E011.hgt", "../N47E011"},
		KindRoutingTile:      {"", "-0_5", "07_5", "90_0", "0_180", "-91_0", "47_11.bin", "47-11", "1_1_1"},
		KindBRouterSegment:   {"", "E11_N45", "E10_N46", "W0_N0", "E0_S0", "E180_N0", "E0_N90", "N45_E10"},
		KindRoutingLandmarks: {"", "Global", "x"},
		CellKind("hgt"):      {"N47E011"},
	}
	for kind, ids := range invalid {
		for _, id := range ids {
			if _, err := ParseCell(kind, id); err == nil {
				t.Errorf("ParseCell(%s, %q) accepted", kind, id)
			}
		}
	}
}

func TestCellFileNameAndBBox(t *testing.T) {
	cases := []struct {
		cell Cell
		file string
	}{
		{Cell{Kind: KindDEMCell, Lat: 47, Lon: 11}, "N47E011.hgt"},
		{Cell{Kind: KindRoutingTile, Lat: -3, Lon: -2}, "tile_-3_-2.bin"},
		{Cell{Kind: KindCoverageTile, Lat: 47, Lon: 8}, "47_8.bin"},
		{Cell{Kind: KindBRouterSegment, Lat: 45, Lon: 10}, "E10_N45.rd5"},
	}
	for _, tc := range cases {
		got, ok := tc.cell.FileName()
		if !ok || got != tc.file {
			t.Errorf("FileName(%+v) = %q, %v; want %q", tc.cell, got, ok, tc.file)
		}
	}
	if _, ok := (Cell{Kind: KindRoutingLandmarks}).FileName(); ok {
		t.Error("landmarks cell has a file name")
	}
	if b := (Cell{Kind: KindBRouterSegment, Lat: -5, Lon: 10}).BBox(); b != (BBox{MinLon: 10, MinLat: -5, MaxLon: 15, MaxLat: 0}) {
		t.Errorf("segment bbox = %+v", b)
	}
	for _, k := range AllCellKinds {
		if !k.Valid() {
			t.Errorf("%s not valid", k)
		}
	}
}

func TestBBox(t *testing.T) {
	ok := BBox{MinLon: 9.53, MinLat: 46.37, MaxLon: 17.16, MaxLat: 49.02}
	if err := ok.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	for _, b := range []BBox{
		{MinLon: 1, MinLat: 1, MaxLon: 1, MaxLat: 2},
		{MinLon: 1, MinLat: 2, MaxLon: 2, MaxLat: 1},
		{MinLon: -181, MinLat: 0, MaxLon: 1, MaxLat: 1},
		{MinLon: 0, MinLat: 0, MaxLon: 1, MaxLat: 91},
		{MinLon: math.NaN(), MinLat: 0, MaxLon: 1, MaxLat: 1},
		{MinLon: 0, MinLat: 0, MaxLon: math.Inf(1), MaxLat: 1},
	} {
		if err := b.Validate(); err == nil {
			t.Errorf("Validate(%+v) accepted", b)
		}
	}
	if got := ok.LatLon(); got != [4]float64{46.37, 9.53, 49.02, 17.16} {
		t.Errorf("LatLon = %v", got)
	}
	if got := ok.LonLat(); got != [4]float64{9.53, 46.37, 17.16, 49.02} {
		t.Errorf("LonLat = %v", got)
	}
	if got := ok.Outward(); got != (BBox{MinLon: 9, MinLat: 46, MaxLon: 18, MaxLat: 50}) {
		t.Errorf("Outward = %+v", got)
	}
	if got := (BBox{MinLon: -180, MinLat: -90, MaxLon: 180, MaxLat: 90}).Outward(); got != (BBox{MinLon: -180, MinLat: -90, MaxLon: 180, MaxLat: 90}) {
		t.Errorf("Outward world = %+v", got)
	}
	if !ok.Intersects(BBox{MinLon: 17, MinLat: 49, MaxLon: 18, MaxLat: 50}) {
		t.Error("overlapping boxes do not intersect")
	}
	if ok.Intersects(BBox{MinLon: 17.16, MinLat: 40, MaxLon: 18, MaxLat: 50}) {
		t.Error("touching boxes intersect")
	}
}
