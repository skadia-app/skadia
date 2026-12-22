package handler

// Integration tests: layers stored with a plain http address before https was
// required stay editable as long as the address is sent back unchanged.
//
// Requires TEST_DATABASE_URL; skipped when unset.

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

const (
	storedHTTPRasterTemplate = "http://203.0.113.10/{z}/{x}/{y}.png"
	storedHTTPStyleURL       = "http://203.0.113.10/styles/basic.json"
)

func patchMapLayerRequest(id int64, body map[string]any, ctx func(context.Context) context.Context) *http.Request {
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPatch, "/map-layers/"+strconv.FormatInt(id, 10), bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", strconv.FormatInt(id, 10))
	return req.WithContext(context.WithValue(ctx(req.Context()), chi.RouteCtxKey, rctx))
}

func errorCode(t *testing.T, rr *httptest.ResponseRecorder) string {
	t.Helper()
	var resp map[string]any
	_ = json.Unmarshal(rr.Body.Bytes(), &resp)
	code, _ := resp["error"].(string)
	return code
}

func TestPatchUserMapLayer_UnchangedStoredHTTPAddress(t *testing.T) {
	h := newUserMapLayerHandler(t)
	pool := h.DB.Pool
	uid := insertTestUser(t, pool)
	other := insertTestUser(t, pool)
	ctx := context.Background()

	insert := func(owner, name, kind string, tpl, style any) int64 {
		var id int64
		if err := pool.QueryRow(ctx, `
			INSERT INTO user_map_layers (user_id, role, name, source_kind, url_template, style_url, enabled, sort_order)
			VALUES ($1, 'base', $2, $3, $4, $5, true, 0) RETURNING id
		`, owner, name, kind, tpl, style).Scan(&id); err != nil {
			t.Fatalf("insert user map layer: %v", err)
		}
		return id
	}
	raster := insert(uid, "Older raster", "raster_tiles", storedHTTPRasterTemplate, nil)
	vector := insert(uid, "Older style", "vector_style", nil, storedHTTPStyleURL)
	foreign := insert(other, "Foreign raster", "raster_tiles", storedHTTPRasterTemplate, nil)
	asUser := func(c context.Context) context.Context { return context.WithValue(c, middleware.UserIDKey, uid) }

	// The layer dialog sends the whole form back, including the unchanged address.
	rr := httptest.NewRecorder()
	h.PatchUserMapLayer(rr, patchMapLayerRequest(raster, map[string]any{
		"name": "Renamed raster", "role": "base", "source_kind": "raster_tiles",
		"url_template": storedHTTPRasterTemplate, "default_opacity": 80,
	}, asUser))
	if rr.Code != http.StatusNoContent {
		t.Fatalf("unchanged url_template: expected 204, got %d: %s", rr.Code, rr.Body.String())
	}
	var name, tpl string
	if err := pool.QueryRow(ctx, `SELECT name, url_template FROM user_map_layers WHERE id = $1`, raster).Scan(&name, &tpl); err != nil {
		t.Fatal(err)
	}
	if name != "Renamed raster" || tpl != storedHTTPRasterTemplate {
		t.Errorf("after edit: name=%q url_template=%q", name, tpl)
	}

	rr = httptest.NewRecorder()
	h.PatchUserMapLayer(rr, patchMapLayerRequest(vector, map[string]any{
		"name": "Renamed style", "source_kind": "vector_style", "style_url": storedHTTPStyleURL,
	}, asUser))
	if rr.Code != http.StatusNoContent {
		t.Fatalf("unchanged style_url: expected 204, got %d: %s", rr.Code, rr.Body.String())
	}

	// Spaces around the address change nothing.
	rr = httptest.NewRecorder()
	h.PatchUserMapLayer(rr, patchMapLayerRequest(raster, map[string]any{
		"url_template": " " + storedHTTPRasterTemplate + "\n",
	}, asUser))
	if rr.Code != http.StatusNoContent {
		t.Errorf("unchanged url_template with spaces: expected 204, got %d: %s", rr.Code, rr.Body.String())
	}

	// A changed plain http address is still rejected.
	rr = httptest.NewRecorder()
	h.PatchUserMapLayer(rr, patchMapLayerRequest(raster, map[string]any{
		"url_template": "http://203.0.113.11/{z}/{x}/{y}.png",
	}, asUser))
	if rr.Code != http.StatusUnprocessableEntity || errorCode(t, rr) != "https_required" {
		t.Errorf("changed url_template: expected 422 https_required, got %d: %s", rr.Code, rr.Body.String())
	}

	// Another user's layer with the same address is not found.
	rr = httptest.NewRecorder()
	h.PatchUserMapLayer(rr, patchMapLayerRequest(foreign, map[string]any{
		"name": "Taken over", "url_template": storedHTTPRasterTemplate,
	}, asUser))
	if rr.Code != http.StatusNotFound {
		t.Errorf("foreign layer: expected 404, got %d: %s", rr.Code, rr.Body.String())
	}
	if err := pool.QueryRow(ctx, `SELECT name FROM user_map_layers WHERE id = $1`, foreign).Scan(&name); err != nil {
		t.Fatal(err)
	}
	if name != "Foreign raster" {
		t.Errorf("foreign layer renamed to %q", name)
	}
}

