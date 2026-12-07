package handler

// Integration tests for the labels_peaks flag on admin map layers and user
// map layers: create, PATCH, wrong JSON type and JSON null on both, system rows.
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

// patchMapLayerRaw sends a raw JSON body to the admin PATCH handler.
func patchMapLayerRaw(t *testing.T, h *Handler, id int64, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPatch, "/admin/map-layers/"+strconv.FormatInt(id, 10), bytes.NewReader([]byte(body)))
	req.Header.Set("Content-Type", "application/json")
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", strconv.FormatInt(id, 10))
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	rr := httptest.NewRecorder()
	h.PatchMapLayer(rr, req)
	return rr
}

// patchUserMapLayerRaw sends a raw JSON body to the user PATCH handler.
func patchUserMapLayerRaw(t *testing.T, h *Handler, uid string, id int64, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPatch, "/map-layers/user/"+strconv.FormatInt(id, 10), bytes.NewReader([]byte(body)))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, uid))
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", strconv.FormatInt(id, 10))
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	rr := httptest.NewRecorder()
	h.PatchUserMapLayer(rr, req)
	return rr
}

func readMapLayerLabelsPeaks(t *testing.T, h *Handler, id int64) bool {
	t.Helper()
	var v bool
	if err := h.DB.Pool.QueryRow(context.Background(),
		`SELECT labels_peaks FROM map_layers WHERE id = $1`, id).Scan(&v); err != nil {
		t.Fatalf("read map_layers.labels_peaks: %v", err)
	}
	return v
}

func readUserMapLayerLabelsPeaks(t *testing.T, h *Handler, id int64) bool {
	t.Helper()
	var v bool
	if err := h.DB.Pool.QueryRow(context.Background(),
		`SELECT labels_peaks FROM user_map_layers WHERE id = $1`, id).Scan(&v); err != nil {
		t.Fatalf("read user_map_layers.labels_peaks: %v", err)
	}
	return v
}

// invalidLabelsPeaksBodies are PATCH bodies whose labels_peaks is not a JSON
// boolean. Each must be rejected with 422 invalid_labels_peaks.
var invalidLabelsPeaksBodies = map[string]string{
	"null":   `{"labels_peaks": null}`,
	"string": `{"labels_peaks": "true"}`,
	"number": `{"labels_peaks": 1}`,
	"object": `{"labels_peaks": {}}`,
}

func assertInvalidLabelsPeaks(t *testing.T, label string, rr *httptest.ResponseRecorder) {
	t.Helper()
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("%s: expected 422, got %d: %s", label, rr.Code, rr.Body.String())
	}
	var resp map[string]any
	_ = json.Unmarshal(rr.Body.Bytes(), &resp)
	if resp["error"] != "invalid_labels_peaks" {
		t.Fatalf("%s: error = %v, want invalid_labels_peaks", label, resp["error"])
	}
}

func TestCreateMapLayer_LabelsPeaks(t *testing.T) {
	h := newMapLayerHandler(t)
	for _, want := range []bool{true, false} {
		body := map[string]any{
			"key":          "labels-peaks-" + strconv.FormatBool(want) + "-" + strconv.FormatInt(time.Now().UnixNano(), 36),
			"role":         "base",
			"name":         "Labels Peaks " + strconv.FormatBool(want) + " " + strconv.FormatInt(time.Now().UnixNano(), 36),
			"source_kind":  "raster_tiles",
			"url_template": handlerTestRasterURLTemplate,
			"labels_peaks": want,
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
			ID          int64 `json:"id"`
			LabelsPeaks *bool `json:"labels_peaks"`
		}
		if err := json.Unmarshal(rr.Body.Bytes(), &row); err != nil {
			t.Fatalf("decode: %v", err)
		}
		t.Cleanup(func() {
			h.DB.Pool.Exec(context.Background(), "DELETE FROM map_layers WHERE id = $1", row.ID) //nolint:errcheck
		})
		if row.LabelsPeaks == nil || *row.LabelsPeaks != want {
			t.Errorf("response labels_peaks = %v, want %v", row.LabelsPeaks, want)
		}
		if got := readMapLayerLabelsPeaks(t, h, row.ID); got != want {
			t.Errorf("stored labels_peaks = %v, want %v", got, want)
		}
	}
}

// invalidLabelsPeaksCreateValues are labels_peaks values a create body must
// reject with 422 invalid_labels_peaks, like PATCH does.
var invalidLabelsPeaksCreateValues = map[string]any{
	"null":   nil,
	"string": "true",
	"number": 1,
}

