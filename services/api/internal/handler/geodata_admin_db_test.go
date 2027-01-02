package handler

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/geodata"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/osm"
	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
	"github.com/skadia-app/skadia/services/api/internal/settings"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// fakeGeodataSettings is an in-memory GeodataSettings. Update applies the
// registered settings write checks (settings.CheckWrite) in q, as the real
// store does in its transaction.
type fakeGeodataSettings struct {
	values map[string]string
	q      settings.Querier
}

func (f *fakeGeodataSettings) Get(key string) settings.CachedSetting {
	return settings.CachedSetting{Value: f.values[key]}
}

// stored returns the value of key as the store resolves it: the stored
// value, else the registered default.
func (f *fakeGeodataSettings) stored(key string) string {
	if v, ok := f.values[key]; ok {
		return v
	}
	return settings.KeysByKey[key].Default
}

func (f *fakeGeodataSettings) Update(ctx context.Context, _ string,
	fn func(cur settings.Current) (map[string]*string, error)) (map[string]string, error) {
	updates, err := fn(f.stored)
	if err != nil || len(updates) == 0 {
		return nil, err
	}
	w := settings.Write{Before: map[string]string{}, After: map[string]string{}, Updated: map[string]bool{}}
	for _, kd := range settings.AllKeys {
		w.Before[kd.Key], w.After[kd.Key] = f.stored(kd.Key), f.stored(kd.Key)
	}
	for k, v := range updates {
		w.Updated[k] = true
		w.After[k] = settings.KeysByKey[k].Default
		if v != nil {
			w.After[k] = *v
		}
	}
	if err := settings.CheckWrite(ctx, f.q, w); err != nil {
		return nil, err
	}
	out := map[string]string{}
	for k, v := range updates {
		if v == nil {
			delete(f.values, k)
			continue
		}
		f.values[k] = *v
		out[k] = *v
	}
	return out, nil
}

// geoTestEnv is a geodata handler on a transaction that is rolled back when
// the test ends; the geodata tables start empty inside it.
type geoTestEnv struct {
	t          *testing.T
	tx         pgx.Tx
	h          *GeodataHandler
	router     chi.Router
	runs       int
	notOffered map[string]bool // capabilities reported as not configured
	settings   *fakeGeodataSettings
	dirs       geodata.Dirs
}

func newGeoTestEnv(t *testing.T) *geoTestEnv {
	t.Helper()
	ctx := context.Background()
	pool := testdb.Open(t)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	for _, table := range []string{"geo_areas", "geo_sources", "geo_artifacts"} {
		if _, err := tx.Exec(ctx, `DELETE FROM `+table); err != nil {
			t.Fatalf("clear %s: %v", table, err)
		}
	}
	base := t.TempDir()
	dirs := geodata.Dirs{
		OSM: filepath.Join(base, "osm"), DEM: filepath.Join(base, "dem"), BRouter: filepath.Join(base, "segments"),
		Routing: filepath.Join(base, "tiles"), Coverage: filepath.Join(base, "coverage"),
	}
	e := &geoTestEnv{t: t, tx: tx, notOffered: map[string]bool{}, dirs: dirs,
		settings: &fakeGeodataSettings{values: map[string]string{}, q: tx}}
	weekly := tasks.Timing{Kind: tasks.KindCalendar, Frequency: tasks.FreqWeekly, Weekday: 1, Time: "03:00"}
	e.h = &GeodataHandler{
		DB:         tx,
		Volumes:    geodata.Volumes{Dirs: dirs},
		Configured: func(c string) bool { return !e.notOffered[c] },
		Settings:   e.settings,
		CheckDisk: func(context.Context, tasks.DiskNeed) tasks.DiskCheck {
			return tasks.DiskCheck{OK: true}
		},
		RequestRun: func(context.Context) error { e.runs++; return nil },
		Schedules: func(context.Context) ([]tasks.Schedule, error) {
			return []tasks.Schedule{
				{TaskKey: geodata.RefreshKey, Enabled: true, Timing: weekly},
				{TaskKey: geodata.RefreshKey, Enabled: false, Timing: tasks.Timing{Kind: tasks.KindInterval, IntervalSeconds: 3600}},
				{TaskKey: geodata.ReconcileKey, Enabled: true, Timing: tasks.Timing{Kind: tasks.KindInterval, IntervalSeconds: 60}},
			}, nil
		},
	}
	r := chi.NewRouter()
	r.Route("/api/v1", func(r chi.Router) {
		r.Route("/admin", e.h.Routes)
		r.Get("/geodata/areas", e.h.ListAvailableAreas)
	})
	e.router = r
	return e
}

func (e *geoTestEnv) do(method, path, body string) *httptest.ResponseRecorder {
	e.t.Helper()
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, path, nil)
	} else {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
	}
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, "00000000-0000-0000-0000-000000000001"))
	rr := httptest.NewRecorder()
	e.router.ServeHTTP(rr, req)
	return rr
}

// expect asserts the status and, for an error, the machine code.
func (e *geoTestEnv) expect(rr *httptest.ResponseRecorder, status int, code string) {
	e.t.Helper()
	if rr.Code != status {
		e.t.Fatalf("status = %d, want %d; body=%s", rr.Code, status, rr.Body.String())
	}
	if code == "" {
		return
	}
	var body struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		e.t.Fatalf("decode error body %q: %v", rr.Body.String(), err)
	}
	if body.Error != code {
		e.t.Fatalf("error code = %q, want %q; body=%s", body.Error, code, rr.Body.String())
	}
}

func decodeAs[T any](t *testing.T, rr *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(rr.Body.Bytes(), &v); err != nil {
		t.Fatalf("decode %q: %v", rr.Body.String(), err)
	}
	return v
}

// create adds a catalogue region with the given features and settles it as
// a successful run would.
func (e *geoTestEnv) create(region string, features ...string) {
	e.t.Helper()
	body, _ := json.Marshal(map[string]any{"kind": "catalog", "region_id": region, "features": features})
	e.expect(e.do(http.MethodPost, "/api/v1/admin/geodata/areas", string(body)), http.StatusCreated, "")
}

func (e *geoTestEnv) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.tx.Exec(context.Background(), sql, args...); err != nil {
		e.t.Fatalf("exec %q: %v", sql, err)
	}
}

// settle records the area as applied and imported once, its features built.
func (e *geoTestEnv) settle(id string) {
	e.t.Helper()
	e.exec(`UPDATE geo_areas SET applied_rev = desired_rev, refresh_requested_at = NULL, requested_ops = '{}',
		manual_requested_at = NULL, manual_ignore_disk = false, osm_generation = 1, enriched_generation = 1,
		osm_source_timestamp = now() - interval '2 days',
		derived_generation = '{"coverage":1,"routing_badrouter":1}' WHERE id = $1`, id)
}

func (e *geoTestEnv) area(id string) GeodataAreaView {
	e.t.Helper()
	views, err := e.h.areaViews(context.Background(), []string{id}, true)
	if err != nil {
		e.t.Fatalf("area views: %v", err)
	}
	if len(views) != 1 {
		e.t.Fatalf("area %s not found", id)
	}
	return views[0]
}

func TestGeodataAPI_Unavailable(t *testing.T) {
	r := chi.NewRouter()
	(&GeodataHandler{}).Routes(r)
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/geodata/areas", nil))
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rr.Code)
	}
}

func TestGeodataAPI_CreateArea(t *testing.T) {
	e := newGeoTestEnv(t)
	e.settings.values[geodata.DefaultsKey] = `{"features":["osm_data"],"auto_update":false}`

	rr := e.do(http.MethodPost, "/api/v1/admin/geodata/areas",
		`{"kind":"catalog","region_id":"liechtenstein","features":["osm_data","elevation"],"ignore_disk_check":true}`)
	e.expect(rr, http.StatusCreated, "")
	a := decodeAs[GeodataAreaView](t, rr)
	if a.ID != "liechtenstein" || a.Kind != "catalog" || a.Label != "Liechtenstein" {
		t.Fatalf("area = %+v", a)
	}
	if !slices.Equal(a.Features, []string{"osm_data", "elevation"}) || a.State != areaStatePending || !a.ManualRequest {
		t.Errorf("features %v, state %q, manual %v", a.Features, a.State, a.ManualRequest)
	}
	if a.AutoUpdate {
		t.Error("auto_update not taken from the server standard")
	}
	if len(a.Categories) != 0 || len(a.CategoriesAll) != len(geodata.AllCategories()) {
		t.Errorf("categories %v, all %d", a.Categories, len(a.CategoriesAll))
	}
	if len(a.Sources) != 1 || a.Sources[0].ID != "liechtenstein" || a.Sources[0].State != geodata.SourceKnown {
		t.Errorf("sources = %+v", a.Sources)
	}
	if st := a.FeaturesStatus["elevation"]; st.State != featureStatePending || st.CellsTotal == 0 {
		t.Errorf("elevation status = %+v", st)
	}
	if a.Update.PeriodSeconds == nil || *a.Update.PeriodSeconds != 7*24*3600 {
		t.Errorf("update period = %v, want one week", a.Update.PeriodSeconds)
	}
	if e.runs != 1 {
		t.Errorf("runs requested = %d, want 1", e.runs)
	}
	stored, err := geodata.GetArea(context.Background(), e.tx, "liechtenstein")
	if err != nil || !stored.ManualIgnoreDisk {
		t.Errorf("stored area: ignore disk %v, err %v", stored.ManualIgnoreDisk, err)
	}

	// The id exists.
	e.expect(e.do(http.MethodPost, "/api/v1/admin/geodata/areas",
		`{"kind":"catalog","region_id":"liechtenstein","features":["osm_data"]}`), http.StatusConflict, geodataErrAreaExists)

	e.notOffered[capabilities.KeyRoutingTiles] = true
	for _, tc := range []struct{ body, code string }{
		{`{"kind":"catalog","region_id":"atlantis","features":["osm_data"]}`, geodataErrUnknownRegion},
		{`{"kind":"bbox","region_id":"austria","features":["osm_data"]}`, geodataErrInvalidArea},
		{`{"kind":"square","region_id":"austria","features":["osm_data"]}`, geodataErrInvalidArea},
		{`{"kind":"catalog","region_id":"austria","label":"Mine","features":["osm_data"]}`, geodataErrInvalidArea},
		// No longer upstream: listed in the catalogue, not offered for adding.
		{`{"kind":"catalog","region_id":"san-marino","features":["osm_data"]}`, geodataErrUnknownRegion},
		{`{"kind":"catalog","region_id":"austria","features":["coverage"]}`, geodata.CodeRequirementMissing},
		{`{"kind":"catalog","region_id":"austria","features":[]}`, geodata.CodeNoFeature},
		{`{"kind":"catalog","region_id":"austria","features":["teleport"]}`, geodata.CodeUnknownFeature},
		{`{"kind":"catalog","region_id":"austria","features":["osm_data","elevation","coverage","routing_badrouter"]}`,
			geodata.CodeFeatureNotOffered},
		{`{"kind":"catalog","region_id":"austria","features":["osm_data"],"categories":["nonsense"]}`, geodata.CodeUnknownCategory},
	} {
		e.expect(e.do(http.MethodPost, "/api/v1/admin/geodata/areas", tc.body), http.StatusUnprocessableEntity, tc.code)
	}
	e.expect(e.do(http.MethodPost, "/api/v1/admin/geodata/areas", `{"kind":"catalog","bogus":1}`),
		http.StatusBadRequest, geodataErrInvalidRequest)
	if e.runs != 1 {
		t.Errorf("rejected requests requested runs: %d", e.runs)
	}
}

