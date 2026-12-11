package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/geodata"
	"github.com/skadia-app/skadia/services/api/internal/offlinemap"
	"github.com/skadia-app/skadia/services/api/internal/offlinemap/pmtiles"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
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
	if st := e.area("ov-map").FeaturesStatus["offline_map"]; st.State != featureStateFailed || st.CellsFailed != 1 ||
		st.Error == nil || st.Error.Code != geodata.CodeUpstreamUnavailable {
		t.Fatalf("failed status = %+v", st)
	}
	list = decodeAs[[]AvailableGeodataArea](t, e.do(http.MethodGet, "/api/v1/geodata/areas", ""))
	if len(list) != 2 {
		t.Fatalf("failed rebuild hides the map: %+v", list)
	}
}

// offlineGateEnv wires the offline checks of e: the worker state of the
// transaction and a legacy archive while *legacy is true; it counts the
// requested offline runs in *offlineRuns.
func (e *geoTestEnv) offlineGateEnv(legacy *bool, offlineRuns *int) {
	e.h.Offline.Gate = func(ctx context.Context) (*geodata.OfflineGate, error) {
		state, err := geodata.OfflineWorkerState(ctx, e.tx)
		if err != nil {
			return nil, err
		}
		return &geodata.OfflineGate{Unavailable: state, LegacyArchive: *legacy}, nil
	}
	e.h.Offline.RequestRun = func(context.Context, tasks.RequestMode) (tasks.RequestResult, error) {
		*offlineRuns++
		return tasks.RequestResult{Status: tasks.StatusRequested}, nil
	}
}

