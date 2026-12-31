package osm

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestRouteRepair(t *testing.T) {
	f := newFirstFixture(t)
	f.stage(t)
	if err := f.ImportRegionFromStaging(t.Context(), "staging_sample", "sample"); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"osm_routes", "osm_route_members"} {
		t.Run(table, func(t *testing.T) {
			ctx := t.Context()
			snapshot := func() string {
				t.Helper()
				var data string
				err := f.Pool.QueryRow(ctx, `
					SELECT jsonb_build_array(
						(SELECT jsonb_agg(to_jsonb(r) ORDER BY to_jsonb(r)) FROM `+table+` r),
						(SELECT jsonb_agg(jsonb_build_array(a.attname,a.atttypid,a.atttypmod,a.attnotnull,
							a.attcompression,pg_get_expr(d.adbin,d.adrelid),a.attacl) ORDER BY a.attnum)
						 FROM pg_attribute a LEFT JOIN pg_attrdef d ON d.adrelid=a.attrelid AND d.adnum=a.attnum
						 WHERE a.attrelid=c.oid AND a.attnum>0 AND NOT a.attisdropped),
						c.relowner, ARRAY(SELECT g::text FROM aclexplode(c.relacl) g ORDER BY 1),
						ARRAY(SELECT pg_get_indexdef(indexrelid) FROM pg_index WHERE indrelid=c.oid ORDER BY 1)
					)::text FROM pg_class c WHERE c.oid=$1::regclass`, table).Scan(&data)
				if err != nil {
					t.Fatal(err)
				}
				return data
			}
			want := snapshot()
			for _, swap := range []bool{false, true} {
				opts := defaultRepairOptions()
				opts.forceDropRename = swap
				before := relOID(t, ctx, f.Pool, table)
				n, kept, err := repairCorruptedTableWith(ctx, f.Pool, table, opts)
				if err != nil || n == 0 || kept != n || (before != relOID(t, ctx, f.Pool, table)) != swap {
					t.Fatalf("swap=%v rows=%d kept=%d err=%v", swap, n, kept, err)
				}
				if got := snapshot(); got != want {
					t.Fatalf("swap=%v changed table\nbefore %s\nafter %s", swap, want, got)
				}
			}
		})
	}
}

func TestRouteOwnershipInterruptsRepair(t *testing.T) {
	f := newFirstFixture(t)
	f.stage(t)
	ctx := t.Context()
	if err := f.ImportRegionFromStaging(ctx, "staging_sample", "sample"); err != nil {
		t.Fatal(err)
	}
	for _, direction := range []string{"down", "up"} {
		old, next := "osm_route_members", "osm_route_way_members"
		if direction == "up" {
			old, next = next, old
		}
		for _, table := range []string{"osm_routes", old} {
			f.exec(t, "CREATE TABLE "+table+"_repair AS TABLE "+table)
		}
		paths, err := filepath.Glob("../migrate/migrations/*_osm_route_ownership." + direction + ".sql")
		if err != nil || len(paths) != 1 {
			t.Fatalf("migration %v: %v", paths, err)
		}
		sql, err := os.ReadFile(paths[0])
		if err != nil {
			t.Fatal(err)
		}
		if err := pgx.BeginFunc(ctx, f.Pool, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, string(sql))
			return err
		}); err != nil {
			t.Fatal(err)
		}
		for _, table := range []string{"osm_routes", old} {
			f.check(t, "to_regclass('"+table+"_repair') IS NULL")
			if err := execInTx(ctx, f.publisher, "TRUNCATE "+table, "INSERT INTO "+table+" SELECT * FROM "+table+"_repair"); err == nil {
				t.Fatal("stale repair succeeded")
			}
			if _, err := replaceWithRepairCopy(ctx, f.publisher, "public", table, table+"_repair", defaultRepairOptions()); err == nil {
				t.Fatal("stale repair swapped")
			}
		}
		f.check(t, "to_regclass('"+old+"') IS NULL AND (SELECT count(*)=3 FROM osm_routes) AND (SELECT count(*)=4 FROM "+next+")")
		if direction == "up" {
			f.check(t, `(SELECT bool_and(source_region='') FROM osm_routes)
				AND (SELECT bool_and(source_region='') FROM osm_route_members)
				AND (SELECT count(*)=2 FROM information_schema.columns WHERE table_schema='public'
					AND table_name IN ('osm_routes','osm_route_members') AND column_name='source_region'
					AND is_nullable='NO' AND column_default IS NULL)`)
		}
	}
}

// Use the same complete staging schema for each file. Every operation
// commits independently, without a subsequent enrichment job.
type routeFixture struct{ *firstFixture }