func TestGeodataAPI_CatalogMarksInstalledAreas(t *testing.T) {
	e := newGeoTestEnv(t)
	e.create("liechtenstein", "osm_data")
	e.exec(`UPDATE geo_sources SET size_bytes = 6 * 1048576 + 1 WHERE id = 'liechtenstein'`)

	rr := e.do(http.MethodGet, "/api/v1/admin/geodata/catalog", "")
	e.expect(rr, http.StatusOK, "")
	entries := decodeAs[[]GeodataCatalogEntry](t, rr)
	if len(entries) != len(osm.Regions) {
		t.Fatalf("entries = %d, want %d", len(entries), len(osm.Regions))
	}
	for _, c := range entries {
		switch c.ID {
		case "liechtenstein":
			if !c.Installed || c.SizeMB != 7 || c.Continent == "" || c.BBox.MaxLon <= c.BBox.MinLon {
				t.Errorf("liechtenstein = %+v", c)
			}
		case "austria":
			if c.Installed {
				t.Error("austria marked installed")
			}
		}
	}
}

func TestGeodataAPI_AreaStates(t *testing.T) {
	e := newGeoTestEnv(t)
	ctx := context.Background()
	e.create("liechtenstein", "osm_data", "elevation", "coverage")
	e.settle("liechtenstein")

	// Settled with every elevation cell present: ok.
	cells := geodata.CellIDsFor(geodata.KindDEMCell, geodata.RegionBBox(mustRegion(t, "liechtenstein")))
	var arts []geodata.Artifact
	for _, c := range cells {
		arts = append(arts, geodata.Artifact{Kind: geodata.KindDEMCell, Cell: c, State: geodata.ArtifactPresent})
	}
	if err := geodata.UpsertArtifacts(ctx, e.tx, arts); err != nil {
		t.Fatal(err)
	}
	a := e.area("liechtenstein")
	if a.State != areaStateOK || !a.OSM.HasData || a.OSM.Generation != 1 || a.OSM.SourceTimestamp == nil {
		t.Fatalf("settled area = state %q, osm %+v", a.State, a.OSM)
	}
	if st := a.FeaturesStatus["elevation"]; st.State != featureStateOK || st.CellsPresent != len(cells) {
		t.Errorf("elevation = %+v", st)
	}
	if st := a.FeaturesStatus["coverage"]; st.State != featureStateOK || st.BuiltFromTimestamp == nil {
		t.Errorf("coverage = %+v", st)
	}

	// Map data newer than the derived data: outdated, attention.
	e.exec(`UPDATE geo_areas SET osm_generation = 2, enriched_generation = 2 WHERE id = 'liechtenstein'`)
	a = e.area("liechtenstein")
	if a.State != areaStateAttention || a.FeaturesStatus["coverage"].State != featureStateOutdated {
		t.Errorf("outdated: state %q, coverage %+v", a.State, a.FeaturesStatus["coverage"])
	}
	e.settle("liechtenstein")

	// Map data older than 90 days with updates on: attention; with updates
	// off: ok (a hint only).
	e.exec(`UPDATE geo_areas SET osm_source_timestamp = now() - interval '100 days' WHERE id = 'liechtenstein'`)
	if s := e.area("liechtenstein").State; s != areaStateAttention {
		t.Errorf("old data, updates on: %q", s)
	}
	e.exec(`UPDATE geo_areas SET auto_update = false WHERE id = 'liechtenstein'`)
	if s := e.area("liechtenstein").State; s != areaStateOK {
		t.Errorf("old data, updates off: %q", s)
	}

	// A failed import with pending work: failed; osm_data failed.
	e.exec(`UPDATE geo_areas SET desired_rev = desired_rev + 1,
		last_error = '{"code":"osm.import.failed","step":"osm_import"}' WHERE id = 'liechtenstein'`)
	a = e.area("liechtenstein")
	if a.State != areaStateFailed || a.FeaturesStatus["osm_data"].State != featureStateFailed || !a.OSM.LastImportFailed {
		t.Errorf("failed import: state %q, osm_data %+v, osm %+v", a.State, a.FeaturesStatus["osm_data"], a.OSM)
	}
	// An attention code.
	e.exec(`UPDATE geo_areas SET last_error = '{"code":"no_data","step":"osm_import"}' WHERE id = 'liechtenstein'`)
	if s := e.area("liechtenstein").State; s != areaStateAttention {
		t.Errorf("no_data: %q", s)
	}
	// Failed before adoption, nothing pending: the area is failed, its map
	// data stays usable.
	e.settle("liechtenstein")
	e.exec(`UPDATE geo_areas SET last_error = '{"code":"failed_before_adoption","step":"osm_import"}' WHERE id = 'liechtenstein'`)
	a = e.area("liechtenstein")
	if a.State != areaStateFailed || a.FeaturesStatus["osm_data"].State != featureStateOK || !a.OSM.LastImportFailed {
		t.Errorf("failed before adoption: state %q, osm_data %+v", a.State, a.FeaturesStatus["osm_data"])
	}

	// A running job applies it: working.
	e.exec(`UPDATE geo_areas SET last_error = NULL, desired_rev = desired_rev + 1 WHERE id = 'liechtenstein'`)
	jobID := uuid.NewString()
	e.exec(`INSERT INTO background_jobs (id, user_id, job_type, status) VALUES ($1, 'system', 'geodata.reconcile', 'running')`, jobID)
	e.exec(`UPDATE geo_areas SET working_job_id = $1, working_step = 'dem_download' WHERE id = 'liechtenstein'`, jobID)
	if a := e.area("liechtenstein"); a.State != areaStateWorking || a.WorkingJobID == nil || *a.WorkingJobID != jobID {
		t.Errorf("running job: state %q, working job %v", a.State, a.WorkingJobID)
	}
	// The job ended without the area recording it: no longer working.
	e.exec(`UPDATE background_jobs SET status = 'failed' WHERE id = $1`, jobID)
	if a := e.area("liechtenstein"); a.State != areaStatePending || a.WorkingJobID != nil {
		t.Errorf("ended job: state %q, working job %v", a.State, a.WorkingJobID)
	}

	// Run statistics give the update duration.
	e.exec(`UPDATE geo_areas SET last_run_stats = '{"source_fetch":{"seconds":10},"osm_import":{"seconds":20},"dem_download":{"seconds":99}}'
		WHERE id = 'liechtenstein'`)
	if u := e.area("liechtenstein").Update; u.LastSeconds == nil || *u.LastSeconds != 30 {
		t.Errorf("update = %+v", u)
	}
	// Merged figures of two runs: only the steps of the last run count.
	e.exec(`UPDATE geo_areas SET last_run_stats = '{
		"source_fetch":{"seconds":10,"run_at":"2026-12-01T00:00:00Z"},
		"osm_import":{"seconds":20,"run_at":"2026-12-08T00:00:00Z"},
		"osm_enrich":{"seconds":5,"run_at":"2026-12-08T00:00:00Z"}}'
		WHERE id = 'liechtenstein'`)
	if u := e.area("liechtenstein").Update; u.LastSeconds == nil || *u.LastSeconds != 25 {
		t.Errorf("last run update = %+v", u)
	}
}

