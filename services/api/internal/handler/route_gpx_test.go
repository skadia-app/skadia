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

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/routing"
)

func gpxBody(t *testing.T, op string, copyRoute bool, tags ...string) []byte {
	t.Helper()
	return gpxPayload(t, originalRouteFixture(), op, copyRoute, tags...)
}

func gpxPayload(t *testing.T, route model.PlannedRoute, op string, copyRoute bool, tags ...string) []byte {
	t.Helper()
	raw, err := json.Marshal(route)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	for key := range fields {
		if _, ok := patchableRouteFields[key]; !ok {
			delete(fields, key)
		}
	}
	payload := map[string]any{"operation_id": op, "allow_copy": copyRoute, "route": fields}
	if tags != nil {
		payload["tag_ids"] = tags
	}
	raw, err = json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func postGPX(h *Handler, user string, body []byte) *httptest.ResponseRecorder {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	req := httptest.NewRequestWithContext(withUserAndAdmin(ctx, user, false), http.MethodPost, "/api/v1/routes/gpx", bytes.NewReader(body))
	w := httptest.NewRecorder()
	h.CreateGPXRoute(w, req)
	return w
}

func gpxStatus(t *testing.T, w *httptest.ResponseRecorder, status int) model.PlannedRoute {
	t.Helper()
	if w.Code != status {
		t.Fatalf("status %d want %d: %.300s", w.Code, status, w.Body.String())
	}
	var r model.PlannedRoute
	if status < 300 {
		if err := json.Unmarshal(w.Body.Bytes(), &r); err != nil || r.ID == "" || r.Version < 1 || w.Header().Get("ETag") != routeETag(r.Version) || r.Tags == nil {
			t.Fatalf("invalid saved response: %.500s", w.Body.String())
		}
	}
	return r
}

func TestGPXRequestValidation(t *testing.T) {
	body := string(gpxBody(t, uuid.NewString(), false))
	for _, tc := range [][2]string{
		{`"route":{`, `"route":{"user_id":"x",`}, {`"route":{`, `"route":{"photos":[],`},
		{`"route":{`, `"route":{"source_id":"x",`}, {`"route":{`, `"tag_ids":null,"route":{`},
		{`"route":{`, `"tag_ids":["bad"],"route":{`}, {`"route":{`, `"unknown":1,"route":{`},
		{`"latlng":[0,0]`, `"latlng":[0,0,0]`}, {`"latlng":[0,0]`, `"latlng":[0,null]`},
		{`"coordinates":[[0,0]`, `"coordinates":[[0,null]`},
		{`"gpx_original":true`, `"gpx_original":true,"extra":1`},
		{`"smooth":false`, `"smooth":true`},
		{`"ele_m":null`, `"ele_m":1`}, {`"dist_m":111.1949266`, `"dist_m":111.3`},
		{`"name":"Loop"`, `"name":"` + strings.Repeat("ä", 201) + `"`},
		{`"sport_type":"hiking"`, `"sport_type":"unknown"`},
	} {
		changed := strings.Replace(body, tc[0], tc[1], 1)
		if changed == body {
			t.Fatalf("missing fixture field: %s", tc[0])
		}
		if _, err := decodeGPXImport([]byte(changed)); err == nil {
			t.Errorf("accepted %s", tc[1])
		}
	}
	gpxStatus(t, postGPX(&Handler{}, uuid.NewString(), bytes.Repeat([]byte(" "), maxGPXBody+1)), 413)
}

func TestGPXImportReplayAndTags(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	user, other := insertTestRouteOwner(t, h), insertTestRouteOwner(t, h)
	a, b := ruleSafetyTag(t, pool, user, "first", false), ruleSafetyTag(t, pool, user, "second", false)
	foreign := ruleSafetyTag(t, pool, other, "foreign", false)
	system := ruleSafetyTag(t, pool, user, "Regen", true)
	op := uuid.NewString()
	for _, invalid := range []string{foreign, system, uuid.NewString()} {
		gpxStatus(t, postGPX(h, user, gpxBody(t, op, false, a, invalid)), 400)
	}
	for _, statement := range []string{"INSERT INTO route_tags", "ST_AsBinary(geometry)"} {
		broken := newTestHandler(t, hookedTestPool(t, queryHook{text: statement, fail: func(string) bool { return true }}))
		gpxStatus(t, postGPX(broken, user, gpxBody(t, op, false, a, b)), 500)
	}
	body := gpxBody(t, op, false, b, a)
	saved := gpxStatus(t, postGPX(h, user, body), 201)
	if len(saved.Tags) != 2 || saved.Version != 1 || saved.RouteSchemaVersion != 1 || saved.TotalElevationGain != nil || saved.RoutingEngine != nil || saved.SourceID != nil {
		t.Fatal("unexpected saved route")
	}
	var source, hash string
	if err := pool.QueryRow(t.Context(), `SELECT source_id,geometry_hash FROM planned_routes WHERE user_id=$1 AND id=$2 AND source_platform='gpx'`, user, saved.ID).Scan(&source, &hash); err != nil || !strings.HasPrefix(source, op+":sha256:") || hash == "" {
		t.Fatalf("source tracking: %v", err)
	}
	gpxStatus(t, postGPX(h, other, gpxBody(t, op, false)), 201)
	if err := h.DB.SetRouteTags(t.Context(), saved.ID, user, []string{b}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `DELETE FROM tags WHERE id=$1 AND user_id=$2`, a, user); err != nil {
		t.Fatal(err)
	}
	retry := gpxStatus(t, postGPX(h, user, gpxBody(t, op, false, strings.ToUpper(a), a, b)), 200)
	if retry.ID != saved.ID || retry.Version != 1 || len(retry.Tags) != 1 || retry.Tags[0].ID != b {
		t.Fatal("replay overwrote current tags")
	}
	for _, tc := range []struct {
		body []byte
		code string
	}{
		{gpxBody(t, op, false, b), "operation_conflict"}, {gpxBody(t, op, true, a, b), "operation_conflict"},
		{gpxBody(t, uuid.NewString(), false, a), "duplicate"},
	} {
		w := postGPX(h, user, tc.body)
		gpxStatus(t, w, 409)
		var problem model.ProblemDetail
		if err := json.Unmarshal(w.Body.Bytes(), &problem); err != nil || problem.Code != tc.code {
			t.Fatalf("wrong conflict: %s", w.Body.String())
		}
	}
	copyBody := gpxBody(t, uuid.NewString(), true)
	copied := gpxStatus(t, postGPX(h, user, copyBody), 201)
	if got := gpxStatus(t, postGPX(h, user, copyBody), 200); got.ID != copied.ID || copied.ID == saved.ID {
		t.Fatal("non-idempotent copy")
	}
	if w := patchRouteRequestWithIfMatch(t, h, user, saved.ID, []byte(`{"name":"Changed"}`), `"1"`); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	if got := gpxStatus(t, postGPX(h, user, body), 200); got.Version != 2 || got.Name != "Changed" {
		t.Fatal("replay returned stale version")
	}
}

func TestGPXImportParallelAccountsAndOperations(t *testing.T) {
	h := newTestHandler(t, fusionTestPool(t))
	second := newTestHandler(t, hookedTestPool(t, queryHook{text: "unused"}))
	for _, same := range []bool{false, true} {
		user := insertTestRouteOwner(t, h)
		first := gpxBody(t, uuid.NewString(), false)
		next, want := first, 200
		if !same {
			next, want = gpxBody(t, uuid.NewString(), false), 409
		}
		results := make(chan int, 2)
		go func() { results <- postGPX(h, user, first).Code }()
		go func() { results <- postGPX(second, user, next).Code }()
		got := []int{<-results, <-results}
		if !slices.Contains(got, 201) || !slices.Contains(got, want) {
			t.Fatalf("parallel imports: %v", got)
		}
	}
}

func TestGPXImportWaitsForTagLifecycle(t *testing.T) {
	h := newTestHandler(t, fusionTestPool(t))
	user := insertTestRouteOwner(t, h)
	tag := ruleSafetyTag(t, h.DB.Pool, user, "Before", false)
	ready := make(chan struct{}, 1)
	other := newTestHandler(t, hookedTestPool(t, queryHook{text: "skadia_tag_automation_lifecycle", onStart: func() { ready <- struct{}{} }}))
	tx, err := h.DB.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if err := database.LockUserTagAutomationLifecycleTx(t.Context(), tx, user); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `UPDATE tags SET name='After' WHERE id=$1 AND user_id=$2`, tag, user); err != nil {
		t.Fatal(err)
	}
	done := make(chan *httptest.ResponseRecorder, 1)
	body := gpxBody(t, uuid.NewString(), false, tag)
	go func() { done <- postGPX(other, user, body) }()
	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("missing tag lifecycle lock")
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	got := gpxStatus(t, <-done, 201)
	if len(got.Tags) != 1 || got.Tags[0].Name != "After" {
		t.Fatal("stale tag selection")
	}
}

