package geodata

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/offlinemap"
)

// offlineViewCell writes a published cell row: key of build, inputs refs,
// built at builtAt, sizeBytes.
func offlineViewCell(t *testing.T, tx pgx.Tx, c offlinemap.CellID, build string, refs []offlinemap.InputRef,
	builtAt time.Time, sizeBytes int64) {
	t.Helper()
	raw, err := json.Marshal(refs)
	if err != nil {
		t.Fatal(err)
	}
	key := offlinemap.Key{Cell: c, Build: build, Rev: 1}.String()
	if _, err := tx.Exec(context.Background(), `
		INSERT INTO geo_offline_cells (cell, key, build, schema_version, min_zoom, max_zoom, size_bytes, inputs, built_at)
		VALUES ($1, $2, $3, '4.15.2', 7, 15, $4, $5, $6)
		ON CONFLICT (cell) DO UPDATE SET key = EXCLUDED.key, build = EXCLUDED.build, size_bytes = EXCLUDED.size_bytes,
		       inputs = EXCLUDED.inputs, built_at = EXCLUDED.built_at`,
		c.String(), key, build, sizeBytes, raw, builtAt); err != nil {
		t.Fatalf("insert cell %s: %v", c, err)
	}
}

// offlineViewOverview publishes the overview of build.
func offlineViewOverview(t *testing.T, tx pgx.Tx, build string) {
	t.Helper()
	key := offlinemap.Key{Overview: true, Build: build, Rev: 1}.String()
	if _, err := tx.Exec(context.Background(), `
		INSERT INTO geo_offline_cells (cell, key, build, schema_version, min_zoom, max_zoom, size_bytes, built_at)
		VALUES ('overview', $1, $2, '4.15.2', 0, 6, 1000, now())`, key, build); err != nil {
		t.Fatalf("insert overview: %v", err)
	}
}

func TestOfflineAreaStates(t *testing.T) {
	tx := storeTestTx(t)
	ctx := context.Background()
	clearOfflineAreas(t, tx)

	// Two areas in one z6 cell, the second at another detail.
	box := BBox{MinLon: 12.1, MinLat: 46.1, MaxLon: 12.4, MaxLat: 46.4}
	for _, n := range []NewArea{offlineTestArea("vs-a", box, 10, true), offlineTestArea("vs-b", box, 12, true),
		newTestArea("vs-osm", FeatureOSMData)} {
		if _, err := CreateArea(ctx, tx, n, ActionOptions{IgnoreDisk: true}); err != nil {
			t.Fatalf("create %s: %v", n.ID, err)
		}
	}
	specA, err := OfflineAreaSpec("vs-a", AreaKindCatalog, box, 10)
	if err != nil {
		t.Fatal(err)
	}
	specB, err := OfflineAreaSpec("vs-b", AreaKindCatalog, box, 12)
	if err != nil {
		t.Fatal(err)
	}
	cells := offlinemap.CellsOf(specA)
	if len(cells) != 1 {
		t.Fatalf("cells of the test box = %v", cells)
	}
	cell := cells[0]

	states := func() map[string]OfflineAreaState {
		t.Helper()
		areas, err := ListAreas(ctx, tx)
		if err != nil {
			t.Fatal(err)
		}
		out, err := OfflineAreaStates(ctx, tx, areas)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	check := func(what, id, state string, ready bool, present int) {
		t.Helper()
		s, ok := states()[id]
		if !ok || s.State != state || s.Ready != ready || s.Present != present || s.Cells != 1 {
			t.Fatalf("%s: %s = %+v (present %v), want %s ready %v present %d", what, id, s, ok, state, ready, present)
		}
	}

	if _, ok := states()["vs-osm"]; ok {
		t.Fatal("an area without offline_map has a state")
	}
	check("nothing built", "vs-a", OfflineStatePending, false, 0)

	built := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	offlineViewCell(t, tx, cell, "20261207", []offlinemap.InputRef{specA.Ref()}, built, 4096)
	check("cell built, no overview", "vs-a", OfflineStatePending, false, 1)
	offlineViewOverview(t, tx, "20261207")
	check("cell and overview built", "vs-a", OfflineStateOK, true, 1)
	if s := states()["vs-a"]; s.Bytes != 4096 {
		t.Fatalf("bytes = %d", s.Bytes)
	}
	// The cell holds vs-a only: vs-b waits for it.
	check("other area not in the cell", "vs-b", OfflineStatePending, false, 0)
	// A cell built for another detail of the area does not count.
	stale := specA.Ref()
	stale.MaxZoom = 9
	offlineViewCell(t, tx, cell, "20261207", []offlinemap.InputRef{stale}, built, 4096)
	check("another detail", "vs-a", OfflineStatePending, false, 0)
	offlineViewCell(t, tx, cell, "20261207", []offlinemap.InputRef{specA.Ref(), specB.Ref()}, built, 4096)
	check("both areas", "vs-b", OfflineStateOK, true, 1)

	// "Aktualisieren" after the build: pending, still served.
	if _, err := tx.Exec(ctx, `UPDATE geo_areas SET offline_refresh_requested_at = $1 WHERE id = 'vs-a'`,
		built.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	check("refresh pending", "vs-a", OfflineStatePending, true, 1)
	if _, err := tx.Exec(ctx, `UPDATE geo_areas SET offline_refresh_requested_at = $1 WHERE id = 'vs-a'`,
		built.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	check("refresh served", "vs-a", OfflineStateOK, true, 1)

	// A move in progress that the cell has not reached yet.
	if _, err := tx.Exec(ctx, `UPDATE geo_offline_state SET target_build = '20261214', target_schema = '4.15.2',
		move_since = $1`, built.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	check("move pending", "vs-a", OfflineStateOutdated, true, 1)
	if _, err := tx.Exec(ctx, `UPDATE geo_offline_state SET target_build = '20261207'`); err != nil {
		t.Fatal(err)
	}
	check("cell on the move target", "vs-a", OfflineStateOK, true, 1)

	// A failed rebuild keeps the archive served; a run working on the cell
	// wins over the failure.
	if _, err := tx.Exec(ctx, `UPDATE geo_offline_cells SET error = '{"code":"upstream_unavailable"}'
		WHERE cell = $1`, cell.String()); err != nil {
		t.Fatal(err)
	}
	check("failed", "vs-a", OfflineStateFailed, true, 1)
	if _, err := tx.Exec(ctx, `UPDATE geo_offline_cells SET working_job_id = gen_random_uuid() WHERE cell = $1`,
		cell.String()); err != nil {
		t.Fatal(err)
	}
	check("working", "vs-a", OfflineStateWorking, true, 1)
	if s := states()["vs-a"]; s.Failed != 1 || s.Working != 1 {
		t.Fatalf("counts = %+v", s)
	}

	// An area whose geometry lies beyond the projection's limit has no
	// cells: never ready.
	polar := offlineTestArea("vs-polar", BBox{MinLon: 0, MinLat: 86, MaxLon: 10, MaxLat: 89}, 10, true)
	if _, err := CreateArea(ctx, tx, polar, ActionOptions{IgnoreDisk: true}); err != nil {
		t.Fatal(err)
	}
	if s := states()["vs-polar"]; s.Ready || s.Cells != 0 || s.State != OfflineStateOK {
		t.Fatalf("polar area = %+v", s)
	}
	if got := OfflineReady(states()); !got["vs-a"] || !got["vs-b"] || got["vs-polar"] {
		t.Fatalf("ready = %v", got)
	}
}
