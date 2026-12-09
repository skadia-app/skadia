package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/geodata"
	"github.com/skadia-app/skadia/services/api/internal/offlinemap"
)

// offlineTestBox is a synthetic box inside one z6 cell.
var offlineTestBox = geodata.BBox{MinLon: 12.1, MinLat: 46.1, MaxLon: 12.4, MaxLat: 46.4}

// clearOffline makes the transaction see no offline map cells, state or
// worker.
func (e *geoTestEnv) clearOffline() {
	e.t.Helper()
	e.exec(`DELETE FROM geo_offline_cells`)
	e.exec(`DELETE FROM geo_offline_garbage`)
	e.exec(`UPDATE geo_offline_state SET target_build = NULL, target_schema = NULL, move_since = NULL,
		move_requested_at = NULL, latest_build = NULL, latest_checked_at = NULL, bytes_per_second = NULL,
		legacy_replace_confirmed_at = NULL, store_probe_errors = '{}'`)
	e.exec(`DELETE FROM task_workers`)
}

// createOfflineArea stores an area with offline_map at detail in
// offlineTestBox directly (no gate), with the extra features fs.
func (e *geoTestEnv) createOfflineArea(id string, detail int, fs ...geodata.Feature) {
	e.t.Helper()
	_, err := geodata.CreateArea(context.Background(), e.tx, geodata.NewArea{
		ID: id, Kind: geodata.AreaKindCatalog, Label: "Offline " + id, BBox: offlineTestBox,
		Features: append(fs, geodata.FeatureOfflineMap), AutoUpdate: true,
		Sources:        []geodata.NewSource{{ID: id, PBFURL: "https://example.invalid/" + id + "-latest.osm.pbf"}},
		OfflineMaxZoom: &detail,
	}, geodata.ActionOptions{IgnoreDisk: true})
	if err != nil {
		e.t.Fatalf("create offline area %s: %v", id, err)
	}
}

// offlineRef returns the cell input and the one cell of an area in
// offlineTestBox.
func offlineRef(t *testing.T, id string, detail int) (offlinemap.InputRef, offlinemap.CellID) {
	t.Helper()
	spec, err := geodata.OfflineAreaSpec(id, geodata.AreaKindCatalog, offlineTestBox, detail)
	if err != nil {
		t.Fatal(err)
	}
	cells := offlinemap.CellsOf(spec)
	if len(cells) != 1 {
		t.Fatalf("cells of the test box = %v", cells)
	}
	return spec.Ref(), cells[0]
}

// publishOffline writes the published overview and cell c of build holding
// refs.
func (e *geoTestEnv) publishOffline(c offlinemap.CellID, build string, sizeBytes int64, refs ...offlinemap.InputRef) {
	e.t.Helper()
	raw, err := json.Marshal(refs)
	if err != nil {
		e.t.Fatal(err)
	}
	e.exec(`INSERT INTO geo_offline_cells (cell, key, build, schema_version, min_zoom, max_zoom, size_bytes, built_at)
		VALUES ('overview', $1, $2, '4.15.2', 0, 6, 1000, now())
		ON CONFLICT (cell) DO UPDATE SET key = EXCLUDED.key, build = EXCLUDED.build`,
		offlinemap.Key{Overview: true, Build: build, Rev: 1}.String(), build)
	e.exec(`INSERT INTO geo_offline_cells (cell, key, build, schema_version, min_zoom, max_zoom, size_bytes, inputs, built_at)
		VALUES ($1, $2, $3, '4.15.2', 7, 15, $4, $5, now())
		ON CONFLICT (cell) DO UPDATE SET key = EXCLUDED.key, build = EXCLUDED.build, inputs = EXCLUDED.inputs,
		       size_bytes = EXCLUDED.size_bytes, built_at = EXCLUDED.built_at`,
		c.String(), offlinemap.Key{Cell: c, Build: build, Rev: 2}.String(), build, sizeBytes, raw)
}

