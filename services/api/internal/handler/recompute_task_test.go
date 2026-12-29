package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/routing"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// recordingReporter is a tasks.Reporter that keeps what a run reported.
type recordingReporter struct {
	mu       sync.Mutex
	total    int64
	progress int64
	code     string
	params   map[string]any
	messages int
}

func (r *recordingReporter) SetPhase(string) {}
func (r *recordingReporter) SetTotal(total int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.total = total
}
func (r *recordingReporter) SetProgress(current int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.progress = current
}
func (r *recordingReporter) SetMessage(code string, params map[string]any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.code, r.params = code, params
	r.messages++
}
func (r *recordingReporter) BeginUnit(string, time.Duration) {}
func (r *recordingReporter) PauseDiskGuard(bool)             {}

// message returns the last message and its params as JSON numbers.
func (r *recordingReporter) message(t *testing.T) (string, map[string]any) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	var params map[string]any
	raw, err := json.Marshal(r.params)
	if err != nil {
		t.Fatalf("marshal params: %v", err)
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		t.Fatalf("unmarshal params: %v", err)
	}
	return r.code, params
}

func TestRecomputeTaskDefinitionShape(t *testing.T) {
	def := (&Handler{}).RecomputeTaskDefinition()
	if def.Key != "activities.recompute" || def.JobType != "activity_recompute_all" {
		t.Fatalf("key/job type = %q/%q", def.Key, def.JobType)
	}
	if def.Scope != tasks.ScopeUser || def.Locality != tasks.Cluster || def.Resource != tasks.ResourceUserBulk || !def.UserSchedulable || def.Hidden {
		t.Fatalf("scope/locality/resource/schedulable/hidden = %q/%v/%q/%v/%v", def.Scope, def.Locality, def.Resource, def.UserSchedulable, def.Hidden)
	}
	if !slices.Equal(def.EventKeys, []string{"geodata.changed"}) {
		t.Fatalf("event keys = %v", def.EventKeys)
	}
	if def.EventMinInterval != 24*time.Hour || def.MinInterval != 7*24*time.Hour || def.MaxRuntime != 12*time.Hour {
		t.Fatalf("intervals = %v/%v/%v", def.EventMinInterval, def.MinInterval, def.MaxRuntime)
	}
	if !slices.Equal(def.Retry, []time.Duration{time.Hour}) || !def.RetryInterrupted || !def.TimeoutFinal {
		t.Fatalf("retry = %v interrupted = %v timeout final = %v", def.Retry, def.RetryInterrupted, def.TimeoutFinal)
	}
	if !slices.Equal(def.ScheduleKinds, []string{tasks.KindOnce, tasks.KindCalendar, tasks.KindManual}) {
		t.Fatalf("schedule kinds = %v", def.ScheduleKinds)
	}
	if def.ValidateParams == nil || def.Run == nil {
		t.Fatal("ValidateParams or Run missing")
	}
	if vols, err := def.VolumesFn(context.Background(), nil); err != nil || vols != nil {
		t.Fatalf("volumes without storage config = %v %v", vols, err)
	}
	// The catalogue accepts it.
	tasks.NewCatalog().Register(def)
}

// activeGraph returns a graph manager whose tiled reader is active: its
// tile directory holds a (dummy) tile file.
func activeGraph(t *testing.T) *routing.GraphManager {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "tile_0_0.bin"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	g := &routing.GraphManager{}
	if ok, err := g.InitTiledReader(dir, 1<<20); err != nil || !ok {
		t.Fatalf("init tiled reader = %v %v", ok, err)
	}
	return g
}

