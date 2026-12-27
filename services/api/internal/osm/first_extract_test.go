package osm

import (
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// The same multi-source rectangle must produce the same multiset in every
// table. Keep the legacy result in a separate schema until after enrichment.
func TestFirstImportExtract(t *testing.T) {
	for _, name := range []string{"osmium", "osm2pgsql"} {
		if _, err := exec.LookPath(name); err != nil {
			t.Skip(err)
		}
	}
	f := newFirstFixture(t)
	ctx := t.Context()
	dir := f.DataDir
	a := writeExtractSource(t, dir, "west", `n1 v1 t2026-01-01T00:00:00Z Tnatural=peak,name=Hill x1 y1
n2 v1 t2026-01-01T00:00:00Z T x1.1 y1
w10 v1 t2026-01-01T00:00:00Z Thighway=path Nn1,n2
r30 v1 t2026-01-01T00:00:00Z Ttype=route,route=hiking,network=nwn,name=Walk Mw10@
`)
	b := writeExtractSource(t, dir, "east", `n3 v1 t2026-01-01T00:00:00Z T x1.3 y1
n4 v1 t2026-01-01T00:00:00Z T x1.4 y1
n5 v1 t2026-01-01T00:00:00Z T x1.4 y1.1
w11 v1 t2026-01-01T00:00:00Z Tlanduse=forest Nn3,n4,n5,n3
w12 v1 t2026-01-01T00:00:00Z Thighway=track,route=ferry Nn4,n5
r31 v1 t2026-01-01T00:00:00Z Ttype=boundary,boundary=administrative,admin_level=2,name=Island,ISO3166-1=ZZ Mw11@outer
`)
	file := filepath.Join(dir, "extract.osm.pbf")
	box := ExtractBBox{MinLon: 0.9, MinLat: 0.9, MaxLon: 1.5, MaxLat: 1.2}
	if err := BuildExtract(ctx, dir, box, []ExtractSource{{Path: a}, {Path: b}}, file, nil); err != nil {
		t.Fatal(err)
	}
	// Include the session holding the region advisory lock in the limit.
	cfg := f.Pool.Config()
	cfg.MaxConns = 2
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	f.Pool = pool
	f.exec(t, "CREATE SCHEMA reference")
	for _, job := range []string{"", f.job} {
		f.importFile(t, file, job, CategoryIDs(), job != "")
		f.check(t, "(SELECT count(*)=2 AND bool_or(is_hikeroute) FROM osm_ways) AND EXISTS(TABLE osm_forests) AND EXISTS(TABLE osm_pois) AND EXISTS(SELECT FROM osm_boundaries WHERE admin_level=2)")
		for _, name := range importNames("") {
			// Geometry is compared by bytes, not spatial equality.
			rows := "SELECT to_jsonb(x)-'id'-'way_id' AS row FROM "
			if job == "" {
				f.exec(t, "CREATE TABLE reference."+name+" AS "+rows+"public."+name+" x")
			} else {
				got := rows + "public." + name + " x"
				want := "TABLE reference." + name
				f.check(t, "NOT EXISTS (("+got+" EXCEPT ALL "+want+") UNION ALL ("+want+" EXCEPT ALL "+got+"))")
			}
		}
		if job == "" {
			if err := f.ClearRegionData(ctx, "sample"); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func (f *firstFixture) importFile(t *testing.T, file, job string, categories []string, wantSwap bool) {
	t.Helper()
	ctx := t.Context()
	var before uint32
	if err := f.Pool.QueryRow(ctx, "SELECT to_regclass('public.osm_ways')::oid").Scan(&before); err != nil {
		t.Fatal(err)
	}
	cfg := PipelineConfig{JobID: job, Categories: categories, LocalPBFOnly: true, SourcePath: file}
	r := &phaseRecorder{}
	if err := f.RunPerRegionErr(ctx, Region{ID: "sample", Label: "Sample", Continent: "test"}, cfg, r); err != nil {
		t.Fatal(err)
	}
	var swapped bool
	if err := f.Pool.QueryRow(ctx, "SELECT to_regclass('public.osm_ways')::oid<>$1", before).Scan(&swapped); err != nil || swapped != wantSwap {
		t.Fatalf("swapped=%v want %v err=%v", swapped, wantSwap, err)
	}
	if !EnrichWays(categories) {
		return
	}
	if err := f.RunEnrichmentAndSplittingErr(ctx, "sample", EnrichmentOptions{NoGlobalFallback: true}, r); err != nil {
		t.Fatal(err)
	}
}

func TestFirstImportRouteCategories(t *testing.T) {
	for _, name := range []string{"osmium", "osm2pgsql"} {
		if _, err := exec.LookPath(name); err != nil {
			t.Skip(err)
		}
	}
	f := newFirstFixture(t)
	file := writeExtractSource(t, f.DataDir, "limited", `n1 v1 t2026-01-01T00:00:00Z T x1 y1
n2 v1 t2026-01-01T00:00:00Z T x1.1 y1
n3 v1 t2026-01-01T00:00:00Z T x25 y25
n4 v1 t2026-01-01T00:00:00Z T x25.1 y25
w10 v1 t2026-01-01T00:00:00Z Thighway=via_ferrata Nn1,n2
w11 v1 t2026-01-01T00:00:00Z Troute=ferry Nn3,n4
w12 v1 t2026-01-01T00:00:00Z Thighway=path Nn3,n4
r30 v1 t2026-01-01T00:00:00Z Ttype=route,route=hiking,network=nwn,name=Walk Mw10@,w11@,w12@
`)
	for _, category := range []string{"climbing", "ferries"} {
		for _, job := range []string{"", f.job} {
			f.importFile(t, file, job, []string{category, "routes"}, job != "" && category == "climbing")
			f.check(t, `(SELECT count(*)=1 AND bool_and(is_hikeroute AND hikeroute_network='nwn' AND NOT is_cycleroute) FROM osm_ways)
				AND (SELECT count(*)=1 AND bool_and(source_region='sample') FROM osm_routes)
				AND (SELECT array_agg(way_osm_id ORDER BY way_osm_id)=ARRAY[10,11,12]::bigint[]
					AND bool_and(source_region='sample') FROM osm_route_members)`)
			// Reimport the same file without routes. Neither category
			// schedules enrichment, so the merge must clear the flags.
			f.importFile(t, file, job, []string{category}, false)
			f.check(t, `NOT EXISTS(TABLE osm_routes) AND NOT EXISTS(TABLE osm_route_regions)
				AND NOT EXISTS(TABLE osm_route_members)
				AND (SELECT count(*)=1 AND bool_and(NOT `+hasRouteFlags+`) FROM osm_ways w)`)
			if err := f.ClearRegionData(t.Context(), "sample"); err != nil {
				t.Fatal(err)
			}
		}
	}
}
