package main

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/geodata"
	"github.com/skadia-app/skadia/services/api/internal/offlinemap"
)

// The AfterRun hook of the offline map, wired with the server's first-run
// checks, tells the requester of a map-only area once its archive is
// built, and not before.
func TestOfflineAfterRun_TellsRequesterOnceTheMapIsBuilt(t *testing.T) {
	ctx := context.Background()
	tx, err := testdb.Open(t).Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`DELETE FROM geo_offline_cells`)
	exec(`DELETE FROM task_workers`)
	exec(`UPDATE geo_offline_state SET store_probe_errors = '{}'`)
	exec(`INSERT INTO task_workers (worker_id, hostname, runs_tasks, volumes) VALUES ('w-om', 'h', true, '{offline_map}')`)
	user := func(admin bool) string {
		id := uuid.NewString()
		exec(`INSERT INTO users (id, username, email, email_verified, registration_source, is_admin)
		      VALUES ($1, $2, $3, true, 'test', $4)`, id, "fr_"+id[:8], "fr_"+id[:8]+"@example.com", admin)
		return id
	}
	requester, admin := user(false), user(true)
	req, err := geodata.CreateAreaRequest(ctx, tx, geodata.NewAreaRequest{UserID: requester,
		Kind: geodata.AreaKindCatalog, RegionID: "luxembourg", Features: []string{"osm_data"}}, 0, nil)
	if err != nil {
		t.Fatalf("create request: %v", err)
	}
	bbox := geodata.BBox{MinLon: 12.1, MinLat: 46.1, MaxLon: 12.4, MaxLat: 46.4}
	detail := 9
	if _, err := geodata.CreateArea(ctx, tx, geodata.NewArea{
		ID: "fr-wired", Kind: geodata.AreaKindCatalog, Label: "Testland", BBox: bbox,
		Features: []geodata.Feature{geodata.FeatureOfflineMap}, AutoUpdate: true, OfflineMaxZoom: &detail,
		Sources: []geodata.NewSource{{ID: "fr-wired", PBFURL: "https://example.invalid/fr-wired-latest.osm.pbf"}},
		Approve: &geodata.RequestApproval{RequestID: req.ID, AdminID: admin},
	}, geodata.ActionOptions{IgnoreDisk: true}); err != nil {
		t.Fatalf("create area: %v", err)
	}

	hook := offlineAfterRun(tx, geodataFirstRunChecks())
	notified := func() int {
		t.Helper()
		if err := hook(ctx, tx); err != nil {
			t.Fatalf("after run: %v", err)
		}
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM notifications
			WHERE user_id = $1 AND data->>'key' = $2 AND data->'params'->>'outcome' = 'ok'`,
			requester, geodata.NotifyAreaRequestReady).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := notified(); n != 0 {
		t.Fatalf("notified before the archive was built: %d", n)
	}

	spec, err := geodata.OfflineAreaSpec("fr-wired", geodata.AreaKindCatalog, bbox, detail)
	if err != nil {
		t.Fatal(err)
	}
	inputs, err := json.Marshal([]offlinemap.InputRef{spec.Ref()})
	if err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO geo_offline_cells (cell, key, build, min_zoom, max_zoom, built_at)
	      VALUES ('overview', $1, '20261207', 0, 6, now())`,
		offlinemap.Key{Overview: true, Build: "20261207", Rev: 1}.String())
	for _, c := range offlinemap.CellsOf(spec) {
		exec(`INSERT INTO geo_offline_cells (cell, key, build, min_zoom, max_zoom, inputs, built_at)
		      VALUES ($1, $2, '20261207', 7, 9, $3, now())`,
			c.String(), offlinemap.Key{Cell: c, Build: "20261207", Rev: 1}.String(), inputs)
	}
	if n := notified(); n != 1 {
		t.Fatalf("notifications after the archive = %d, want 1", n)
	}
	if n := notified(); n != 1 {
		t.Fatalf("notifications after a further run = %d, want 1", n)
	}
}
