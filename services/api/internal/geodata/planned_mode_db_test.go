package geodata

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

// In build mode planning checks the segment mode as PATCH does: a planned
// removal of the map data of an area with BRouter routing, or BRouter
// routing planned for an area without map data, is refused now instead of
// failing on its day. In download mode both are accepted.
func TestPlannedChange_BuildModeNeedsMapData(t *testing.T) {
	h := newChangeHarness(t)
	ctx := context.Background()
	if _, err := h.tx.Exec(ctx, `DELETE FROM task_schedules WHERE task_key = $1`, ChangeAreaKey); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2031, 3, 1, 12, 0, 0, 0, time.UTC)
	both := h.area("pm-both", FeatureOSMData, FeatureRoutingBRouter)
	bare := h.area("pm-bare", FeatureElevation)
	dropMap := PlannedChangeInput{Date: planDate(5), RemoveFeatures: []string{"osm_data"}, Confirmed: true}
	addRouting := PlannedChangeInput{Date: planDate(5), AddFeatures: []string{"routing_brouter"}}

	storeSegmentMode(t, h.tx, BRouterModeBuild)
	if _, err := CreatePlannedChange(ctx, h.tx, both.ID, dropMap, now, nil); !requirementMissing(err) {
		t.Errorf("planned removal of map data in build mode: %v", err)
	}
	if _, err := CreatePlannedChange(ctx, h.tx, bare.ID, addRouting, now, nil); !requirementMissing(err) {
		t.Errorf("planned routing without map data in build mode: %v", err)
	}
	// Routing with map data is fine.
	if _, err := CreatePlannedChange(ctx, h.tx, bare.ID, PlannedChangeInput{Date: planDate(6),
		AddFeatures: []string{"osm_data", "routing_brouter"}}, now, nil); err != nil {
		t.Errorf("planned routing with map data in build mode: %v", err)
	}

	storeSegmentMode(t, h.tx, BRouterModeDownload)
	if _, err := CreatePlannedChange(ctx, h.tx, both.ID, dropMap, now, nil); err != nil {
		t.Errorf("planned removal of map data in download mode: %v", err)
	}
	if _, err := CreatePlannedChange(ctx, h.tx, bare.ID, addRouting, now, nil); err != nil {
		t.Errorf("planned routing without map data in download mode: %v", err)
	}
}

func TestCheckPlannedChange_SegmentMode(t *testing.T) {
	both := Area{ID: "x", Features: []Feature{FeatureOSMData, FeatureRoutingBRouter}}
	routeOnly := Area{ID: "y", Features: []Feature{FeatureRoutingBRouter}}
	drop := ChangeAreaParams{RemoveFeatures: []Feature{FeatureOSMData}, Confirmed: true}
	if err := CheckPlannedChange(both, drop, BRouterModeBuild, nil); !requirementMissing(err) {
		t.Errorf("drop map data in build mode: %v", err)
	}
	if err := CheckPlannedChange(both, drop, BRouterModeDownload, nil); err != nil {
		t.Errorf("drop map data in download mode: %v", err)
	}
	// A change that leaves the features alone is not checked (as PATCH).
	if err := CheckPlannedChange(routeOnly, ChangeAreaParams{AutoUpdate: new(true)}, BRouterModeBuild, nil); err != nil {
		t.Errorf("auto update only: %v", err)
	}
	if err := CheckPlannedChange(routeOnly, ChangeAreaParams{AddFeatures: []Feature{FeatureRoutingBRouter}}, BRouterModeBuild, nil); err != nil {
		t.Errorf("no change of the set: %v", err)
	}
}