func (f routeFixture) reset(t *testing.T) {
	t.Helper()
	f.exec(t, `TRUNCATE osm_ways, osm_way_regions, osm_routes, osm_route_regions, osm_route_members`)
}

func (f routeFixture) load(t *testing.T, region, network string, member, ways int) {
	t.Helper()
	f.exec(t, `TRUNCATE staging_sample.osm_routes, staging_sample.osm_route_members, staging_sample.osm_ways`)
	if network != "" {
		f.exec(t, `INSERT INTO staging_sample.osm_routes(osm_id,relation_id,name,route,network,geom)
			VALUES (5,5,'Loop',CASE WHEN right($1,1)='n' AND substr($1,2,1)='c' THEN 'bicycle' ELSE 'hiking' END,
				$1,ST_GeomFromText('MULTILINESTRING((1 1,1.1 1))',4326))`, network)
		if member != 0 {
			f.exec(t, `INSERT INTO staging_sample.osm_route_members VALUES
				(5,$1,'forward','relation'),(5,$1,'backward','relation'),(5,$1,'forward','relation')`, member)
		}
	}
	if ways > 0 {
		f.exec(t, `INSERT INTO staging_sample.osm_ways(osm_id,highway,geom)
			SELECT i,'path',ST_GeomFromText('LINESTRING(21 20,21 21)',4326) FROM generate_series(1,$1::int) i`, ways)
	}
	if err := f.ImportRegionFromStaging(t.Context(), "staging_sample", region); err != nil {
		t.Fatal(err)
	}
}

func (f routeFixture) remove(t *testing.T, region string) {
	t.Helper()
	if err := f.ClearRegionData(t.Context(), region, ""); err != nil {
		t.Fatal(err)
	}
}

func (f routeFixture) owners(t *testing.T, owners string) {
	t.Helper()
	f.check(t, `(SELECT array_agg(source_region ORDER BY source_region) FROM osm_routes)=string_to_array('`+owners+`',NULL)
		AND (SELECT string_agg(region_id,'' ORDER BY region_id) FROM osm_route_regions)='`+owners+`'
		AND (SELECT string_agg(source_region,'' ORDER BY source_region) FROM (
			SELECT source_region FROM osm_route_members GROUP BY source_region
			HAVING array_agg(role ORDER BY role)=ARRAY['backward','forward']) m)='`+owners+`'
		AND (SELECT count(*) FROM osm_route_members)=2*length('`+owners+`')`)
}

func TestRouteNeighbours(t *testing.T) {
	f := routeFixture{newFirstFixture(t)}
	f.stage(t)
	for _, order := range []string{"ab", "ba"} {
		t.Run(order, func(t *testing.T) {
			f.reset(t)
			for _, r := range order {
				f.load(t, string(r), "lcn", 1, 2)
			}
			f.owners(t, "ab")
			for range 10 {
				f.load(t, "a", "lcn", 1, 2)
			}
			f.owners(t, "ab")
			f.load(t, "a", "", 0, 2)
			f.owners(t, "b")
			f.check(t, "(SELECT is_cycleroute FROM osm_ways WHERE osm_id=1)")
			f.load(t, "b", "lcn", 0, 2)
			f.check(t, "NOT EXISTS (SELECT FROM osm_ways w WHERE "+hasRouteFlags+")")

			f.reset(t)
			for _, r := range order {
				if r == 'a' {
					f.load(t, "a", "lcn", 1, 2)
				} else {
					f.load(t, "b", "iwn", 2, 2)
				}
			}
			f.owners(t, "ab")
			for range 2 {
				f.check(t, `(SELECT is_cycleroute AND NOT is_hikeroute AND cycleroute_network='lcn' AND hikeroute_network IS NULL FROM osm_ways WHERE osm_id=1)
					AND (SELECT NOT is_cycleroute AND is_hikeroute AND hikeroute_network='iwn' AND cycleroute_network IS NULL FROM osm_ways WHERE osm_id=2)`)
				if err := EnrichRouteMembership(t.Context(), f.Pool, ""); err != nil {
					t.Fatal(err)
				}
			}

			f.reset(t)
			f.load(t, "a", "", 0, 1)
			f.load(t, "b", "", 0, 1)
			f.exec(t, "UPDATE osm_ways SET is_hikeroute=true,cycleroute_network='rcn'")
			for _, r := range order {
				if r == 'a' {
					f.load(t, "a", "", 0, 1)
				} else {
					f.remove(t, "b")
				}
			}
			f.check(t, "(SELECT NOT "+hasRouteFlags+" FROM osm_ways w)")
		})
	}
}