// A worker claims the bulk recompute only when it gives the same result as
// any other: it can read the originals (with a local store, or a library
// directory next to an object store, that is the library volume; originals
// in the object store alone need none) and, when this process reads
// routing tiles, it has the tile volume. The engine asks at every claim, so
// tiles that appear after start-up count. (Installed tiles that this
// process does not read: TestRecomputeTaskDB_VolumesFollowInstalledTiles.)
func TestRecomputeTaskDefinitionVolumes(t *testing.T) {
	library := &HandlerConfig{StorageBackend: "local", LibraryBasePath: "/data/library"}
	objectStore := &HandlerConfig{StorageBackend: "s3"}
	active := activeGraph(t)
	for _, tc := range []struct {
		name  string
		cfg   *HandlerConfig
		graph *routing.GraphManager
		want  []string
	}{
		{"no config", nil, nil, nil},
		{"object store only", objectStore, nil, nil},
		{"local store", library, nil, []string{tasks.VolumeLibrary}},
		{"object store with library", &HandlerConfig{StorageBackend: "s3", LibraryBasePath: "/data/library"}, nil, []string{tasks.VolumeLibrary}},
		{"local store without path", &HandlerConfig{StorageBackend: "local"}, nil, []string{tasks.VolumeLibrary}},
		// A graph manager without tiles (profile core, no tiles yet) reads none.
		{"graph without tiles", library, &routing.GraphManager{}, []string{tasks.VolumeLibrary}},
		{"routing tiles, object store", objectStore, active, []string{tasks.VolumeRouting}},
		{"routing tiles and library", library, active, []string{tasks.VolumeRouting, tasks.VolumeLibrary}},
	} {
		def := (&Handler{Config: tc.cfg, GraphManager: tc.graph}).RecomputeTaskDefinition()
		if def.NeedsVolumes != nil || def.VolumesFn == nil {
			t.Fatalf("%s: the volumes must be decided at claim", tc.name)
		}
		got, err := def.VolumesFn(context.Background(), nil)
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("%s: volumes = %v %v, want %v", tc.name, got, err, tc.want)
		}
		// Canonical order: a subsequence of tasks.AllVolumes.
		i := 0
		for _, v := range tasks.AllVolumes {
			if i < len(got) && got[i] == v {
				i++
			}
		}
		if i != len(got) {
			t.Errorf("%s: volumes %v not in the order of %v", tc.name, got, tasks.AllVolumes)
		}
		tasks.NewCatalog().Register(def)
	}

	// Tiles that appear after start-up: the next claim needs the tile volume.
	dir := t.TempDir()
	g := &routing.GraphManager{}
	def := (&Handler{Config: objectStore, GraphManager: g}).RecomputeTaskDefinition()
	if got, err := def.VolumesFn(context.Background(), nil); err != nil || len(got) != 0 {
		t.Fatalf("before tiles: %v %v", got, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tile_0_0.bin"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Reload(dir, 1<<20); err != nil {
		t.Fatal(err)
	}
	if got, err := def.VolumesFn(context.Background(), nil); err != nil || !slices.Equal(got, []string{tasks.VolumeRouting}) {
		t.Fatalf("after tiles appeared: %v %v", got, err)
	}
}

func TestParseRecomputeParams(t *testing.T) {
	id := uuid.NewString()
	ids := make([]string, 5001)
	for i := range ids {
		ids[i] = fmt.Sprintf("%q", uuid.NewString())
	}
	boxes := make([]string, 51)
	for i := range boxes {
		boxes[i] = "[1,2,3,4]"
	}
	for _, tc := range []struct {
		name, body string
		wantErr    string
	}{
		{name: "empty", body: ""},
		{name: "null", body: "null"},
		{name: "object", body: "{}"},
		{name: "full", body: `{"sport_types":["cycling"],"format":"gpx","before":"2026-01-01T00:00:00Z","after":"2025-01-01T00:00:00Z","ids":["` + id + `"],"scope":["geo","streams"],"bbox":[[-180,-90,180,90],[7.1,46.2,7.9,46.8]]}`},
		{name: "unknown key", body: `{"scopes":["geo"]}`, wantErr: "unknown field"},
		{name: "invalid scope", body: `{"scope":["bogus"]}`, wantErr: "invalid scope"},
		{name: "trailing data", body: `{} {}`, wantErr: "trailing"},
		{name: "not an object", body: `[]`, wantErr: "invalid filter"},
		{name: "id not a uuid", body: `{"ids":["x"]}`, wantErr: "not a UUID"},
		{name: "too many ids", body: `{"ids":[` + strings.Join(ids, ",") + `]}`, wantErr: "at most 5000 ids"},
		{name: "5000 ids", body: `{"ids":[` + strings.Join(ids[:5000], ",") + `]}`},
		{name: "too many boxes", body: `{"bbox":[` + strings.Join(boxes, ",") + `]}`, wantErr: "at most 50 boxes"},
		{name: "50 boxes", body: `{"bbox":[` + strings.Join(boxes[:50], ",") + `]}`},
		{name: "box of three", body: `{"bbox":[[1,2,3]]}`, wantErr: "4 numbers"},
		{name: "box of five", body: `{"bbox":[[1,2,3,4,5]]}`, wantErr: "4 numbers"},
		{name: "lon out of range", body: `{"bbox":[[-181,0,1,1]]}`, wantErr: "outside"},
		{name: "lat out of range", body: `{"bbox":[[0,0,1,90.5]]}`, wantErr: "outside"},
		{name: "min equals max", body: `{"bbox":[[1,0,1,1]]}`, wantErr: "below max"},
		{name: "antimeridian", body: `{"bbox":[[170,0,-170,1]]}`, wantErr: "below max"},
		{name: "lat min above max", body: `{"bbox":[[0,2,1,1]]}`, wantErr: "below max"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, err := parseRecomputeParams([]byte(tc.body))
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("parseRecomputeParams: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want %q (filter %+v)", err, tc.wantErr, f)
			}
		})
	}

	f, err := parseRecomputeParams([]byte(`{"ids":["` + id + `"],"scope":["geo"],"bbox":[[7.1,46.2,7.9,46.8]]}`))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.IDs, []string{id}) || !slices.Equal(f.Scope, []string{"geo"}) || len(f.BBox) != 1 || f.BBox[0] != [4]float64{7.1, 46.2, 7.9, 46.8} {
		t.Fatalf("filter = %+v", f)
	}
	// The validator of the catalogue entry is the same rule.
	if err := (&Handler{}).RecomputeTaskDefinition().ValidateParams(json.RawMessage(`{"bbox":[[1,2,3]]}`)); err == nil {
		t.Fatal("ValidateParams accepted a box of three numbers")
	}
}