func TestGeodataAPI_ContinuesAtAndHiresCells(t *testing.T) {
	e := newGeoTestEnv(t)
	e.create("liechtenstein", "osm_data", "elevation")
	a, err := geodata.GetArea(context.Background(), e.tx, "liechtenstein")
	if err != nil {
		t.Fatal(err)
	}
	// An attempt that did the fetch before an orderly restart.
	attempt, _ := json.Marshal(geodata.Attempt{Rev: a.DesiredRev, Done: []string{string(geodata.StepSourceFetch)}})
	e.exec(`UPDATE geo_areas SET attempt = $2 WHERE id = $1`, "liechtenstein", attempt)
	if got := e.area("liechtenstein").ContinuesAt; got == nil || *got != string(geodata.StepOSMImport) {
		t.Errorf("continues_at = %v, want osm_import", got)
	}

	// A higher-resolution elevation file for one cell of the area.
	cells := geodata.CellIDsFor(geodata.KindDEMCell, a.BBox)
	hires := filepath.Join(e.dirs.DEM, "sonny-1")
	if err := os.MkdirAll(hires, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hires, cells[0]+".hgt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hires, "N00E000.hgt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if n := e.area("liechtenstein").HiresDEMCells; n != 1 {
		t.Errorf("hires cells = %d, want 1", n)
	}
}

func TestGeodataAPI_PatchArea(t *testing.T) {
	e := newGeoTestEnv(t)
	e.create("liechtenstein", "osm_data", "elevation")
	e.settle("liechtenstein")
	runs := e.runs

	// Label only: no work, no run.
	rr := e.do(http.MethodPatch, "/api/v1/admin/geodata/areas/liechtenstein", `{"label":"Ländle","auto_update":false}`)
	e.expect(rr, http.StatusOK, "")
	if a := decodeAs[GeodataAreaView](t, rr); a.Label != "Ländle" || a.AutoUpdate || a.State != areaStateOK || a.ManualRequest {
		t.Errorf("after rename: %+v", a)
	}
	if e.runs != runs {
		t.Error("a rename requested a run")
	}

	// Removing osm_data needs the confirmation.
	e.expect(e.do(http.MethodPatch, "/api/v1/admin/geodata/areas/liechtenstein", `{"features":["elevation"]}`),
		http.StatusUnprocessableEntity, geodataErrConfirmRequired)
	rr = e.do(http.MethodPatch, "/api/v1/admin/geodata/areas/liechtenstein?confirm=true", `{"features":["elevation"]}`)
	e.expect(rr, http.StatusOK, "")
	if a := decodeAs[GeodataAreaView](t, rr); !slices.Contains(a.RequestedOps, "remove_osm") || a.State != areaStatePending {
		t.Errorf("after removing osm_data: ops %v, state %q", a.RequestedOps, a.State)
	}
	if e.runs != runs+1 {
		t.Errorf("runs = %d, want %d", e.runs, runs+1)
	}

	// A feature the server does not offer cannot be added; one the area
	// keeps is accepted.
	e.notOffered[capabilities.KeyDEMCorrection] = true
	e.notOffered[capabilities.KeyOSMImport] = true
	e.expect(e.do(http.MethodPatch, "/api/v1/admin/geodata/areas/liechtenstein", `{"features":["elevation","osm_data"]}`),
		http.StatusUnprocessableEntity, geodata.CodeFeatureNotOffered)
	e.expect(e.do(http.MethodPatch, "/api/v1/admin/geodata/areas/liechtenstein", `{"features":["elevation"],"categories":["ways"]}`),
		http.StatusOK, "")

	e.expect(e.do(http.MethodPatch, "/api/v1/admin/geodata/areas/atlantis", `{"label":"x"}`),
		http.StatusNotFound, geodataErrNotFound)
	e.expect(e.do(http.MethodPatch, "/api/v1/admin/geodata/areas/Not_Valid", `{"label":"x"}`),
		http.StatusNotFound, geodataErrNotFound)
	e.expect(e.do(http.MethodPatch, "/api/v1/admin/geodata/areas/liechtenstein", `{"label":""}`),
		http.StatusUnprocessableEntity, geodataErrInvalidArea)
}

func TestGeodataAPI_DeleteArea(t *testing.T) {
	e := newGeoTestEnv(t)
	e.create("liechtenstein", "osm_data")
	e.settle("liechtenstein")

	e.expect(e.do(http.MethodDelete, "/api/v1/admin/geodata/areas/liechtenstein", ""),
		http.StatusUnprocessableEntity, geodataErrConfirmRequired)

	jobID := uuid.NewString()
	e.exec(`INSERT INTO background_jobs (id, user_id, job_type, status) VALUES ($1, 'system', 'geodata.reconcile', 'running')`, jobID)
	e.exec(`UPDATE geo_areas SET working_job_id = $1 WHERE id = 'liechtenstein'`, jobID)
	e.expect(e.do(http.MethodDelete, "/api/v1/admin/geodata/areas/liechtenstein?confirm=true", ""),
		http.StatusConflict, geodataErrAreaWorking)
	e.exec(`UPDATE background_jobs SET status = 'completed' WHERE id = $1`, jobID)

	runs := e.runs
	rr := e.do(http.MethodDelete, "/api/v1/admin/geodata/areas/liechtenstein?confirm=true", "")
	e.expect(rr, http.StatusAccepted, "")
	if a := decodeAs[GeodataAreaView](t, rr); a.State != areaStateDeleting || !slices.Contains(a.RequestedOps, "delete") {
		t.Errorf("after delete: state %q, ops %v", a.State, a.RequestedOps)
	}
	if e.runs != runs+1 {
		t.Error("delete requested no run")
	}
	// Actions on an area being deleted are refused.
	e.expect(e.do(http.MethodPost, "/api/v1/admin/geodata/areas/liechtenstein/refresh", ""),
		http.StatusConflict, geodataErrAreaDeleting)
	e.expect(e.do(http.MethodDelete, "/api/v1/admin/geodata/areas/atlantis?confirm=true", ""),
		http.StatusNotFound, geodataErrNotFound)
}

func TestGeodataAPI_RowActions(t *testing.T) {
	e := newGeoTestEnv(t)
	e.create("liechtenstein", "osm_data", "elevation", "coverage")
	e.settle("liechtenstein")
	e.create("slovenia", "elevation")
	e.settle("slovenia")

	runs := e.runs
	for _, action := range []string{"refresh", "redownload", "rebuild", "reimport"} {
		rr := e.do(http.MethodPost, "/api/v1/admin/geodata/areas/liechtenstein/"+action, `{"ignore_disk_check":true}`)
		e.expect(rr, http.StatusAccepted, "")
		if a := decodeAs[GeodataAreaView](t, rr); !a.ManualRequest || a.State != areaStatePending {
			t.Errorf("%s: manual %v, state %q", action, a.ManualRequest, a.State)
		}
	}
	if e.runs != runs+4 {
		t.Errorf("runs = %d, want %d", e.runs, runs+4)
	}
	a := e.area("liechtenstein")
	for _, op := range []string{"redownload", "rebuild", "reimport"} {
		if !slices.Contains(a.RequestedOps, op) {
			t.Errorf("op %s missing: %v", op, a.RequestedOps)
		}
	}
	if a.FeaturesStatus["coverage"].State != featureStatePending || a.FeaturesStatus["osm_data"].State != featureStatePending {
		t.Errorf("feature states after rebuild/reimport: %+v", a.FeaturesStatus)
	}

	// Retry while work is pending; an empty body is accepted.
	e.exec(`UPDATE geo_areas SET last_error = '{"code":"timeout"}', next_attempt_at = now() + interval '1 hour'
		WHERE id = 'liechtenstein'`)
	rr := e.do(http.MethodPost, "/api/v1/admin/geodata/areas/liechtenstein/retry", "")
	e.expect(rr, http.StatusAccepted, "")
	if a := decodeAs[GeodataAreaView](t, rr); a.LastError != nil || a.NextAttemptAt != nil {
		t.Errorf("retry kept the error: %+v %v", a.LastError, a.NextAttemptAt)
	}

	// Refused actions.
	e.expect(e.do(http.MethodPost, "/api/v1/admin/geodata/areas/slovenia/retry", "{}"),
		http.StatusConflict, geodataErrNothingPending)
	e.expect(e.do(http.MethodPost, "/api/v1/admin/geodata/areas/slovenia/refresh", "{}"),
		http.StatusUnprocessableEntity, geodataErrNoOSMData)
	e.expect(e.do(http.MethodPost, "/api/v1/admin/geodata/areas/slovenia/rebuild", "{}"),
		http.StatusUnprocessableEntity, geodataErrNothingToBuild)
	e.expect(e.do(http.MethodPost, "/api/v1/admin/geodata/areas/slovenia/explode", "{}"),
		http.StatusNotFound, geodataErrNotFound)
	e.expect(e.do(http.MethodPost, "/api/v1/admin/geodata/areas/atlantis/refresh", "{}"),
		http.StatusNotFound, geodataErrNotFound)
	e.expect(e.do(http.MethodPost, "/api/v1/admin/geodata/areas/slovenia/reimport", `{"force":true}`),
		http.StatusBadRequest, geodataErrInvalidRequest)
}

// rebuild_outdated asks for the outdated derived cells of an area without
// forcing every cell: it adds the op, sets the manual marker and requests a
// run; an area without derived data is refused.
func TestGeodataAPI_RebuildOutdatedAction(t *testing.T) {
	e := newGeoTestEnv(t)
	e.create("liechtenstein", "osm_data", "elevation", "coverage")
	e.settle("liechtenstein")
	e.create("slovenia", "elevation")
	e.settle("slovenia")

	runs := e.runs
	rr := e.do(http.MethodPost, "/api/v1/admin/geodata/areas/liechtenstein/rebuild_outdated", "{}")
	e.expect(rr, http.StatusAccepted, "")
	a := decodeAs[GeodataAreaView](t, rr)
	if !a.ManualRequest || a.State != areaStatePending || !slices.Equal(a.RequestedOps, []string{"rebuild_outdated"}) {
		t.Fatalf("after rebuild_outdated: manual %v, state %q, ops %v", a.ManualRequest, a.State, a.RequestedOps)
	}
	if e.runs != runs+1 {
		t.Errorf("runs = %d, want %d", e.runs, runs+1)
	}
	e.expect(e.do(http.MethodPost, "/api/v1/admin/geodata/areas/slovenia/rebuild_outdated", "{}"),
		http.StatusUnprocessableEntity, geodataErrNothingToBuild)
}

func TestGeodataAPI_Plan(t *testing.T) {
	e := newGeoTestEnv(t)
	e.create("liechtenstein", "osm_data")
	e.settle("liechtenstein")

	// The client's add change: id and the create body.
	rr := e.do(http.MethodPost, "/api/v1/admin/geodata/plan", `{"changes":[
		{"op":"add","id":"slovenia","area":{"kind":"catalog","region_id":"slovenia","features":["osm_data","elevation"],
		 "auto_update":true,"ignore_disk_check":false}},
		{"op":"update","id":"liechtenstein","area":{"categories":["ways"],"label":"x"}}]}`)
	e.expect(rr, http.StatusOK, "")
	plan := decodeAs[geodata.Plan](t, rr)
	if len(plan.Areas) != 2 || plan.Areas[0].ID != "slovenia" || !plan.OK {
		t.Fatalf("plan = %+v", plan)
	}
	if !plan.Areas[0].HasStep(geodata.StepSourceFetch) || !plan.Areas[0].HasStep(geodata.StepDEMDownload) {
		t.Errorf("steps of the new area = %+v", plan.Areas[0].Steps)
	}
	var raw map[string]any
	_ = json.Unmarshal(rr.Body.Bytes(), &raw)
	for _, k := range []string{"areas", "totals", "ok", "warnings"} {
		if _, ok := raw[k]; !ok {
			t.Errorf("plan JSON misses %q: %s", k, rr.Body.String())
		}
	}
	// Nothing was written.
	if _, err := geodata.GetArea(context.Background(), e.tx, "slovenia"); err == nil {
		t.Error("the plan created the area")
	}

	e.expect(e.do(http.MethodPost, "/api/v1/admin/geodata/plan",
		`{"changes":[{"op":"add","area":{"kind":"catalog","region_id":"liechtenstein","features":["osm_data"]}}]}`),
		http.StatusConflict, geodataErrAreaExists)
	e.expect(e.do(http.MethodPost, "/api/v1/admin/geodata/plan", `{"changes":[{"op":"refresh","id":"atlantis"}]}`),
		http.StatusNotFound, geodataErrNotFound)
	e.expect(e.do(http.MethodPost, "/api/v1/admin/geodata/plan",
		`{"changes":[{"op":"add","area":{"kind":"catalog","region_id":"atlantis","features":["osm_data"]}}]}`),
		http.StatusUnprocessableEntity, geodataErrUnknownRegion)
	e.notOffered[capabilities.KeyDEMCorrection] = true
	e.expect(e.do(http.MethodPost, "/api/v1/admin/geodata/plan",
		`{"changes":[{"op":"update","id":"liechtenstein","area":{"features":["osm_data","elevation"]}}]}`),
		http.StatusUnprocessableEntity, geodata.CodeFeatureNotOffered)
	e.expect(e.do(http.MethodPost, "/api/v1/admin/geodata/plan", `{"changes":[]}`),
		http.StatusBadRequest, geodataErrInvalidRequest)
	e.expect(e.do(http.MethodPost, "/api/v1/admin/geodata/plan", `{"changes":[{"op":"teleport","id":"liechtenstein"}]}`),
		http.StatusBadRequest, geodataErrInvalidRequest)

	// Retry previews the stored area's pending work; a settled area has none.
	e.expect(e.do(http.MethodPost, "/api/v1/admin/geodata/plan", `{"changes":[{"op":"retry","id":"liechtenstein"}]}`),
		http.StatusConflict, geodataErrNothingPending)
	e.exec(`UPDATE geo_areas SET desired_rev = applied_rev + 1, last_error = '{"code":"timeout"}' WHERE id = 'liechtenstein'`)
	rr = e.do(http.MethodPost, "/api/v1/admin/geodata/plan", `{"changes":[{"op":"retry","id":"liechtenstein"}]}`)
	e.expect(rr, http.StatusOK, "")
	if p := decodeAs[geodata.Plan](t, rr); len(p.Areas) != 1 || p.Areas[0].ID != "liechtenstein" {
		t.Errorf("retry plan = %+v", p)
	}
}

func TestGeodataAPI_StorageAndDefaults(t *testing.T) {
	e := newGeoTestEnv(t)

	rr := e.do(http.MethodGet, "/api/v1/admin/geodata/storage", "")
	e.expect(rr, http.StatusOK, "")
	var storage map[string]any
	_ = json.Unmarshal(rr.Body.Bytes(), &storage)
	for _, k := range []string{"filesystems", "kinds", "sources", "database", "unassigned_osm_rows", "adopted"} {
		if _, ok := storage[k]; !ok {
			t.Errorf("storage misses %q: %s", k, rr.Body.String())
		}
	}

	// Built-in default without a stored value; features not offered are
	// left out.
	e.notOffered[capabilities.KeyRoutingTiles] = true
	rr = e.do(http.MethodGet, "/api/v1/admin/geodata/defaults", "")
	e.expect(rr, http.StatusOK, "")
	d := decodeAs[geodataDefaultsView](t, rr)
	if slices.Contains(d.Features, "routing_badrouter") || !slices.Contains(d.Features, "osm_data") || !d.AutoUpdate {
		t.Errorf("defaults = %+v", d)
	}

	rr = e.do(http.MethodPut, "/api/v1/admin/geodata/defaults", `{"features":["coverage","osm_data"],"auto_update":false}`)
	e.expect(rr, http.StatusOK, "")
	if got := e.settings.values[geodata.DefaultsKey]; got != `{"features":["osm_data","coverage"],"auto_update":false}` {
		t.Errorf("stored defaults = %s", got)
	}
	d = decodeAs[geodataDefaultsView](t, rr)
	if !slices.Equal(d.Features, []string{"osm_data", "coverage"}) || d.AutoUpdate {
		t.Errorf("defaults after PUT = %+v", d)
	}

	e.expect(e.do(http.MethodPut, "/api/v1/admin/geodata/defaults", `{"features":["coverage"],"auto_update":true}`),
		http.StatusUnprocessableEntity, geodata.CodeRequirementMissing)
	e.expect(e.do(http.MethodPut, "/api/v1/admin/geodata/defaults",
		`{"features":["osm_data","elevation","coverage","routing_badrouter"],"auto_update":true}`),
		http.StatusUnprocessableEntity, geodata.CodeFeatureNotOffered)
	e.expect(e.do(http.MethodPut, "/api/v1/admin/geodata/defaults", `{"features":[]}`),
		http.StatusUnprocessableEntity, geodata.CodeNoFeature)
}

// GET/PUT /defaults carry the derived data policy with the values this
// server offers; PUT stores only the fields given.
func TestGeodataAPI_DefaultsPolicy(t *testing.T) {
	e := newGeoTestEnv(t)
	put := func(body string) *httptest.ResponseRecorder {
		return e.do(http.MethodPut, "/api/v1/admin/geodata/defaults", body)
	}
	recordBuild := func(available bool) {
		t.Helper()
		if err := geodata.RecordSegmentBuild(context.Background(), e.tx, "test-geodata-worker", "", available); err != nil {
			t.Fatal(err)
		}
	}
	// The geodata worker recorded that it can build segments; this
	// process's own capability does not count.
	recordBuild(true)
	e.notOffered[capabilities.KeyBRouterSegmentBuild] = true

	// Nothing stored: manual, download; build offered with the capability.
	d := decodeAs[geodataDefaultsView](t, e.do(http.MethodGet, "/api/v1/admin/geodata/defaults", ""))
	if !d.SegmentBuild.Available || d.SegmentBuild.RecordedAt == nil {
		t.Fatalf("segment build = %+v", d.SegmentBuild)
	}
	if d.DerivedRebuild != geodata.DerivedRebuildManual || d.BRouterMode != settings.BRouterModeDownload ||
		!slices.Equal(d.Offered.DerivedRebuild, geodata.DerivedRebuildOffered()) ||
		!slices.Equal(d.Offered.BRouterMode, []string{settings.BRouterModeDownload, settings.BRouterModeBuild}) {
		t.Fatalf("defaults = %+v", d)
	}
	rr := e.do(http.MethodGet, "/api/v1/admin/geodata/defaults", "")
	for _, key := range []string{`"derived_rebuild":"manual"`, `"brouter_mode":"download"`,
		`"offered":{"derived_rebuild":["manual","monthly","with_updates"],"brouter_mode":["download","build"],` +
			`"excluded":[{"derived_rebuild":"with_updates","brouter_mode":"build"}]}`} {
		if !strings.Contains(rr.Body.String(), key) {
			t.Errorf("defaults JSON lacks %s: %s", key, rr.Body.String())
		}
	}

	// Partial bodies: only auto_update; only the policy; offered is ignored.
	e.expect(put(`{"features":["osm_data","coverage"],"auto_update":true}`), http.StatusOK, "")
	rr = put(`{"auto_update":false}`)
	e.expect(rr, http.StatusOK, "")
	if got := e.settings.values[geodata.DefaultsKey]; got != `{"features":["osm_data","coverage"],"auto_update":false}` {
		t.Errorf("auto_update only: stored %s", got)
	}
	rr = put(`{"features":["osm_data"]}`)
	e.expect(rr, http.StatusOK, "")
	if got := e.settings.values[geodata.DefaultsKey]; got != `{"features":["osm_data"],"auto_update":false}` {
		t.Errorf("features only: stored %s", got)
	}
	before := e.settings.values[geodata.DefaultsKey]
	rr = put(`{"derived_rebuild":"monthly","offered":{"derived_rebuild":["x"]}}`)
	e.expect(rr, http.StatusOK, "")
	if e.settings.values[geodata.DerivedRebuildKey] != geodata.DerivedRebuildMonthly ||
		e.settings.values[geodata.DefaultsKey] != before {
		t.Errorf("policy only: stored %v", e.settings.values)
	}
	if _, ok := e.settings.values[geodata.BRouterModeKey]; ok {
		t.Error("brouter_mode stored without being sent")
	}
	if d := decodeAs[geodataDefaultsView](t, rr); d.DerivedRebuild != geodata.DerivedRebuildMonthly ||
		d.BRouterMode != settings.BRouterModeDownload || !slices.Equal(d.Features, []string{"osm_data"}) {
		t.Errorf("after policy PUT = %+v", d)
	}
	e.expect(put(`{"brouter_mode":"build","derived_rebuild":"monthly"}`), http.StatusOK, "")
	if d := decodeAs[geodataDefaultsView](t, e.do(http.MethodGet, "/api/v1/admin/geodata/defaults", "")); d.BRouterMode != settings.BRouterModeBuild ||
		d.DerivedRebuild != geodata.DerivedRebuildMonthly {
		t.Errorf("after both = %+v", d)
	}
	e.expect(put(`{}`), http.StatusOK, "")

	// with_updates and build are not offered together: 422 naming the
	// combination, also when one value comes from the stored setting;
	// nothing of the body is stored.
	combination := func(body string) {
		t.Helper()
		stored := maps.Clone(e.settings.values)
		rr := put(body)
		e.expect(rr, http.StatusUnprocessableEntity, geodata.CodeCombinationNotOffered)
		var me struct {
			Details map[string]any `json:"details"`
		}
		_ = json.Unmarshal(rr.Body.Bytes(), &me)
		if me.Details["derived_rebuild"] != geodata.DerivedRebuildWithUpdates ||
			me.Details["brouter_mode"] != settings.BRouterModeBuild {
			t.Errorf("%s: details = %v", body, me.Details)
		}
		if !maps.Equal(stored, e.settings.values) {
			t.Errorf("%s: refused body changed the settings", body)
		}
	}
	combination(`{"derived_rebuild":"with_updates"}`) // build stored
	combination(`{"auto_update":true,"derived_rebuild":"with_updates","brouter_mode":"build"}`)
	e.expect(put(`{"derived_rebuild":"with_updates","brouter_mode":"download"}`), http.StatusOK, "")
	combination(`{"brouter_mode":"build"}`) // with_updates stored
	e.expect(put(`{"derived_rebuild":"monthly","brouter_mode":"build"}`), http.StatusOK, "")

	// A stored combination (written past this endpoint) reads
	// derived_rebuild as manual and keeps the segment mode.
	e.settings.values[geodata.DerivedRebuildKey] = geodata.DerivedRebuildWithUpdates
	if d := decodeAs[geodataDefaultsView](t, e.do(http.MethodGet, "/api/v1/admin/geodata/defaults", "")); d.DerivedRebuild != geodata.DerivedRebuildManual ||
		d.BRouterMode != settings.BRouterModeBuild {
		t.Errorf("stored combination = %+v", d)
	}
	// The rule is judged on the stored values: sending its segment mode
	// again leaves the stored combination as it is and passes; changing
	// either value must resolve it.
	e.expect(put(`{"brouter_mode":"build"}`), http.StatusOK, "")
	e.expect(put(`{"derived_rebuild":"monthly"}`), http.StatusOK, "")

	// Values not offered: 422 value_not_offered naming the field; nothing
	// of the body is stored.
	notOffered := func(body, field string) {
		t.Helper()
		stored := maps.Clone(e.settings.values)
		rr := put(body)
		e.expect(rr, http.StatusUnprocessableEntity, geodataErrValueNotOffered)
		var me struct {
			Details map[string]any `json:"details"`
		}
		_ = json.Unmarshal(rr.Body.Bytes(), &me)
		if me.Details["field"] != field {
			t.Errorf("%s: details = %v", body, me.Details)
		}
		if !maps.Equal(stored, e.settings.values) {
			t.Errorf("%s: refused body changed the settings", body)
		}
	}
	notOffered(`{"derived_rebuild":"weekly"}`, "derived_rebuild")
	notOffered(`{"auto_update":true,"brouter_mode":"local"}`, "brouter_mode")
	// The geodata worker restarted without the capability: build is no
	// longer offered, but the stored build is shown as stored (the runs
	// fail its cells with build_unavailable instead of downloading).
	recordBuild(false)
	d = decodeAs[geodataDefaultsView](t, e.do(http.MethodGet, "/api/v1/admin/geodata/defaults", ""))
	if !slices.Equal(d.Offered.BRouterMode, []string{settings.BRouterModeDownload}) || d.SegmentBuild.Available ||
		d.BRouterMode != settings.BRouterModeBuild || d.Offered.Excluded == nil || len(d.Offered.Excluded) != 0 {
		t.Errorf("without capability = %+v", d)
	}
	// The combination rule is judged on the stored values: with build
	// stored, with_updates is refused; other values may still be written.
	combination(`{"derived_rebuild":"with_updates"}`)
	e.expect(put(`{"derived_rebuild":"manual","auto_update":false}`), http.StatusOK, "")
	e.expect(put(`{"brouter_mode":"download"}`), http.StatusOK, "")
	// Back to build needs the capability.
	notOffered(`{"brouter_mode":"build"}`, "brouter_mode")
	recordBuild(true)
	e.expect(put(`{"brouter_mode":"build"}`), http.StatusOK, "")
}

// seedGeoArtifacts inserts present rows of kind.
func (e *geoTestEnv) seedGeoArtifacts(kind geodata.CellKind, cells ...string) {
	e.t.Helper()
	arts := make([]geodata.Artifact, 0, len(cells))
	for _, c := range cells {
		arts = append(arts, geodata.Artifact{Kind: kind, Cell: c, State: geodata.ArtifactPresent})
	}
	if err := geodata.UpsertArtifacts(context.Background(), e.tx, arts); err != nil {
		e.t.Fatal(err)
	}
}

// writeTileHeader writes the file of a routing tile with the given content
// version; the file holds nothing but its header.
func (e *geoTestEnv) writeTileHeader(cell string, content uint16) {
	e.t.Helper()
	c, err := geodata.ParseCell(geodata.KindRoutingTile, cell)
	if err != nil {
		e.t.Fatal(err)
	}
	name, _ := c.FileName()
	header := make([]byte, graph.HeaderSize)
	copy(header, graph.Magic)
	binary.LittleEndian.PutUint32(header[4:8], graph.FormatVersion)
	binary.LittleEndian.PutUint16(header[62:64], content)
	path := filepath.Join(e.h.Volumes.Dirs.Routing, name)
	if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o755), os.WriteFile(path, header, 0o644)); err != nil {
		e.t.Fatal(err)
	}
}

