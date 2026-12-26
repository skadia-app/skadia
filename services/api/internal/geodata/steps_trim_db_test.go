package geodata

import (
	"context"
	"fmt"
	"slices"
	"testing"
)

// A rectangle keeps its point rows inside its rectangle grown by
// rectangleMargin; rows of other areas, also of the same OSM object, and
// its ways stay. Two overlapping rectangles and a catalogue area.
func TestTrimRectanglePointsDB(t *testing.T) {
	tx := adoptTestTx(t)
	ctx := context.Background()
	a := Area{ID: "area-0000f001", Kind: AreaKindBBox, BBox: BBox{MinLon: 6.3, MinLat: 49.4, MaxLon: 6.5, MaxLat: 49.6}}
	b := Area{ID: "area-0000f002", Kind: AreaKindBBox, BBox: BBox{MinLon: 6.45, MinLat: 49.5, MaxLon: 6.8, MaxLat: 49.7}}
	const catalog = "luxembourg"
	for _, p := range []struct {
		area     string
		osmID    int64
		lon, lat float64
	}{
		{a.ID, 9_100_001, 6.4, 49.5},   // inside a
		{a.ID, 9_100_002, 6.55, 49.45}, // 0.05° east of a: in the margin
		{a.ID, 9_100_003, 6.3, 49.31},  // 0.09° south of a: in the margin
		{a.ID, 9_100_004, 6.7, 49.65},  // inside b, 0.2° outside a
		{a.ID, 9_100_005, 8.5, 47.0},   // far away
		{a.ID, 9_100_006, 6.61, 49.5},  // just beyond the margin
		{b.ID, 9_100_004, 6.7, 49.65},  // b's row of the same summit
		{b.ID, 9_100_002, 6.55, 49.45}, // inside b
		{b.ID, 9_100_001, 6.4, 49.5},   // 0.05° west of b: in its margin
		{catalog, 9_100_005, 8.5, 47.0},
	} {
		insertPOI(t, tx, p.area, p.osmID, p.lon, p.lat)
	}
	insertWayRegion(t, tx, a.ID, 9_200_001)
	// Keep a polygon reaching into the margin, drop a distant outline.
	if _, err := tx.Exec(ctx, `
		INSERT INTO osm_pois (osm_id, osm_type, category, type, geom, source_region)
		VALUES (9_100_007, 'W', 'aerodrome', 'aeroway', ST_MakeEnvelope(6.58, 49.0, 6.7, 49.35, 4326), $1),
			(9_100_008, 'W', 'parking', 'parking', ST_MakeEnvelope(8.5, 47.0, 8.6, 47.1, 4326), $1)`, a.ID); err != nil {
		t.Fatal(err)
	}

	rows := func() []string {
		t.Helper()
		r, err := tx.Query(ctx, `SELECT source_region || ' ' || osm_id FROM osm_pois
			WHERE osm_id BETWEEN 9100000 AND 9199999 ORDER BY source_region, osm_id`)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		var out []string
		for r.Next() {
			var s string
			if err := r.Scan(&s); err != nil {
				t.Fatal(err)
			}
			out = append(out, s)
		}
		return out
	}
	row := func(area string, ids ...int64) []string {
		var out []string
		for _, id := range ids {
			out = append(out, fmt.Sprintf("%s %d", area, id))
		}
		return out
	}

	for range 2 { // a second pass deletes nothing more
		if err := trimRectanglePoints(ctx, tx, a); err != nil {
			t.Fatal(err)
		}
		want := slices.Concat(row(a.ID, 9_100_001, 9_100_002, 9_100_003, 9_100_007),
			row(b.ID, 9_100_001, 9_100_002, 9_100_004), row(catalog, 9_100_005))
		if got := rows(); !slices.Equal(got, want) {
			t.Fatalf("after trimming %s: %v, want %v", a.ID, got, want)
		}
	}
	if err := trimRectanglePoints(ctx, tx, b); err != nil {
		t.Fatal(err)
	}
	want := slices.Concat(row(a.ID, 9_100_001, 9_100_002, 9_100_003, 9_100_007),
		row(b.ID, 9_100_001, 9_100_002, 9_100_004), row(catalog, 9_100_005))
	if got := rows(); !slices.Equal(got, want) {
		t.Fatalf("after trimming %s: %v, want %v", b.ID, got, want)
	}
	var ways int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM osm_way_regions WHERE region_id = $1`, a.ID).Scan(&ways); err != nil || ways != 1 {
		t.Fatalf("ways of %s = %d %v", a.ID, ways, err)
	}
}