func TestCreateMapLayer_LabelsPeaksInvalid(t *testing.T) {
	h := newMapLayerHandler(t)
	for label, value := range invalidLabelsPeaksCreateValues {
		key := "labels-peaks-invalid-" + label + "-" + strconv.FormatInt(time.Now().UnixNano(), 36)
		body := map[string]any{
			"key":          key,
			"role":         "base",
			"name":         "Labels Peaks Invalid " + label + " " + strconv.FormatInt(time.Now().UnixNano(), 36),
			"source_kind":  "raster_tiles",
			"url_template": handlerTestRasterURLTemplate,
			"labels_peaks": value,
		}
		b, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, "/admin/map-layers", bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		req = req.WithContext(withUserAndAdmin(req.Context(), "admin", true))
		rr := httptest.NewRecorder()
		h.CreateMapLayer(rr, req)
		assertInvalidLabelsPeaks(t, "admin create "+label, rr)
		var n int
		if err := h.DB.Pool.QueryRow(context.Background(),
			`SELECT count(*) FROM map_layers WHERE key = $1`, key).Scan(&n); err != nil {
			t.Fatalf("count map_layers: %v", err)
		}
		if n != 0 {
			t.Fatalf("admin create %s: rejected body inserted a row", label)
		}
	}
}

func TestPatchMapLayer_LabelsPeaks(t *testing.T) {
	h := newMapLayerHandler(t)
	id := insertTestMapLayer(t, h, "patch-labels-peaks-"+strconv.FormatInt(time.Now().UnixNano(), 36), "Patch Labels Peaks")

	if got := readMapLayerLabelsPeaks(t, h, id); got {
		t.Fatalf("new layer labels_peaks = true, want default false")
	}
	for _, want := range []bool{true, false} {
		rr := patchMapLayerRaw(t, h, id, `{"labels_peaks": `+strconv.FormatBool(want)+`}`)
		if rr.Code != http.StatusNoContent {
			t.Fatalf("PATCH labels_peaks=%v: expected 204, got %d: %s", want, rr.Code, rr.Body.String())
		}
		if got := readMapLayerLabelsPeaks(t, h, id); got != want {
			t.Fatalf("labels_peaks after PATCH = %v, want %v", got, want)
		}
	}

	for label, body := range invalidLabelsPeaksBodies {
		assertInvalidLabelsPeaks(t, "admin "+label, patchMapLayerRaw(t, h, id, body))
	}
	if got := readMapLayerLabelsPeaks(t, h, id); got {
		t.Fatalf("rejected PATCH changed labels_peaks to true")
	}
}

// TestPatchMapLayer_LabelsPeaks_SystemRow verifies that the flag stays
// editable on system layers (it is not a protected field).
func TestPatchMapLayer_LabelsPeaks_SystemRow(t *testing.T) {
	h := newMapLayerHandler(t)
	var sysID int64
	var original bool
	if err := h.DB.Pool.QueryRow(context.Background(),
		`SELECT id, labels_peaks FROM map_layers WHERE is_system = true AND key = 'satellite'`,
	).Scan(&sysID, &original); err != nil {
		t.Fatalf("seeded satellite system layer missing: %v", err)
	}
	t.Cleanup(func() {
		h.DB.Pool.Exec(context.Background(), //nolint:errcheck
			`UPDATE map_layers SET labels_peaks = $1 WHERE id = $2`, original, sysID)
	})

	rr := patchMapLayerRaw(t, h, sysID, `{"labels_peaks": `+strconv.FormatBool(!original)+`}`)
	if rr.Code != http.StatusNoContent {
		t.Fatalf("PATCH system layer labels_peaks: expected 204, got %d: %s", rr.Code, rr.Body.String())
	}
	if got := readMapLayerLabelsPeaks(t, h, sysID); got != !original {
		t.Fatalf("system layer labels_peaks = %v, want %v", got, !original)
	}
	assertInvalidLabelsPeaks(t, "system null", patchMapLayerRaw(t, h, sysID, `{"labels_peaks": null}`))
}