// expectCleanupCell asserts a 422 with code that names cell in
// details.cell.
func (e *geoTestEnv) expectCleanupCell(rr *httptest.ResponseRecorder, code, cell string) {
	e.t.Helper()
	e.expect(rr, http.StatusUnprocessableEntity, code)
	var me struct {
		Details map[string]any `json:"details"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &me); err != nil || me.Details["cell"] != cell {
		e.t.Fatalf("details = %v (%v), want cell %q; body=%s", me.Details, err, cell, rr.Body.String())
	}
}

func TestGeodataAPI_Cleanup(t *testing.T) {
	e := newGeoTestEnv(t)
	ctx := context.Background()
	e.create("liechtenstein", "osm_data", "elevation")
	desired := geodata.CellIDsFor(geodata.KindDEMCell, geodata.RegionBBox(mustRegion(t, "liechtenstein")))[0]
	e.seedGeoArtifacts(geodata.KindDEMCell, desired, "N80E170")
	e.seedGeoArtifacts(geodata.KindRoutingTile, "80_170", "80_171")
	post := func(body string) *httptest.ResponseRecorder {
		return e.do(http.MethodPost, "/api/v1/admin/geodata/cleanup", body)
	}
	runs := e.runs

	e.expect(post(`{"kind":"routing_tile","cells":["80_170"]}`), http.StatusUnprocessableEntity, geodataErrConfirmRequired)
	e.expect(post(`{"kind":"routing_tile","cells":["80_170"],"confirm":false}`), http.StatusUnprocessableEntity,
		geodataErrConfirmRequired)
	e.expect(post(`{"kind":"routing_tile","cells":[],"confirm":true}`), http.StatusUnprocessableEntity,
		geodata.CleanupCellsRequired)
	e.expect(post(`{"kind":"routing_tile","confirm":true}`), http.StatusUnprocessableEntity, geodata.CleanupCellsRequired)
	e.expect(post(`{"kind":"routing_tile","cells":["80_170"],"confirm":true,"force":true}`), http.StatusBadRequest,
		geodataErrInvalidRequest)
	e.expectCleanupCell(post(`{"kind":"routing_tile","cells":["80_170","../80_171"],"confirm":true}`),
		geodata.CleanupInvalidCell, "../80_171")
	e.expectCleanupCell(post(`{"kind":"routing_tile","cells":["N80E170"],"confirm":true}`),
		geodata.CleanupWrongKind, "N80E170")
	e.expectCleanupCell(post(`{"kind":"osm","cells":["80_170"],"confirm":true}`), geodata.CleanupWrongKind, "80_170")
	e.expectCleanupCell(post(`{"kind":"routing_tile","cells":["80_170","80_172"],"confirm":true}`),
		geodata.CleanupNoRow, "80_172")
	e.expectCleanupCell(post(`{"kind":"dem_cell","cells":["N80E170","`+desired+`"],"confirm":true}`),
		geodata.CleanupDesired, desired)
	if e.runs != runs {
		t.Fatalf("refused requests requested runs: %d", e.runs-runs)
	}
	rows, err := geodata.ListArtifacts(ctx, e.tx, geodata.KindRoutingTile, nil)
	if err != nil {
		t.Fatal(err)
	}
	for c, a := range rows {
		if a.CleanupRequestedAt != nil {
			t.Fatalf("refused request marked %s", c)
		}
	}

	rr := post(`{"kind":"routing_tile","cells":["80_170","80_171","80_170"],"confirm":true}`)
	e.expect(rr, http.StatusAccepted, "")
	if got := rr.Body.String(); strings.TrimSpace(got) != `{"requested":2}` {
		t.Errorf("body = %s", got)
	}
	if e.runs != runs+1 {
		t.Errorf("runs requested = %d, want 1", e.runs-runs)
	}
	rows, err = geodata.ListArtifacts(ctx, e.tx, geodata.KindRoutingTile, nil)
	if err != nil {
		t.Fatal(err)
	}
	if rows["80_170"].CleanupRequestedAt == nil || rows["80_171"].CleanupRequestedAt == nil {
		t.Errorf("cells not marked: %+v", rows)
	}

	// The storage view names the requested cells of each group.
	st := decodeAs[GeodataStorageView](t, e.do(http.MethodGet, "/api/v1/admin/geodata/storage", ""))
	groups := unassignedGroupsOf(st, geodata.KindRoutingTile)
	if len(groups) != 1 || !slices.Equal(groups[0].CleanupRequested, []string{"80_170", "80_171"}) ||
		groups[0].CleanupRequestedAt == nil {
		t.Fatalf("storage groups = %+v", groups)
	}

	// A request can be taken back.
	del := func(body string) *httptest.ResponseRecorder {
		return e.do(http.MethodDelete, "/api/v1/admin/geodata/cleanup", body)
	}
	e.expect(del(`{"kind":"routing_tile","cells":[]}`), http.StatusUnprocessableEntity, geodata.CleanupCellsRequired)
	e.expectCleanupCell(del(`{"kind":"routing_tile","cells":["../80_170"]}`), geodata.CleanupInvalidCell, "../80_170")
	e.expectCleanupCell(del(`{"kind":"routing_tile","cells":["N80E170"]}`), geodata.CleanupWrongKind, "N80E170")
	e.expect(del(`{"kind":"routing_tile","cells":["80_170"],"confirm":true}`), http.StatusBadRequest,
		geodataErrInvalidRequest)
	runs = e.runs
	rr = del(`{"kind":"routing_tile","cells":["80_170","80_172"]}`)
	e.expect(rr, http.StatusOK, "")
	if got := strings.TrimSpace(rr.Body.String()); got != `{"withdrawn":1}` {
		t.Errorf("withdraw body = %s", got)
	}
	if e.runs != runs {
		t.Errorf("withdrawing requested a run")
	}
	st = decodeAs[GeodataStorageView](t, e.do(http.MethodGet, "/api/v1/admin/geodata/storage", ""))
	if groups = unassignedGroupsOf(st, geodata.KindRoutingTile); len(groups) != 1 ||
		!slices.Equal(groups[0].CleanupRequested, []string{"80_171"}) {
		t.Fatalf("storage groups after withdraw = %+v", groups)
	}

	// Before the adoption: 409, nothing marked.
	e.h.Adopted = func(context.Context) (bool, error) { return false, nil }
	e.expect(post(`{"kind":"dem_cell","cells":["N80E170"],"confirm":true}`), http.StatusConflict, geodataErrAdoptionPending)
	e.expect(del(`{"kind":"routing_tile","cells":["80_171"]}`), http.StatusConflict, geodataErrAdoptionPending)
}

func TestGeodataAPI_CleanupIntermediate(t *testing.T) {
	e := newGeoTestEnv(t)
	ctx := context.Background()
	post := func(body string) *httptest.ResponseRecorder {
		return e.do(http.MethodPost, "/api/v1/admin/geodata/cleanup-intermediate", body)
	}
	runs := e.runs
	e.expect(post(`{"kind":"source"}`), http.StatusUnprocessableEntity, geodataErrConfirmRequired)
	for _, kind := range []string{"part", "tile_temp", "", "../source"} {
		rr := post(`{"kind":"` + kind + `","confirm":true}`)
		e.expect(rr, http.StatusUnprocessableEntity, geodata.CleanupWrongKind)
		var me struct {
			Details map[string]any `json:"details"`
		}
		if err := json.Unmarshal(rr.Body.Bytes(), &me); err != nil || me.Details["kind"] != kind {
			t.Errorf("%q: details = %v", kind, me.Details)
		}
	}
	if e.runs != runs {
		t.Fatalf("refused requests requested runs: %d", e.runs-runs)
	}
	if got, err := geodata.RequestedIntermediate(ctx, e.tx); err != nil || len(got) != 0 {
		t.Fatalf("requested before = %v %v", got, err)
	}

	// Nothing on disk: nothing to delete.
	for _, kind := range geodata.CleanupKinds {
		e.expect(post(`{"kind":"`+kind+`","confirm":true}`), http.StatusUnprocessableEntity,
			geodata.CleanupNothingToDelete)
	}
	e.create("liechtenstein", "osm_data")
	writeGeoFile(t, filepath.Join(e.dirs.OSM, "orphan-latest.osm.pbf"), 7)
	writeGeoFile(t, filepath.Join(e.dirs.OSM, "liechtenstein-latest-filtered.osm.pbf"), 5)
	writeGeoFile(t, filepath.Join(e.dirs.DEM, "glo30_tiles", "N47E009.tif"), 3)
	runs = e.runs
	want := map[string]string{"source": `"count":1,"bytes":7`, "filtered": `"count":1,"bytes":5`, "dem_source": `"count":1,"bytes":3`}
	for _, kind := range geodata.CleanupKinds {
		rr := post(`{"kind":"` + kind + `","confirm":true}`)
		e.expect(rr, http.StatusAccepted, "")
		if got := strings.TrimSpace(rr.Body.String()); got != `{"kind":"`+kind+`",`+want[kind]+`}` {
			t.Errorf("body = %s", got)
		}
	}
	got, err := geodata.RequestedIntermediate(ctx, e.tx)
	if err != nil || !slices.Equal(got, geodata.CleanupKinds) {
		t.Fatalf("requested = %v %v", got, err)
	}
	if e.runs != runs+len(geodata.CleanupKinds) {
		t.Errorf("runs requested = %d", e.runs-runs)
	}

	// What the admin confirmed must still be what is listed.
	e.expect(post(`{"kind":"source","confirm":true,"count":1}`), http.StatusBadRequest, geodataErrInvalidRequest)
	rr := post(`{"kind":"source","confirm":true,"count":2,"bytes":7}`)
	e.expect(rr, http.StatusConflict, geodata.CleanupListingChanged)
	var me struct {
		Details map[string]any `json:"details"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &me); err != nil || me.Details["count"] != float64(1) ||
		me.Details["bytes"] != float64(7) || me.Details["kind"] != "source" {
		t.Errorf("listing_changed details = %v", me.Details)
	}
	e.expect(post(`{"kind":"source","confirm":true,"count":1,"bytes":7}`), http.StatusAccepted, "")

	// The storage view shows the pending requests.
	st := decodeAs[GeodataStorageView](t, e.do(http.MethodGet, "/api/v1/admin/geodata/storage", ""))
	for _, in := range st.Intermediate {
		if in.Deletable != (in.CleanupRequest != nil) {
			t.Errorf("storage %s: request %+v", in.Kind, in.CleanupRequest)
		}
	}

	// Requests can be taken back.
	del := func(body string) *httptest.ResponseRecorder {
		return e.do(http.MethodDelete, "/api/v1/admin/geodata/cleanup-intermediate", body)
	}
	e.expect(del(`{"kind":"part"}`), http.StatusUnprocessableEntity, geodata.CleanupWrongKind)
	rr = del(`{"kind":"source"}`)
	e.expect(rr, http.StatusOK, "")
	if got := strings.TrimSpace(rr.Body.String()); got != `{"kind":"source","withdrawn":true}` {
		t.Errorf("withdraw body = %s", got)
	}
	rr = del(`{"kind":"source"}`)
	if got := strings.TrimSpace(rr.Body.String()); got != `{"kind":"source","withdrawn":false}` {
		t.Errorf("second withdraw body = %s", got)
	}
	if got, _ := geodata.RequestedIntermediate(ctx, e.tx); !slices.Equal(got, []string{"filtered", "dem_source"}) {
		t.Errorf("requested after withdraw = %v", got)
	}

	e.h.Adopted = func(context.Context) (bool, error) { return false, nil }
	e.expect(post(`{"kind":"source","confirm":true}`), http.StatusConflict, geodataErrAdoptionPending)
	e.expect(del(`{"kind":"filtered"}`), http.StatusConflict, geodataErrAdoptionPending)
}