func TestPatchMapLayer_UnchangedStoredHTTPAddress(t *testing.T) {
	h := newMapLayerHandler(t)
	ctx := context.Background()
	id := insertTestMapLayer(t, h, "stored-http-"+strconv.FormatInt(time.Now().UnixNano(), 36), "Older admin raster")
	if _, err := h.DB.Pool.Exec(ctx, `UPDATE map_layers SET url_template = $1 WHERE id = $2`, storedHTTPRasterTemplate, id); err != nil {
		t.Fatal(err)
	}
	asAdmin := func(c context.Context) context.Context { return withUserAndAdmin(c, "admin", true) }

	rr := httptest.NewRecorder()
	h.PatchMapLayer(rr, patchMapLayerRequest(id, map[string]any{
		"name": "Renamed admin raster", "url_template": storedHTTPRasterTemplate,
	}, asAdmin))
	if rr.Code != http.StatusNoContent {
		t.Fatalf("unchanged url_template: expected 204, got %d: %s", rr.Code, rr.Body.String())
	}
	var name, tpl string
	if err := h.DB.Pool.QueryRow(ctx, `SELECT name, url_template FROM map_layers WHERE id = $1`, id).Scan(&name, &tpl); err != nil {
		t.Fatal(err)
	}
	if name != "Renamed admin raster" || tpl != storedHTTPRasterTemplate {
		t.Errorf("after edit: name=%q url_template=%q", name, tpl)
	}

	rr = httptest.NewRecorder()
	req := patchMapLayerRequest(id, map[string]any{"url_template": "http://203.0.113.11/{z}/{x}/{y}.png"}, asAdmin)
	req.Header.Set("X-If-Match-Updated-At", time.Now().Format(time.RFC3339Nano))
	h.PatchMapLayer(rr, req)
	if rr.Code != http.StatusUnprocessableEntity || errorCode(t, rr) != "https_required" {
		t.Errorf("changed url_template: expected 422 https_required, got %d: %s", rr.Code, rr.Body.String())
	}

	rr = httptest.NewRecorder()
	h.PatchMapLayer(rr, patchMapLayerRequest(id+1_000_000, map[string]any{"url_template": storedHTTPRasterTemplate}, asAdmin))
	if rr.Code != http.StatusNotFound {
		t.Errorf("missing layer: expected 404, got %d: %s", rr.Code, rr.Body.String())
	}
}

