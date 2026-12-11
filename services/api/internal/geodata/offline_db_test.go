package geodata

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/offlinemap"
)

// offlineTestArea is a map-only offline area in a synthetic bbox (catalogue
// kind with an id the catalogue does not know, so its bbox is its
// geometry).
func offlineTestArea(id string, bbox BBox, detail int, autoUpdate bool) NewArea {
	n := offlineArea(id, new(detail))
	n.BBox = bbox
	n.AutoUpdate = autoUpdate
	return n
}

// clearOfflineAreas makes the transaction see no offline area, cell or
// garbage row.
func clearOfflineAreas(t *testing.T, tx pgx.Tx) {
	t.Helper()
	ctx := context.Background()
	for _, q := range []string{
		`DELETE FROM geo_offline_cells`,
		`DELETE FROM geo_offline_garbage`,
		`UPDATE geo_areas SET features = array_remove(features, 'offline_map'), offline_max_zoom = NULL
		  WHERE 'offline_map' = ANY (features) AND cardinality(features) > 1`,
		`DELETE FROM geo_areas WHERE features = ARRAY['offline_map']`,
		`UPDATE geo_offline_state SET target_build = NULL, target_schema = NULL, move_since = NULL,
		        move_requested_at = NULL, latest_build = NULL, latest_checked_at = NULL, bytes_per_second = NULL`,
	} {
		if _, err := tx.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

func TestDesiredOffline(t *testing.T) {
	tx := storeTestTx(t)
	ctx := context.Background()
	clearOfflineAreas(t, tx)

	d, err := DesiredOffline(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	if d.Overview || len(d.Areas) != 0 || len(d.Cells) != 0 {
		t.Fatalf("empty desired set = %+v", d)
	}

	// Two areas inside one z6 cell, one across two cells, one catalogue
	// area with its polygon, one without the feature, one being removed.
	a := BBox{MinLon: 12, MinLat: 46, MaxLon: 13, MaxLat: 47}
	b := BBox{MinLon: 14, MinLat: 46, MaxLon: 15, MaxLat: 47}
	wide := BBox{MinLon: 16, MinLat: 46, MaxLon: 18, MaxLat: 47}
	for _, n := range []NewArea{
		offlineTestArea("ds-a", a, 8, true),
		offlineTestArea("ds-b", b, 10, false),
		offlineTestArea("ds-wide", wide, 9, true),
		newTestArea("ds-osm", FeatureOSMData),
		offlineTestArea("ds-gone", a, 12, true),
	} {
		if _, err := CreateArea(ctx, tx, n, ActionOptions{IgnoreDisk: true}); err != nil {
			t.Fatalf("create %s: %v", n.ID, err)
		}
	}
	li := offlineArea("liechtenstein", new(13))
	li.BBox = BBox{MinLon: 9.47, MinLat: 47.05, MaxLon: 9.64, MaxLat: 47.27}
	if _, err := CreateArea(ctx, tx, li, ActionOptions{IgnoreDisk: true}); err != nil {
		t.Fatalf("create catalogue area: %v", err)
	}
	if _, err := RequestDelete(ctx, tx, "ds-gone", ActionOptions{}); err != nil {
		t.Fatalf("delete: %v", err)
	}
	refresh := time.Date(2026, 3, 2, 10, 0, 0, 0, time.UTC)
	if _, err := tx.Exec(ctx, `UPDATE geo_areas SET offline_refresh_requested_at = $1 WHERE id = 'ds-b'`, refresh); err != nil {
		t.Fatal(err)
	}

	d, err = DesiredOffline(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, ar := range d.Areas {
		ids = append(ids, ar.ID)
	}
	if !slices.Equal(ids, []string{"ds-a", "ds-b", "ds-wide", "liechtenstein"}) || !d.Overview {
		t.Fatalf("areas = %v, overview %v", ids, d.Overview)
	}
	byID := func(id string) OfflineArea { ar, _ := d.Area(id); return ar }
	// The specs and cells come from the process cache the views use.
	offlineCellsCache.mu.Lock()
	_, cached := offlineCellsCache.m[offlineCellsKey{id: "ds-a", kind: AreaKindCatalog, bbox: a, maxZoom: 8}]
	offlineCellsCache.mu.Unlock()
	if !cached {
		t.Fatal("ds-a not in the cache of offline cells")
	}
	if ar := byID("ds-b"); ar.AutoUpdate || ar.RefreshRequestedAt == nil || !ar.RefreshRequestedAt.Equal(refresh) ||
		ar.Spec.MaxZoom != 10 || ar.Label == "" {
		t.Fatalf("ds-b = %+v", ar)
	}

	// The rectangle areas are their bboxes; the catalogue area is its
	// polygon (a hash other than its bbox's).
	for _, tc := range []struct {
		id   string
		bbox BBox
		zoom int
	}{{"ds-a", a, 8}, {"ds-b", b, 10}, {"ds-wide", wide, 9}} {
		geom, err := offlinemap.BboxGeometry(tc.bbox.MinLon, tc.bbox.MinLat, tc.bbox.MaxLon, tc.bbox.MaxLat)
		if err != nil {
			t.Fatal(err)
		}
		want, err := offlinemap.NewAreaSpec(tc.id, geom, tc.zoom)
		if err != nil {
			t.Fatal(err)
		}
		ar := byID(tc.id)
		if ar.Spec.GeomHash != want.GeomHash || !slices.Equal(ar.Cells, offlinemap.CellsOf(want)) {
			t.Errorf("%s: hash %s cells %v, want %s %v", tc.id, ar.Spec.GeomHash, ar.Cells, want.GeomHash, offlinemap.CellsOf(want))
		}
	}
	liBox, _ := OfflineAreaSpec("liechtenstein", AreaKindBBox, li.BBox, 13)
	if lia := byID("liechtenstein"); lia.Spec.GeomHash == liBox.GeomHash || len(lia.Cells) == 0 {
		t.Errorf("catalogue area hash %s equals its bbox hash or has no cells %v", lia.Spec.GeomHash, lia.Cells)
	}

	// Cells: each with the areas touching it, in id order; ds-a and ds-b
	// share one cell, ds-wide reaches into a second.
	if len(byID("ds-a").Cells) != 1 || !slices.Equal(byID("ds-a").Cells, byID("ds-b").Cells) || len(byID("ds-wide").Cells) != 2 {
		t.Fatalf("cells a %v b %v wide %v", byID("ds-a").Cells, byID("ds-b").Cells, byID("ds-wide").Cells)
	}
	shared := d.Cells[byID("ds-a").Cells[0]]
	var in []string
	for _, s := range shared.Inputs {
		in = append(in, s.ID)
	}
	if shared.Cell != byID("ds-a").Cells[0] || !slices.Equal(in, []string{"ds-a", "ds-b", "ds-wide"}) {
		t.Fatalf("shared cell %v inputs %v", shared.Cell, in)
	}
	total := 0
	for _, ar := range d.Areas {
		for _, c := range ar.Cells {
			if _, ok := d.Cells[c]; !ok {
				t.Errorf("cell %v of %s missing", c, ar.ID)
			}
		}
		total += len(ar.Cells)
	}
	inputs := 0
	for _, cs := range d.Cells {
		inputs += len(cs.Inputs)
	}
	if inputs != total {
		t.Errorf("inputs %d, area cells %d", inputs, total)
	}

	// A geometry beyond the projection's limit has no cells but stays an
	// offline area (the overview is still wanted).
	if _, err := tx.Exec(ctx, `UPDATE geo_areas SET min_lat = 86, max_lat = 89 WHERE id = 'ds-wide'`); err != nil {
		t.Fatal(err)
	}
	d, err = DesiredOffline(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	if w, ok := d.Area("ds-wide"); !ok || len(w.Cells) != 0 {
		t.Fatalf("polar area = %+v, %v", w, ok)
	}
}

func TestOfflineWorkerState(t *testing.T) {
	tx := storeTestTx(t)
	ctx := context.Background()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	state := func() string {
		t.Helper()
		s, err := OfflineWorkerState(ctx, tx)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	exec(`DELETE FROM task_workers`)
	exec(`UPDATE geo_offline_state SET store_probe_errors = '{}'`)
	if s := state(); s != OfflineNoWorker {
		t.Fatalf("no worker: %q", s)
	}

	// A live worker with a failed probe: the store is unwritable.
	exec(`INSERT INTO task_workers (worker_id, hostname, runs_tasks, volumes) VALUES ('w-bad', 'h', true, '{osm}')`)
	exec(`UPDATE geo_offline_state SET store_probe_errors = '{"w-bad": {"code": "store_unwritable"}, "w-none": {"code": "x"}}'`)
	if s := state(); s != OfflineStoreUnwritable {
		t.Fatalf("failed probe: %q", s)
	}
	// A dead worker's entry and an API instance's entry do not count.
	exec(`UPDATE task_workers SET heartbeat_at = now() - interval '1 hour' WHERE worker_id = 'w-bad'`)
	if s := state(); s != OfflineNoWorker {
		t.Fatalf("dead worker's probe: %q", s)
	}
	exec(`UPDATE task_workers SET heartbeat_at = now(), runs_tasks = false WHERE worker_id = 'w-bad'`)
	if s := state(); s != OfflineNoWorker {
		t.Fatalf("non-worker's probe: %q", s)
	}

	// A task worker listing the volume: available (also when it was seen a
	// while ago, until the reaper removes it).
	exec(`INSERT INTO task_workers (worker_id, hostname, runs_tasks, volumes, heartbeat_at)
	      VALUES ('w-ok', 'h', true, '{osm,offline_map}', now() - interval '2 hours')`)
	if s := state(); s != "" {
		t.Fatalf("worker with volume: %q", s)
	}
	exec(`UPDATE task_workers SET runs_tasks = false WHERE worker_id = 'w-ok'`)
	if s := state(); s != OfflineNoWorker {
		t.Fatalf("volume on a non-worker: %q", s)
	}
}