func writeGeoFile(t *testing.T, path string, size int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, make([]byte, size), 0o644); err != nil {
		t.Fatal(err)
	}
}

// GET /storage runs the inventory pass first, so a file no row knows yet
// is listed as unassigned; intermediate files are listed per kind.
func TestGeodataAPI_StorageUnassigned(t *testing.T) {
	e := newGeoTestEnv(t)
	ctx := context.Background()
	if _, err := e.tx.Exec(ctx, `DELETE FROM server_settings WHERE key = $1`, geodata.AdoptedKey); err != nil {
		t.Fatal(err)
	}
	if err := geodata.MarkAdopted(ctx, e.tx, geodata.AdoptionVersion); err != nil {
		t.Fatal(err)
	}
	e.freeGeodataSlot()
	if err := os.MkdirAll(e.dirs.Routing, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.dirs.Routing, "tile_80_170.bin"), make([]byte, 40), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.dirs.Routing, "tile_80_170.bin.tmp"), make([]byte, 5), 0o644); err != nil {
		t.Fatal(err)
	}

	// Without the pass the file is not known.
	st := decodeAs[GeodataStorageView](t, e.do(http.MethodGet, "/api/v1/admin/geodata/storage", ""))
	if groups := unassignedGroupsOf(st, geodata.KindRoutingTile); len(groups) != 0 {
		t.Fatalf("unassigned without pass = %+v", groups)
	}

	e.h.InventoryPass = geodata.NewInventoryPass(e.tx, e.dirs)
	rr := e.do(http.MethodGet, "/api/v1/admin/geodata/storage", "")
	e.expect(rr, http.StatusOK, "")
	for _, key := range []string{
		`{"kind":"routing_tile","groups":[{"cells":["80_170"],"bytes":40,"adopted":false,` +
			`"bbox":{"min_lon":170,"min_lat":80,"max_lon":171,"max_lat":81},` +
			`"cleanup_requested":[],"cleanup_requested_at":null}]}`,
		`{"kind":"tile_temp","count":1,"bytes":5,"deletable":false,"cleanup_request":null}`,
		`{"kind":"source","count":0,"bytes":0,"deletable":true,"cleanup_request":null}`,
	} {
		if !strings.Contains(rr.Body.String(), key) {
			t.Errorf("storage JSON lacks %s: %s", key, rr.Body.String())
		}
	}

	// A failing pass is only logged.
	e.h.InventoryPass = geodata.NewInventoryPass(failingQuerier{}, e.dirs)
	e.expect(e.do(http.MethodGet, "/api/v1/admin/geodata/storage", ""), http.StatusOK, "")
}

