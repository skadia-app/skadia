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

	// A way of another region with enrichment values that a global
	// enrichment would reset.
	const wayID = -987654321
	if _, err := pool.Exec(ctx, `
		INSERT INTO osm_ways (osm_id, highway, geom, forest_pct)
		VALUES ($1, 'path', ST_GeomFromText('LINESTRING(10 50, 10.001 50.001)', 4326), 42)`, wayID); err != nil {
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

	var forest *float64
	if err := pool.QueryRow(ctx, `SELECT forest_pct FROM osm_ways WHERE osm_id = $1`, wayID).Scan(&forest); err != nil {
		t.Fatal(err)
	}
	if forest == nil || *forest != 42 {
		t.Fatalf("forest_pct of a foreign way = %v, want untouched 42", forest)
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