func TestParseRecomputeEvent(t *testing.T) {
	for _, raw := range []string{"", "null", "  "} {
		if boxes, isEvent, err := parseRecomputeEvent(json.RawMessage(raw)); err != nil || isEvent || boxes != nil {
			t.Fatalf("%q: boxes=%v event=%v err=%v", raw, boxes, isEvent, err)
		}
	}
	boxes, isEvent, err := parseRecomputeEvent(json.RawMessage(`{}`))
	if err != nil || !isEvent || len(boxes) != 0 {
		t.Fatalf("{}: boxes=%v event=%v err=%v", boxes, isEvent, err)
	}
	boxes, isEvent, err = parseRecomputeEvent(json.RawMessage(`{"bboxes":[[1,2,3,4],[5,6,7,8]],"other":1}`))
	if err != nil || !isEvent || len(boxes) != 2 || boxes[1] != [4]float64{5, 6, 7, 8} {
		t.Fatalf("bboxes: boxes=%v event=%v err=%v", boxes, isEvent, err)
	}
	if _, isEvent, err = parseRecomputeEvent(json.RawMessage(`{"bboxes":[[1,2,3]]}`)); err == nil || !isEvent {
		t.Fatalf("invalid box: event=%v err=%v", isEvent, err)
	}
}

func TestTooManyRecomputeFailures(t *testing.T) {
	for _, tc := range []struct {
		failed, total int
		want          bool
	}{
		{0, 0, false}, {0, 10, false}, {1, 10, false}, {2, 10, true},
		{2, 19, true}, {2, 20, false}, {10, 100, false}, {11, 100, true}, {1, 1, true},
	} {
		if got := tooManyRecomputeFailures(tc.failed, tc.total); got != tc.want {
			t.Errorf("tooManyRecomputeFailures(%d, %d) = %v, want %v", tc.failed, tc.total, got, tc.want)
		}
	}
}

func runRecomputeForTest(t *testing.T, h *Handler, params, event string) (*recordingReporter, error) {
	t.Helper()
	rep := &recordingReporter{}
	err := h.runRecomputeTask(context.Background(), tasks.RunContext{
		JobID: uuid.NewString(), UserID: uuid.NewString(),
		Params: json.RawMessage(params), Event: json.RawMessage(event), Reporter: rep,
	})
	return rep, err
}

func wantFinalSkip(t *testing.T, err error, reason string) {
	t.Helper()
	se, ok := errors.AsType[*tasks.SkippedError](err)
	if !ok || !se.Final || se.Reason != reason {
		t.Fatalf("err = %v, want final skip %q", err, reason)
	}
}

