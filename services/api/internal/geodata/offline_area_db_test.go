package geodata

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// offlineArea is newTestArea with offline_map at detail (nil = default).
func offlineArea(id string, detail *int, fs ...Feature) NewArea {
	n := newTestArea(id, append(fs, FeatureOfflineMap)...)
	n.OfflineMaxZoom = detail
	return n
}

// wantAreaError fails unless err is an *AreaError with code and returns it.
func wantAreaError(t *testing.T, what string, err error, code string) *AreaError {
	t.Helper()
	ae, ok := errors.AsType[*AreaError](err)
	if !ok || ae.Code != code {
		t.Fatalf("%s = %v, want %s", what, err, code)
	}
	return ae
}

// wantAreaCode fails the test unless err is an AreaError with the given code.
func wantAreaCode(t *testing.T, what string, err error, code string) {
	t.Helper()
	_ = wantAreaError(t, what, err, code)
}

// resetOfflineState makes the transaction see no managed overview and no
// confirmed legacy replacement.
func resetOfflineState(t *testing.T, tx pgx.Tx) {
	t.Helper()
	ctx := context.Background()
	if _, err := tx.Exec(ctx, `DELETE FROM geo_offline_cells WHERE cell = 'overview'`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE geo_offline_state SET legacy_replace_confirmed_at = NULL`); err != nil {
		t.Fatal(err)
	}
}

func legacyConfirmed(t *testing.T, tx pgx.Tx) bool {
	t.Helper()
	var ok bool
	if err := tx.QueryRow(context.Background(),
		`SELECT legacy_replace_confirmed_at IS NOT NULL FROM geo_offline_state`).Scan(&ok); err != nil {
		t.Fatal(err)
	}
	return ok
}

func TestOfflineArea_CreateDetailAndMapOnly(t *testing.T) {
	tx := storeTestTx(t)
	ctx := context.Background()

	// Map only: applied at once, no manual marker, sources kept.
	var eff ActionEffect
	a, err := CreateArea(ctx, tx, offlineArea("st-om-only", nil), ActionOptions{IgnoreDisk: true, Effect: &eff})
	if err != nil {
		t.Fatalf("create map-only: %v", err)
	}
	if a.OfflineMaxZoom == nil || *a.OfflineMaxZoom != DefaultOfflineDetail {
		t.Fatalf("default detail = %v", a.OfflineMaxZoom)
	}
	if a.Pending() || a.AppliedRev != a.DesiredRev || a.ManualRequestedAt != nil || a.ManualIgnoreDisk {
		t.Fatalf("map-only area: rev %d/%d marker %v ignore %v", a.DesiredRev, a.AppliedRev, a.ManualRequestedAt, a.ManualIgnoreDisk)
	}
	if !slices.Equal(a.SourceIDs, []string{"st-om-only"}) || a.OfflineRefreshRequestedAt != nil {
		t.Fatalf("map-only area sources %v refresh %v", a.SourceIDs, a.OfflineRefreshRequestedAt)
	}
	if eff != (ActionEffect{Offline: true}) {
		t.Fatalf("map-only effect = %+v", eff)
	}

	// With map data: pending as any new area, both tasks get work.
	a, err = CreateArea(ctx, tx, offlineArea("st-om-osm", new(15), FeatureOSMData), ActionOptions{Effect: &eff})
	if err != nil {
		t.Fatalf("create osm+offline: %v", err)
	}
	if *a.OfflineMaxZoom != 15 || !a.Pending() || a.ManualRequestedAt == nil {
		t.Fatalf("osm+offline area: detail %v pending %v marker %v", *a.OfflineMaxZoom, a.Pending(), a.ManualRequestedAt)
	}
	if eff != (ActionEffect{Reconcile: true, Offline: true}) {
		t.Fatalf("osm+offline effect = %+v", eff)
	}
	if _, err := CreateArea(ctx, tx, newTestArea("st-om-none", FeatureOSMData), ActionOptions{Effect: &eff}); err != nil {
		t.Fatal(err)
	}
	if eff != (ActionEffect{Reconcile: true}) {
		t.Fatalf("osm-only effect = %+v", eff)
	}

	for _, d := range []int{6, 16, 0} {
		ae := wantAreaError(t, "detail", func() error {
			_, err := CreateArea(ctx, tx, offlineArea("st-om-bad", new(d)), ActionOptions{})
			return err
		}(), CodeOfflineDetailInvalid)
		if ae.Params["min"] != MinOfflineDetail || ae.Params["max"] != MaxOfflineDetail {
			t.Fatalf("detail %d params = %v", d, ae.Params)
		}
	}
	n := newTestArea("st-om-bad", FeatureOSMData)
	n.OfflineMaxZoom = new(12)
	_, err = CreateArea(ctx, tx, n, ActionOptions{})
	wantAreaCode(t, "detail without feature", err, CodeOfflineDetailWithoutFeature)
	if _, err := GetArea(ctx, tx, "st-om-bad"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("refused area stored: %v", err)
	}

	// The low-level insert keeps detail and feature together.
	row := Area{ID: "st-om-row", Kind: AreaKindCatalog, Label: "Row", BBox: n.BBox, Features: []Feature{FeatureOfflineMap}}
	if err := InsertAreaRow(ctx, tx, row); !errors.Is(err, ErrInvalidArea) {
		t.Fatalf("insert without detail = %v", err)
	}
	row.Features, row.OfflineMaxZoom = []Feature{FeatureOSMData}, new(10)
	wantAreaCode(t, "insert detail without feature", InsertAreaRow(ctx, tx, row), CodeOfflineDetailWithoutFeature)
	row.Features = []Feature{FeatureOfflineMap}
	if err := InsertAreaRow(ctx, tx, row); err != nil {
		t.Fatalf("insert map-only row: %v", err)
	}
	if got := mustArea(t, tx, "st-om-row"); *got.OfflineMaxZoom != 10 {
		t.Fatalf("row detail = %v", got.OfflineMaxZoom)
	}
}

func TestOfflineArea_EditDoesNotBumpForTheOfflineMapAlone(t *testing.T) {
	tx := storeTestTx(t)
	ctx := context.Background()
	if _, err := CreateArea(ctx, tx, newTestArea("st-om-edit", FeatureOSMData), ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	settle(t, tx, "st-om-edit")
	edit := func(r EditRequest) (Area, ActionEffect, error) {
		t.Helper()
		var eff ActionEffect
		a, err := EditArea(ctx, tx, "st-om-edit", r, nil, ActionOptions{Effect: &eff})
		return a, eff, err
	}

	// Adding offline_map: no bump, no marker, detail 13, offline work.
	a, eff, err := edit(EditRequest{AddFeatures: []string{"offline_map"}})
	if err != nil {
		t.Fatalf("add offline_map: %v", err)
	}
	if a.DesiredRev != 1 || a.Pending() || a.ManualRequestedAt != nil || *a.OfflineMaxZoom != DefaultOfflineDetail {
		t.Fatalf("after adding: rev %d pending %v marker %v detail %v", a.DesiredRev, a.Pending(), a.ManualRequestedAt, a.OfflineMaxZoom)
	}
	if eff != (ActionEffect{Offline: true}) {
		t.Fatalf("add effect = %+v", eff)
	}
	// The detail alone.
	a, eff, err = edit(EditRequest{OfflineMaxZoom: new(15)})
	if err != nil || *a.OfflineMaxZoom != 15 || a.DesiredRev != 1 || eff != (ActionEffect{Offline: true}) {
		t.Fatalf("detail 15: %v %+v %v", a.OfflineMaxZoom, eff, err)
	}
	// The same detail again changes nothing.
	a, eff, err = edit(EditRequest{OfflineMaxZoom: new(15)})
	if err != nil || eff != (ActionEffect{}) || a.DesiredRev != 1 {
		t.Fatalf("same detail: %+v %v", eff, err)
	}
	// A feature set that keeps offline_map keeps its detail.
	a, _, err = edit(EditRequest{Features: []string{"osm_data", "offline_map"}, Label: new("Neu")})
	if err != nil || *a.OfflineMaxZoom != 15 {
		t.Fatalf("set keeping offline_map: %v %v", a.OfflineMaxZoom, err)
	}
	_, _, err = edit(EditRequest{OfflineMaxZoom: new(5)})
	wantAreaCode(t, "detail 5", err, CodeOfflineDetailInvalid)

	// Adding another feature together with a detail change bumps for the
	// other feature only.
	a, eff, err = edit(EditRequest{AddFeatures: []string{"elevation"}, OfflineMaxZoom: new(11)})
	if err != nil || a.DesiredRev != 2 || a.ManualRequestedAt == nil || *a.OfflineMaxZoom != 11 ||
		eff != (ActionEffect{Reconcile: true, Offline: true}) {
		t.Fatalf("elevation + detail: rev %d marker %v detail %v effect %+v err %v",
			a.DesiredRev, a.ManualRequestedAt, a.OfflineMaxZoom, eff, err)
	}
	settle(t, tx, "st-om-edit")

	// Removing offline_map clears the detail, without a bump.
	a, eff, err = edit(EditRequest{RemoveFeatures: []string{"offline_map"}})
	if err != nil || a.OfflineMaxZoom != nil || a.DesiredRev != 2 || a.Pending() || eff != (ActionEffect{Offline: true}) {
		t.Fatalf("remove offline_map: detail %v rev %d effect %+v err %v", a.OfflineMaxZoom, a.DesiredRev, eff, err)
	}
	// A detail for an area without the feature.
	_, _, err = edit(EditRequest{OfflineMaxZoom: new(12)})
	wantAreaCode(t, "detail without feature", err, CodeOfflineDetailWithoutFeature)
	_, _, err = edit(EditRequest{AddFeatures: []string{"coverage"}, OfflineMaxZoom: new(12)})
	wantAreaCode(t, "detail with another feature", err, CodeOfflineDetailWithoutFeature)
	// Added with a detail.
	a, _, err = edit(EditRequest{Features: []string{"osm_data", "elevation", "offline_map"}, OfflineMaxZoom: new(9)})
	if err != nil || *a.OfflineMaxZoom != 9 || a.DesiredRev != 2 {
		t.Fatalf("set with detail: %v rev %d %v", a.OfflineMaxZoom, a.DesiredRev, err)
	}

	// The low-level patch follows the same rules.
	a, err = PatchArea(ctx, tx, "st-om-edit", AreaPatch{OfflineMaxZoom: new(14)}, ActionOptions{})
	if err != nil || *a.OfflineMaxZoom != 14 || a.DesiredRev != 2 {
		t.Fatalf("patch detail: %v %v", a.OfflineMaxZoom, err)
	}

	// offline_map is not offered on this server.
	if _, err := CreateArea(ctx, tx, newTestArea("st-om-core", FeatureOSMData), ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	notOffline := func(c string) bool { return c != "offline_map" }
	_, err = EditArea(ctx, tx, "st-om-core", EditRequest{AddFeatures: []string{"offline_map"}}, notOffline, ActionOptions{})
	var fe *FeatureError
	if !errors.As(err, &fe) || fe.Code != CodeFeatureNotOffered || fe.Feature != FeatureOfflineMap {
		t.Fatalf("not offered = %v", err)
	}
}

func TestOfflineArea_GateAndLegacyConfirmation(t *testing.T) {
	tx := storeTestTx(t)
	ctx := context.Background()
	resetOfflineState(t, tx)

	for _, reason := range []string{OfflineNoWorker, OfflineStoreUnwritable} {
		_, err := CreateArea(ctx, tx, offlineArea("st-om-gate", nil),
			ActionOptions{Offline: &OfflineGate{Unavailable: reason}})
		if ae := wantAreaError(t, "create "+reason, err, CodeOfflineUnavailable); ae.Params["reason"] != reason {
			t.Fatalf("reason = %v, want %s", ae.Params["reason"], reason)
		}
	}

	legacy := &OfflineGate{LegacyArchive: true}
	_, err := CreateArea(ctx, tx, offlineArea("st-om-gate", nil), ActionOptions{Offline: legacy})
	wantAreaCode(t, "create over legacy", err, CodeOfflineLegacyConfirmRequired)
	if legacyConfirmed(t, tx) {
		t.Fatal("refused create stored the confirmation")
	}
	// An edit adding the feature is refused alike and changes nothing.
	if _, err := CreateArea(ctx, tx, newTestArea("st-om-gate2", FeatureOSMData), ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	_, err = EditArea(ctx, tx, "st-om-gate2", EditRequest{AddFeatures: []string{"offline_map"}, Label: new("X")}, nil,
		ActionOptions{Offline: legacy})
	wantAreaCode(t, "edit over legacy", err, CodeOfflineLegacyConfirmRequired)
	if a := mustArea(t, tx, "st-om-gate2"); a.HasFeature(FeatureOfflineMap) || a.Label == "X" {
		t.Fatalf("refused edit changed the area: %+v", a)
	}
	_, err = EditArea(ctx, tx, "st-om-gate2", EditRequest{AddFeatures: []string{"offline_map"}}, nil,
		ActionOptions{Offline: &OfflineGate{Unavailable: OfflineNoWorker, LegacyArchive: true}})
	wantAreaCode(t, "unavailable first", err, CodeOfflineUnavailable)

	// Confirmed: stored with the area, in the same transaction.
	n := offlineArea("st-om-gate", new(10))
	n.ConfirmLegacyReplace = true
	if _, err := CreateArea(ctx, tx, n, ActionOptions{Offline: legacy}); err != nil {
		t.Fatalf("confirmed create: %v", err)
	}
	if !legacyConfirmed(t, tx) {
		t.Fatal("confirmation not stored")
	}
	// Once confirmed, later areas need no confirmation.
	if _, err := EditArea(ctx, tx, "st-om-gate2", EditRequest{AddFeatures: []string{"offline_map"}}, nil,
		ActionOptions{Offline: legacy}); err != nil {
		t.Fatalf("edit after the confirmation: %v", err)
	}
	// A detail change of an area that has the feature is not checked.
	if _, err := EditArea(ctx, tx, "st-om-gate2", EditRequest{OfflineMaxZoom: new(8)}, nil,
		ActionOptions{Offline: &OfflineGate{Unavailable: OfflineNoWorker}}); err != nil {
		t.Fatalf("detail change while unavailable: %v", err)
	}

	// A managed overview replaces the legacy archive already: no question.
	resetOfflineState(t, tx)
	if _, err := tx.Exec(ctx, `INSERT INTO geo_offline_cells (cell, key, build, min_zoom, max_zoom)
		VALUES ('overview', 'overview/20261207-1.pmtiles', '20261207', 0, 6)`); err != nil {
		t.Fatal(err)
	}
	if _, err := CreateArea(ctx, tx, offlineArea("st-om-gate3", nil), ActionOptions{Offline: legacy}); err != nil {
		t.Fatalf("create with a managed overview: %v", err)
	}
	if legacyConfirmed(t, tx) {
		t.Fatal("confirmation stored although not asked")
	}
	// Without a gate (adoption, tests) nothing is checked.
	resetOfflineState(t, tx)
	if _, err := CreateArea(ctx, tx, offlineArea("st-om-gate4", nil), ActionOptions{}); err != nil {
		t.Fatalf("create without a gate: %v", err)
	}
}

func TestOfflineArea_RefreshSplitPerFeature(t *testing.T) {
	tx := storeTestTx(t)
	ctx := context.Background()
	refresh := func(id string) (Area, ActionEffect, error) {
		t.Helper()
		var eff ActionEffect
		a, err := RequestRefresh(ctx, tx, id, ActionOptions{Effect: &eff})
		return a, eff, err
	}

	// Map only: no ErrNoOSMData, only the offline cells.
	if _, err := CreateArea(ctx, tx, offlineArea("st-om-r1", nil), ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	a, eff, err := refresh("st-om-r1")
	if err != nil {
		t.Fatalf("refresh map-only: %v", err)
	}
	if a.OfflineRefreshRequestedAt == nil || a.RefreshRequestedAt != nil || a.ManualRequestedAt != nil || a.Pending() ||
		eff != (ActionEffect{Offline: true}) {
		t.Fatalf("map-only refresh: offline %v osm %v marker %v effect %+v",
			a.OfflineRefreshRequestedAt, a.RefreshRequestedAt, a.ManualRequestedAt, eff)
	}

	// Map data and offline map: both.
	if _, err := CreateArea(ctx, tx, offlineArea("st-om-r2", nil, FeatureOSMData), ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	settle(t, tx, "st-om-r2")
	a, eff, err = refresh("st-om-r2")
	if err != nil || a.OfflineRefreshRequestedAt == nil || a.RefreshRequestedAt == nil || a.ManualRequestedAt == nil ||
		eff != (ActionEffect{Reconcile: true, Offline: true}) {
		t.Fatalf("osm+offline refresh: offline %v osm %v marker %v effect %+v err %v",
			a.OfflineRefreshRequestedAt, a.RefreshRequestedAt, a.ManualRequestedAt, eff, err)
	}
	// The OSM part refused refuses the whole action.
	settle(t, tx, "st-om-r2")
	if _, err := tx.Exec(ctx, `UPDATE geo_areas SET offline_refresh_requested_at = NULL WHERE id = 'st-om-r2'`); err != nil {
		t.Fatal(err)
	}
	jobID := uuid.NewString()
	if _, err := tx.Exec(ctx, `INSERT INTO background_jobs (id, user_id, job_type, status) VALUES ($1, 'system', 'st_geodata_test', 'running')`, jobID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE geo_areas SET working_job_id = $2, attempt = '{"rev": 1, "refresh_at": "2026-12-08T10:00:00Z"}'::jsonb
		WHERE id = $1`, "st-om-r2", jobID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := refresh("st-om-r2"); !errors.Is(err, ErrAreaWorking) {
		t.Fatalf("refresh during a run serving one = %v", err)
	}
	if a := mustArea(t, tx, "st-om-r2"); a.OfflineRefreshRequestedAt != nil {
		t.Fatal("refused refresh flagged the offline cells")
	}

	// Map data only: unchanged.
	if _, err := CreateArea(ctx, tx, newTestArea("st-om-r3", FeatureOSMData), ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	settle(t, tx, "st-om-r3")
	a, eff, err = refresh("st-om-r3")
	if err != nil || a.OfflineRefreshRequestedAt != nil || a.RefreshRequestedAt == nil || eff != (ActionEffect{Reconcile: true}) {
		t.Fatalf("osm-only refresh: %+v %+v %v", a, eff, err)
	}
	// Neither feature.
	if _, err := CreateArea(ctx, tx, newTestArea("st-om-r4", FeatureElevation), ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := refresh("st-om-r4"); !errors.Is(err, ErrNoOSMData) {
		t.Fatalf("refresh of an elevation area = %v", err)
	}
}

func TestOfflineArea_DeleteRequestsTheOfflineMap(t *testing.T) {
	tx := storeTestTx(t)
	ctx := context.Background()
	if _, err := CreateArea(ctx, tx, offlineArea("st-om-d1", nil), ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	var eff ActionEffect
	a, err := RequestDelete(ctx, tx, "st-om-d1", ActionOptions{Effect: &eff})
	if err != nil || !a.HasOp(OpDelete) || !a.Pending() || eff != (ActionEffect{Reconcile: true, Offline: true}) {
		t.Fatalf("delete map-only: %+v %v", eff, err)
	}
	if _, err := CreateArea(ctx, tx, newTestArea("st-om-d2", FeatureOSMData), ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := RequestDelete(ctx, tx, "st-om-d2", ActionOptions{Effect: &eff}); err != nil || eff != (ActionEffect{Reconcile: true}) {
		t.Fatalf("delete osm-only: %+v %v", eff, err)
	}
	// An action that fails leaves the effect alone.
	eff = ActionEffect{Offline: true}
	if _, err := RequestRefresh(ctx, tx, "st-om-missing", ActionOptions{Effect: &eff}); !errors.Is(err, ErrNotFound) ||
		eff != (ActionEffect{Offline: true}) {
		t.Fatalf("failed action: %+v %v", eff, err)
	}
}

// A map-only area lists its sources but never keeps another area's source
// file: the question "is the file still used" counts areas with osm_data.
func TestOfflineArea_MapOnlyAreasDoNotHoldSourceFiles(t *testing.T) {
	tx := storeTestTx(t)
	ctx := context.Background()
	osmArea := newTestArea("st-om-src", FeatureOSMData)
	if _, err := CreateArea(ctx, tx, osmArea, ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE geo_sources SET state = 'present', size_bytes = 10 WHERE id = 'st-om-src'`); err != nil {
		t.Fatal(err)
	}
	settle(t, tx, "st-om-src")
	mapOnly := Area{ID: "area-0000c001", Kind: AreaKindBBox, Label: "Map", BBox: osmArea.BBox,
		Features: []Feature{FeatureOfflineMap}, SourceIDs: []string{"st-om-src"}, OfflineMaxZoom: new(10)}
	if err := InsertAreaRow(ctx, tx, mapOnly); err != nil {
		t.Fatal(err)
	}
	a := mustArea(t, tx, "st-om-src")
	if own, err := ownSourcePresent(ctx, tx, a); err != nil || !own {
		t.Fatalf("own source with a map-only area beside = %v, %v", own, err)
	}
	if _, err := PatchArea(ctx, tx, "st-om-src", AreaPatch{Features: []Feature{FeatureElevation}}, ActionOptions{}); !errors.Is(err, ErrConfirmRequired) {
		t.Fatalf("removing osm_data with the file only listed by a map-only area = %v", err)
	}
	// An area with osm_data that lists the file keeps it.
	other := mapOnly
	other.ID, other.Features, other.OfflineMaxZoom = "area-0000c002", []Feature{FeatureOSMData}, nil
	if err := InsertAreaRow(ctx, tx, other); err != nil {
		t.Fatal(err)
	}
	if own, err := ownSourcePresent(ctx, tx, a); err != nil || own {
		t.Fatalf("own source with an osm area beside = %v, %v", own, err)
	}
}

func TestOfflineArea_SourceRemoveIgnoresMapOnlyAreas(t *testing.T) {
	e := newStepEnv(t)
	h := e.h
	ctx := context.Background()
	a := e.addRectangle("area-0000c011", "luxembourg")
	n := NewArea{ID: "area-0000c012", Kind: AreaKindBBox, Label: "Karte", BBox: extractBBox,
		Features: []Feature{FeatureOfflineMap}, AutoUpdate: true,
		Sources: []NewSource{{ID: "luxembourg", PBFURL: "https://example.invalid/luxembourg-latest.osm.pbf"}}}
	if _, err := CreateArea(ctx, h.tx, n, ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	shared := e.writeFile("luxembourg-latest.osm.pbf", 3000)
	if _, err := e.run(StepSourceRemove, StepInput{Area: a, Work: Work{Rev: 1, Ops: []Op{OpDelete}}, Reporter: h.rep}); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if !fileGone(t, shared) {
		t.Fatal("source file kept for a map-only area")
	}

	// Control: an area with osm_data keeps it.
	b := e.addRectangle("area-0000c013", "luxembourg")
	e.addRectangle("area-0000c014", "luxembourg")
	shared = e.writeFile("luxembourg-latest.osm.pbf", 3000)
	if _, err := e.run(StepSourceRemove, StepInput{Area: b, Work: Work{Rev: 1, Ops: []Op{OpDelete}}, Reporter: h.rep}); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if fileGone(t, shared) {
		t.Fatal("source file of another osm area deleted")
	}
}

// A map-only area adds no volume to geodata.reconcile.
func TestOfflineArea_MapOnlyAreaLeavesAreaVolumes(t *testing.T) {
	tx := storeTestTx(t)
	ctx := context.Background()
	if _, err := tx.Exec(ctx, `DELETE FROM geo_areas`); err != nil {
		t.Fatal(err)
	}
	if _, err := CreateArea(ctx, tx, newTestArea("st-om-v1", FeatureElevation), ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	before, err := AreaVolumes(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := CreateArea(ctx, tx, offlineArea("st-om-v2", nil), ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := EditArea(ctx, tx, "st-om-v1", EditRequest{AddFeatures: []string{"offline_map"}}, nil, ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	after, err := AreaVolumes(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(before, after) || slices.Contains(after, "") {
		t.Fatalf("AreaVolumes = %q, want %q", after, before)
	}
}

// An area with offline_map whose geometry has no cells (beyond the latitude
// limit of the map tiles) is refused when it is added, gains the feature or
// a new detail, in the preview and when a change is planned; an area stored
// before keeps its other edits.
func TestOfflineArea_RefusedWithoutCells(t *testing.T) {
	tx := storeTestTx(t)
	ctx := context.Background()
	polar := BBox{MinLon: 0, MinLat: 86, MaxLon: 10, MaxLat: 89}
	opts := ActionOptions{IgnoreDisk: true}

	n := offlineArea("st-om-polar", nil)
	n.BBox = polar
	_, err := CreateArea(ctx, tx, n, opts)
	wantAreaCode(t, "add with offline_map", err, CodeOfflineNoCells)

	osm := newTestArea("st-om-polar-osm", FeatureOSMData)
	osm.BBox = polar
	if _, err := CreateArea(ctx, tx, osm, opts); err != nil {
		t.Fatalf("add without offline_map: %v", err)
	}
	_, err = PatchArea(ctx, tx, osm.ID, AreaPatch{Features: []Feature{FeatureOSMData, FeatureOfflineMap}}, opts)
	wantAreaCode(t, "gain offline_map", err, CodeOfflineNoCells)
	_, err = EditArea(ctx, tx, osm.ID, EditRequest{AddFeatures: []string{"offline_map"}}, nil, opts)
	wantAreaCode(t, "edit gaining offline_map", err, CodeOfflineNoCells)

	// The preview of the same edit.
	_, err = BuildPlan(ctx, PlanEnv{DB: tx, Volumes: Volumes{Probe: fakeProbe(5 << 30)}, Now: time.Now},
		[]PlanChange{{Op: ChangeUpdate, ID: osm.ID, Area: &PlanAreaInput{Features: []string{"osm_data", "offline_map"}}}})
	wantAreaCode(t, "preview gaining offline_map", err, CodeOfflineNoCells)

	// A planned change.
	a, err := GetArea(ctx, tx, osm.ID)
	if err != nil {
		t.Fatal(err)
	}
	err = CheckPlannedChange(a, ChangeAreaParams{AddFeatures: []Feature{FeatureOfflineMap}}, BRouterModeDownload, nil)
	wantAreaCode(t, "planned gain", err, CodeOfflineNoCells)

	// An area stored with offline_map before: other edits pass, a new
	// detail is refused.
	if _, err := tx.Exec(ctx, `
		UPDATE geo_areas SET features = '{osm_data,offline_map}', offline_max_zoom = 10 WHERE id = $1`, osm.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := PatchArea(ctx, tx, osm.ID, AreaPatch{Label: new("Polar")}, opts); err != nil {
		t.Fatalf("label of a stored area: %v", err)
	}
	_, err = PatchArea(ctx, tx, osm.ID, AreaPatch{OfflineMaxZoom: new(12)}, opts)
	wantAreaCode(t, "new detail", err, CodeOfflineNoCells)
}
