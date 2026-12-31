package handler

// Integration tests for GetMapLayers, CreateMapLayer, PatchMapLayer,
// DeleteMapLayer, BulkSortMapLayers.
//
// Requires TEST_DATABASE_URL; skipped when unset.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// newMapLayerHandler returns a Handler backed by the live test DB.
func newMapLayerHandler(t *testing.T) *Handler {
	t.Helper()
	pool := fusionTestPool(t) // defined in testhelpers_test.go
	return &Handler{DB: &database.DB{Pool: pool}}
}

// serveMapLayer calls an admin handler. Without ifMatch it leaves out the header.
func serveMapLayer(serve http.HandlerFunc, method string, id int64, ifMatch string, body map[string]any) *httptest.ResponseRecorder {
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(method, "/admin/map-layers", bytes.NewReader(raw))
	if ifMatch != "" {
		req.Header.Set("X-If-Match-Updated-At", ifMatch)
	}
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", strconv.FormatInt(id, 10))
	ctx := context.WithValue(req.Context(), chi.RouteCtxKey, rctx)
	rr := httptest.NewRecorder()
	serve(rr, req.WithContext(withUserAndAdmin(ctx, "admin", true)))
	return rr
}

// makeTestVectorLayer turns a layer of insertTestMapLayer into a vector style.
func makeTestVectorLayer(t *testing.T, h *Handler, id int64) {
	t.Helper()
	if _, err := h.DB.Pool.Exec(context.Background(),
		`UPDATE map_layers SET source_kind = 'vector_style', url_template = NULL, style_url = $1 WHERE id = $2`,
		handlerTestVectorStyleURL, id); err != nil {
		t.Fatal(err)
	}
}

// insertTestMapLayer inserts a non-system raster layer directly via SQL and
// schedules cleanup. Bypasses the handler so tests can PATCH otherwise-immutable
// fields (url_template, style_url, etc.) without triggering ErrSystemLayerImmutable.
func insertTestMapLayer(t *testing.T, h *Handler, key, name string) int64 {
	t.Helper()
	tpl := handlerTestRasterURLTemplate
	var id int64
	err := h.DB.Pool.QueryRow(context.Background(), `
		INSERT INTO map_layers (key, role, name, source_kind, url_template, is_system, enabled, sort_order, default_opacity)
		VALUES ($1, 'base', $2, 'raster_tiles', $3, false, true, 100, 100)
		RETURNING id
	`, key, name, tpl).Scan(&id)
	if err != nil {
		t.Fatalf("insertTestMapLayer: %v", err)
	}
	t.Cleanup(func() {
		h.DB.Pool.Exec(context.Background(), "DELETE FROM map_layers WHERE id = $1", id) //nolint:errcheck
	})
	return id
}

