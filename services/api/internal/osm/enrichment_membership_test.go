package osm

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// Temporary tables on one connection keep measurements independent of imports.
func TestSpatialEnrichmentOnlyWritesChanges(t *testing.T) {
	ctx := context.Background()
	cfg := testdb.Open(t).Config()
	cfg.MaxConns = 1
	cfg.ConnConfig.RuntimeParams["search_path"] = "pg_temp,pg_catalog"
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	exec := func(q string) {
		t.Helper()
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE TEMP TABLE osm_ways (
 osm_id bigint primary key, highway text default 'path',
 is_cycleroute boolean default false, cycleroute_network text,
 is_hikeroute boolean default false, hikeroute_network text,
 forest_pct real, protected_area boolean, landuse_class int, noise_score real,
 traffic_class int, urbanization real, river_proximity real);
 CREATE TEMP TABLE osm_routes (osm_id bigint, route text, network text);
 CREATE TEMP TABLE osm_route_way_members (route_osm_id bigint, way_osm_id bigint);
 INSERT INTO osm_ways(osm_id,landuse_class) VALUES (1,2),(2,NULL),(3,NULL);
 INSERT INTO osm_routes VALUES (1,'bicycle','lcn'),(2,'bicycle','ncn'),(3,'foot',NULL);
 INSERT INTO osm_route_way_members VALUES (1,1),(2,1),(3,1);
 CREATE TEMP TABLE writes (id bigint);
 CREATE FUNCTION pg_temp.capture() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN INSERT INTO writes VALUES (NEW.osm_id); RETURN NEW; END $$;
 CREATE TRIGGER capture AFTER UPDATE ON osm_ways FOR EACH ROW EXECUTE FUNCTION pg_temp.capture();`)
	t.Setenv("SKADIA_WRITE_COVERAGE_TO_DB", "")
	check := func(want int, predicate string) {
		t.Helper()
		var n int
		var ok bool
		if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM writes), (`+predicate+`) IS TRUE FROM osm_ways WHERE osm_id=1`).Scan(&n, &ok); err != nil {
			t.Fatal(err)
		}
		if n != want || !ok {
			t.Fatalf("writes = %d, want %d, expected %s: %v", n, want, predicate, ok)
		}
		exec("TRUNCATE writes")
	}
	for _, want := range []int{1, 0} {
		if err := RunSpatialEnrichment(ctx, pool, "", nil); err != nil {
			t.Fatal(err)
		}
		check(want, "landuse_class=2 AND is_cycleroute AND cycleroute_network='ncn' AND is_hikeroute AND hikeroute_network IS NULL")
	}
	exec("DELETE FROM osm_route_way_members WHERE route_osm_id != 1")
	if err := EnrichRouteMembership(ctx, pool, " AND w.osm_id = 2"); err != nil {
		t.Fatal(err)
	}
	check(0, "is_hikeroute AND cycleroute_network='ncn'")
	if err := EnrichRouteMembership(ctx, pool, ""); err != nil {
		t.Fatal(err)
	}
	check(1, "NOT is_hikeroute AND cycleroute_network='lcn'")
	exec("DELETE FROM osm_route_way_members")
	if err := EnrichRouteMembership(ctx, pool, ""); err != nil {
		t.Fatal(err)
	}
	check(1, "NOT is_cycleroute AND cycleroute_network IS NULL")
	if _, err := prepareCoverageWrites(ctx, pool, ""); err != nil {
		t.Fatal(err)
	}
	check(1, "landuse_class IS NULL")
	if _, err := prepareCoverageWrites(ctx, pool, ""); err != nil {
		t.Fatal(err)
	}
	check(0, "landuse_class IS NULL")
}
