package osm

import (
	"context"
	"errors"
	"math"
	"path/filepath"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

type phaseRecorder struct{ phases []string }

func (r *phaseRecorder) SetPhase(p string) { r.phases = append(r.phases, p) }
func (r *phaseRecorder) SetProgress(int64) {}
func (r *phaseRecorder) SetTotal(int64)    {}

func TestRunPerRegionLocalPBFOnlyMissingSource(t *testing.T) {
	pool := testdb.Open(t)
	dir := t.TempDir()
	p := &Pipeline{Pool: pool, DataDir: dir}
	reg := Region{ID: "test-local-only", Label: "Test", SizeMB: 1 << 20} // huge: a disk check would fail first

	err := p.RunPerRegionErr(context.Background(), reg, PipelineConfig{
		Categories:   []string{"summits"},
		LocalPBFOnly: true,
		SourcePath:   filepath.Join(dir, "absent-latest.osm.pbf"),
	}, &phaseRecorder{})
	pe, ok := errors.AsType[*PipelineError](err)
	if !ok {
		t.Fatalf("err = %v, want *PipelineError", err)
	}
	if pe.Code != CodeSourceMissing {
		t.Fatalf("code = %q, want %q", pe.Code, CodeSourceMissing)
	}
	if pe.Params["file"] != "absent-latest.osm.pbf" {
		t.Fatalf("params = %v", pe.Params)
	}
	// The region was never marked as importing.
	var n int
	if err := pool.QueryRow(context.Background(),
		`SELECT count(*) FROM osm_import_regions WHERE region_id = $1`, reg.ID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("osm_import_regions has %d rows for a missing source", n)
	}
}

func TestEnrichmentNoGlobalFallback(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()

	// A way of another region with a route membership that has no route
	// behind it. A global enrichment would clear it.
	const wayID = -987654321
	if _, err := pool.Exec(ctx, `
		INSERT INTO osm_ways (osm_id, highway, geom, is_hikeroute, hikeroute_network)
		VALUES ($1, 'path', ST_GeomFromText('LINESTRING(10 50, 10.001 50.001)', 4326), true, 'lwn')`, wayID); err != nil {
		t.Fatalf("insert way: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM osm_ways WHERE osm_id = $1`, wayID)
	})

	for _, filter := range []string{"test-area-without-ways", ""} {
		_, err := enrichmentBBoxClause(ctx, pool, filter, SpatialEnrichmentOptions{NoGlobalFallback: true})
		if !errors.Is(err, ErrEmptyEnrichmentExtent) {
			t.Fatalf("filter %q: err = %v, want ErrEmptyEnrichmentExtent", filter, err)
		}
	}
	clause, err := enrichmentBBoxClause(ctx, pool, "test-area-without-ways", SpatialEnrichmentOptions{})
	if err != nil || clause != "" {
		t.Fatalf("legacy fallback: clause %q err %v, want global", clause, err)
	}

	p := &Pipeline{Pool: pool}
	err = p.RunEnrichmentAndSplittingErr(ctx, "test-area-without-ways", EnrichmentOptions{NoGlobalFallback: true}, &phaseRecorder{})
	pe, ok := errors.AsType[*PipelineError](err)
	if !ok || pe.Code != "osm.enrichment.empty_extent" || !errors.Is(err, ErrEmptyEnrichmentExtent) {
		t.Fatalf("err = %v, want empty_extent PipelineError", err)
	}

	var untouched bool
	if err := pool.QueryRow(ctx, `SELECT is_hikeroute AND hikeroute_network = 'lwn' FROM osm_ways WHERE osm_id = $1`, wayID).Scan(&untouched); err != nil {
		t.Fatal(err)
	}
	if !untouched {
		t.Fatal("route membership of a foreign way was changed by a refused enrichment")
	}
}

type progressRecorder struct {
	phaseRecorder
	total, current int64
}

func (r *progressRecorder) SetTotal(n int64)    { r.total = n }
func (r *progressRecorder) SetProgress(n int64) { r.current = n }

// The enrichment of an area enters the route membership of the ways in its
// extent and leaves every way outside alone. It never writes the landscape
// columns, also with the retired switch for them still set.
func TestEnrichmentOfAnAreaWritesRouteMembershipOnly(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	const (
		inside, outside, unfilled = int64(-8400001), int64(-8400002), int64(-8400003)
		route                     = int64(-8400101)
		area                      = "test-area-landscape"
	)
	t.Cleanup(func() {
		bg := context.Background()
		for _, del := range []struct {
			sql  string
			args []any
		}{
			{`DELETE FROM osm_route_members WHERE route_osm_id = $1 AND source_region = $2`, []any{route, area}},
			{`DELETE FROM osm_routes WHERE osm_id = $1 AND source_region = $2`, []any{route, area}},
			{`DELETE FROM osm_ways WHERE osm_id IN ($1, $2, $3)`, []any{inside, outside, unfilled}},
		} {
			if _, err := pool.Exec(bg, del.sql, del.args...); err != nil {
				t.Errorf("cleanup %q: %v", del.sql, err)
			}
		}
	})
	// All three ways belong to a cycle route. Two hold landscape values, the
	// third in the extent has none: the retired write path would fill it. The
	// way outside also carries a hiking membership without a route behind it.
	if _, err := pool.Exec(ctx, `
		INSERT INTO osm_ways (osm_id, highway, geom, is_hikeroute, hikeroute_network,
			forest_pct, protected_area, landuse_class, noise_score, traffic_class, urbanization, river_proximity)
		VALUES
			($1, 'path', ST_GeomFromText('LINESTRING(-130.15 -51.1, -130.14 -51.1)', 4326), false, NULL, 41, 1, 2, 43, 4, 45, 46),
			($2, 'path', ST_GeomFromText('LINESTRING(-131.15 -51.1, -131.14 -51.1)', 4326), true, 'lwn', 41, 1, 2, 43, 4, 45, 46),
			($3, 'primary', ST_GeomFromText('LINESTRING(-130.14 -51.1, -130.13 -51.1)', 4326), false, NULL,
				NULL, NULL, NULL, NULL, NULL, NULL, NULL)`,
		inside, outside, unfilled); err != nil {
		t.Fatalf("insert ways: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO osm_routes (osm_id, route, network, geom, source_region)
		VALUES ($1, 'bicycle', 'rcn', ST_GeomFromText('MULTILINESTRING((-131.15 -51.1, -130.14 -51.1))', 4326), $2)`,
		route, area); err != nil {
		t.Fatalf("insert route: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO osm_route_members (route_osm_id, way_osm_id, source_region)
		VALUES ($1, $2, $5), ($1, $3, $5), ($1, $4, $5)`, route, inside, outside, unfilled, area); err != nil {
		t.Fatalf("insert route members: %v", err)
	}
	t.Setenv("SKADIA_WRITE_COVERAGE_TO_DB", "true")

	rec := &progressRecorder{}
	p := &Pipeline{Pool: pool}
	err := p.RunEnrichmentAndSplittingErr(ctx, area, EnrichmentOptions{
		NoGlobalFallback: true,
		Extent:           &ExtractBBox{MinLon: -130.2, MinLat: -51.2, MaxLon: -130.0, MaxLat: -51.0},
	}, rec)
	if err != nil {
		t.Fatalf("RunEnrichmentAndSplittingErr: %v", err)
	}
	if rec.total != 1 || rec.current != 1 {
		t.Errorf("progress = %d of %d, want 1 of 1", rec.current, rec.total)
	}

	const (
		landscapeKept = `(forest_pct, protected_area, landuse_class, noise_score, traffic_class, urbanization, river_proximity)
			= (41, 1, 2, 43, 4, 45, 46)`
		landscapeEmpty = `num_nonnulls(forest_pct, protected_area, landuse_class, noise_score, traffic_class,
			urbanization, river_proximity) = 0`
		onCycleRoute = "is_cycleroute AND cycleroute_network = 'rcn' AND NOT is_hikeroute AND hikeroute_network IS NULL"
	)
	for _, tc := range []struct {
		name          string
		way           int64
		want          string
		wantLandscape string
	}{
		{"way in the extent", inside, onCycleRoute, landscapeKept},
		{"way in the extent without landscape values", unfilled, onCycleRoute, landscapeEmpty},
		{"way outside", outside, "is_cycleroute IS NOT TRUE AND cycleroute_network IS NULL AND is_hikeroute AND hikeroute_network = 'lwn'", landscapeKept},
	} {
		var membership, landscape bool
		if err := pool.QueryRow(ctx, `SELECT (`+tc.want+`) IS TRUE, (`+tc.wantLandscape+`) IS TRUE
			FROM osm_ways WHERE osm_id = $1`, tc.way).Scan(&membership, &landscape); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if !membership {
			t.Errorf("%s: route membership is not %s", tc.name, tc.want)
		}
		if !landscape {
			t.Errorf("%s: landscape columns changed", tc.name)
		}
	}
}

// An extent replaces the extent of the region's ways, also for a region
// without ways; an invalid one is refused.
func TestEnrichmentExtent(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	ext := &ExtractBBox{MinLon: 6.2, MinLat: 49.3, MaxLon: 6.6, MaxLat: 49.7}
	clause, err := enrichmentBBoxClause(ctx, pool, "test-area-without-ways", SpatialEnrichmentOptions{NoGlobalFallback: true, Extent: ext})
	want := ` AND ST_Intersects(w.geom, ST_GeomFromText('POLYGON((6.2 49.3,6.6 49.3,6.6 49.7,6.2 49.7,6.2 49.3))', 4326))`
	if err != nil || clause != want {
		t.Fatalf("clause %q err %v, want %q", clause, err, want)
	}
	var ok bool
	if err := pool.QueryRow(ctx, `SELECT ST_Intersects(ST_GeomFromText('POINT(6.4 49.5)', 4326), ST_GeomFromText('POLYGON((6.2 49.3,6.6 49.3,6.6 49.7,6.2 49.7,6.2 49.3))', 4326))`).Scan(&ok); err != nil || !ok {
		t.Fatalf("extent polygon does not hold its centre: %v %v", ok, err)
	}
	for _, bad := range []*ExtractBBox{
		{MinLon: 6.6, MinLat: 49.3, MaxLon: 6.2, MaxLat: 49.7},
		{MinLon: 6.2, MinLat: 49.3, MaxLon: math.Inf(1), MaxLat: 49.7},
		{MinLon: math.NaN(), MinLat: 49.3, MaxLon: 6.6, MaxLat: 49.7},
	} {
		if _, err := enrichmentBBoxClause(ctx, pool, "x", SpatialEnrichmentOptions{Extent: bad}); !errors.Is(err, ErrEmptyEnrichmentExtent) {
			t.Fatalf("extent %v: err %v", bad, err)
		}
	}
}