func TestGPXResponseSizeRollback(t *testing.T) {
	h := newTestHandler(t, fusionTestPool(t))
	user := insertTestRouteOwner(t, h)
	body := gpxBody(t, uuid.NewString(), false)
	// Escaping expands each angle bracket to six bytes in the JSON response.
	big := bytes.Replace(body, []byte(`"route":{`), []byte(`"route":{"description":"`+strings.Repeat("<", maxGPXBody/6)+`",`), 1)
	gpxStatus(t, postGPX(h, user, big), 413)
	gpxStatus(t, postGPX(h, user, body), 201)
}

func TestGPXDuplicateUsesCurrentLineAndDirection(t *testing.T) {
	h := newTestHandler(t, fusionTestPool(t))
	user := insertTestRouteOwner(t, h)
	makeRoute := func(points [][]float64) model.PlannedRoute {
		r := originalRouteFixture()
		s := &r.Segments[0]
		s.Geometry.Coordinates = points
		line, _ := json.Marshal(s.Geometry)
		r.GeometryGeoJSON = string(line)
		p := make([]routing.ElevationPoint, len(points))
		for i := range p {
			p[i].DistM = 111.19492664455875 * float64(i)
		}
		s.DistanceM = p[len(p)-1].DistM
		r.TotalDistanceM = &s.DistanceM
		s.ElevationProfile, _ = json.Marshal(p)
		r.ElevationProfile = s.ElevationProfile
		r.Waypoints[0].LatLng = [2]float64{0, points[0][0]}
		r.Waypoints[1].LatLng = [2]float64{0, points[len(points)-1][0]}
		return r
	}
	post := func(r model.PlannedRoute, status int) model.PlannedRoute {
		t.Helper()
		return gpxStatus(t, postGPX(h, user, gpxPayload(t, r, uuid.NewString(), false)), status)
	}
	forward := makeRoute([][]float64{{0, 0}, {.001, 0}, {.002, 0}})
	reverse := makeRoute([][]float64{{.002, 0}, {.001, 0}, {0, 0}})
	saved := post(forward, 201)
	if saved.TotalElevationGain != nil || saved.TotalElevationLoss != nil || saved.RouteSchemaVersion != 1 {
		t.Fatal("empty heights lost")
	}
	post(reverse, 201)
	post(forward, 409)
	// A rounded hash or rounded GeoJSON output would conflate these lines.
	post(makeRoute([][]float64{{0, 0}, {.0010000000001, 0}, {.002, 0}}), 201)
	changed := makeRoute([][]float64{{.002, 0}, {.003, 0}, {.004, 0}})
	changed.Segments[0].GPXOriginal = false
	patch := gpxPayload(t, changed, uuid.NewString(), false)
	var envelope gpxRequest
	if err := json.Unmarshal(patch, &envelope); err != nil {
		t.Fatal(err)
	}
	raw := bytes.Replace(envelope.Route, []byte("{"), []byte(`{"gpx_edit_version":1,"replace_gpx_original":true,`), 1)
	if w := patchRouteRequestWithIfMatch(t, h, user, saved.ID, raw, `"1"`); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	post(forward, 201)
	post(changed, 409)

	legacy := makeRoute([][]float64{{.010, 0}, {.011, 0}, {.012, 0}, {.013, 0}})
	legacy.UserID = user
	s := &legacy.Segments[0]
	s.GPXOriginal = false
	s.ApproachFrom = [][]float64{{.010, 0}, {.011, 0}}
	s.ApproachTo = [][]float64{{.012, 0}, {.013, 0}}
	s.Geometry.Coordinates = [][]float64{{.011, 0, 10}, {.012, 0, 20}}
	legacy.GeometryGeoJSON = `{"type":"LineString","coordinates":[[0.011,0],[0.012,0]]}`
	if _, err := h.DB.CreateRoute(t.Context(), &legacy); err != nil {
		t.Fatal(err)
	}
	post(makeRoute([][]float64{{.010, 0}, {.011, 0}, {.012, 0}, {.013, 0}}), 409)
	legacy.Segments = nil
	legacy.GeometryGeoJSON = `{"type":"LineString","coordinates":[[180,0],[180,0],[179.999,0]]}`
	if _, err := h.DB.CreateRoute(t.Context(), &legacy); err != nil {
		t.Fatal(err)
	}
	post(makeRoute([][]float64{{-180, 0}, {179.999, 0}}), 409)
}

