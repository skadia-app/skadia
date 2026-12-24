package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/geodata"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

// policySettingsKeys are the server_settings rows the policy tests write.
var policySettingsKeys = []string{geodata.DerivedRebuildKey, geodata.BRouterModeKey, geodata.SegmentBuildKey}

// newPolicySettingsStore returns a settings store on the test database with
// the policy rows cleared before and after the test.
func newPolicySettingsStore(t *testing.T) (*settings.SettingsStore, *database.DB) {
	t.Helper()
	pool := testdb.Open(t)
	clear := func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM server_settings WHERE key = ANY($1)`, policySettingsKeys)
	}
	clear()
	t.Cleanup(clear)
	db := &database.DB{Pool: pool}
	return settings.NewSettingsStore(db, nil, "local"), db
}

// putAdminSettings sends a body to PUT /admin/settings.
func putAdminSettings(h *Handler, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPut, "/api/v1/admin/settings", strings.NewReader(body))
	rr := httptest.NewRecorder()
	h.AdminPutSettings(rr, req)
	return rr
}

// The generic settings route applies the policy rules of the geodata
// defaults: a combination not offered together is refused, judged on the
// stored values.
func TestAdminSettings_GeodataPolicyCombination(t *testing.T) {
	store, db := newPolicySettingsStore(t)
	h := &Handler{DB: db, Settings: store}
	ctx := context.Background()
	if err := geodata.RecordSegmentBuild(ctx, db.Pool, "test-geodata-worker", "", true); err != nil {
		t.Fatal(err)
	}

	if rr := putAdminSettings(h, `{"geodata.derived_rebuild":"with_updates","geodata.brouter_mode":"build"}`); rr.Code != http.StatusBadRequest {
		t.Fatalf("both at once: status %d, body %s", rr.Code, rr.Body.String())
	}
	monthly, build := geodata.DerivedRebuildMonthly, settings.BRouterModeBuild
	if _, err := store.Put(ctx, map[string]*string{geodata.DerivedRebuildKey: &monthly, geodata.BRouterModeKey: &build}, ""); err != nil {
		t.Fatal(err)
	}
	if rr := putAdminSettings(h, `{"geodata.derived_rebuild":"with_updates"}`); rr.Code != http.StatusBadRequest ||
		!strings.Contains(rr.Body.String(), "not offered") {
		t.Fatalf("with build stored: status %d, body %s", rr.Code, rr.Body.String())
	}
	if got := store.Get(geodata.DerivedRebuildKey).Value; got != monthly {
		t.Errorf("stored derived_rebuild = %q, want %q", got, monthly)
	}
}

// The generic settings route stores build only when the geodata worker
// recorded that it can build segments.
func TestAdminSettings_GeodataBuildNeedsTheCapability(t *testing.T) {
	store, db := newPolicySettingsStore(t)
	h := &Handler{DB: db, Settings: store}
	ctx := context.Background()

	if rr := putAdminSettings(h, `{"geodata.brouter_mode":"build"}`); rr.Code != http.StatusBadRequest {
		t.Fatalf("no record: status %d, body %s", rr.Code, rr.Body.String())
	}
	if err := geodata.RecordSegmentBuild(ctx, db.Pool, "test-geodata-worker", "", false); err != nil {
		t.Fatal(err)
	}
	if rr := putAdminSettings(h, `{"geodata.brouter_mode":"build"}`); rr.Code != http.StatusBadRequest {
		t.Fatalf("worker without capability: status %d, body %s", rr.Code, rr.Body.String())
	}
	if got := store.Get(geodata.BRouterModeKey).Value; got != settings.BRouterModeDownload {
		t.Fatalf("stored brouter_mode = %q", got)
	}
	if err := geodata.RecordSegmentBuild(ctx, db.Pool, "test-geodata-worker", "", true); err != nil {
		t.Fatal(err)
	}
	build := settings.BRouterModeBuild
	if _, err := store.Put(ctx, map[string]*string{geodata.BRouterModeKey: &build}, ""); err != nil {
		t.Fatalf("with the capability: %v", err)
	}
}

// In build mode routing_brouter needs osm_data on every route: adding,
// editing and previewing refuse it with requirement_missing, and the switch
// to build is refused with build_needs_map_data naming the areas without
// map data; nothing is added on its own.
func TestGeodataAPI_BuildModeNeedsMapData(t *testing.T) {
	e := newGeoTestEnv(t)
	ctx := context.Background()
	if err := geodata.RecordSegmentBuild(ctx, e.tx, "test-geodata-worker", "", true); err != nil {
		t.Fatal(err)
	}
	e.create("liechtenstein", "routing_brouter")
	e.settle("liechtenstein")

	rr := e.do(http.MethodPut, "/api/v1/admin/geodata/defaults", `{"brouter_mode":"build"}`)
	e.expect(rr, http.StatusUnprocessableEntity, geodata.CodeBuildNeedsMapData)
	var me struct {
		Details struct {
			Areas []geodata.AreaRef `json:"areas"`
		} `json:"details"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &me); err != nil || len(me.Details.Areas) != 1 ||
		me.Details.Areas[0].ID != "liechtenstein" || me.Details.Areas[0].Label != "Liechtenstein" {
		t.Fatalf("details = %+v (%v); body %s", me.Details, err, rr.Body.String())
	}
	if _, ok := e.settings.values[geodata.BRouterModeKey]; ok {
		t.Fatal("build stored")
	}
	if slices.Contains(e.area("liechtenstein").Features, "osm_data") {
		t.Fatal("map data added")
	}

	// With map data the switch passes.
	e.expect(e.do(http.MethodPatch, "/api/v1/admin/geodata/areas/liechtenstein",
		`{"features":["osm_data","routing_brouter"]}`), http.StatusOK, "")
	e.expect(e.do(http.MethodPut, "/api/v1/admin/geodata/defaults", `{"brouter_mode":"build"}`), http.StatusOK, "")
	// The fake store keeps its values in memory; the area routes read the
	// stored mode in their transaction.
	e.exec(`INSERT INTO server_settings (key, value, encrypted, updated_at) VALUES ($1, 'build', false, now())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`, geodata.BRouterModeKey)

	e.expect(e.do(http.MethodPost, "/api/v1/admin/geodata/areas",
		`{"kind":"catalog","region_id":"malta","features":["routing_brouter"]}`),
		http.StatusUnprocessableEntity, geodata.CodeRequirementMissing)
	e.expect(e.do(http.MethodPatch, "/api/v1/admin/geodata/areas/liechtenstein?confirm=true",
		`{"features":["routing_brouter"]}`), http.StatusUnprocessableEntity, geodata.CodeRequirementMissing)
	e.expect(e.do(http.MethodPost, "/api/v1/admin/geodata/plan",
		`{"changes":[{"op":"add","area":{"kind":"catalog","region_id":"malta","features":["routing_brouter"]}}]}`),
		http.StatusUnprocessableEntity, geodata.CodeRequirementMissing)
	e.expect(e.do(http.MethodPost, "/api/v1/admin/geodata/plan",
		`{"changes":[{"op":"update","id":"liechtenstein","area":{"features":["routing_brouter"]}}]}`),
		http.StatusUnprocessableEntity, geodata.CodeRequirementMissing)
	e.expect(e.do(http.MethodPost, "/api/v1/admin/geodata/areas",
		`{"kind":"catalog","region_id":"malta","features":["osm_data","routing_brouter"]}`), http.StatusCreated, "")
}
