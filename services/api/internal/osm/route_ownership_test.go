package osm

import (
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