// An event run whose scopes read no map data is skipped for good; it never
// falls back to all scopes. No database is needed to decide it.
func TestRunRecomputeTask_EventWithoutMapScopeSkips(t *testing.T) {
	for _, params := range []string{`{"scope":["streams"]}`, `{"scope":["speed_smooth","metrics"]}`} {
		_, err := runRecomputeForTest(t, &Handler{}, params, `{"bboxes":[[1,2,3,4]]}`)
		wantFinalSkip(t, err, "no_matching_scope")
	}
}

// An event without changed areas matches no activity.
func TestRunRecomputeTask_EventWithoutBoxesSkips(t *testing.T) {
	_, err := runRecomputeForTest(t, &Handler{}, `{"scope":["lifts"]}`, `{}`)
	wantFinalSkip(t, err, "no_matching_activities")
}

// A scope the params name that needs a feature the server cannot serve
// fails the run once, without a retry, with the reason as the run's
// message.
func TestRunRecomputeTask_ScopeUnavailableFailsPermanently(t *testing.T) {
	h := &Handler{Config: &HandlerConfig{DeploymentProfile: "core"}}
	for _, tc := range []struct{ params, event, feature string }{
		{params: `{"scope":["surfaces"]}`, feature: capabilities.KeySurfaceEnrichment},
		{params: `{"scope":["streams","summits"]}`, feature: capabilities.KeyGeoPOIEnrichment},
		// An event run of a full recompute checks the map-data scopes.
		{params: `{"scope":["streams","geo"]}`, event: `{"bboxes":[[1,2,3,4]]}`, feature: capabilities.KeyGeoPOIEnrichment},
	} {
		rep, err := runRecomputeForTest(t, h, tc.params, tc.event)
		if err == nil || !tasks.IsPermanent(err) {
			t.Fatalf("%s: err = %v, want permanent", tc.params, err)
		}
		code, params := rep.message(t)
		if code != "workshopOperations.reprocess.run.scopeUnavailable" || params["feature"] != tc.feature || params["reason"] != capabilities.ReasonCoreProfile {
			t.Fatalf("%s: message = %q %v", tc.params, code, params)
		}
	}
}

// Params that name no scope mean every scope the server can serve: scopes
// whose feature is unavailable are left out instead of failing the run,
// for a run that follows a map update too. Named scopes stay as named.
func TestRecomputeRunScope(t *testing.T) {
	h := &Handler{Config: &HandlerConfig{DeploymentProfile: "core"}}
	ctx := context.Background()
	unavailable := []string{"summits", "settlements", "forests", "water", "borders", "surfaces", "stops"}

	// No scope named: the scopes the server can serve.
	scope, ok, key, _ := h.recomputeRunScope(ctx, nil, false)
	if !ok || key != "" || len(scope) == 0 {
		t.Fatalf("all scopes on core = %v %v %q", scope, ok, key)
	}
	want := expandRecomputeScopeLeaves(nil)
	for _, leaf := range unavailable {
		delete(want, leaf)
	}
	if !maps.Equal(scope, want) {
		t.Fatalf("all scopes on core = %v, want %v", scope, want)
	}
	if key, _ := h.recomputeScopeUnavailableReason(ctx, scope); key != "" {
		t.Fatalf("the kept scopes still need %s", key)
	}
	// A map update: the map-data scopes the server can serve (lifts need
	// no feature of their own).
	scope, ok, key, _ = h.recomputeRunScope(ctx, nil, true)
	if !ok || key != "" || !maps.Equal(scope, map[string]bool{"lifts": true}) {
		t.Fatalf("event, all scopes on core = %v %v %q", scope, ok, key)
	}

	// Named scopes: an unavailable one fails, others pass as named.
	if _, ok, key, reason := h.recomputeRunScope(ctx, map[string]bool{"streams": true, "surfaces": true}, false); ok ||
		key != capabilities.KeySurfaceEnrichment || reason != capabilities.ReasonCoreProfile {
		t.Fatalf("named surfaces on core = %v %q %q", ok, key, reason)
	}
	if scope, ok, key, _ := h.recomputeRunScope(ctx, map[string]bool{"streams": true, "lifts": true}, true); !ok || key != "" ||
		!maps.Equal(scope, map[string]bool{"lifts": true}) {
		t.Fatalf("event, named lifts = %v %v %q", scope, ok, key)
	}
	if _, ok, key, _ := h.recomputeRunScope(ctx, map[string]bool{"streams": true}, true); ok || key != "" {
		t.Fatalf("event without a named map-data scope = %v %q, want nothing left", ok, key)
	}
}