// machineDetails returns the details of a machine error body.
func machineDetails(t *testing.T, rr *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var body struct {
		Details map[string]any `json:"details"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode %q: %v", rr.Body.String(), err)
	}
	return body.Details
}

func TestGeodataAPI_OfflineMapAreaWrites(t *testing.T) {
	e := newGeoTestEnv(t)
	e.clearOffline()
	legacy, offlineRuns := false, 0
	e.offlineGateEnv(&legacy, &offlineRuns)
	post := func(body string) *httptest.ResponseRecorder {
		return e.do(http.MethodPost, "/api/v1/admin/geodata/areas", body)
	}
	runs := func(what string, reconcile, offline int) {
		t.Helper()
		if e.runs != reconcile || offlineRuns != offline {
			t.Fatalf("%s: runs reconcile %d offline %d, want %d %d", what, e.runs, offlineRuns, reconcile, offline)
		}
	}

	// No worker lists the volume.
	rr := post(`{"kind":"catalog","region_id":"liechtenstein","features":["offline_map"]}`)
	e.expect(rr, http.StatusUnprocessableEntity, geodata.CodeOfflineUnavailable)
	if d := machineDetails(t, rr); d["reason"] != geodata.OfflineNoWorker {
		t.Fatalf("details = %v", d)
	}
	// A live worker failed its write probe of the store.
	e.exec(`INSERT INTO task_workers (worker_id, hostname, runs_tasks, volumes) VALUES ('w-bad', 'h', true, '{osm}')`)
	e.exec(`UPDATE geo_offline_state SET store_probe_errors = '{"w-bad": {"code": "store_unwritable"}}'`)
	rr = post(`{"kind":"catalog","region_id":"liechtenstein","features":["offline_map"]}`)
	e.expect(rr, http.StatusUnprocessableEntity, geodata.CodeOfflineUnavailable)
	if d := machineDetails(t, rr); d["reason"] != geodata.OfflineStoreUnwritable {
		t.Fatalf("details = %v", d)
	}
	runs("refused", 0, 0)

	e.exec(`INSERT INTO task_workers (worker_id, hostname, runs_tasks, volumes) VALUES ('w-om', 'h', true, '{offline_map}')`)
	// Detail out of range, detail without the feature.
	rr = post(`{"kind":"catalog","region_id":"liechtenstein","features":["offline_map"],"offline_detail":16}`)
	e.expect(rr, http.StatusUnprocessableEntity, geodata.CodeOfflineDetailInvalid)
	if d := machineDetails(t, rr); d["min"] != float64(7) || d["max"] != float64(15) {
		t.Fatalf("details = %v", d)
	}
	e.expect(post(`{"kind":"catalog","region_id":"liechtenstein","features":["osm_data"],"offline_detail":12}`),
		http.StatusUnprocessableEntity, geodata.CodeOfflineDetailWithoutFeature)

	// A legacy archive is served: the admin confirms its replacement once.
	legacy = true
	e.expect(post(`{"kind":"catalog","region_id":"liechtenstein","features":["offline_map"]}`),
		http.StatusUnprocessableEntity, geodata.CodeOfflineLegacyConfirmRequired)
	rr = post(`{"kind":"catalog","region_id":"liechtenstein","features":["offline_map"],"confirm_legacy_replace":true}`)
	e.expect(rr, http.StatusCreated, "")
	var confirmed bool
	if err := e.tx.QueryRow(context.Background(),
		`SELECT legacy_replace_confirmed_at IS NOT NULL FROM geo_offline_state`).Scan(&confirmed); err != nil || !confirmed {
		t.Fatalf("confirmation stored = %v, %v", confirmed, err)
	}
	// Map only: the default detail, applied at once, the offline run only.
	v := decodeAs[GeodataAreaView](t, rr)
	if v.OfflineDetail == nil || *v.OfflineDetail != geodata.DefaultOfflineDetail || v.State != areaStateOK {
		t.Fatalf("map-only area = detail %v state %s", v.OfflineDetail, v.State)
	}
	runs("map-only create", 0, 1)

	// With map data both runs; the confirmation holds.
	e.expect(post(`{"kind":"catalog","region_id":"slovenia","features":["osm_data","offline_map"],"offline_detail":11}`),
		http.StatusCreated, "")
	runs("osm and offline create", 1, 2)
	if v := e.area("slovenia"); v.OfflineDetail == nil || *v.OfflineDetail != 11 {
		t.Fatalf("detail = %v", v.OfflineDetail)
	}

	// The detail alone: the offline run only.
	e.expect(e.do(http.MethodPatch, "/api/v1/admin/geodata/areas/liechtenstein", `{"offline_detail":14}`),
		http.StatusOK, "")
	runs("detail", 1, 3)
	e.expect(e.do(http.MethodPatch, "/api/v1/admin/geodata/areas/liechtenstein", `{"offline_detail":4}`),
		http.StatusUnprocessableEntity, geodata.CodeOfflineDetailInvalid)
	// Gaining osm_data on the map-only area: the area's run only.
	e.expect(e.do(http.MethodPatch, "/api/v1/admin/geodata/areas/liechtenstein",
		`{"features":["osm_data","offline_map"]}`), http.StatusOK, "")
	runs("gain osm_data", 2, 3)
	// Dropping offline_map: the offline run only.
	e.settle("slovenia")
	e.expect(e.do(http.MethodPatch, "/api/v1/admin/geodata/areas/slovenia", `{"features":["osm_data"]}`),
		http.StatusOK, "")
	runs("drop offline_map", 2, 4)
	if v := e.area("slovenia"); v.OfflineDetail != nil {
		t.Fatalf("detail after removal = %v", *v.OfflineDetail)
	}
	// Gaining offline_map again is checked again: without a worker it is
	// refused and nothing is requested.
	e.exec(`DELETE FROM task_workers WHERE worker_id = 'w-om'`)
	e.expect(e.do(http.MethodPatch, "/api/v1/admin/geodata/areas/slovenia", `{"features":["osm_data","offline_map"]}`),
		http.StatusUnprocessableEntity, geodata.CodeOfflineUnavailable)
	runs("refused gain", 2, 4)
	// A label change touches no feature: no check, no run.
	e.expect(e.do(http.MethodPatch, "/api/v1/admin/geodata/areas/liechtenstein", `{"label":"LI"}`), http.StatusOK, "")
	runs("label", 2, 4)
}

func TestGeodataAPI_OfflineMapRowActions(t *testing.T) {
	e := newGeoTestEnv(t)
	e.clearOffline()
	legacy, offlineRuns := false, 0
	e.offlineGateEnv(&legacy, &offlineRuns)
	e.createOfflineArea("oa-map", 12)
	e.createOfflineArea("oa-both", 10, geodata.FeatureOSMData)
	e.settle("oa-both")
	e.createOfflineArea("oa-del", 9)

	// "Aktualisieren" on a map-only area: the offline cells only.
	rr := e.do(http.MethodPost, "/api/v1/admin/geodata/areas/oa-map/refresh", "")
	e.expect(rr, http.StatusAccepted, "")
	if e.runs != 0 || offlineRuns != 1 {
		t.Fatalf("map-only refresh: runs %d %d", e.runs, offlineRuns)
	}
	var at *time.Time
	if err := e.tx.QueryRow(context.Background(),
		`SELECT offline_refresh_requested_at FROM geo_areas WHERE id = 'oa-map'`).Scan(&at); err != nil || at == nil {
		t.Fatalf("refresh flag = %v, %v", at, err)
	}
	// Both parts on an area with map data.
	e.expect(e.do(http.MethodPost, "/api/v1/admin/geodata/areas/oa-both/refresh", ""), http.StatusAccepted, "")
	if e.runs != 1 || offlineRuns != 2 {
		t.Fatalf("osm and offline refresh: runs %d %d", e.runs, offlineRuns)
	}
	// Map data only actions stay refused on a map-only area.
	e.expect(e.do(http.MethodPost, "/api/v1/admin/geodata/areas/oa-map/reimport", ""),
		http.StatusUnprocessableEntity, geodataErrNoOSMData)
	// Deleting a map-only area: the area's run removes the row, the
	// offline run its cells.
	e.expect(e.do(http.MethodDelete, "/api/v1/admin/geodata/areas/oa-del?confirm=true", ""), http.StatusAccepted, "")
	if e.runs != 2 || offlineRuns != 3 {
		t.Fatalf("delete: runs %d %d", e.runs, offlineRuns)
	}

	// A planned detail change shows in the area view.
	rr = e.do(http.MethodPost, "/api/v1/admin/geodata/areas/oa-map/planned-changes", `{"date":"2099-01-05","offline_detail":14}`)
	e.expect(rr, http.StatusCreated, "")
	if c := decodeAs[GeodataPlannedChange](t, rr); c.OfflineDetail == nil || *c.OfflineDetail != 14 {
		t.Fatalf("planned change = %+v", c)
	}
	if v := e.area("oa-map"); len(v.PlannedChanges) != 1 || v.PlannedChanges[0].OfflineDetail == nil {
		t.Fatalf("planned changes = %+v", v.PlannedChanges)
	}
	e.expect(e.do(http.MethodPost, "/api/v1/admin/geodata/areas/oa-both/planned-changes",
		`{"date":"2099-01-06","remove_features":["offline_map"],"offline_detail":14}`),
		http.StatusUnprocessableEntity, geodata.CodeOfflineDetailWithoutFeature)
}

func TestGeodataAPI_OfflineMapStorage(t *testing.T) {
	e := newGeoTestEnv(t)
	e.clearOffline()
	e.h.Volumes.Dirs.OfflineMap = t.TempDir()
	e.h.Offline.Store = offlinemap.StoreKindLocal
	e.h.Offline.Legacy = func(context.Context) (offlinemap.LegacyInfo, bool) {
		return offlinemap.LegacyInfo{Path: "/tiles/basemap.pmtiles", Size: 10}, true
	}
	e.createOfflineArea("os-a", 11)
	refA, cell := offlineRef(t, "os-a", 11)
	e.publishOffline(cell, "20261207", 7000, refA)

	rr := e.do(http.MethodGet, "/api/v1/admin/geodata/storage", "")
	e.expect(rr, http.StatusOK, "")
	var body struct {
		FileSystems []geodata.FileSystem `json:"filesystems"`
		Offline     map[string]any       `json:"offline"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	hasVolume := false
	for _, fs := range body.FileSystems {
		hasVolume = hasVolume || slices.Contains(fs.Volumes, "offline_map")
	}
	if !hasVolume {
		t.Errorf("filesystems = %+v, want the offline_map volume", body.FileSystems)
	}
	o := body.Offline
	for _, k := range []string{"mode", "store", "available", "unavailable_reason", "local_store_not_shared", "target", "latest_build", "overview",
		"cells", "move", "schemas", "legacy", "areas", "errors", "settings"} {
		if _, ok := o[k]; !ok {
			t.Errorf("offline has no %q: %v", k, o)
		}
	}
	if o["mode"] != "managed" || o["store"] != "local" || o["available"] != false || o["unavailable_reason"] != "no_worker" ||
		o["local_store_not_shared"] != false || o["move"] != nil {
		t.Errorf("offline = %v", o)
	}
	areas, _ := o["areas"].([]any)
	if len(areas) != 1 || areas[0].(map[string]any)["cells_bytes"] != float64(7000) {
		t.Errorf("areas = %v", o["areas"])
	}
	if l, _ := o["legacy"].(map[string]any); l["present"] != true || l["bytes"] != float64(10) {
		t.Errorf("legacy = %v", o["legacy"])
	}
}

func TestGeodataAPI_OfflineMapPlan(t *testing.T) {
	e := newGeoTestEnv(t)
	e.clearOffline()
	rr := e.do(http.MethodPost, "/api/v1/admin/geodata/plan", `{"changes":[{"op":"add","area":{"kind":"catalog",
		"region_id":"liechtenstein","features":["offline_map"],"offline_detail":11,"confirm_legacy_replace":true}}]}`)
	e.expect(rr, http.StatusOK, "")
	var p struct {
		Areas []struct {
			ID      string               `json:"id"`
			Steps   []any                `json:"steps"`
			Offline *geodata.OfflinePlan `json:"offline"`
		} `json:"areas"`
		Warnings []geodata.PlanWarning `json:"warnings"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &p); err != nil {
		t.Fatal(err)
	}
	if len(p.Areas) != 1 || len(p.Areas[0].Steps) != 0 || p.Areas[0].Offline == nil ||
		p.Areas[0].Offline.MaxZoom != 11 || p.Areas[0].Offline.Cells != 1 {
		t.Fatalf("plan = %s", rr.Body.String())
	}
	// This handler has no upstream: no figures, a warning.
	if !slices.ContainsFunc(p.Warnings, func(w geodata.PlanWarning) bool {
		return w.Code == geodata.WarnOfflineUpstreamUnavailable && w.Params["reason"] == geodata.OfflineUpstreamNotConfigured
	}) {
		t.Fatalf("warnings = %+v", p.Warnings)
	}
	e.expect(e.do(http.MethodPost, "/api/v1/admin/geodata/plan", `{"changes":[{"op":"add","area":{"kind":"catalog",
		"region_id":"liechtenstein","features":["offline_map"],"offline_detail":5}}]}`),
		http.StatusUnprocessableEntity, geodata.CodeOfflineDetailInvalid)
	e.expect(e.do(http.MethodPost, "/api/v1/admin/geodata/plan", `{"changes":[{"op":"add","area":{"kind":"catalog",
		"region_id":"liechtenstein","features":["osm_data"],"offline_detail":12}}]}`),
		http.StatusUnprocessableEntity, geodata.CodeOfflineDetailWithoutFeature)
}

// offlineTestBuild is the one build of offlineTestUpstream, a Monday.
const offlineTestBuild = "20261207"

// offlineTestUpstream returns an upstream client of a synthetic build host
// that serves offlineTestBuild as a minimal archive (one tile) whose
// metadata carries the tile schema version.
func offlineTestUpstream(t *testing.T, version string) *offlinemap.Upstream {
	t.Helper()
	root, err := pmtiles.SerializeEntries([]pmtiles.EntryV3{{TileID: 0, Offset: 0, Length: 4, RunLength: 1}}, pmtiles.Gzip)
	if err != nil {
		t.Fatal(err)
	}
	meta, err := pmtiles.SerializeMetadata(map[string]any{"name": "synthetic", "version": version}, pmtiles.Gzip)
	if err != nil {
		t.Fatal(err)
	}
	h := pmtiles.HeaderV3{SpecVersion: 3, Clustered: true, InternalCompression: pmtiles.Gzip,
		TileCompression: pmtiles.Gzip, TileType: pmtiles.Mvt, AddressedTilesCount: 1, TileEntriesCount: 1,
		TileContentsCount: 1}
	h.RootOffset, h.RootLength = pmtiles.HeaderV3LenBytes, uint64(len(root))
	h.MetadataOffset, h.MetadataLength = h.RootOffset+h.RootLength, uint64(len(meta))
	h.LeafDirectoryOffset = h.MetadataOffset + h.MetadataLength
	h.TileDataOffset, h.TileDataLength = h.LeafDirectoryOffset, 4
	archive := slices.Concat(pmtiles.SerializeHeader(h), root, meta, []byte("tile"))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.TrimPrefix(r.URL.Path, "/") != offlineTestBuild+".pmtiles" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("ETag", `"`+offlineTestBuild+`"`)
		http.ServeContent(w, r, offlineTestBuild+".pmtiles", time.Time{}, bytes.NewReader(archive))
	}))
	t.Cleanup(srv.Close)
	now, _ := time.Parse("20060102", offlineTestBuild)
	up, err := offlinemap.NewUpstream(offlinemap.UpstreamConfig{
		BaseURL: srv.URL, Client: srv.Client(),
		Now:         func() time.Time { return now.Add(12 * time.Hour) },
		Sleep:       func(context.Context, time.Duration) error { return nil },
		BackoffBase: time.Millisecond, BackoffMax: time.Millisecond, MaxAttempts: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	return up
}

func TestGeodataAPI_OfflineMapUpdateAndRetry(t *testing.T) {
	e := newGeoTestEnv(t)
	e.clearOffline()
	legacy, offlineRuns := false, 0
	e.offlineGateEnv(&legacy, &offlineRuns)
	post := func(path, body string) *httptest.ResponseRecorder {
		return e.do(http.MethodPost, "/api/v1/admin/geodata/offline/"+path, body)
	}
	e.expect(post("update", `{}`), http.StatusConflict, geodata.CodeOfflineNothingDesired)
	e.expect(post("update", `{"dry_run":true}`), http.StatusConflict, geodata.CodeOfflineNothingDesired)
	e.expect(post("retry", `{}`), http.StatusConflict, geodata.CodeOfflineNothingFailed)
	e.expect(post("update", `{"dry":true}`), http.StatusBadRequest, "")
	if offlineRuns != 0 {
		t.Fatalf("runs = %d", offlineRuns)
	}

	e.createOfflineArea("ou-a", 10)
	// This handler has no upstream: the dry run cannot size the move.
	rr := post("update", `{"dry_run":true}`)
	e.expect(rr, http.StatusServiceUnavailable, geodata.CodeOfflineUpstreamUnavailable)
	if d := machineDetails(t, rr); d["reason"] != geodata.OfflineUpstreamNotConfigured {
		t.Fatalf("details = %v", d)
	}
	requested := func() bool {
		t.Helper()
		var v bool
		if err := e.tx.QueryRow(context.Background(),
			`SELECT move_requested_at IS NOT NULL FROM geo_offline_state`).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	if requested() {
		t.Fatal("dry run requested a move")
	}
	// A move that cannot start answers as the dry run and is not
	// requested: no upstream, a build of another schema major.
	rr = post("update", "")
	e.expect(rr, http.StatusServiceUnavailable, geodata.CodeOfflineUpstreamUnavailable)
	if d := machineDetails(t, rr); d["reason"] != geodata.OfflineUpstreamNotConfigured {
		t.Fatalf("details = %v", d)
	}
	if requested() || offlineRuns != 0 {
		t.Fatalf("update without upstream: requested %v, runs %d", requested(), offlineRuns)
	}
	e.h.Offline.Upstream = offlineTestUpstream(t, "5.0.0")
	rr = post("update", "")
	e.expect(rr, http.StatusConflict, geodata.CodeOfflineSchemaMismatch)
	if d := machineDetails(t, rr); d["schema"] != "5.0.0" {
		t.Fatalf("details = %v", d)
	}
	if requested() || offlineRuns != 0 {
		t.Fatalf("update on another schema: requested %v, runs %d", requested(), offlineRuns)
	}
	// An empty body starts the move.
	e.h.Offline.Upstream = offlineTestUpstream(t, "4.15.2")
	rr = post("update", "")
	e.expect(rr, http.StatusAccepted, "")
	if v := decodeAs[OfflineRunView](t, rr); v.Status != tasks.StatusRequested || offlineRuns != 1 {
		t.Fatalf("update = %+v, runs %d", v, offlineRuns)
	}
	if !requested() {
		t.Fatal("move not requested")
	}

	_, cell := offlineRef(t, "ou-a", 10)
	e.exec(`INSERT INTO geo_offline_cells (cell, error) VALUES ($1, '{"code":"timeout"}')`, cell.String())
	rr = post("retry", `{}`)
	e.expect(rr, http.StatusAccepted, "")
	if offlineRuns != 2 {
		t.Fatalf("retry runs = %d", offlineRuns)
	}
	var failed bool
	if err := e.tx.QueryRow(context.Background(),
		`SELECT EXISTS (SELECT 1 FROM geo_offline_cells WHERE error IS NOT NULL)`).Scan(&failed); err != nil || failed {
		t.Fatalf("retry left failed cells: %v %v", failed, err)
	}
	// A refused run request answers with its own status.
	e.exec(`UPDATE geo_offline_cells SET error = '{"code":"timeout"}' WHERE cell = $1`, cell.String())
	e.h.Offline.RequestRun = func(context.Context, tasks.RequestMode) (tasks.RequestResult, error) {
		return tasks.RequestResult{}, &tasks.Error{Class: tasks.ClassConflict, Code: "task_disabled"}
	}
	e.expect(post("retry", `{}`), http.StatusConflict, "task_disabled")
}
