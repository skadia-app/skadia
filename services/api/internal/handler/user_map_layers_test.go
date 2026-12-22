package handler

// Integration tests for GetUserMapLayers, CreateUserMapLayer,
// PatchUserMapLayer, DeleteUserMapLayer, BulkSortUserMapLayers.
//
// Requires TEST_DATABASE_URL; skipped when unset.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

func newUserMapLayerHandler(t *testing.T) *Handler {
	t.Helper()
	pool := fusionTestPool(t)
	return &Handler{
		DB: &database.DB{Pool: pool},
		Settings: settings.NewStoreForTest(map[string]string{
			"library.user_map_layer_limit":                "50",
			"library.user_map_layer_rate_limit_per_10min": "60",
		}),
	}
}

// insertTestUserMapLayer inserts a layer for uid and schedules cleanup.
func insertTestUserMapLayer(t *testing.T, h *Handler, uid, name string) int64 {
	t.Helper()
	body := map[string]any{
		"name":         name,
		"url_template": handlerTestRasterURLTemplate,
		"enabled":      true,
	}
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/map-layers/user/", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, uid))
	rr := httptest.NewRecorder()
	h.CreateUserMapLayer(rr, req)
	if rr.Code != http.StatusCreated {
		t.Fatalf("insertTestUserMapLayer: got %d: %s", rr.Code, rr.Body.String())
	}
	var resp struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	t.Cleanup(func() {
		h.DB.Pool.Exec(context.Background(), "DELETE FROM user_map_layers WHERE id = $1", resp.ID) //nolint:errcheck
	})
	return resp.ID
}

func TestUserIsolation(t *testing.T) {
	pool := fusionTestPool(t)
	h := newUserMapLayerHandler(t)
	h.DB = &database.DB{Pool: pool}

	uidA := insertTestUser(t, pool)
	uidB := insertTestUser(t, pool)

	insertTestUserMapLayer(t, h, uidA, "Layer A")

	// User B must not see User A's layers.
	req := httptest.NewRequest(http.MethodGet, "/map-layers/user/", nil)
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, uidB))
	rr := httptest.NewRecorder()
	h.GetUserMapLayers(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
	var list []map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(list) != 0 {
		t.Errorf("user B saw %d layers (should be 0); isolation broken", len(list))
	}
}

func TestCreateUserMapLayer_LimitReached(t *testing.T) {
	pool := fusionTestPool(t)
	uid := insertTestUser(t, pool)
	h := &Handler{
		DB: &database.DB{Pool: pool},
		Settings: settings.NewStoreForTest(map[string]string{
			"library.user_map_layer_limit":                "1",
			"library.user_map_layer_rate_limit_per_10min": "60",
		}),
	}

	insertTestUserMapLayer(t, h, uid, "First Layer")

	body := map[string]any{
		"name":         "Second Layer",
		"url_template": handlerTestRasterURLTemplate,
	}
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/map-layers/user/", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, uid))
	rr := httptest.NewRecorder()
	h.CreateUserMapLayer(rr, req)

	if rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("expected 422, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp["error"] != "limit_reached" {
		t.Errorf("expected error=limit_reached, got %q", resp["error"])
	}
}

func TestCreateUserMapLayer_PrivateIP_Blocked(t *testing.T) {
	pool := fusionTestPool(t)
	uid := insertTestUser(t, pool)
	h := newUserMapLayerHandler(t)
	h.DB = &database.DB{Pool: pool}

	body := map[string]any{
		"name":         "Private IP",
		"url_template": "https://192.168.1.1/{z}/{x}/{y}.png",
	}
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/map-layers/user/", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, uid))
	rr := httptest.NewRecorder()
	h.CreateUserMapLayer(rr, req)

	if rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("expected 422, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp["error"] != "private_address_blocked" {
		t.Errorf("expected error=private_address_blocked, got %q", resp["error"])
	}
}