// An event run of a schedule without named scopes on a server that cannot
// serve the map-data features is not a failure.
func TestRunRecomputeTask_EventWithoutNamedScopesOnCore(t *testing.T) {
	h := &Handler{Config: &HandlerConfig{DeploymentProfile: "core"}}
	// Lifts remain, so the run goes on to the changed areas; without boxes
	// nothing matches.
	_, err := runRecomputeForTest(t, h, `{}`, `{}`)
	wantFinalSkip(t, err, "no_matching_activities")
}

func TestRunRecomputeTask_InvalidParamsFailPermanently(t *testing.T) {
	for _, tc := range []struct{ params, event string }{
		{params: `{"scope":["bogus"]}`},
		{params: `{"nope":1}`},
		{params: `{}`, event: `{"bboxes":[[1]]}`},
	} {
		_, err := runRecomputeForTest(t, &Handler{}, tc.params, tc.event)
		if err == nil || !tasks.IsPermanent(err) {
			t.Fatalf("%s %s: err = %v, want permanent", tc.params, tc.event, err)
		}
	}
}

func recomputeRequest(t *testing.T, h *Handler, method, target, body, userID string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID))
	rec := httptest.NewRecorder()
	switch {
	case strings.HasPrefix(target, "/api/v1/activities/recompute-all"):
		h.RecomputeAllActivities(rec, req)
	case strings.HasPrefix(target, "/api/v1/activities/recompute-status"):
		h.RecomputeStatus(rec, req)
	default:
		t.Fatalf("unknown target %s", target)
	}
	return rec
}

func TestRecomputeAllActivities_RefusesInvalidFilter(t *testing.T) {
	h := &Handler{}
	for _, body := range []string{`{"scope":["bogus"]}`, `{"unknown":true}`, `{"bbox":[[1,2,3]]}`, `{`, `{"ids":["x"]}`} {
		rec := recomputeRequest(t, h, http.MethodPost, "/api/v1/activities/recompute-all", body, uuid.NewString())
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: status = %d %s, want 400", body, rec.Code, rec.Body.String())
		}
	}
	big := `{"sport_types":["` + strings.Repeat("x", recomputeMaxBodyBytes) + `"]}`
	if rec := recomputeRequest(t, h, http.MethodPost, "/api/v1/activities/recompute-all", big, uuid.NewString()); rec.Code != http.StatusBadRequest {
		t.Fatalf("large body: status = %d, want 400", rec.Code)
	}
}

func TestRecomputeAllActivities_FeatureUnavailable(t *testing.T) {
	h := &Handler{Config: &HandlerConfig{DeploymentProfile: "core"}}
	rec := recomputeRequest(t, h, http.MethodPost, "/api/v1/activities/recompute-all", `{"scope":["geo"]}`, uuid.NewString())
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "feature_unavailable") {
		t.Fatalf("status = %d %s, want 503 feature_unavailable", rec.Code, rec.Body.String())
	}
	// A filter without scopes recomputes what the server can serve: it is
	// not refused for a feature (here it reaches the missing engine).
	prev := tasks.Default()
	tasks.SetDefault(nil)
	t.Cleanup(func() { tasks.SetDefault(prev) })
	for _, body := range []string{``, `{}`, `{"sport_types":["cycling"]}`} {
		rec = recomputeRequest(t, h, http.MethodPost, "/api/v1/activities/recompute-all", body, uuid.NewString())
		if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), `"error":"engine_unavailable"`) {
			t.Fatalf("%q: status = %d %s, want 503 engine_unavailable", body, rec.Code, rec.Body.String())
		}
	}
}

func TestRecomputeAllActivities_WithoutEngine(t *testing.T) {
	prev := tasks.Default()
	tasks.SetDefault(nil)
	t.Cleanup(func() { tasks.SetDefault(prev) })
	rec := recomputeRequest(t, &Handler{}, http.MethodPost, "/api/v1/activities/recompute-all", `{"scope":["streams"]}`, uuid.NewString())
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), `"error":"engine_unavailable"`) {
		t.Fatalf("status = %d %s, want 503 engine_unavailable", rec.Code, rec.Body.String())
	}
}

func TestRecomputeStatus_RefusesInvalidScheduleID(t *testing.T) {
	rec := recomputeRequest(t, &Handler{}, http.MethodGet, "/api/v1/activities/recompute-status?schedule_id=x", "", uuid.NewString())
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}