func TestCreateUserMapLayer_LabelsPeaks(t *testing.T) {
	pool := fusionTestPool(t)
	uid := insertTestUser(t, pool)
	h := newUserMapLayerHandler(t)

	for _, tc := range []struct {
		name string
		body map[string]any
		want bool
	}{
		{"explicit true", map[string]any{"labels_peaks": true}, true},
		{"omitted", map[string]any{}, false},
	} {
		tc.body["name"] = "Labels Peaks " + tc.name + " " + strconv.FormatInt(time.Now().UnixNano(), 36)
		tc.body["role"] = "base"
		tc.body["url_template"] = handlerTestRasterURLTemplate
		b, _ := json.Marshal(tc.body)
		req := httptest.NewRequest(http.MethodPost, "/map-layers/user/", bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, uid))
		rr := httptest.NewRecorder()
		h.CreateUserMapLayer(rr, req)
		if rr.Code != http.StatusCreated {
			t.Fatalf("%s: expected 201, got %d: %s", tc.name, rr.Code, rr.Body.String())
		}
		var resp struct {
			ID          int64 `json:"id"`
			LabelsPeaks *bool `json:"labels_peaks"`
		}
		if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		t.Cleanup(func() {
			h.DB.Pool.Exec(context.Background(), "DELETE FROM user_map_layers WHERE id = $1", resp.ID) //nolint:errcheck
		})
		if resp.LabelsPeaks == nil || *resp.LabelsPeaks != tc.want {
			t.Errorf("%s: response labels_peaks = %v, want %v", tc.name, resp.LabelsPeaks, tc.want)
		}
		if got := readUserMapLayerLabelsPeaks(t, h, resp.ID); got != tc.want {
			t.Errorf("%s: stored labels_peaks = %v, want %v", tc.name, got, tc.want)
		}
	}

	// GET returns the flag.
	req := httptest.NewRequest(http.MethodGet, "/map-layers/user/", nil)
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, uid))
	rr := httptest.NewRecorder()
	h.GetUserMapLayers(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET: expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
	var list []map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	trueCount := 0
	for _, l := range list {
		v, ok := l["labels_peaks"].(bool)
		if !ok {
			t.Fatalf("GET: layer without boolean labels_peaks: %v", l)
		}
		if v {
			trueCount++
		}
	}
	if len(list) != 2 || trueCount != 1 {
		t.Fatalf("GET: got %d layers with %d flagged, want 2 with 1 flagged", len(list), trueCount)
	}
}

func TestCreateUserMapLayer_LabelsPeaksInvalid(t *testing.T) {
	pool := fusionTestPool(t)
	uid := insertTestUser(t, pool)
	h := newUserMapLayerHandler(t)
	for label, value := range invalidLabelsPeaksCreateValues {
		body := map[string]any{
			"name":         "Labels Peaks Invalid " + label + " " + strconv.FormatInt(time.Now().UnixNano(), 36),
			"role":         "base",
			"url_template": handlerTestRasterURLTemplate,
			"labels_peaks": value,
		}
		b, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, "/map-layers/user/", bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, uid))
		rr := httptest.NewRecorder()
		h.CreateUserMapLayer(rr, req)
		assertInvalidLabelsPeaks(t, "user create "+label, rr)
	}
	var n int
	if err := h.DB.Pool.QueryRow(context.Background(),
		`SELECT count(*) FROM user_map_layers WHERE user_id = $1`, uid).Scan(&n); err != nil {
		t.Fatalf("count user_map_layers: %v", err)
	}
	if n != 0 {
		t.Fatalf("rejected create bodies inserted %d rows", n)
	}
}

func TestPatchUserMapLayer_LabelsPeaks(t *testing.T) {
	pool := fusionTestPool(t)
	uid := insertTestUser(t, pool)
	h := newUserMapLayerHandler(t)
	id := insertTestUserMapLayer(t, h, uid, "Patch Labels Peaks "+strconv.FormatInt(time.Now().UnixNano(), 36))

	for _, want := range []bool{true, false} {
		rr := patchUserMapLayerRaw(t, h, uid, id, `{"labels_peaks": `+strconv.FormatBool(want)+`}`)
		if rr.Code != http.StatusNoContent {
			t.Fatalf("PATCH labels_peaks=%v: expected 204, got %d: %s", want, rr.Code, rr.Body.String())
		}
		if got := readUserMapLayerLabelsPeaks(t, h, id); got != want {
			t.Fatalf("labels_peaks after PATCH = %v, want %v", got, want)
		}
	}

	for label, body := range invalidLabelsPeaksBodies {
		assertInvalidLabelsPeaks(t, "user "+label, patchUserMapLayerRaw(t, h, uid, id, body))
	}
	if got := readUserMapLayerLabelsPeaks(t, h, id); got {
		t.Fatalf("rejected PATCH changed labels_peaks to true")
	}

	// Another user cannot set the flag on this layer.
	other := insertTestUser(t, pool)
	if rr := patchUserMapLayerRaw(t, h, other, id, `{"labels_peaks": true}`); rr.Code != http.StatusNotFound {
		t.Fatalf("foreign PATCH: expected 404, got %d: %s", rr.Code, rr.Body.String())
	}
	if got := readUserMapLayerLabelsPeaks(t, h, id); got {
		t.Fatalf("foreign PATCH changed labels_peaks")
	}
}