// freeGeodataSlot ends, inside the test transaction, every running geodata
// job other tests may have left in the shared database: the throttled
// inventory pass skips while the geodata slot is taken.
func (e *geoTestEnv) freeGeodataSlot() {
	e.t.Helper()
	if _, err := e.tx.Exec(context.Background(), `
		UPDATE background_jobs SET status = 'failed'
		 WHERE status = 'running' AND (resource_class = $1 OR job_type = ANY($2::text[]))`,
		database.ResourceClassGeodata, database.LegacyGeodataJobTypes); err != nil {
		e.t.Fatal(err)
	}
}

// failingQuerier fails every query.
type failingQuerier struct{ geodata.Querier }

func (failingQuerier) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errors.New("db down")
}

func (failingQuerier) QueryRow(context.Context, string, ...any) pgx.Row {
	return failingRow{}
}

func (failingQuerier) Begin(context.Context) (pgx.Tx, error) {
	return nil, errors.New("db down")
}

type failingRow struct{}

func (failingRow) Scan(...any) error { return errors.New("db down") }

func unassignedGroupsOf(st GeodataStorageView, kind geodata.CellKind) []geodata.UnassignedGroup {
	for _, u := range st.Unassigned {
		if u.Kind == kind {
			return u.Groups
		}
	}
	return nil
}