// Layers are loaded by the browser, which only accepts https servers, so a
// plain http layer is rejected with its own code instead of staying empty.
func TestCreateUserMapLayer_PlainHTTP_Rejected(t *testing.T) {
	pool := fusionTestPool(t)
	uid := insertTestUser(t, pool)
	h := newUserMapLayerHandler(t)
	h.DB = &database.DB{Pool: pool}

	for _, body := range []map[string]any{
		{"name": "Plain raster", "url_template": "http://tiles.example.org/{z}/{x}/{y}.png"},
		{"name": "Plain style", "source_kind": "vector_style", "style_url": "http://tiles.example.org/styles/basic.json"},
	} {
		b, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, "/map-layers/user/", bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, uid))
		rr := httptest.NewRecorder()
		h.CreateUserMapLayer(rr, req)

		if rr.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s: expected 422, got %d: %s", body["name"], rr.Code, rr.Body.String())
			continue
		}
		var resp map[string]any
		if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if resp["error"] != "https_required" {
			t.Errorf("%s: expected error=https_required, got %q", body["name"], resp["error"])
		}
	}
}

func TestCreateUserMapLayer_UnresolvedHostname_ReturnsHostResolutionFailed(t *testing.T) {
	pool := fusionTestPool(t)
	uid := insertTestUser(t, pool)
	h := newUserMapLayerHandler(t)
	h.DB = &database.DB{Pool: pool}

	body := map[string]any{
		"name":         "Unresolved Host",
		"url_template": "https://tiles.invalid/{z}/{x}/{y}.png",
	}
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/map-layers/user/", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, uid))
	rr := httptest.NewRecorder()
	h.CreateUserMapLayer(rr, req)

	if rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("expected 422, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp["error"] != "host_resolution_failed" {
		t.Errorf("expected error=host_resolution_failed, got %q", resp["error"])
	}
}

func TestMapLayerAddressValidationErrorCode_HostResolutionFailed(t *testing.T) {
	err := fmt.Errorf("wrapped: %w", model.ErrHostResolutionFailed)

	if got := mapLayerAddressValidationErrorCode(err, "invalid_url"); got != "host_resolution_failed" {
		t.Fatalf("expected host_resolution_failed, got %q", got)
	}
}

// A template that names a tile in a way the map cannot use is rejected with a
// code of its own on both endpoints.
func TestMapLayers_TemplateFormHasOwnErrorCode(t *testing.T) {
	uh := newUserMapLayerHandler(t)
	ah := newMapLayerHandler(t)
	uid := insertTestUser(t, uh.DB.Pool)
	post := func(serve http.HandlerFunc, ctx context.Context, tpl string) *httptest.ResponseRecorder {
		b, _ := json.Marshal(map[string]any{"name": "Template form", "role": "overlay", "source_kind": "raster_tiles", "url_template": tpl})
		req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(b)).WithContext(ctx)
		req.Header.Set("Content-Type", "application/json")
		rr := httptest.NewRecorder()
		serve(rr, req)
		return rr
	}
	for tpl, want := range map[string]string{
		"https://203.0.113.10/{z}/{x}/{y}/{-y}.png":                     model.TileTemplateAddressAmbiguous,
		"https://203.0.113.10/wms?SRS=EPSG:25832&BBOX={bbox-epsg-3857}": model.TileTemplateUnsupportedProjection,
		"https://user:secret@203.0.113.10/{z}/{x}/{y}.png":              model.TileTemplateCredentials,
		"https://{switch:a,b}.example.org/{switch:c,d}/{z}/{x}/{y}.png": model.TileTemplateMultipleSwitches,
	} {
		for name, rr := range map[string]*httptest.ResponseRecorder{
			"user":  post(uh.CreateUserMapLayer, context.WithValue(context.Background(), middleware.UserIDKey, uid), tpl),
			"admin": post(ah.CreateMapLayer, withUserAndAdmin(context.Background(), "admin", true), tpl),
		} {
			if rr.Code != http.StatusUnprocessableEntity || errorCode(t, rr) != want {
				t.Errorf("%s %s: expected 422 %s, got %d: %s", name, tpl, want, rr.Code, rr.Body.String())
			}
			if strings.Contains(rr.Body.String(), "secret") {
				t.Errorf("%s %s: the answer repeats the password", name, tpl)
			}
		}
	}

	// Surrounding spaces are not stored.
	const address = "https://203.0.113.10/{z}/{x}/{-y}.png"
	rr := post(uh.CreateUserMapLayer, context.WithValue(context.Background(), middleware.UserIDKey, uid), " "+address+"\n")
	var created model.UserMapLayer
	if err := json.Unmarshal(rr.Body.Bytes(), &created); err != nil || created.URLTemplate == nil || *created.URLTemplate != address {
		t.Errorf("address with spaces: got %d: %s", rr.Code, rr.Body.String())
	}
}