// An unchanged stored address, plain http or https, is left out of the
// update without resolving its host, so renaming works even when the host no
// longer resolves (".invalid" never does, RFC 2606) or DNS is down. A changed
// address is still resolved.
func TestPatchMapLayers_UnchangedStoredAddressWithoutLookup(t *testing.T) {
	ctx := context.Background()
	uh := newUserMapLayerHandler(t)
	ah := newMapLayerHandler(t)
	uid := insertTestUser(t, uh.DB.Pool)
	asUser := func(c context.Context) context.Context { return context.WithValue(c, middleware.UserIDKey, uid) }
	asAdmin := func(c context.Context) context.Context { return withUserAndAdmin(c, "admin", true) }

	for i, unresolvable := range []string{
		"http://tiles.example.invalid/{z}/{x}/{y}.png",
		"https://tiles.example.invalid/{z}/{x}/{y}.png",
		// Valid when it was saved; a new address may have only one server list.
		"https://{switch:a,b}.example.invalid/{switch:c,d}/{z}/{x}/{y}.png",
	} {
		var userLayer int64
		if err := uh.DB.Pool.QueryRow(ctx, `
			INSERT INTO user_map_layers (user_id, role, name, source_kind, url_template, enabled, sort_order)
			VALUES ($1, 'base', $2, 'raster_tiles', $3, true, 0) RETURNING id
		`, uid, "Unresolvable raster "+strconv.Itoa(i), unresolvable).Scan(&userLayer); err != nil {
			t.Fatalf("insert user map layer: %v", err)
		}
		rr := httptest.NewRecorder()
		uh.PatchUserMapLayer(rr, patchMapLayerRequest(userLayer, map[string]any{
			"name": "Renamed unresolvable " + strconv.Itoa(i), "url_template": unresolvable, "default_opacity": 60,
		}, asUser))
		if rr.Code != http.StatusNoContent {
			t.Fatalf("user layer %s: expected 204, got %d: %s", unresolvable, rr.Code, rr.Body.String())
		}

		id := insertTestMapLayer(t, ah, "stored-unresolvable-"+strconv.FormatInt(time.Now().UnixNano(), 36), "Unresolvable admin raster")
		if _, err := ah.DB.Pool.Exec(ctx, `UPDATE map_layers SET url_template = $1 WHERE id = $2`, unresolvable, id); err != nil {
			t.Fatal(err)
		}
		rr = httptest.NewRecorder()
		ah.PatchMapLayer(rr, patchMapLayerRequest(id, map[string]any{
			"name": "Renamed unresolvable admin", "url_template": unresolvable,
		}, asAdmin))
		if rr.Code != http.StatusNoContent {
			t.Fatalf("admin layer %s: expected 204, got %d: %s", unresolvable, rr.Code, rr.Body.String())
		}
		var name string
		if err := ah.DB.Pool.QueryRow(ctx, `SELECT name FROM map_layers WHERE id = $1`, id).Scan(&name); err != nil {
			t.Fatal(err)
		}
		if name != "Renamed unresolvable admin" {
			t.Errorf("admin layer %s: name = %q", unresolvable, name)
		}

		// A changed address is validated, including the lookup.
		rr = httptest.NewRecorder()
		uh.PatchUserMapLayer(rr, patchMapLayerRequest(userLayer, map[string]any{
			"url_template": "https://other.example.invalid/{z}/{x}/{y}.png",
		}, asUser))
		if rr.Code != http.StatusUnprocessableEntity || errorCode(t, rr) != "host_resolution_failed" {
			t.Errorf("changed url_template: expected 422 host_resolution_failed, got %d: %s", rr.Code, rr.Body.String())
		}
		// The message is fixed text; the resolver's error names its address.
		var body map[string]any
		_ = json.Unmarshal(rr.Body.Bytes(), &body)
		if body["message"] != "hostname resolution failed" {
			t.Errorf("changed url_template: message = %q, want the fixed text", body["message"])
		}
	}
}