func TestGeodataAPI_OfflineMapViews(t *testing.T) {
	e := newGeoTestEnv(t)
	e.clearOffline()
	e.createOfflineArea("ov-map", 12)
	e.createOfflineArea("ov-both", 10, geodata.FeatureOSMData)
	e.settle("ov-both")

	// Nothing published: the map-only area has nothing usable, the other
	// one its map data only.
	list := decodeAs[[]AvailableGeodataArea](t, e.do(http.MethodGet, "/api/v1/geodata/areas", ""))
	if len(list) != 1 || !slices.Equal(list[0].Features, []string{"osm_data"}) {
		t.Fatalf("before the build: %+v", list)
	}
	v := e.area("ov-map")
	st := v.FeaturesStatus["offline_map"]
	if st.State != featureStatePending || st.CellsTotal != 1 || st.CellsPresent != 0 {
		t.Fatalf("offline_map status = %+v", st)
	}
	if v.OfflineDetail == nil || *v.OfflineDetail != 12 || v.State != areaStateOK {
		t.Fatalf("view = detail %v state %s", v.OfflineDetail, v.State)
	}
	if v := e.area("ov-both"); v.OfflineDetail == nil || *v.OfflineDetail != 10 {
		t.Fatalf("ov-both detail = %v", v.OfflineDetail)
	}

	// The cell holds ov-map only.
	refMap, cell := offlineRef(t, "ov-map", 12)
	refBoth, _ := offlineRef(t, "ov-both", 10)
	e.publishOffline(cell, "20261207", 5000, refMap)
	list = decodeAs[[]AvailableGeodataArea](t, e.do(http.MethodGet, "/api/v1/geodata/areas", ""))
	byLabel := map[string][]string{}
	for _, a := range list {
		byLabel[a.Label] = a.Features
	}
	if !slices.Equal(byLabel["Offline ov-map"], []string{"offline_map"}) ||
		!slices.Equal(byLabel["Offline ov-both"], []string{"osm_data"}) {
		t.Fatalf("after the first build: %+v", list)
	}
	if st := e.area("ov-map").FeaturesStatus["offline_map"]; st.State != featureStateOK || st.CellsPresent != 1 {
		t.Fatalf("built status = %+v", st)
	}

	// Both areas in the cell; a move the cell has not reached yet shows the
	// feature outdated without putting the area in attention.
	e.publishOffline(cell, "20261207", 5000, refMap, refBoth)
	e.exec(`UPDATE geo_offline_state SET target_build = '20261214', target_schema = '4.15.2', move_since = $1`,
		time.Now().Add(time.Hour))
	list = decodeAs[[]AvailableGeodataArea](t, e.do(http.MethodGet, "/api/v1/geodata/areas", ""))
	for _, a := range list {
		if !slices.Contains(a.Features, "offline_map") {
			t.Fatalf("offline map not available during a move: %+v", list)
		}
	}
	v = e.area("ov-both")
	if st := v.FeaturesStatus["offline_map"]; st.State != featureStateOutdated {
		t.Fatalf("moving status = %+v", st)
	}
	if v.State != areaStateOK {
		t.Fatalf("area state during a move = %s", v.State)
	}
	// A failed rebuild keeps the tiles served and shows the failure.
	e.exec(`UPDATE geo_offline_cells SET error = '{"code":"upstream_unavailable"}' WHERE cell = $1`, cell.String())
	if st := e.area("ov-map").FeaturesStatus["offline_map"]; st.State != featureStateFailed || st.CellsFailed != 1 {
		t.Fatalf("failed status = %+v", st)
	}
	list = decodeAs[[]AvailableGeodataArea](t, e.do(http.MethodGet, "/api/v1/geodata/areas", ""))
	if len(list) != 2 {
		t.Fatalf("failed rebuild hides the map: %+v", list)
	}
}
