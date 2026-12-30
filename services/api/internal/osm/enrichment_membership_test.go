package osm

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

type settingsTimeout struct{ err error }

func (s *settingsTimeout) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "current_setting('shared_buffers')") {
		// Expire a query in flight, so the driver discards this session.
		short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
		defer cancel()
		_, s.err = conn.PgConn().Exec(short, "SELECT pg_sleep(10)").ReadAll()
	}
	return ctx
}

func (*settingsTimeout) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestRouteWorkMemSettingsTimeout(t *testing.T) {
	ctx := t.Context()
	cfg := testdb.Open(t).Config()
	cfg.MaxConns = 1
	probe := &settingsTimeout{}
	cfg.ConnConfig.Tracer = probe
	cfg.ConnConfig.RuntimeParams["work_mem"] = "7MB"
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, `
			CREATE TEMP TABLE osm_ways (osm_id bigint, is_cycleroute boolean CHECK(current_setting('work_mem')='7MB'),
				is_hikeroute boolean, cycleroute_network text, hikeroute_network text);
			CREATE TEMP TABLE osm_routes (osm_id bigint, route text, network text, source_region text DEFAULT 'a');
			CREATE TEMP TABLE osm_route_members (route_osm_id bigint, way_osm_id bigint, source_region text DEFAULT 'a');
			INSERT INTO osm_ways(osm_id) VALUES (1);
			INSERT INTO osm_routes VALUES (1,'bicycle','lcn');
			INSERT INTO osm_route_members VALUES (1,1)`)
		return err
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := EnrichRouteMembership(ctx, pool, ""); err != nil {
		t.Fatal(err)
	}
	var cycle bool
	err = pool.QueryRow(ctx, "SELECT is_cycleroute FROM osm_ways").Scan(&cycle)
	if !errors.Is(probe.err, context.DeadlineExceeded) || err != nil || !cycle {
		t.Fatalf("settings=%v, cycle=%v, err=%v", probe.err, cycle, err)
	}
}

// Temporary tables on one connection keep measurements independent of imports.
// The enrichment writes route membership only: the landscape columns keep what
// they hold, also with the retired switch for writing them still set.
func TestSpatialEnrichmentOnlyWritesChanges(t *testing.T) {
	ctx := context.Background()
	cfg := testdb.Open(t).Config()
	cfg.MaxConns = 1
	cfg.ConnConfig.RuntimeParams["work_mem"] = "7MB"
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
 forest_pct smallint, protected_area smallint, landuse_class smallint, noise_score smallint,
 traffic_class smallint, urbanization smallint, river_proximity smallint);
 CREATE TEMP TABLE osm_routes (osm_id bigint, route text, network text, source_region text DEFAULT 'a');
 CREATE TEMP TABLE osm_route_members (route_osm_id bigint, way_osm_id bigint, source_region text DEFAULT 'a');
 INSERT INTO osm_ways(osm_id) VALUES (1),(2),(3);
 UPDATE osm_ways SET forest_pct=41, protected_area=1, landuse_class=2, noise_score=43,
  traffic_class=4, urbanization=45, river_proximity=46 WHERE osm_id=1;
 INSERT INTO osm_routes VALUES (1,'bicycle','lcn'),(2,'bicycle','ncn'),(3,'foot',NULL);
 INSERT INTO osm_route_members VALUES (1,1),(2,1),(3,1);
 CREATE TEMP TABLE writes (id bigint, memory bigint DEFAULT pg_size_bytes(current_setting('work_mem')));
 CREATE FUNCTION pg_temp.capture() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN INSERT INTO writes(id) VALUES (NEW.osm_id); RETURN NEW; END $$;
 CREATE TRIGGER capture AFTER UPDATE ON osm_ways FOR EACH ROW EXECUTE FUNCTION pg_temp.capture();`)
	t.Setenv("SKADIA_WRITE_COVERAGE_TO_DB", "true")
	const landscapeKept = `(forest_pct, protected_area, landuse_class, noise_score, traffic_class, urbanization, river_proximity)
		= (41, 1, 2, 43, 4, 45, 46)`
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
	checkMemory := func() {
		t.Helper()
		var restored, bounded bool
		err := pool.QueryRow(ctx, `SELECT current_setting('work_mem')='7MB',
			NOT EXISTS (SELECT FROM writes WHERE memory !=
				GREATEST(32, LEAST(128, pg_size_bytes(current_setting('shared_buffers'))/33554432))*1048576)`).Scan(&restored, &bounded)
		if err != nil || !restored || !bounded {
			t.Errorf("work_mem restored=%v, bounded during update=%v, err=%v", restored, bounded, err)
		}
	}
	for _, want := range []int{1, 0} {
		var progress [][2]int64
		if err := RunSpatialEnrichment(ctx, pool, "", func(current, total int64) {
			progress = append(progress, [2]int64{current, total})
		}); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(progress, [][2]int64{{0, 1}, {1, 1}}) {
			t.Fatalf("progress = %v, want one step from start to end", progress)
		}
		checkMemory()
		check(want, landscapeKept+" AND is_cycleroute AND cycleroute_network='ncn' AND is_hikeroute AND hikeroute_network IS NULL")
	}
	exec("DELETE FROM osm_route_members WHERE route_osm_id != 1")
	if err := EnrichRouteMembership(ctx, pool, " AND w.osm_id = 2"); err != nil {
		t.Fatal(err)
	}
	check(0, "is_hikeroute AND cycleroute_network='ncn'")
	if err := EnrichRouteMembership(ctx, pool, ""); err != nil {
		t.Fatal(err)
	}
	check(1, "NOT is_hikeroute AND cycleroute_network='lcn'")
	exec("DELETE FROM osm_route_members")
	if err := EnrichRouteMembership(ctx, pool, ""); err != nil {
		t.Fatal(err)
	}
	check(1, landscapeKept+" AND NOT is_cycleroute AND cycleroute_network IS NULL")
	exec("DROP TABLE osm_routes")
	if err := EnrichRouteMembership(ctx, pool, ""); err == nil {
		t.Fatal("expected update failure without routes")
	}
	checkMemory()
}

func TestRouteWorkMem(t *testing.T) {
	for shared, want := range map[int64]string{
		0:         "",
		512 * mib: "32MB",
		2 * gib:   "64MB",
		8 * gib:   "128MB",
	} {
		if got := routeWorkMem(shared); got != want {
			t.Errorf("shared_buffers=%d: got %q, want %q", shared, got, want)
		}
	}
}
