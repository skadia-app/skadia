package geodata

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

// storeSegmentMode writes geodata.brouter_mode in tx, past the settings
// store.
func storeSegmentMode(t *testing.T, tx pgx.Tx, mode string) {
	t.Helper()
	if _, err := tx.Exec(context.Background(), `
		INSERT INTO server_settings (key, value, encrypted, updated_at) VALUES ($1, $2, false, now())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`, BRouterModeKey, mode); err != nil {
		t.Fatal(err)
	}
}

func requirementMissing(err error) bool {
	fe, ok := errors.AsType[*FeatureError](err)
	return ok && fe.Code == CodeRequirementMissing && fe.Feature == FeatureRoutingBRouter && fe.Requires == FeatureOSMData
}

// In build mode adding or editing an area refuses routing_brouter without
// osm_data; in download mode both are accepted.
func TestBuildMode_AreaNeedsMapData(t *testing.T) {
	tx := recTestTx(t)
	ctx := context.Background()
	storeSegmentMode(t, tx, BRouterModeBuild)

	if _, err := CreateArea(ctx, tx, newTestArea("bm-route", FeatureRoutingBRouter), ActionOptions{}); !requirementMissing(err) {
		t.Fatalf("add without map data: %v", err)
	}
	if _, err := CreateArea(ctx, tx, newTestArea("bm-both", FeatureOSMData, FeatureRoutingBRouter), ActionOptions{}); err != nil {
		t.Fatalf("add with map data: %v", err)
	}
	settle(t, tx, "bm-both")
	drop := AreaPatch{Features: []Feature{FeatureRoutingBRouter}, ConfirmRemoveOSM: true}
	if _, err := PatchArea(ctx, tx, "bm-both", drop, ActionOptions{}); !requirementMissing(err) {
		t.Fatalf("remove map data: %v", err)
	}
	// Edits that leave the features alone are not checked.
	label := "Renamed"
	if _, err := PatchArea(ctx, tx, "bm-both", AreaPatch{Label: &label}, ActionOptions{}); err != nil {
		t.Fatalf("rename: %v", err)
	}

	storeSegmentMode(t, tx, BRouterModeDownload)
	if _, err := PatchArea(ctx, tx, "bm-both", drop, ActionOptions{}); err != nil {
		t.Fatalf("remove map data in download mode: %v", err)
	}
	if _, err := CreateArea(ctx, tx, newTestArea("bm-route", FeatureRoutingBRouter), ActionOptions{}); err != nil {
		t.Fatalf("add without map data in download mode: %v", err)
	}
}

// Switching to build is refused while areas have BRouter routing without
// map data; the error names them. Areas being deleted do not count.
func TestBuildMode_WriteNamesAreasWithoutMapData(t *testing.T) {
	tx := recTestTx(t)
	ctx := context.Background()
	if _, err := tx.Exec(ctx, `DELETE FROM geo_areas`); err != nil {
		t.Fatal(err)
	}
	if err := RecordSegmentBuild(ctx, tx, "test-geodata-worker", "", true); err != nil {
		t.Fatal(err)
	}
	for _, n := range []NewArea{
		newTestArea("bm-route", FeatureRoutingBRouter),
		newTestArea("bm-both", FeatureOSMData, FeatureRoutingBRouter),
		newTestArea("bm-gone", FeatureRoutingBRouter),
	} {
		if _, err := CreateArea(ctx, tx, n, ActionOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE geo_areas SET requested_ops = '{delete}' WHERE id = 'bm-gone'`); err != nil {
		t.Fatal(err)
	}
	toBuild := policyWrite(nil, map[string]string{BRouterModeKey: BRouterModeBuild})
	err := settings.CheckWrite(ctx, tx, toBuild)
	pe, ok := errors.AsType[*PolicyError](err)
	if !ok || pe.Code != CodeBuildNeedsMapData || !errors.Is(err, settings.ErrValidation) {
		t.Fatalf("build: %v", err)
	}
	refs, _ := pe.Params["areas"].([]AreaRef)
	if len(refs) != 1 || refs[0] != (AreaRef{ID: "bm-route", Label: "Testland bm-route"}) {
		t.Fatalf("areas = %#v", pe.Params["areas"])
	}
	// Nothing is added on its own: the area keeps its features.
	if a, _ := GetArea(ctx, tx, "bm-route"); a.HasFeature(FeatureOSMData) {
		t.Fatal("map data added")
	}
	settle(t, tx, "bm-route")
	if _, err := PatchArea(ctx, tx, "bm-route", AreaPatch{Features: []Feature{FeatureOSMData, FeatureRoutingBRouter}}, ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := settings.CheckWrite(ctx, tx, toBuild); err != nil {
		t.Fatalf("build after adding map data: %v", err)
	}
}

// An area added while a switch to build is being written cannot slip past
// the check: the write waits for the area's transaction (shared settings
// lock) and then sees the area.
func TestBuildMode_AreaAndSwitchDoNotRace(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	const id = "bm-race"
	keys := []string{BRouterModeKey, DerivedRebuildKey, SegmentBuildKey}
	clear := func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, `DELETE FROM geo_areas WHERE id = $1`, id)
		_, _ = pool.Exec(bg, `DELETE FROM geo_sources WHERE id = $1`, id)
		_, _ = pool.Exec(bg, `DELETE FROM server_settings WHERE key = ANY($1)`, keys)
	}
	clear()
	t.Cleanup(clear)
	if err := RecordSegmentBuild(ctx, pool, "test-geodata-worker", "", true); err != nil {
		t.Fatal(err)
	}
	store := settings.NewSettingsStore(&database.DB{Pool: pool}, nil, "local")

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if _, err := CreateArea(ctx, tx, newTestArea(id, FeatureRoutingBRouter), ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		build := BRouterModeBuild
		_, err := store.Put(ctx, map[string]*string{BRouterModeKey: &build}, "")
		done <- err
	}()
	waited := false
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline) && !waited; {
		if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_locks WHERE locktype = 'advisory' AND NOT granted
			AND database = (SELECT oid FROM pg_database WHERE datname = current_database()))`).Scan(&waited); err != nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	commitErr := tx.Commit(ctx)
	err = <-done
	if commitErr != nil {
		t.Fatal(commitErr)
	}
	if !waited {
		t.Fatal("the settings write did not wait for the area's transaction")
	}
	if pe, ok := errors.AsType[*PolicyError](err); !ok || pe.Code != CodeBuildNeedsMapData {
		t.Fatalf("switch to build after the area committed: %v", err)
	}
}