// The switch to build mode also looks at the areas' pending planned
// changes: an area whose planned change would leave BRouter routing without
// map data is named, though it has map data today. A planned removal of the
// area ends what is checked.
func TestBuildMode_WriteNamesAreasOfPlannedChanges(t *testing.T) {
	h := newChangeHarness(t)
	ctx := context.Background()
	for _, q := range []string{`DELETE FROM geo_areas`, `DELETE FROM task_schedules WHERE task_key = '` + ChangeAreaKey + `'`} {
		if _, err := h.tx.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if err := RecordSegmentBuild(ctx, h.tx, "test-geodata-worker", "", true); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2031, 3, 1, 12, 0, 0, 0, time.UTC)
	dropping := h.area("pw-drop", FeatureOSMData, FeatureRoutingBRouter)
	gaining := h.area("pw-gain", FeatureElevation)
	removed := h.area("pw-gone", FeatureOSMData, FeatureRoutingBRouter)
	fine := h.area("pw-fine", FeatureOSMData, FeatureRoutingBRouter)
	plan := func(id string, in PlannedChangeInput) {
		t.Helper()
		if _, err := CreatePlannedChange(ctx, h.tx, id, in, now, nil); err != nil {
			t.Fatalf("plan %s: %v", id, err)
		}
	}
	plan(dropping.ID, PlannedChangeInput{Date: planDate(5), RemoveFeatures: []string{"osm_data"}, Confirmed: true})
	plan(gaining.ID, PlannedChangeInput{Date: planDate(5), AddFeatures: []string{"routing_brouter"}})
	plan(removed.ID, PlannedChangeInput{Date: planDate(5), Delete: true, Confirmed: true})
	plan(removed.ID, PlannedChangeInput{Date: planDate(6), RemoveFeatures: []string{"osm_data"}, Confirmed: true})
	plan(fine.ID, PlannedChangeInput{Date: planDate(5), AutoUpdate: new(false)})

	err := settings.CheckWrite(ctx, h.tx, policyWrite(nil, map[string]string{BRouterModeKey: BRouterModeBuild}))
	pe, ok := errors.AsType[*PolicyError](err)
	if !ok || pe.Code != CodeBuildNeedsMapData {
		t.Fatalf("build: %v", err)
	}
	refs, _ := pe.Params["areas"].([]AreaRef)
	var ids []string
	for _, r := range refs {
		ids = append(ids, r.ID)
	}
	if len(ids) != 2 || ids[0] != dropping.ID || ids[1] != gaining.ID {
		t.Fatalf("named areas = %v", ids)
	}
}

// A planned change being stored holds the shared settings lock: a switch to
// build waits for it and then sees the planned change.
func TestBuildMode_PlannedChangeAndSwitchDoNotRace(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	const id = "pm-race"
	keys := []string{BRouterModeKey, DerivedRebuildKey, SegmentBuildKey}
	clear := func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, `DELETE FROM task_schedules WHERE task_key = $1 AND params->>'area_id' = $2`, ChangeAreaKey, id)
		_, _ = pool.Exec(bg, `DELETE FROM geo_areas WHERE id = $1`, id)
		_, _ = pool.Exec(bg, `DELETE FROM geo_sources WHERE id = $1`, id)
		_, _ = pool.Exec(bg, `DELETE FROM server_settings WHERE key = ANY($1)`, keys)
	}
	clear()
	t.Cleanup(clear)
	if err := RecordSegmentBuild(ctx, pool, "test-geodata-worker", "", true); err != nil {
		t.Fatal(err)
	}
	if _, err := CreateArea(ctx, pool, newTestArea(id, FeatureOSMData, FeatureRoutingBRouter), ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE geo_areas SET requested_ops = '{}' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	store := settings.NewSettingsStore(&database.DB{Pool: pool}, nil, "local")

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if _, err := CreatePlannedChange(ctx, tx, id, PlannedChangeInput{Date: "2099-01-01",
		RemoveFeatures: []string{"osm_data"}, Confirmed: true}, time.Now(), nil); err != nil {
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
		t.Fatal("the settings write did not wait for the planned change's transaction")
	}
	if pe, ok := errors.AsType[*PolicyError](err); !ok || pe.Code != CodeBuildNeedsMapData {
		t.Fatalf("switch to build after the planned change committed: %v", err)
	}
}