// The overview counts the cells built from inputs that changed since
// (stored input version differs) and shows the feature as outdated.
func TestGeodataAPI_CellsOutdated(t *testing.T) {
	e := newGeoTestEnv(t)
	ctx := context.Background()
	e.create("liechtenstein", "osm_data", "elevation", "coverage", "routing_badrouter")
	e.settle("liechtenstein")
	tiles := geodata.CellIDsFor(geodata.KindRoutingTile, geodata.RegionBBox(mustRegion(t, "liechtenstein")))
	e.seedGeoArtifacts(geodata.KindRoutingTile, tiles...)
	for _, id := range tiles {
		e.writeTileHeader(id, graph.ContentVersion-1)
	}

	// Rows without a version count as current while the derived data was
	// built from the current import.
	a := e.area("liechtenstein")
	if st := a.FeaturesStatus["routing_badrouter"]; st.CellsOutdated != 0 || st.State != featureStateOK || st.CellsOlderContent != len(tiles) {
		t.Fatalf("unversioned = %+v", st)
	}
	if a.State != areaStateOK {
		t.Fatalf("state = %q", a.State)
	}

	// A stored version that no longer matches: one outdated cell.
	if err := geodata.SetInputVersions(ctx, e.tx, geodata.KindRoutingTile, map[string]string{tiles[0]: "stale"}); err != nil {
		t.Fatal(err)
	}
	a = e.area("liechtenstein")
	if st := a.FeaturesStatus["routing_badrouter"]; st.CellsOutdated != 1 || st.State != featureStateOutdated {
		t.Fatalf("stale version = %+v", st)
	}
	if a.State != areaStateAttention {
		t.Errorf("state = %q", a.State)
	}
	if st := a.FeaturesStatus["coverage"]; st.CellsOutdated != 0 {
		t.Errorf("coverage = %+v", st)
	}
	rr := e.do(http.MethodGet, "/api/v1/admin/geodata/areas", "")
	if !strings.Contains(rr.Body.String(), `"cells_outdated":1`) {
		t.Errorf("areas JSON lacks cells_outdated: %s", rr.Body.String())
	}

	// The current version, built again: current again.
	e.writeTileHeader(tiles[0], graph.ContentVersion)
	cur, err := geodata.InputVersions(ctx, e.tx, e.h.versionEnv(geodata.Policy{}), geodata.KindRoutingTile,
		[]string{tiles[0]}, mustAreas(t, e))
	if err != nil {
		t.Fatal(err)
	}
	if err := geodata.SetInputVersions(ctx, e.tx, geodata.KindRoutingTile, cur); err != nil {
		t.Fatal(err)
	}
	if st := e.area("liechtenstein").FeaturesStatus["routing_badrouter"]; st.CellsOutdated != 0 || st.State != featureStateOK || st.CellsOlderContent != len(tiles)-1 {
		t.Errorf("current version = %+v", st)
	}
}

func mustAreas(t *testing.T, e *geoTestEnv) []geodata.Area {
	t.Helper()
	areas, err := geodata.ListAreas(context.Background(), e.tx)
	if err != nil {
		t.Fatal(err)
	}
	return areas
}

func TestGeodataAPI_AdoptionPending(t *testing.T) {
	e := newGeoTestEnv(t)
	e.create("liechtenstein", "osm_data")
	adopted := false
	e.h.Adopted = func(context.Context) (bool, error) { return adopted, nil }
	runs := e.runs

	// Before adoption every change of areas and the plan answer 409.
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodPost, "/api/v1/admin/geodata/areas", `{"kind":"catalog","region_id":"slovenia","features":["osm_data"]}`},
		{http.MethodPatch, "/api/v1/admin/geodata/areas/liechtenstein", `{"label":"Renamed"}`},
		{http.MethodDelete, "/api/v1/admin/geodata/areas/liechtenstein?confirm=true", ""},
		{http.MethodPost, "/api/v1/admin/geodata/areas/liechtenstein/refresh", ""},
		{http.MethodPost, "/api/v1/admin/geodata/plan", `{"changes":[{"op":"refresh","id":"liechtenstein"}]}`},
	} {
		e.expect(e.do(tc.method, tc.path, tc.body), http.StatusConflict, geodataErrAdoptionPending)
	}
	if e.runs != runs {
		t.Errorf("refused requests requested runs: %d", e.runs-runs)
	}
	if _, err := geodata.GetArea(context.Background(), e.tx, "slovenia"); !errors.Is(err, geodata.ErrNotFound) {
		t.Errorf("area written before adoption: %v", err)
	}
	// Reading stays open; the storage summary says adoption is pending.
	for _, path := range []string{"catalog", "areas", "defaults"} {
		e.expect(e.do(http.MethodGet, "/api/v1/admin/geodata/"+path, ""), http.StatusOK, "")
	}
	e.expect(e.do(http.MethodPut, "/api/v1/admin/geodata/defaults", `{"features":["osm_data"],"auto_update":true}`),
		http.StatusOK, "")
	st := decodeAs[GeodataStorageView](t, e.do(http.MethodGet, "/api/v1/admin/geodata/storage", ""))
	if st.Adopted {
		t.Error("storage reports adopted before adoption")
	}

	// A failed read of the marker is an error, not a refusal.
	e.h.Adopted = func(context.Context) (bool, error) { return false, errors.New("db down") }
	e.expect(e.do(http.MethodPost, "/api/v1/admin/geodata/areas/liechtenstein/refresh", ""),
		http.StatusInternalServerError, "")

	// After adoption the routes work again.
	adopted = true
	e.h.Adopted = func(context.Context) (bool, error) { return adopted, nil }
	e.expect(e.do(http.MethodPost, "/api/v1/admin/geodata/areas/liechtenstein/refresh", ""), http.StatusAccepted, "")
	st = decodeAs[GeodataStorageView](t, e.do(http.MethodGet, "/api/v1/admin/geodata/storage", ""))
	if !st.Adopted {
		t.Error("storage reports not adopted after adoption")
	}
}

