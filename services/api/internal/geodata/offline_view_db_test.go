package geodata

import (
	"context"
	"encoding/json"
	"fmt"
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
	if s := states()["vs-a"]; s.Failed != 1 || s.Working != 1 || s.Err == nil || s.Err.Code != CodeUpstreamUnavailable {
		t.Fatalf("counts = %+v", s)
	}

	// An area whose geometry lies beyond the projection's limit has no
	// cells: never ready. Writes refuse such an area (offline_no_cells); one
	// stored before stays.
	polar := offlineTestArea("vs-polar", BBox{MinLon: 0, MinLat: 46, MaxLon: 10, MaxLat: 47}, 10, true)
	if _, err := CreateArea(ctx, tx, polar, ActionOptions{IgnoreDisk: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE geo_areas SET min_lat = 86, max_lat = 89 WHERE id = 'vs-polar'`); err != nil {
		t.Fatal(err)
	}
	if s := states()["vs-polar"]; s.Ready || s.Cells != 0 || s.State != OfflineStateOK {
		t.Fatalf("polar area = %+v", s)
	}
	if got := OfflineReady(states()); !got["vs-a"] || !got["vs-b"] || got["vs-polar"] {
		t.Fatalf("ready = %v", got)
	}
}

func TestLoadOfflineStorage(t *testing.T) {
	tx := storeTestTx(t)
	ctx := context.Background()
	clearOfflineAreas(t, tx)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`DELETE FROM task_workers`)
	exec(`UPDATE geo_offline_state SET store_probe_errors = '{}', legacy_replace_confirmed_at = NULL`)
	legacyAt := time.Date(2026, 11, 1, 8, 0, 0, 0, time.UTC)
	legacy := false
	env := OfflineStorageEnv{Store: offlinemap.StoreKindS3, Legacy: func(context.Context) (offlinemap.LegacyInfo, bool) {
		return offlinemap.LegacyInfo{Path: "/tiles/basemap.pmtiles", Size: 4242, ModTime: legacyAt}, legacy
	}}
	load := func() OfflineStorage {
		t.Helper()
		s, err := LoadOfflineStorage(ctx, tx, env)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}

	s := load()
	if s.Mode != OfflineModeNone || s.Store != "s3" || s.Available || s.UnavailableReason == nil ||
		*s.UnavailableReason != OfflineNoWorker || s.Target != nil || s.Overview != nil || s.Move != nil ||
		s.Legacy.Present || len(s.Areas) != 0 || s.Cells.Desired != 0 {
		t.Fatalf("empty = %+v", s)
	}
	if s.Settings.RefreshDays != 30 || s.Settings.MoveBudgetGB != 20 {
		t.Fatalf("settings = %+v", s.Settings)
	}
	legacy = true
	exec(`INSERT INTO task_workers (worker_id, hostname, runs_tasks, volumes) VALUES ('w-om', 'h', true, '{offline_map}')`)
	if s = load(); s.Mode != OfflineModeLegacy || !s.Legacy.Present || *s.Legacy.Bytes != 4242 ||
		!s.Legacy.ModifiedAt.Equal(legacyAt) || s.Legacy.ReplaceConfirmed || !s.Available || s.UnavailableReason != nil {
		t.Fatalf("legacy = %+v", s)
	}

	// Two areas in one cell, a third with a cell of its own.
	box := BBox{MinLon: 12.1, MinLat: 46.1, MaxLon: 12.4, MaxLat: 46.4}
	far := BBox{MinLon: 20.1, MinLat: 40.1, MaxLon: 20.3, MaxLat: 40.3}
	for _, n := range []NewArea{offlineTestArea("st-a", box, 10, true), offlineTestArea("st-b", box, 12, false),
		offlineTestArea("st-c", far, 9, true)} {
		if _, err := CreateArea(ctx, tx, n, ActionOptions{IgnoreDisk: true}); err != nil {
			t.Fatalf("create %s: %v", n.ID, err)
		}
	}
	ref := func(id string, b BBox, z int) (offlinemap.InputRef, offlinemap.CellID) {
		spec, err := OfflineAreaSpec(id, AreaKindCatalog, b, z)
		if err != nil {
			t.Fatal(err)
		}
		return spec.Ref(), offlinemap.CellsOf(spec)[0]
	}
	refA, cellAB := ref("st-a", box, 10)
	refB, _ := ref("st-b", box, 12)
	refC, cellC := ref("st-c", far, 9)
	old := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	built := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	offlineViewOverview(t, tx, "20261207")
	offlineViewCell(t, tx, cellAB, "20261207", []offlinemap.InputRef{refA, refB}, built, 3000)
	offlineViewCell(t, tx, cellC, "20261130", []offlinemap.InputRef{refC}, old, 500)
	// A cell no area touches any more, waiting for its removal.
	gone := offlinemap.CellID{X: 1, Y: 1}
	offlineViewCell(t, tx, gone, "20261130", nil, old, 70)
	exec(`UPDATE geo_offline_cells SET error = $2 WHERE cell = $1`, cellC.String(),
		`{"code":"upstream_unavailable","params":{"status":503},"at":"2026-12-08T01:00:00Z"}`)
	exec(`UPDATE geo_offline_state SET target_build = '20261207', target_schema = '4.15.2', latest_build = '20261209',
		legacy_replace_confirmed_at = now(), move_since = $1, move_requested_at = $1`, built.Add(-time.Hour))

	s = load()
	if s.Mode != OfflineModeManaged || !s.Legacy.ReplaceConfirmed {
		t.Fatalf("mode = %s, legacy %+v", s.Mode, s.Legacy)
	}
	if s.Target == nil || s.Target.Build != "20261207" || !s.Target.SchemaCompatible || *s.LatestBuild != "20261209" {
		t.Fatalf("target = %+v latest %v", s.Target, s.LatestBuild)
	}
	if s.Overview == nil || s.Overview.Bytes != 1000 || *s.Overview.Build != "20261207" {
		t.Fatalf("overview = %+v", s.Overview)
	}
	c := s.Cells
	if c.Desired != 2 || c.Present != 2 || c.Failed != 1 || c.Working != 0 || c.Bytes != 3570 {
		t.Fatalf("cells = %+v", c)
	}
	if len(c.Builds) != 2 || c.Builds[0] != (OfflineStorageBuild{Build: "20261207", Cells: 1}) ||
		c.Builds[1] != (OfflineStorageBuild{Build: "20261130", Cells: 2}) {
		t.Fatalf("builds = %+v", c.Builds)
	}
	if len(s.Schemas) != 1 || s.Schemas[0] != (OfflineStorageSchema{Major: 4, Cells: 3}) {
		t.Fatalf("schemas = %+v", s.Schemas)
	}
	// Admin move since before the build of the shared cell: the overview
	// (built now) and that cell are done, st-c's cell still moves and
	// failed.
	if m := s.Move; m == nil || *m.ToBuild != "20261207" || m.Done != 2 || m.Total != 3 || m.Failed != 1 {
		t.Fatalf("move = %+v", s.Move)
	}
	if len(s.Errors) != 1 || s.Errors[0].Cell != cellC.String() || s.Errors[0].Code != CodeUpstreamUnavailable ||
		s.Errors[0].Params["status"] != float64(503) {
		t.Fatalf("errors = %+v", s.Errors)
	}
	want := []OfflineStorageArea{
		{ID: "st-a", MaxZoom: 10, State: OfflineStateOK, Cells: 1, CellsBytes: 3000},
		{ID: "st-b", MaxZoom: 12, State: OfflineStateOK, Cells: 1, CellsBytes: 3000},
		{ID: "st-c", MaxZoom: 9, State: OfflineStateFailed, Cells: 1, CellsBytes: 500},
	}
	if len(s.Areas) != len(want) {
		t.Fatalf("areas = %+v", s.Areas)
	}
	for i := range want {
		if s.Areas[i] != want[i] {
			t.Fatalf("area %d = %+v, want %+v", i, s.Areas[i], want[i])
		}
	}

	// Errors are capped at 20, newest first.
	for i := range 25 {
		exec(`INSERT INTO geo_offline_cells (cell, error) VALUES ($1, $2)`,
			offlinemap.CellID{X: uint32(i), Y: 60}.String(),
			fmt.Sprintf(`{"code":"store_failed","at":"2026-11-0%dT0%d:00:00Z"}`, 1+i%9, i%10))
	}
	s = load()
	if len(s.Errors) != offlineStorageErrorsMax || s.Errors[0].Cell != cellC.String() {
		t.Fatalf("errors = %d, first %+v", len(s.Errors), s.Errors[0])
	}
	for i := 1; i < len(s.Errors); i++ {
		if s.Errors[i].At.After(*s.Errors[i-1].At) {
			t.Fatalf("errors not newest first at %d", i)
		}
	}
}

// The storage view warns about a local store that more than one live
// process lists the volume offline_map for.
func TestLoadOfflineStorage_LocalStoreNotShared(t *testing.T) {
	tx := storeTestTx(t)
	ctx := context.Background()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	notShared := func(store string) bool {
		t.Helper()
		s, err := LoadOfflineStorage(ctx, tx, OfflineStorageEnv{Store: store})
		if err != nil {
			t.Fatal(err)
		}
		return s.LocalStoreNotShared
	}
	exec(`DELETE FROM task_workers`)
	exec(`INSERT INTO task_workers (worker_id, hostname, runs_tasks, volumes) VALUES
		('w-1', 'h1', true, '{offline_map}'), ('w-osm', 'h2', true, '{osm}'), ('w-api', 'h3', false, '{offline_map}')`)
	if notShared(offlinemap.StoreKindLocal) {
		t.Fatal("one process with the volume warned")
	}
	exec(`INSERT INTO task_workers (worker_id, hostname, runs_tasks, volumes, heartbeat_at)
		VALUES ('w-dead', 'h4', true, '{offline_map}', now() - interval '1 hour')`)
	if notShared(offlinemap.StoreKindLocal) {
		t.Fatal("a dead process counted")
	}
	exec(`INSERT INTO task_workers (worker_id, hostname, runs_tasks, volumes) VALUES ('w-2', 'h5', true, '{osm,offline_map}')`)
	if !notShared(offlinemap.StoreKindLocal) {
		t.Fatal("two live processes with a local store not warned")
	}
	if notShared(offlinemap.StoreKindS3) {
		t.Fatal("a bucket store warned")
	}
}
