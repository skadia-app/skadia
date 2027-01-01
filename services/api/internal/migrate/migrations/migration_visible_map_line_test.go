package migrations_test

import (
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestMigration_VisibleMapLine_RoundTrip(t *testing.T) {
	ctx := t.Context()
	pool := testdb.OpenOwn(t)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	up, down := migrationSQLFilesByTopic(t, "visible_map_line")
	filterUp, filterDown := migrationSQLFilesByTopic(t, "shared_map_line_filters")
	const state = `SELECT p.proowner::text, coalesce(p.proacl::text, ''), p.prosecdef::text, pg_get_functiondef(p.oid)
		FROM pg_proc p WHERE p.oid='public.heatmap_lines_mvt(integer,integer,integer,json)'::regprocedure`
	tile := func() [4]string {
		t.Helper()
		var result [4]string
		if err := tx.QueryRow(ctx, state).Scan(&result[0], &result[1], &result[2], &result[3]); err != nil {
			t.Fatal(err)
		}
		return result
	}
	_, mapDown := migrationSQLFilesByTopic(t, "heatmap_outings")
	recordingsViewExec(t, tx, mapDown)
	before := tile()
	for _, sql := range []string{down, filterDown, filterUp, up} {
		if _, err := tx.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	if tile() != before {
		t.Fatal("tile owner, grants or definition changed")
	}
	// The first line is gone, the second is partially trimmed, the third
	// unchanged. Their original ordinals must still identify their sports.
	var ok bool
	err = tx.QueryRow(ctx, `
		SELECT array_agg(line_no ORDER BY line_no) = ARRAY[2,3]::bigint[]
		       AND ST_Collect(geom ORDER BY line_no) =
		           ST_GeomFromText('MULTILINESTRING((1.002 1,1.003 1),(1.004 1,1.005 1))',4326)
		FROM skadia_visible_map_lines(
		    ARRAY[ST_GeomFromText('LINESTRING(1 1,1.001 1)',4326),
		          ST_GeomFromText('LINESTRING(1.001 1,1.003 1)',4326),
		          ST_GeomFromText('LINESTRING(1.004 1,1.005 1)',4326)],
		    ST_GeomFromText('MULTILINESTRING((1.002 1,1.003 1),(1.004 1,1.005 1))',4326),
		    NULL, 2000)`).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("visible lines after reapplying migrations: %v, %v", ok, err)
	}
}