func TestGeodataAPI_AvailableAreasForUsers(t *testing.T) {
	e := newGeoTestEnv(t)
	e.create("liechtenstein", "osm_data", "elevation")
	e.settle("liechtenstein")
	e.create("slovenia", "osm_data")
	e.settle("slovenia")
	e.create("switzerland", "osm_data") // never applied: nothing usable yet
	e.create("austria", "osm_data")
	e.settle("austria")
	e.do(http.MethodDelete, "/api/v1/admin/geodata/areas/austria?confirm=true", "")
	// The elevation download of liechtenstein failed for its cells.
	var failed []geodata.Artifact
	for _, c := range geodata.CellIDsFor(geodata.KindDEMCell, geodata.RegionBBox(mustRegion(t, "liechtenstein"))) {
		failed = append(failed, geodata.Artifact{Kind: geodata.KindDEMCell, Cell: c, State: geodata.ArtifactFailed})
	}
	if err := geodata.UpsertArtifacts(context.Background(), e.tx, failed); err != nil {
		t.Fatal(err)
	}

	rr := e.do(http.MethodGet, "/api/v1/geodata/areas", "")
	e.expect(rr, http.StatusOK, "")
	if strings.Contains(rr.Body.String(), `"id"`) || strings.Contains(rr.Body.String(), "last_error") ||
		strings.Contains(rr.Body.String(), "size") {
		t.Errorf("user view leaks admin fields: %s", rr.Body.String())
	}
	list := decodeAs[[]AvailableGeodataArea](t, rr)
	if len(list) != 2 {
		t.Fatalf("areas = %+v, want liechtenstein and slovenia", list)
	}
	li := list[0]
	if li.Label != "Liechtenstein" || li.Kind != "catalog" || li.SourceTimestamp == nil {
		t.Fatalf("liechtenstein = %+v", li)
	}
	// Elevation failed: only the map data is usable.
	if !slices.Equal(li.Features, []string{"osm_data"}) {
		t.Errorf("features = %v", li.Features)
	}
	r := mustRegion(t, "liechtenstein")
	if li.Cells.MinLon != float64(int(r.MinLon)) || li.Cells.MaxLat != float64(int(r.MaxLat)+1) {
		t.Errorf("cells = %+v for bbox %v,%v,%v,%v", li.Cells, r.MinLon, r.MinLat, r.MaxLon, r.MaxLat)
	}

	// A reimport that is pending and failed keeps the data that is still
	// served: slovenia stays listed with its map data.
	e.exec(`UPDATE geo_areas SET desired_rev = desired_rev + 1, requested_ops = '{reimport}',
		last_error = '{"code":"osm.import.failed","step":"osm_import"}' WHERE id = 'slovenia'`)
	list = decodeAs[[]AvailableGeodataArea](t, e.do(http.MethodGet, "/api/v1/geodata/areas", ""))
	if len(list) != 2 || list[1].Label != mustRegion(t, "slovenia").Label || !slices.Equal(list[1].Features, []string{"osm_data"}) {
		t.Errorf("reimport pending: %+v", list)
	}
	// A pending removal of the map data takes it away.
	e.exec(`UPDATE geo_areas SET requested_ops = '{remove_osm}', last_error = NULL WHERE id = 'slovenia'`)
	list = decodeAs[[]AvailableGeodataArea](t, e.do(http.MethodGet, "/api/v1/geodata/areas", ""))
	if len(list) != 1 || list[0].Label != "Liechtenstein" {
		t.Errorf("removal pending: %+v", list)
	}

	// Without a user the route answers 401.
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/geodata/areas", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("anonymous status = %d", rec.Code)
	}
}

func TestReadGeodataVersion(t *testing.T) {
	if v := (&Handler{}).readGeodataVersion(context.Background()); v != nil {
		t.Errorf("version without a database = %v", *v)
	}
	pool := testdb.Open(t)
	want, err := geodata.ReadVersion(context.Background(), pool)
	if err != nil {
		t.Fatal(err)
	}
	got := (&Handler{DB: &database.DB{Pool: pool}}).readGeodataVersion(context.Background())
	if got == nil || *got < want {
		t.Errorf("version = %v, want at least %d", got, want)
	}
}

func TestAreaStateOrder(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	old := now.Add(-100 * 24 * time.Hour)
	job := "j"
	base := geodata.Area{DesiredRev: 2, AppliedRev: 2, OSMGeneration: 1, AutoUpdate: true}
	for _, tc := range []struct {
		name     string
		mutate   func(*geodata.Area)
		working  bool
		outdated bool
		want     string
	}{
		{"ok", func(*geodata.Area) {}, false, false, areaStateOK},
		{"pending", func(a *geodata.Area) { a.DesiredRev = 3 }, false, false, areaStatePending},
		{"working beats everything", func(a *geodata.Area) {
			a.WorkingJobID = &job
			a.RequestedOps = []geodata.Op{geodata.OpDelete}
			a.LastError = &geodata.ErrorInfo{Code: "x"}
		}, true, false, areaStateWorking},
		{"deleting beats an error", func(a *geodata.Area) {
			a.RequestedOps = []geodata.Op{geodata.OpDelete}
			a.LastError = &geodata.ErrorInfo{Code: "x"}
		}, false, false, areaStateDeleting},
		{"failed", func(a *geodata.Area) { a.LastError = &geodata.ErrorInfo{Code: geodata.CodeTimeout} }, false, false, areaStateFailed},
		{"insufficient disk", func(a *geodata.Area) {
			a.LastError = &geodata.ErrorInfo{Code: geodata.CodeInsufficientDisk}
		}, false, false, areaStateAttention},
		{"source too old", func(a *geodata.Area) { a.LastError = &geodata.ErrorInfo{Code: geodata.CodeSourceTooOld} }, false, false, areaStateAttention},
		{"cancelled", func(a *geodata.Area) { a.LastError = &geodata.ErrorInfo{Code: geodata.CodeCancelled} }, false, false, areaStateAttention},
		{"interrupted", func(a *geodata.Area) { a.LastError = &geodata.ErrorInfo{Code: geodata.CodeInterrupted} }, false, false, areaStateAttention},
		{"old data", func(a *geodata.Area) { a.OSMSourceTimestamp = &old }, false, false, areaStateAttention},
		{"old data without updates", func(a *geodata.Area) { a.OSMSourceTimestamp = &old; a.AutoUpdate = false }, false, false, areaStateOK},
		{"outdated derived data", func(*geodata.Area) {}, false, true, areaStateAttention},
	} {
		a := base
		tc.mutate(&a)
		if got := areaState(a, tc.working, tc.outdated, now); got != tc.want {
			t.Errorf("%s: state = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func mustRegion(t *testing.T, id string) osm.Region {
	t.Helper()
	r, ok := osm.RegionByID(id)
	if !ok {
		t.Fatalf("region %s not in the catalogue", id)
	}
	return r
}

// TestGeodataVersionKeysAgree pins the copy of the geodata version key in the
// database package (summit tile token) to the geodata package's key.
func TestGeodataVersionKeysAgree(t *testing.T) {
	if database.GeodataVersionKey != geodata.VersionKey {
		t.Fatalf("database.GeodataVersionKey = %q, geodata.VersionKey = %q", database.GeodataVersionKey, geodata.VersionKey)
	}
}

func TestGeodataAPI_ImportReads(t *testing.T) {
	e := newGeoTestEnv(t)
	e.create("liechtenstein", "osm_data")
	e.settle("liechtenstein")
	if v := e.area("liechtenstein").OSM; v.CurrentRead != nil || v.LastRead != nil || v.MemoryInterrupted {
		t.Fatalf("legacy area: %+v", v)
	}
	jobID := uuid.NewString()
	e.exec(`INSERT INTO background_jobs (id,user_id,job_type,status) VALUES ($1,'system','geodata.reconcile','running')`, jobID)
	e.exec(`UPDATE geo_areas SET working_job_id=$1, working_step='osm_import',
        last_run_stats=jsonb_set('{"osm_import":{"seconds":14},"osm_read":{"generation":1,
            "latest":{"reason":"memory"},"reading_memory":true,"previous":{"reason":"budget",
            "needed_bytes":3221225472,"available_bytes":0}}}', '{osm_read,job_id}', to_jsonb($1::uuid))
        WHERE id='liechtenstein'`, jobID)
	v := e.area("liechtenstein").OSM
	if v.CurrentRead == nil || v.CurrentRead.Reason != osm.ReadMemory || v.LastRead == nil || v.LastRead.Reason != osm.ReadBudget ||
		v.LastRead.AvailableBytes == nil || *v.LastRead.AvailableBytes != 0 || v.LastRead.NeededBytes != 3221225472 {
		t.Fatalf("current=%+v last=%+v", v.CurrentRead, v.LastRead)
	}
	e.exec(`UPDATE background_jobs SET status='failed',error='interrupted' WHERE id=$1`, jobID)
	if _, err := geodata.ReleaseStaleAreas(t.Context(), e.tx); err != nil {
		t.Fatal(err)
	}
	if v := e.area("liechtenstein").OSM; v.CurrentRead != nil || v.LastRead == nil || v.LastRead.Reason != osm.ReadMemory || !v.MemoryInterrupted {
		t.Fatalf("interrupted read: %+v", v)
	}
}

func TestGeodataAPI_OlderImportContent(t *testing.T) {
	e := newGeoTestEnv(t)
	const id = "liechtenstein"
	e.create(id, "osm_data")
	if e.area(id).OSM.OlderContent {
		t.Fatal("no map data")
	}
	e.settle(id)
	if a := e.area(id); !a.OSM.OlderContent || a.State != areaStateOK || a.OSM.LastRead != nil {
		t.Fatalf("unversioned import: %s %+v", a.State, a.OSM)
	}
	e.exec(`UPDATE geo_areas SET last_error='{"code":"no_data"}' WHERE id=$1`, id)
	if e.area(id).OSM.OlderContent {
		t.Fatal("import produced no rows")
	}
	e.exec(`UPDATE geo_areas SET last_error=NULL WHERE id=$1`, id)
	for _, v := range []int{geodata.ImportContentVersion - 1, geodata.ImportContentVersion, geodata.ImportContentVersion + 1} {
		e.exec(`UPDATE geo_areas SET last_run_stats=jsonb_build_object('osm_read',
            jsonb_build_object('generation', osm_generation, 'content_version', $2::int)) WHERE id=$1`, id, v)
		if got := e.area(id).OSM.OlderContent; got != (v < geodata.ImportContentVersion) {
			t.Fatalf("import version %d: older=%v", v, got)
		}
	}
	jobID := uuid.NewString()
	e.exec(`INSERT INTO background_jobs (id,user_id,job_type,status) VALUES ($1,'system','geodata.reconcile','running')`, jobID)
	e.exec(`UPDATE geo_areas SET last_run_stats='{}',working_job_id=$2,working_step='osm_import' WHERE id=$1`, id, jobID)
	if e.area(id).OSM.OlderContent {
		t.Fatal("suggestion during import")
	}
}