func TestGPXImportWaitsForTagMerge(t *testing.T) {
	h := newTestHandler(t, fusionTestPool(t))
	user := insertTestRouteOwner(t, h)
	source := ruleSafetyTag(t, h.DB.Pool, user, "Source", false)
	target := ruleSafetyTag(t, h.DB.Pool, user, "Target", false)
	body := gpxBody(t, uuid.NewString(), false, source)
	saved := gpxStatus(t, postGPX(h, user, body), 201)
	tx, err := h.DB.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if _, err := h.DB.MergeTagTx(t.Context(), tx, target, source, user); err != nil {
		t.Fatal(err)
	}
	ready := make(chan struct{}, 1)
	other := newTestHandler(t, hookedTestPool(t, queryHook{text: "skadia_tag_automation_lifecycle", onStart: func() { ready <- struct{}{} }}))
	done := make(chan *httptest.ResponseRecorder, 1)
	copyRequest := gpxBody(t, uuid.NewString(), true, source)
	go func() { done <- postGPX(other, user, copyRequest) }()
	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("missing tag lifecycle lock")
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	gpxStatus(t, <-done, 400)
	got := gpxStatus(t, postGPX(h, user, body), 200)
	if got.ID != saved.ID || got.Version != 1 || len(got.Tags) != 1 || got.Tags[0].ID != target {
		t.Fatal("replay did not preserve merged tags")
	}
}
