package migrations_test

import (
	"context"
	_ "embed"
	"testing"
)

//go:embed 000564_detach_heatmap_way.up.sql
var detachHeatmapWay string

//go:embed 000564_detach_heatmap_way.down.sql
var attachHeatmapWay string

func TestMigration_DetachHeatmapWay_RoundTrip(t *testing.T) {
	ctx := t.Context()
	tx, err := migrationTestPool(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	run := func(sql string) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want bool) {
		t.Helper()
		var present, correct bool
		err := tx.QueryRow(ctx, `SELECT count(*) > 0, coalesce(bool_and(NOT convalidated AND confdeltype='c'), false)
			FROM pg_constraint WHERE conrelid='heatmap_trail_matches'::regclass AND confrelid='osm_ways'::regclass`).Scan(&present, &correct)
		if err != nil || present != want || correct != want {
			t.Fatalf("want unvalidated cascading FK=%v, present=%v correct=%v error=%v", want, present, correct, err)
		}
	}
	check(false)
	run(attachHeatmapWay)
	check(true)
	run(detachHeatmapWay)
	run(detachHeatmapWay)
	check(false)
	run("ALTER TABLE public.osm_ways RENAME COLUMN id TO old_id")
	run(attachHeatmapWay)
	check(false)
	run("ALTER TABLE public.osm_ways ADD COLUMN id bigint")
	run(attachHeatmapWay)
	check(false)
}