func TestRouteOnlyAndWayOnly(t *testing.T) {
	f := routeFixture{newFirstFixture(t)}
	f.stage(t)
	for _, order := range []string{"rw", "wr"} {
		for _, ways := range []int{1, 10000} {
			f.reset(t)
			for _, r := range order {
				if r == 'r' {
					f.load(t, "r", "ncn", 1, 0)
				} else {
					f.load(t, "w", "", 0, ways)
				}
			}
			for range 2 {
				f.check(t, "(SELECT is_cycleroute AND cycleroute_network='ncn' FROM osm_ways WHERE osm_id=1)")
				f.load(t, "w", "", 0, ways)
			}
			f.remove(t, "w")
			if err := EnrichRouteMembership(t.Context(), f.Pool, ""); err != nil {
				t.Fatal(err)
			}
			f.owners(t, "r")
			f.load(t, "w", "", 0, ways)
			f.check(t, "(SELECT is_cycleroute FROM osm_ways WHERE osm_id=1)")
			f.remove(t, "r")
			f.check(t, "NOT EXISTS (SELECT FROM osm_ways w WHERE "+hasRouteFlags+")")
		}
	}
	f.reset(t)
	f.load(t, "country", "nwn", 1, 2)
	for range 2 {
		f.load(t, "rectangle", "", 0, 1)
		f.check(t, "(SELECT is_hikeroute FROM osm_ways WHERE osm_id=1)")
	}
}

func (f routeFixture) legacy(t *testing.T) {
	t.Helper()
	f.reset(t)
	f.exec(t, `INSERT INTO osm_route_regions VALUES (5,'a'),(5,'b');
		INSERT INTO osm_routes(osm_id,name,route,network,geom,source_region)
		SELECT 5,'Loop','hiking','iwn',ST_GeomFromText('MULTILINESTRING((1 1,1.1 1))',4326),'' FROM generate_series(1,5);
		INSERT INTO osm_route_members(route_osm_id,way_osm_id,source_region) VALUES (5,2,'')`)
}

func TestRouteSourcesConverge(t *testing.T) {
	f := routeFixture{newFirstFixture(t)}
	f.stage(t)
	for _, order := range []string{"abc", "acb", "bac", "bca", "cab", "cba"} {
		t.Run(order, func(t *testing.T) {
			f.reset(t)
			for _, r := range order {
				f.load(t, string(r), map[rune]string{'a': "lcn", 'b': "rcn", 'c': "icn"}[r], 1, 2)
			}
			f.check(t, "(SELECT cycleroute_network='icn' FROM osm_ways WHERE osm_id=1)")
			f.remove(t, "c")
			f.owners(t, "ab")
			f.check(t, "(SELECT cycleroute_network='rcn' FROM osm_ways WHERE osm_id=1)")
			f.legacy(t)
			for _, r := range order {
				if r == 'c' {
					f.load(t, "w", "", 0, 2)
				} else {
					f.load(t, string(r), "lcn", 1, 0)
				}
			}
			f.owners(t, "ab")
			f.check(t, "(SELECT NOT "+hasRouteFlags+" FROM osm_ways w WHERE osm_id=2)")
		})
	}
	for _, layout := range []string{"id", "relation_id"} {
		if layout == "relation_id" {
			f.exec(t, "ALTER TABLE osm_routes RENAME COLUMN id TO relation_id")
		}
		f.legacy(t)
		f.load(t, "a", "lcn", 1, 2)
		f.check(t, `(SELECT count(*)=6 FROM osm_routes)
			AND (SELECT is_hikeroute AND NOT is_cycleroute FROM osm_ways WHERE osm_id=2)
			AND (SELECT NOT is_hikeroute AND is_cycleroute FROM osm_ways WHERE osm_id=1)`)
		f.load(t, "b", "rcn", 1, 2)
		f.owners(t, "ab")
		f.legacy(t)
		f.remove(t, "b")
		f.load(t, "a", "lcn", 1, 2)
		f.owners(t, "a")
	}
}

func TestRouteChangesRollback(t *testing.T) {
	f := routeFixture{newFirstFixture(t)}
	f.stage(t)
	f.load(t, "a", "lcn", 1, 1)
	f.exec(t, "TRUNCATE staging_sample.osm_routes,staging_sample.osm_route_members; UPDATE staging_sample.osm_ways SET highway='changed'")
	ctx := t.Context()
	err := importTransaction(ctx, f.publisher, func(tx pgx.Tx) error {
		return mergeRegionRows(ctx, tx, &regionUpdate{region: "a", staging: "staging_sample"}, "", func(context.Context, pgx.Tx) error { return errRecordFailed })
	})
	if err != errRecordFailed {
		t.Fatal(err)
	}
	f.owners(t, "a")
	f.check(t, `(SELECT highway='path' AND is_cycleroute AND cycleroute_network='lcn' FROM osm_ways)
		AND (SELECT region_id='a' FROM osm_way_regions)`)
}