func TestCreateUserMapLayer_DuplicateName_Returns409(t *testing.T) {
	pool := fusionTestPool(t)
	uid := insertTestUser(t, pool)
	h := newUserMapLayerHandler(t)
	h.DB = &database.DB{Pool: pool}

	insertTestUserMapLayer(t, h, uid, "My Layer")

	body := map[string]any{
		"name":         "My Layer",
		"url_template": handlerTestOtherRasterURLTemplate,
	}
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/map-layers/user/", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, uid))
	rr := httptest.NewRecorder()
	h.CreateUserMapLayer(rr, req)

	if rr.Code != http.StatusConflict {
		t.Errorf("expected 409, got %d: %s", rr.Code, rr.Body.String())
	}
}

func TestCreateUserMapLayer_XSSInAttribution_IsSanitized(t *testing.T) {
	pool := fusionTestPool(t)
	uid := insertTestUser(t, pool)
	h := newUserMapLayerHandler(t)
	h.DB = &database.DB{Pool: pool}

	xss := `<a href="https://safe.com">OK</a><script>alert(1)</script>`
	body := map[string]any{
		"name":         "XSS Test " + uuid.New().String()[:8],
		"url_template": handlerTestRasterURLTemplate,
		"attribution":  xss,
	}
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/map-layers/user/", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, uid))
	rr := httptest.NewRecorder()
	h.CreateUserMapLayer(rr, req)

	if rr.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp struct {
		ID          int64   `json:"id"`
		Attribution *string `json:"attribution,omitempty"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	t.Cleanup(func() {
		h.DB.Pool.Exec(context.Background(), "DELETE FROM user_map_layers WHERE id = $1", resp.ID) //nolint:errcheck
	})
	if resp.Attribution == nil {
		t.Fatal("attribution should be present")
	}
	if *resp.Attribution == xss {
		t.Error("XSS payload was not sanitized")
	}
}

// TestPatchUserMapLayer_OpacityFractional verifies finding #7 on the user path.
func TestPatchUserMapLayer_OpacityFractional(t *testing.T) {
	pool := fusionTestPool(t)
	uid := insertTestUser(t, pool)
	h := newUserMapLayerHandler(t)
	h.DB = &database.DB{Pool: pool}
	id := insertTestUserMapLayer(t, h, uid, "OpacityFrac")

	body := map[string]any{"default_opacity": 33.5}
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPatch, "/map-layers/user/"+strconv.FormatInt(id, 10), bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, uid))
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", strconv.FormatInt(id, 10))
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	rr := httptest.NewRecorder()
	h.PatchUserMapLayer(rr, req)

	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for fractional opacity, got %d: %s", rr.Code, rr.Body.String())
	}
}

// TestBulkSortUserMapLayers_EmptyBody verifies finding #19 on the user path.
func TestBulkSortUserMapLayers_EmptyBody(t *testing.T) {
	pool := fusionTestPool(t)
	uid := insertTestUser(t, pool)
	h := newUserMapLayerHandler(t)
	h.DB = &database.DB{Pool: pool}

	body := []map[string]any{}
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/map-layers/user/sort", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, uid))
	rr := httptest.NewRecorder()
	h.BulkSortUserMapLayers(rr, req)

	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for empty bulk-sort, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp map[string]any
	_ = json.Unmarshal(rr.Body.Bytes(), &resp)
	if resp["error"] != "items_required" {
		t.Errorf("expected error=items_required, got %q", resp["error"])
	}
}

// TestCreateUserMapLayer_DefaultsEnabledTrue verifies that a layer created without
// an explicit "enabled" field in the JSON body has enabled=true in the response.
// The frontend create modal does not include an enabled toggle, so the handler
// must not pass through the Go zero-value (false).
func TestCreateUserMapLayer_DefaultsEnabledTrue(t *testing.T) {
	pool := fusionTestPool(t)
	uid := insertTestUser(t, pool)
	h := newUserMapLayerHandler(t)
	h.DB = &database.DB{Pool: pool}

	// Intentionally no "enabled" field — client did not set it.
	body := map[string]any{
		"name":         "Default Enabled " + strconv.FormatInt(time.Now().UnixNano(), 36),
		"url_template": handlerTestRasterURLTemplate,
	}
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/map-layers/user/", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, uid))
	rr := httptest.NewRecorder()
	h.CreateUserMapLayer(rr, req)

	if rr.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp struct {
		ID      int64 `json:"id"`
		Enabled bool  `json:"enabled"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	t.Cleanup(func() {
		h.DB.Pool.Exec(context.Background(), "DELETE FROM user_map_layers WHERE id = $1", resp.ID) //nolint:errcheck
	})
	if !resp.Enabled {
		t.Error("enabled must default to true when not supplied by client")
	}
}

func TestDeleteUserMapLayer_UserIsolation(t *testing.T) {
	pool := fusionTestPool(t)
	uidA := insertTestUser(t, pool)
	uidB := insertTestUser(t, pool)
	h := newUserMapLayerHandler(t)
	h.DB = &database.DB{Pool: pool}

	layerID := insertTestUserMapLayer(t, h, uidA, "A's Layer")

	// User B tries to delete User A's layer — must 404.
	req := httptest.NewRequest(http.MethodDelete, "/map-layers/user/"+strconv.FormatInt(layerID, 10), nil)
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, uidB))
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", strconv.FormatInt(layerID, 10))
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	rr := httptest.NewRecorder()
	h.DeleteUserMapLayer(rr, req)

	if rr.Code != http.StatusNotFound {
		t.Errorf("expected 404 for cross-user delete, got %d: %s", rr.Code, rr.Body.String())
	}
}

