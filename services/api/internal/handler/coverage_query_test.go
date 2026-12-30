package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/osm/coverage"
)

func TestQueryCoverageRequiresInternalSecretWhenConfigured(t *testing.T) {
	h := &Handler{Config: &HandlerConfig{MLCallbackSecret: "secret"}}
	req := httptest.NewRequest(http.MethodGet, "/internal/coverage/query?lat=47.2&lon=11.4&layers=forest", nil)
	rec := httptest.NewRecorder()

	h.QueryCoverage(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401; body=%s", rec.Code, rec.Body.String())
	}
}

func TestQueryCoverageRejectsInvalidCoordinatesBeforeReader(t *testing.T) {
	h := &Handler{}
	req := httptest.NewRequest(http.MethodGet, "/internal/coverage/query?lat=91&lon=11.4&layers=forest", nil)
	rec := httptest.NewRecorder()

	h.QueryCoverage(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body=%s", rec.Code, rec.Body.String())
	}
}

func TestQueryCoverageRejectsInvalidLayerBeforeReader(t *testing.T) {
	h := &Handler{}
	req := httptest.NewRequest(http.MethodGet, "/internal/coverage/query?lat=47.2&lon=11.4&layers=../secret", nil)
	rec := httptest.NewRecorder()

	h.QueryCoverage(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body=%s", rec.Code, rec.Body.String())
	}
}

func TestParseCoverageQueryLayersDedupesAndCaps(t *testing.T) {
	layers, err := parseCoverageQueryLayers("forest, traffic,forest")
	if err != nil {
		t.Fatalf("parseCoverageQueryLayers: %v", err)
	}
	if len(layers) != 2 || layers[0] != "forest" || layers[1] != "traffic" {
		t.Fatalf("layers = %#v, want deduped ordered layers", layers)
	}

	if _, err := parseCoverageQueryLayers("forest,landuse,water,protected,urbanization,river_proximity,noise,traffic,populate"); err == nil {
		t.Fatal("parseCoverageQueryLayers accepted too many layers")
	}
}

// The point query answers with the cell value as stored, also one that the
// layer does not know, with -1 for a layer it cannot read, and with 503
// until the process has loaded the coverage directory.
func TestQueryCoverageAnswersWithStoredCellValues(t *testing.T) {
	base := t.TempDir()
	h := &Handler{
		Config:          &HandlerConfig{DeploymentProfile: "full", RoutingGraphPath: filepath.Join(base, "graph.bin")},
		CoverageBaseDir: filepath.Join(base, "coverage"),
	}
	h.CoverageReader = coverage.NewReloadable(h.CoverageBaseDir, 16)
	defer h.CoverageReader.Close()
	query := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/internal/coverage/query?lat=47.5&lon=8.5&layers=forest,protected", nil)
		rec := httptest.NewRecorder()
		h.QueryCoverage(rec, req)
		return rec
	}

	header := coverage.FCOVHeader{Magic: [4]byte{'F', 'C', 'O', 'V'}, ResM: 100, Rows: 2, Cols: 2, MinLat: 47, MinLon: 8, MaxLat: 48, MaxLon: 9}
	if err := coverage.WriteFCOV(filepath.Join(h.CoverageBaseDir, coverage.LayerForest, "47_8.bin"), header, []uint8{7, 7, 7, 7}); err != nil {
		t.Fatal(err)
	}
	// The files are there, but the handle has not loaded their directory yet.
	if rec := query(); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("before the directory is loaded: status = %d, want 503; body=%s", rec.Code, rec.Body.String())
	}
	if _, err := h.CoverageReader.Reload(); err != nil {
		t.Fatal(err)
	}
	rec := query()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var got map[string]int
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode %s: %v", rec.Body.String(), err)
	}
	if got["forest"] != 7 || got["protected"] != -1 || len(got) != 2 {
		t.Errorf("answer = %v, want forest 7 as stored and protected -1 for the missing file", got)
	}
}