// mapLayerUpdatedAt returns the value for X-If-Match-Updated-At.
func mapLayerUpdatedAt(t *testing.T, h *Handler, id int64) string {
	t.Helper()
	layer, err := h.DB.GetMapLayer(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return layer.UpdatedAt.Format(time.RFC3339Nano)
}

func TestGetMapLayers_ReturnsSeededLayers(t *testing.T) {
	h := newMapLayerHandler(t)
	req := httptest.NewRequest(http.MethodGet, "/map-layers", nil)
	req = req.WithContext(withUserAndAdmin(req.Context(), "any-user", false))
	rr := httptest.NewRecorder()
	h.GetMapLayers(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp struct {
		Layers           []map[string]any          `json:"layers"`
		SystemVisibility map[string]map[string]any `json:"system_visibility"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	systemKeys := map[string]bool{}
	for _, layer := range resp.Layers {
		if isSys, _ := layer["is_system"].(bool); isSys {
			if key, _ := layer["key"].(string); key != "" {
				systemKeys[key] = true
			}
		}
	}
	for _, wantKey := range []string{"cyclosm", "dark", "offline", "osm", "satellite", "topo"} {
		if !systemKeys[wantKey] {
			t.Errorf("missing seeded system map layer %q (got system keys: %v)", wantKey, systemKeys)
		}
	}
	if want := len(model.SystemLayerKeySet()); len(resp.SystemVisibility) != want {
		t.Errorf("expected %d system_visibility entries, got %d", want, len(resp.SystemVisibility))
	}
}

// TestCreateMapLayer_IsNotShipped verifies that a layer created by an
// administrator is never marked as shipped with Skadia, whatever the client sends.
func TestCreateMapLayer_IsNotShipped(t *testing.T) {
	h := newMapLayerHandler(t)
	tpl := handlerTestRasterURLTemplate
	body := map[string]any{
		"key":          "test-force-" + strconv.FormatInt(time.Now().UnixNano(), 36),
		"role":         "base",
		"name":         "Test Force",
		"source_kind":  "raster_tiles",
		"url_template": tpl,
		"is_system":    true, // must be ignored
		"enabled":      true,
	}
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/admin/map-layers", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(withUserAndAdmin(req.Context(), "admin", true))
	rr := httptest.NewRecorder()
	h.CreateMapLayer(rr, req)

	if rr.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", rr.Code, rr.Body.String())
	}
	var row struct {
		ID       int64 `json:"id"`
		IsSystem bool  `json:"is_system"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &row); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if row.IsSystem {
		t.Error("is_system must be false for admin-created layers")
	}
	// Cleanup
	h.DB.Pool.Exec(context.Background(), "DELETE FROM map_layers WHERE id = $1", row.ID) //nolint:errcheck
}

func TestPatchMapLayer_NameChange(t *testing.T) {
	h := newMapLayerHandler(t)
	id := insertTestMapLayer(t, h, "patch-name-"+strconv.FormatInt(time.Now().UnixNano(), 36), "Original Name")

	body := map[string]any{"name": "Updated Name"}
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPatch, "/admin/map-layers/"+strconv.FormatInt(id, 10), bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", strconv.FormatInt(id, 10))
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	rr := httptest.NewRecorder()
	h.PatchMapLayer(rr, req)

	if rr.Code != http.StatusNoContent {
		t.Errorf("expected 204, got %d: %s", rr.Code, rr.Body.String())
	}
}

func TestPatchMapLayer_SystemLayer_ImmutableField(t *testing.T) {
	h := newMapLayerHandler(t)
	var sysID int64
	err := h.DB.Pool.QueryRow(context.Background(),
		`SELECT id FROM map_layers WHERE key = 'osm' AND is_system`).Scan(&sysID)
	if err != nil {
		t.Fatalf("shipped layer: %v", err)
	}

	body := map[string]any{
		"url_template": handlerTestUpdatedRasterURLTemplate,
	}
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPatch, "/admin/map-layers/"+strconv.FormatInt(sysID, 10), bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	// URL changes on system layers require If-Match — but system layer will
	// reject before we even get to that check (ErrSystemLayerImmutable).
	req.Header.Set("X-If-Match-Updated-At", time.Now().Format(time.RFC3339Nano))
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", strconv.FormatInt(sysID, 10))
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	rr := httptest.NewRecorder()
	h.PatchMapLayer(rr, req)

	if rr.Code != http.StatusUnprocessableEntity || errorCode(t, rr) != "system_layer_field_immutable" {
		t.Errorf("expected 422 system_layer_field_immutable, got %d: %s", rr.Code, rr.Body.String())
	}
}

func TestPatchMapLayer_UrlTemplate_NoIfMatch_Returns428(t *testing.T) {
	h := newMapLayerHandler(t)
	id := insertTestMapLayer(t, h, "patch-no-ifmatch-"+strconv.FormatInt(time.Now().UnixNano(), 36), "No IfMatch Test")

	body := map[string]any{"url_template": handlerTestUpdatedRasterURLTemplate}
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPatch, "/admin/map-layers/"+strconv.FormatInt(id, 10), bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	// No X-If-Match-Updated-At — must return 428 Precondition Required.
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", strconv.FormatInt(id, 10))
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	rr := httptest.NewRecorder()
	h.PatchMapLayer(rr, req)

	if rr.Code != http.StatusPreconditionRequired {
		t.Errorf("expected 428, got %d: %s", rr.Code, rr.Body.String())
	}
}

func TestPatchMapLayer_StaleIfMatch_Returns412(t *testing.T) {
	h := newMapLayerHandler(t)
	id := insertTestMapLayer(t, h, "stale-ifmatch-"+strconv.FormatInt(time.Now().UnixNano(), 36), "Stale Test")

	past := time.Now().Add(-1 * time.Hour).Format(time.RFC3339Nano)
	body := map[string]any{"url_template": handlerTestUpdatedRasterURLTemplate}
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPatch, "/admin/map-layers/"+strconv.FormatInt(id, 10), bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-If-Match-Updated-At", past)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", strconv.FormatInt(id, 10))
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	rr := httptest.NewRecorder()
	h.PatchMapLayer(rr, req)

	if rr.Code != http.StatusPreconditionFailed {
		t.Errorf("expected 412, got %d: %s", rr.Code, rr.Body.String())
	}
}

func TestDeleteMapLayer_SystemLayer_Returns409(t *testing.T) {
	h := newMapLayerHandler(t)
	var sysID int64
	err := h.DB.Pool.QueryRow(context.Background(),
		`SELECT id FROM map_layers WHERE is_system = true LIMIT 1`).Scan(&sysID)
	if err != nil {
		t.Skipf("no system layer: %v", err)
	}

	req := httptest.NewRequest(http.MethodDelete, "/admin/map-layers/"+strconv.FormatInt(sysID, 10), nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", strconv.FormatInt(sysID, 10))
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	rr := httptest.NewRecorder()
	h.DeleteMapLayer(rr, req)

	if rr.Code != http.StatusConflict {
		t.Errorf("expected 409, got %d: %s", rr.Code, rr.Body.String())
	}
}

func TestBulkSortMapLayers_ReflectsNewOrder(t *testing.T) {
	h := newMapLayerHandler(t)
	ts := strconv.FormatInt(time.Now().UnixNano(), 36)
	id1 := insertTestMapLayer(t, h, "sort-a-"+ts, "Sort A")
	id2 := insertTestMapLayer(t, h, "sort-b-"+ts, "Sort B")

	body := []map[string]any{
		{"id": id1, "sort_order": 50},
		{"id": id2, "sort_order": 10},
	}
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/admin/map-layers/sort", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	h.BulkSortMapLayers(rr, req)

	if rr.Code != http.StatusNoContent {
		t.Errorf("expected 204, got %d: %s", rr.Code, rr.Body.String())
	}

	var so1, so2 int32
	h.DB.Pool.QueryRow(context.Background(), "SELECT sort_order FROM map_layers WHERE id=$1", id1).Scan(&so1) //nolint:errcheck
	h.DB.Pool.QueryRow(context.Background(), "SELECT sort_order FROM map_layers WHERE id=$1", id2).Scan(&so2) //nolint:errcheck
	if so1 != 50 || so2 != 10 {
		t.Errorf("sort_order mismatch: id1=%d (want 50), id2=%d (want 10)", so1, so2)
	}
}

// TestPatchMapLayer_OpacityFractional_Rejected verifies finding #7: a JSON
// number with a non-integer fraction must be rejected before SMALLINT cast.
func TestPatchMapLayer_OpacityFractional_Rejected(t *testing.T) {
	h := newMapLayerHandler(t)
	id := insertTestMapLayer(t, h, "opacity-frac-"+strconv.FormatInt(time.Now().UnixNano(), 36), "Opacity Frac")

	body := map[string]any{"default_opacity": 42.7}
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPatch, "/admin/map-layers/"+strconv.FormatInt(id, 10), bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", strconv.FormatInt(id, 10))
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	rr := httptest.NewRecorder()
	h.PatchMapLayer(rr, req)

	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for fractional opacity, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp["error"] != "invalid_opacity" {
		t.Errorf("expected error=invalid_opacity, got %q", resp["error"])
	}
}

// TestPatchMapLayer_StyleURLTooLong verifies finding #4/#13: style_url longer
// than 2048 chars is rejected with style_url_too_long before reaching the DB.
func TestPatchMapLayer_StyleURLTooLong(t *testing.T) {
	h := newMapLayerHandler(t)
	id := insertTestMapLayer(t, h, "style-long-"+strconv.FormatInt(time.Now().UnixNano(), 36), "Style Long")
	makeTestVectorLayer(t, h, id)

	long := "https://example.com/" + strings.Repeat("x", 2050) + "/style.json"
	body := map[string]any{"style_url": long}
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPatch, "/admin/map-layers/"+strconv.FormatInt(id, 10), bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-If-Match-Updated-At", time.Now().Format(time.RFC3339Nano))
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", strconv.FormatInt(id, 10))
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	rr := httptest.NewRecorder()
	h.PatchMapLayer(rr, req)

	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for too-long style_url, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp map[string]any
	_ = json.Unmarshal(rr.Body.Bytes(), &resp)
	if resp["error"] != "style_url_too_long" {
		t.Errorf("expected error=style_url_too_long, got %q", resp["error"])
	}
}

// TestPatchMapLayer_StyleURLBadScheme verifies an ftp:// or javascript: scheme
// is rejected (#4).
func TestPatchMapLayer_StyleURLBadScheme(t *testing.T) {
	h := newMapLayerHandler(t)
	id := insertTestMapLayer(t, h, "style-scheme-"+strconv.FormatInt(time.Now().UnixNano(), 36), "Style Scheme")
	makeTestVectorLayer(t, h, id)

	body := map[string]any{"style_url": "ftp://example.com/style.json"}
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPatch, "/admin/map-layers/"+strconv.FormatInt(id, 10), bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-If-Match-Updated-At", time.Now().Format(time.RFC3339Nano))
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", strconv.FormatInt(id, 10))
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	rr := httptest.NewRecorder()
	h.PatchMapLayer(rr, req)

	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for bad style_url scheme, got %d: %s", rr.Code, rr.Body.String())
	}
}

// A plain http style or tile URL would stay empty in the browser, so the admin
// endpoints reject it with a dedicated code unless the server loads the tiles.
func TestMapLayerAdmin_PlainHTTPRejected(t *testing.T) {
	h := newMapLayerHandler(t)
	id := insertTestMapLayer(t, h, "plain-http-"+strconv.FormatInt(time.Now().UnixNano(), 36), "Plain HTTP")

	for _, body := range []map[string]any{
		{"url_template": "http://tiles.example.org/{z}/{x}/{y}.png"},
		{"style_url": "http://tiles.example.org/styles/basic.json"},
	} {
		want := "proxy_required"
		if _, style := body["style_url"]; style {
			// Styles cannot be loaded through the server.
			want = "https_required"
			makeTestVectorLayer(t, h, id)
		}
		b, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPatch, "/admin/map-layers/"+strconv.FormatInt(id, 10), bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-If-Match-Updated-At", mapLayerUpdatedAt(t, h, id))
		rctx := chi.NewRouteContext()
		rctx.URLParams.Add("id", strconv.FormatInt(id, 10))
		req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
		rr := httptest.NewRecorder()
		h.PatchMapLayer(rr, req)

		if rr.Code != http.StatusUnprocessableEntity {
			t.Errorf("patch %v: expected 422, got %d: %s", body, rr.Code, rr.Body.String())
			continue
		}
		var resp map[string]any
		_ = json.Unmarshal(rr.Body.Bytes(), &resp)
		if resp["error"] != want {
			t.Errorf("patch %v: expected error=%s, got %q", body, want, resp["error"])
		}
	}

	create := map[string]any{
		"key":          "plain-http-new-" + strconv.FormatInt(time.Now().UnixNano(), 36),
		"role":         "base",
		"name":         "Plain HTTP New",
		"source_kind":  "raster_tiles",
		"url_template": "http://tiles.example.org/{z}/{x}/{y}.png",
	}
	b, _ := json.Marshal(create)
	req := httptest.NewRequest(http.MethodPost, "/admin/map-layers", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(withUserAndAdmin(req.Context(), "admin", true))
	rr := httptest.NewRecorder()
	h.CreateMapLayer(rr, req)
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("create: expected 422, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp map[string]any
	_ = json.Unmarshal(rr.Body.Bytes(), &resp)
	if resp["error"] != "proxy_required" {
		t.Errorf("create: expected error=proxy_required, got %q", resp["error"])
	}
}

// TestPatchMapLayer_StyleURLRelativeAllowed: same-origin /api/v1/ paths must pass.
func TestPatchMapLayer_StyleURLRelativeAllowed(t *testing.T) {
	h := newMapLayerHandler(t)
	// Seed a vector_style layer so style_url is a meaningful field.
	tpl := handlerTestRasterURLTemplate
	_ = tpl
	body := map[string]any{
		"key":         "style-rel-" + strconv.FormatInt(time.Now().UnixNano(), 36),
		"role":        "base",
		"name":        "Style Rel",
		"source_kind": "vector_style",
		"style_url":   "/api/v1/tiles/style.json",
		"enabled":     true,
		"sort_order":  100,
	}
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/admin/map-layers", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(withUserAndAdmin(req.Context(), "admin", true))
	rr := httptest.NewRecorder()
	h.CreateMapLayer(rr, req)
	if rr.Code != http.StatusCreated {
		t.Fatalf("expected 201 for /api/v1/ style_url, got %d: %s", rr.Code, rr.Body.String())
	}
	var row struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &row)
	t.Cleanup(func() {
		h.DB.Pool.Exec(context.Background(), "DELETE FROM map_layers WHERE id = $1", row.ID) //nolint:errcheck
	})
}

// TestCreateMapLayer_InvalidCapability verifies finding #12: an unknown
// capability key on POST is rejected.
func TestCreateMapLayer_InvalidCapability(t *testing.T) {
	h := newMapLayerHandler(t)
	bogus := "totally_made_up_capability"
	body := map[string]any{
		"key":                 "bad-cap-" + strconv.FormatInt(time.Now().UnixNano(), 36),
		"role":                "base",
		"name":                "Bad Cap",
		"source_kind":         "raster_tiles",
		"url_template":        handlerTestRasterURLTemplate,
		"requires_capability": bogus,
		"enabled":             true,
	}
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/admin/map-layers", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(withUserAndAdmin(req.Context(), "admin", true))
	rr := httptest.NewRecorder()
	h.CreateMapLayer(rr, req)

	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for unknown capability, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp map[string]any
	_ = json.Unmarshal(rr.Body.Bytes(), &resp)
	if resp["error"] != "invalid_capability" {
		t.Errorf("expected error=invalid_capability, got %q", resp["error"])
	}
}

// TestPatchMapLayer_InvalidCapability verifies #12 on the PATCH path.
func TestPatchMapLayer_InvalidCapability(t *testing.T) {
	h := newMapLayerHandler(t)
	id := insertTestMapLayer(t, h, "patch-bad-cap-"+strconv.FormatInt(time.Now().UnixNano(), 36), "Patch Bad Cap")

	body := map[string]any{"requires_capability": "nope_not_real"}
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPatch, "/admin/map-layers/"+strconv.FormatInt(id, 10), bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", strconv.FormatInt(id, 10))
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	rr := httptest.NewRecorder()
	h.PatchMapLayer(rr, req)

	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for unknown capability, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp map[string]any
	_ = json.Unmarshal(rr.Body.Bytes(), &resp)
	if resp["error"] != "invalid_capability" {
		t.Errorf("expected error=invalid_capability, got %q", resp["error"])
	}
}

// TestBulkSortMapLayers_EmptyBody verifies finding #19: empty items array
// returns 422 items_required instead of silently succeeding.
func TestBulkSortMapLayers_EmptyBody(t *testing.T) {
	h := newMapLayerHandler(t)
	body := []map[string]any{}
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/admin/map-layers/sort", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	h.BulkSortMapLayers(rr, req)

	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for empty bulk-sort, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp map[string]any
	_ = json.Unmarshal(rr.Body.Bytes(), &resp)
	if resp["error"] != "items_required" {
		t.Errorf("expected error=items_required, got %q", resp["error"])
	}
}

// TestBulkSortMapLayers_CtxCanceled verifies finding #9: a canceled request
// short-circuits the retry loop instead of returning serialization_retry_exhausted.
func TestBulkSortMapLayers_CtxCanceled(t *testing.T) {
	h := newMapLayerHandler(t)
	ts := strconv.FormatInt(time.Now().UnixNano(), 36)
	id := insertTestMapLayer(t, h, "ctx-cancel-"+ts, "Ctx Cancel")

	body := []map[string]any{{"id": id, "sort_order": 1}}
	b, _ := json.Marshal(body)
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // already canceled
	req := httptest.NewRequest(http.MethodPost, "/admin/map-layers/sort", bytes.NewReader(b)).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	h.BulkSortMapLayers(rr, req)

	// Either 0 (handler returned without writing) or any non-409 status is
	// acceptable; what we MUST NOT see is 409 serialization_retry_exhausted.
	if rr.Code == http.StatusConflict {
		var resp map[string]any
		_ = json.Unmarshal(rr.Body.Bytes(), &resp)
		if resp["error"] == "serialization_retry_exhausted" {
			t.Fatalf("canceled context produced serialization_retry_exhausted; ctx-cancel short-circuit broken")
		}
	}
}

// TestCreateMapLayer_KeySlugifiedFromName verifies that when no key is supplied,
// the handler derives one by slugifying the name.
func TestCreateMapLayer_KeySlugifiedFromName(t *testing.T) {
	h := newMapLayerHandler(t)
	tpl := handlerTestRasterURLTemplate
	body := map[string]any{
		// key intentionally omitted — handler must generate it
		"role":         "base",
		"name":         "OpenStreetMap DE",
		"source_kind":  "raster_tiles",
		"url_template": tpl,
		"enabled":      true,
	}
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/admin/map-layers", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(withUserAndAdmin(req.Context(), "admin", true))
	rr := httptest.NewRecorder()
	h.CreateMapLayer(rr, req)

	if rr.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", rr.Code, rr.Body.String())
	}
	var row struct {
		ID  int64  `json:"id"`
		Key string `json:"key"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &row); err != nil {
		t.Fatalf("decode: %v", err)
	}
	t.Cleanup(func() {
		h.DB.Pool.Exec(context.Background(), "DELETE FROM map_layers WHERE id = $1", row.ID) //nolint:errcheck
	})
	if row.Key != "openstreetmap-de" {
		t.Errorf("expected key=openstreetmap-de, got %q", row.Key)
	}
}

// TestMapLayerKeys_ReservedForUsers verifies that a layer of the instance cannot
// get a key the web interface gives the layers of users.
func TestMapLayerKeys_ReservedForUsers(t *testing.T) {
	for name, want := range map[string]string{
		"User overlay 5":               "map-user-overlay-5",
		"USER":                         "map-user", // a collision would make it "user-2"
		"User base map with long name": "map-user-base-map-with-long-name",
		"Username map":                 "username-map",
		"Trails for users":             "trails-for-users",
	} {
		if got := slugifyName(name); got != want {
			t.Errorf("slugifyName(%q) = %q, want %q", name, got, want)
		}
	}

	h := newMapLayerHandler(t)
	for _, key := range []string{"user-overlay-5", "user"} {
		rr := serveMapLayer(h.CreateMapLayer, http.MethodPost, 0, "", map[string]any{
			"key": key, "role": "overlay", "name": "Reserved", "source_kind": "raster_tiles",
			"url_template": handlerTestRasterURLTemplate, "enabled": true,
		})
		if rr.Code != http.StatusUnprocessableEntity || !strings.Contains(rr.Body.String(), `"reserved_key"`) {
			t.Errorf("key %q: got %d: %s", key, rr.Code, rr.Body.String())
		}
	}
}

// TestAdminMapLayer_CorrectAndDelete verifies that a layer an administrator
// created can be corrected and deleted by them.
func TestAdminMapLayer_CorrectAndDelete(t *testing.T) {
	h := newMapLayerHandler(t)
	rr := serveMapLayer(h.CreateMapLayer, http.MethodPost, 0, "", map[string]any{
		"role": "overlay", "name": "Correct " + strconv.FormatInt(time.Now().UnixNano(), 36),
		"source_kind": "raster_tiles", "url_template": handlerTestRasterURLTemplate, "enabled": true,
	})
	var created struct {
		ID        int64  `json:"id"`
		UpdatedAt string `json:"updated_at"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &created); err != nil || rr.Code != http.StatusCreated {
		t.Fatalf("create: got %d: %s", rr.Code, rr.Body.String())
	}
	t.Cleanup(func() {
		h.DB.Pool.Exec(context.Background(), "DELETE FROM map_layers WHERE id = $1", created.ID) //nolint:errcheck
	})

	rr = serveMapLayer(h.PatchMapLayer, http.MethodPatch, created.ID, created.UpdatedAt,
		map[string]any{"url_template": handlerTestUpdatedRasterURLTemplate, "tile_size": 512})
	if rr.Code != http.StatusNoContent {
		t.Fatalf("correct: got %d: %s", rr.Code, rr.Body.String())
	}
	stored, err := h.DB.GetMapLayer(context.Background(), created.ID)
	if err != nil || stored.URLTemplate == nil || *stored.URLTemplate != handlerTestUpdatedRasterURLTemplate || stored.TileSize != 512 {
		t.Fatalf("after the correction: %+v (err=%v)", stored, err)
	}

	if rr = serveMapLayer(h.DeleteMapLayer, http.MethodDelete, created.ID, "", nil); rr.Code != http.StatusNoContent {
		t.Fatalf("delete: got %d: %s", rr.Code, rr.Body.String())
	}
	if _, err := h.DB.GetMapLayer(context.Background(), created.ID); !errors.Is(err, database.ErrNotFound) {
		t.Errorf("layer still exists: err=%v", err)
	}
}

// TestCreateMapLayer_KeyCollisionSuffix verifies that a duplicate name triggers
// the "-2" suffix retry and produces a unique key.
func TestCreateMapLayer_KeyCollisionSuffix(t *testing.T) {
	h := newMapLayerHandler(t)
	tpl := handlerTestRasterURLTemplate
	ts := strconv.FormatInt(time.Now().UnixNano(), 36)
	sharedName := "Collision " + ts

	// Insert first layer with the derived key (no explicit key).
	body1 := map[string]any{
		"role": "base", "name": sharedName,
		"source_kind": "raster_tiles", "url_template": tpl, "enabled": true,
	}
	b1, _ := json.Marshal(body1)
	req1 := httptest.NewRequest(http.MethodPost, "/admin/map-layers", bytes.NewReader(b1))
	req1.Header.Set("Content-Type", "application/json")
	req1 = req1.WithContext(withUserAndAdmin(req1.Context(), "admin", true))
	rr1 := httptest.NewRecorder()
	h.CreateMapLayer(rr1, req1)
	if rr1.Code != http.StatusCreated {
		t.Fatalf("first create: got %d: %s", rr1.Code, rr1.Body.String())
	}
	var row1 struct {
		ID  int64  `json:"id"`
		Key string `json:"key"`
	}
	_ = json.Unmarshal(rr1.Body.Bytes(), &row1)
	t.Cleanup(func() {
		h.DB.Pool.Exec(context.Background(), "DELETE FROM map_layers WHERE id = $1", row1.ID) //nolint:errcheck
	})

	// Insert second layer with the same name — key collision must produce suffix.
	body2 := map[string]any{
		"role": "base", "name": sharedName,
		"source_kind": "raster_tiles", "url_template": tpl, "enabled": true,
	}
	b2, _ := json.Marshal(body2)
	req2 := httptest.NewRequest(http.MethodPost, "/admin/map-layers", bytes.NewReader(b2))
	req2.Header.Set("Content-Type", "application/json")
	req2 = req2.WithContext(withUserAndAdmin(req2.Context(), "admin", true))
	rr2 := httptest.NewRecorder()
	h.CreateMapLayer(rr2, req2)
	if rr2.Code != http.StatusCreated {
		t.Fatalf("second create (suffix): got %d: %s", rr2.Code, rr2.Body.String())
	}
	var row2 struct {
		ID  int64  `json:"id"`
		Key string `json:"key"`
	}
	_ = json.Unmarshal(rr2.Body.Bytes(), &row2)
	t.Cleanup(func() {
		h.DB.Pool.Exec(context.Background(), "DELETE FROM map_layers WHERE id = $1", row2.ID) //nolint:errcheck
	})

	if row2.Key == row1.Key {
		t.Errorf("second layer got same key %q — suffix retry did not work", row2.Key)
	}
	if row2.ID == 0 {
		t.Error("second layer ID not populated")
	}
}

// TestPatchMapLayer_StripsImmutableFields verifies that sending key + source_kind
// in a PATCH body together with min_zoom succeeds (immutable fields are silently
// dropped rather than rejected with 422).
func TestPatchMapLayer_StripsImmutableFields(t *testing.T) {
	h := newMapLayerHandler(t)
	id := insertTestMapLayer(t, h, "strip-immutable-"+strconv.FormatInt(time.Now().UnixNano(), 36), "Strip Immutable")

	// Fetch the current key so we can verify it is unchanged after the PATCH.
	var origKey string
	h.DB.Pool.QueryRow(context.Background(), "SELECT key FROM map_layers WHERE id = $1", id).Scan(&origKey) //nolint:errcheck

	body := map[string]any{
		"key":         "totally-new-key", // must be silently dropped
		"source_kind": "vector_style",    // must be silently dropped
		"min_zoom":    float64(3),
	}
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPatch, "/admin/map-layers/"+strconv.FormatInt(id, 10), bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", strconv.FormatInt(id, 10))
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	rr := httptest.NewRecorder()
	h.PatchMapLayer(rr, req)

	if rr.Code != http.StatusNoContent {
		t.Fatalf("expected 204, got %d: %s", rr.Code, rr.Body.String())
	}

	// Verify key and source_kind are unchanged in the DB.
	var gotKey, gotKind string
	h.DB.Pool.QueryRow(context.Background(),
		"SELECT key, source_kind FROM map_layers WHERE id = $1", id,
	).Scan(&gotKey, &gotKind) //nolint:errcheck
	if gotKey != origKey {
		t.Errorf("key was mutated: want %q, got %q", origKey, gotKey)
	}
	if gotKind != "raster_tiles" {
		t.Errorf("source_kind was mutated: want raster_tiles, got %q", gotKind)
	}
}

// Ensure middleware is used (withUserAndAdmin uses middleware.UserIDKey).
var _ = middleware.UserIDKey