// TestCreateUserMapLayer_DefaultsRoleAndSourceKind verifies that omitting
// role and source_kind results in role='overlay' and source_kind='raster_tiles'.
func TestCreateUserMapLayer_DefaultsRoleAndSourceKind(t *testing.T) {
	pool := fusionTestPool(t)
	uid := insertTestUser(t, pool)
	h := newUserMapLayerHandler(t)
	h.DB = &database.DB{Pool: pool}

	body := map[string]any{
		"name":         "Defaults " + strconv.FormatInt(time.Now().UnixNano(), 36),
		"url_template": handlerTestRasterURLTemplate,
	}
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/map-layers/user/", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, uid))
	rr := httptest.NewRecorder()
	h.CreateUserMapLayer(rr, req)

	if rr.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp struct {
		ID         int64  `json:"id"`
		Role       string `json:"role"`
		SourceKind string `json:"source_kind"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	t.Cleanup(func() {
		h.DB.Pool.Exec(context.Background(), "DELETE FROM user_map_layers WHERE id = $1", resp.ID) //nolint:errcheck
	})
	if resp.Role != "overlay" {
		t.Errorf("expected role=overlay, got %q", resp.Role)
	}
	if resp.SourceKind != "raster_tiles" {
		t.Errorf("expected source_kind=raster_tiles, got %q", resp.SourceKind)
	}
}

// TestCreateUserMapLayer_BaseLayer verifies that role='base' with a raster URL is accepted.
func TestCreateUserMapLayer_BaseLayer(t *testing.T) {
	pool := fusionTestPool(t)
	uid := insertTestUser(t, pool)
	h := newUserMapLayerHandler(t)
	h.DB = &database.DB{Pool: pool}

	body := map[string]any{
		"name":         "Base " + strconv.FormatInt(time.Now().UnixNano(), 36),
		"role":         "base",
		"source_kind":  "raster_tiles",
		"url_template": handlerTestRasterURLTemplate,
	}
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/map-layers/user/", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, uid))
	rr := httptest.NewRecorder()
	h.CreateUserMapLayer(rr, req)

	if rr.Code != http.StatusCreated {
		t.Fatalf("expected 201 for base raster layer, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp struct {
		ID   int64  `json:"id"`
		Role string `json:"role"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	t.Cleanup(func() {
		h.DB.Pool.Exec(context.Background(), "DELETE FROM user_map_layers WHERE id = $1", resp.ID) //nolint:errcheck
	})
	if resp.Role != "base" {
		t.Errorf("expected role=base, got %q", resp.Role)
	}
}

// TestCreateUserMapLayer_VectorStyle verifies that source_kind='vector_style'
// with a valid style_url is accepted.
func TestCreateUserMapLayer_VectorStyle(t *testing.T) {
	pool := fusionTestPool(t)
	uid := insertTestUser(t, pool)
	h := newUserMapLayerHandler(t)
	h.DB = &database.DB{Pool: pool}

	body := map[string]any{
		"name":        "VectorStyle " + strconv.FormatInt(time.Now().UnixNano(), 36),
		"source_kind": "vector_style",
		"style_url":   handlerTestVectorStyleURL,
	}
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/map-layers/user/", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, uid))
	rr := httptest.NewRecorder()
	h.CreateUserMapLayer(rr, req)

	if rr.Code != http.StatusCreated {
		t.Fatalf("expected 201 for vector_style layer, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp struct {
		ID         int64   `json:"id"`
		SourceKind string  `json:"source_kind"`
		StyleURL   *string `json:"style_url,omitempty"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	t.Cleanup(func() {
		h.DB.Pool.Exec(context.Background(), "DELETE FROM user_map_layers WHERE id = $1", resp.ID) //nolint:errcheck
	})
	if resp.SourceKind != "vector_style" {
		t.Errorf("expected source_kind=vector_style, got %q", resp.SourceKind)
	}
	if resp.StyleURL == nil || *resp.StyleURL == "" {
		t.Error("style_url should be present in response")
	}
}

// TestCreateUserMapLayer_VectorStyleWithoutStyleURL_422 verifies that omitting
// style_url when source_kind='vector_style' returns 422 url_source_kind_mismatch.
func TestCreateUserMapLayer_VectorStyleWithoutStyleURL_422(t *testing.T) {
	pool := fusionTestPool(t)
	uid := insertTestUser(t, pool)
	h := newUserMapLayerHandler(t)
	h.DB = &database.DB{Pool: pool}

	body := map[string]any{
		"name":        "BadVector " + uuid.New().String()[:8],
		"source_kind": "vector_style",
		// style_url intentionally missing
	}
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/map-layers/user/", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, uid))
	rr := httptest.NewRecorder()
	h.CreateUserMapLayer(rr, req)

	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp["error"] != "url_source_kind_mismatch" {
		t.Errorf("expected error=url_source_kind_mismatch, got %q", resp["error"])
	}
}

// TestCreateUserMapLayer_RasterWithStyleURL_422 verifies that providing
// style_url with source_kind='raster_tiles' (the default) returns 422.
func TestCreateUserMapLayer_RasterWithStyleURL_422(t *testing.T) {
	pool := fusionTestPool(t)
	uid := insertTestUser(t, pool)
	h := newUserMapLayerHandler(t)
	h.DB = &database.DB{Pool: pool}

	body := map[string]any{
		"name":         "BadRaster " + uuid.New().String()[:8],
		"source_kind":  "raster_tiles",
		"url_template": handlerTestRasterURLTemplate,
		"style_url":    handlerTestVectorStyleURL,
	}
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/map-layers/user/", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, uid))
	rr := httptest.NewRecorder()
	h.CreateUserMapLayer(rr, req)

	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp["error"] != "url_source_kind_mismatch" {
		t.Errorf("expected error=url_source_kind_mismatch, got %q", resp["error"])
	}
}

// TestPatchUserMapLayer_ChangeSourceKind verifies that PATCH can switch
// source_kind from raster_tiles to vector_style when the correct URL fields are provided.
func TestPatchUserMapLayer_ChangeSourceKind(t *testing.T) {
	pool := fusionTestPool(t)
	uid := insertTestUser(t, pool)
	h := newUserMapLayerHandler(t)
	h.DB = &database.DB{Pool: pool}

	// Create a raster layer first.
	layerID := insertTestUserMapLayer(t, h, uid, "ToConvert "+strconv.FormatInt(time.Now().UnixNano(), 36))

	// PATCH it to vector_style — must provide style_url and no url_template.
	patchBody := map[string]any{
		"source_kind": "vector_style",
		"style_url":   handlerTestVectorStyleURL,
	}
	pb, _ := json.Marshal(patchBody)
	req := httptest.NewRequest(http.MethodPatch, "/map-layers/user/"+strconv.FormatInt(layerID, 10), bytes.NewReader(pb))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, uid))
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", strconv.FormatInt(layerID, 10))
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	rr := httptest.NewRecorder()
	h.PatchUserMapLayer(rr, req)

	if rr.Code != http.StatusNoContent {
		t.Fatalf("expected 204 for source_kind switch, got %d: %s", rr.Code, rr.Body.String())
	}
}
