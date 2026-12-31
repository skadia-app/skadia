package tools

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/geodata"
	"github.com/skadia-app/skadia/services/api/internal/geosearch"
)

func TestNaturalRoutingToolsMetadata(t *testing.T) {
	reg := NewRegistry()
	RegisterRouteTools(reg)

	for _, name := range []string{
		"resolve_user_location",
		"geocode_place",
		"resolve_route_place",
		"resolve_route_feature",
		"get_routing_coverage",
		"analyze_route_points",
		"get_agent_service_status",
		"plan_route_between",
		"suggest_route_goal",
	} {
		tool := reg.tools[name]
		if tool == nil {
			t.Fatalf("tool %q was not registered", name)
		}
		if tool.Permission != PermissionRead {
			t.Fatalf("%s permission = %q, want read", name, tool.Permission)
		}
		if tool.ExecuteRead == nil {
			t.Fatalf("%s ExecuteRead is nil", name)
		}
		if err := validateSchema(name, tool.InputSchema); err != nil {
			t.Fatalf("%s schema invalid: %v", name, err)
		}
	}
}

func TestRouteResolverRefRoundTripAndRejectsForeignRefs(t *testing.T) {
	ref := routeResolverRef{Kind: "settlement", Source: "osm_pois", Name: "Synthetic Start", Lat: 48.0, Lng: 11.0}
	encoded := encodeRouteResolverRef("", ref)
	decoded, err := decodeRouteResolverRef(encoded)
	if err != nil {
		t.Fatalf("decodeRouteResolverRef: %v", err)
	}
	if decoded.Kind != ref.Kind || decoded.Source != ref.Source || decoded.Name != ref.Name || decoded.Lat != ref.Lat || decoded.Lng != ref.Lng {
		t.Fatalf("decoded = %#v, want %#v", decoded, ref)
	}
	if _, err := decodeRouteResolverRef("not-a-route-ref"); err == nil {
		t.Fatal("decodeRouteResolverRef accepted a foreign ref")
	}
}

func TestPlanRouteBetweenConvertsNamedLatLngToLegacyLonLatPreview(t *testing.T) {
	segmentsDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(segmentsDir, "E10_N45.rd5"), []byte("x"), 0o644); err != nil {
		t.Fatalf("write rd5 fixture: %v", err)
	}
	startRef := encodeRouteResolverRef("", routeResolverRef{Kind: "settlement", Source: "osm_pois", GeometryKind: geosearch.GeometryPoint, Name: "Synthetic Start", Lat: 48.0, Lng: 11.0})
	var gotQuery string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		_ = json.NewEncoder(w).Encode(map[string]any{"type": "FeatureCollection", "features": []any{}})
	}))
	defer server.Close()

	result, err := executePlanRouteBetween(context.Background(), &Deps{BRouterURL: server.URL, BRouterSegmentsDir: segmentsDir}, "user-1", json.RawMessage(`{
		"from": {"ref": "`+startRef+`"},
		"to": {"lat": 48.1, "lng": 11.2},
		"profile_key": "hiking-mountain"
	}`))
	if err != nil {
		t.Fatalf("executePlanRouteBetween: %v", err)
	}
	for _, want := range []string{
		"lonlats=11.000000%2C48.000000%7C11.200000%2C48.100000",
		"profile=hiking-mountain",
	} {
		if !strings.Contains(gotQuery, want) {
			t.Fatalf("query missing %q in %q", want, gotQuery)
		}
	}
	got := result.(map[string]any)
	if got["agent_tool"] != "plan_route_between" {
		t.Fatalf("agent_tool = %#v, want plan_route_between", got["agent_tool"])
	}
}

func TestPlanRouteBetweenCoverageAcceptsOwnedUserLocationRefs(t *testing.T) {
	userID := "user-owned-route-ref"
	segmentsDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(segmentsDir, "E10_N45.rd5"), []byte("x"), 0o644); err != nil {
		t.Fatalf("write rd5 fixture: %v", err)
	}
	startRef := encodeRouteResolverRef(userID, routeResolverRef{Kind: "location_tag", Source: "user_location", GeometryKind: geosearch.GeometryPoint, UserID: userID, Name: "Saved Start", Lat: 48.0, Lng: 11.0})
	called := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		_ = json.NewEncoder(w).Encode(map[string]any{"type": "FeatureCollection", "features": []any{}})
	}))
	defer server.Close()

	result, err := executePlanRouteBetween(reading(t.Context()), &Deps{BRouterURL: server.URL, BRouterSegmentsDir: segmentsDir}, userID, json.RawMessage(`{
		"from": {"ref": "`+startRef+`"},
		"to": {"lat": 48.1, "lng": 11.2},
		"profile_key": "hiking-mountain"
	}`))
	if err != nil {
		t.Fatalf("executePlanRouteBetween: %v", err)
	}
	if !called {
		t.Fatalf("route preview was not called; result=%#v", result)
	}
}

func TestSuggestRouteGoalUsesInjectedRoundTripSuggester(t *testing.T) {
	var captured RouteGoalSuggestionRequest
	routingTileDir := t.TempDir()
	for _, tile := range []string{"tile_47_10.bin", "tile_47_11.bin", "tile_48_10.bin", "tile_48_11.bin"} {
		if err := os.WriteFile(filepath.Join(routingTileDir, tile), []byte("x"), 0o644); err != nil {
			t.Fatalf("write routing tile fixture: %v", err)
		}
	}
	deps := &Deps{
		RoutingTilesDir: routingTileDir,
		RouteGoalSuggester: func(_ context.Context, userID string, req RouteGoalSuggestionRequest) (RouteGoalSuggestionResponse, error) {
			if userID != "user-1" {
				t.Fatalf("userID = %q, want user-1", userID)
			}
			captured = req
			return RouteGoalSuggestionResponse{
				Variants: []map[string]any{{
					"variant":    1,
					"distance_m": 12000.0,
					"ascent_m":   450.0,
				}},
				CoverageAvailable: true,
			}, nil
		},
	}
	result, err := executeSuggestRouteGoal(context.Background(), deps, "user-1", json.RawMessage(`{
		"start": {"lat": 48.0, "lng": 11.0},
		"round_trip": true,
		"target_distance_m": 12000,
		"target_ascent_m": 450,
		"profile_key": "mtb",
		"difficulty": {"max_mtb_scale": "S2"},
		"landscape_prefs": {"forest": 8, "water": 4},
		"max_variants": 2
	}`))
	if err != nil {
		t.Fatalf("executeSuggestRouteGoal: %v", err)
	}
	got := result.(map[string]any)
	if got["status"] != "ok" {
		t.Fatalf("status = %#v, want ok: %#v", got["status"], got)
	}
	if captured.StartLat != 48.0 || captured.StartLng != 11.0 {
		t.Fatalf("captured start = %#v, want lat/lng", captured)
	}
	if captured.Profile != "mtb" || captured.TargetDistanceM != 12000 || captured.MaxMtbScale == nil || *captured.MaxMtbScale != 2 {
		t.Fatalf("captured request = %#v, want mapped profile/distance/difficulty", captured)
	}
	variants := got["variants"].([]map[string]any)
	if len(variants) != 1 {
		t.Fatalf("variants = %#v, want one", variants)
	}
}

func TestSuggestRouteGoalReturnsStructuredUnsupportedStateWithoutSuggester(t *testing.T) {
	result, err := executeSuggestRouteGoal(context.Background(), nil, "user-1", json.RawMessage(`{
		"start": {"lat": 48.0, "lng": 11.0},
		"round_trip": true,
		"target_ascent_m": 800
	}`))
	if err != nil {
		t.Fatalf("executeSuggestRouteGoal: %v", err)
	}
	got := result.(map[string]any)
	if got["status"] != "unsupported_backend_path" {
		t.Fatalf("status = %#v, want unsupported_backend_path", got["status"])
	}
	if got["target_ascent_m"] == nil {
		t.Fatalf("result missing target_ascent_m: %#v", got)
	}
}

func TestSuggestRouteGoalSchemaRemovesAndRejectsDuration(t *testing.T) {
	tool := SuggestRouteGoalTool()
	if strings.Contains(string(tool.InputSchema), "target_duration_min") {
		t.Fatalf("suggest_route_goal schema still exposes target_duration_min: %s", tool.InputSchema)
	}
	if err := validateArgs(tool.Name, tool.InputSchema, json.RawMessage(`{
		"start": {"lat": 48.0, "lng": 11.0},
		"round_trip": true,
		"target_duration_min": 90
	}`)); err == nil {
		t.Fatal("validateArgs accepted duration-based suggest_route_goal request")
	}
}

func TestSuggestRouteGoalRejectsFixedEndAlongAvoidAndViaFerrata(t *testing.T) {
	result, err := executeSuggestRouteGoal(context.Background(), nil, "user-1", json.RawMessage(`{
		"start": {"lat": 48.0, "lng": 11.0},
		"end": {"lat": 48.1, "lng": 11.1},
		"round_trip": false,
		"elevation_mode": "moderate",
		"preferences": {"min_forest_share": 60},
		"target_feature_refs": ["route-ref:target"],
		"near_feature_refs": ["route-ref:near"],
		"along_feature_refs": ["route-ref:00000000-0000-0000-0000-000000000000"],
		"avoid_feature_refs": ["route-ref:00000000-0000-0000-0000-000000000000"],
		"difficulty": {"max_via_ferrata": "K3"}
	}`))
	if err != nil {
		t.Fatalf("executeSuggestRouteGoal: %v", err)
	}
	got := result.(map[string]any)
	if got["status"] != "unsupported_constraint" {
		t.Fatalf("status = %#v, want unsupported_constraint: %#v", got["status"], got)
	}
	for _, want := range []string{"fixed_end_goal", "elevation_mode", "preferences", "target_feature_refs", "near_feature_refs", "along_feature_refs", "avoid_feature_refs", "max_via_ferrata"} {
		if !containsAnyString(got["unsupported_constraints"], want) {
			t.Fatalf("unsupported_constraints = %#v, want %s", got["unsupported_constraints"], want)
		}
	}
	if variants := got["variants"].([]any); len(variants) != 0 {
		t.Fatalf("variants = %#v, want none for unsupported constraints", variants)
	}
}

func containsAnyString(raw any, want string) bool {
	switch values := raw.(type) {
	case []string:
		if slices.Contains(values, want) {
			return true
		}
	case []any:
		for _, value := range values {
			if s, ok := value.(string); ok && s == want {
				return true
			}
		}
	}
	return false
}

func TestMapDataCoverageListsAreasWithMapData(t *testing.T) {
	ts := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	area := func(id, label string, minLat, minLon, maxLat, maxLon float64, edit func(*geodata.Area)) geodata.Area {
		a := geodata.Area{
			ID: id, Kind: geodata.AreaKindCatalog, Label: label,
			BBox:          geodata.BBox{MinLat: minLat, MinLon: minLon, MaxLat: maxLat, MaxLon: maxLon},
			Features:      []geodata.Feature{geodata.FeatureOSMData},
			OSMGeneration: 1,
		}
		if edit != nil {
			edit(&a)
		}
		return a
	}
	areas := []geodata.Area{
		area("area-b", "Beta", 47, 10, 49, 12, func(a *geodata.Area) {
			a.OSMSourceTimestamp = &ts
			a.Features = append(a.Features, geodata.FeatureElevation)
		}),
		area("area-a", "Alpha", 48.1, 11.1, 48.5, 11.5, func(a *geodata.Area) {
			// A reimport in progress keeps the data that is served.
			a.RequestedOps = []geodata.Op{geodata.OpReimport}
		}),
		area("area-far", "Far", 10, 10, 11, 11, nil),
		area("area-new", "New", 47, 10, 49, 12, func(a *geodata.Area) { a.OSMGeneration = 0 }),
		area("area-deleting", "Deleting", 47, 10, 49, 12, func(a *geodata.Area) { a.RequestedOps = []geodata.Op{geodata.OpDelete} }),
		area("area-removing", "Removing", 47, 10, 49, 12, func(a *geodata.Area) { a.RequestedOps = []geodata.Op{geodata.OpRemoveOSM} }),
		area("area-elevation", "Elevation", 47, 10, 49, 12, func(a *geodata.Area) { a.Features = []geodata.Feature{geodata.FeatureElevation} }),
		area("area-rect", "Rectangle", 47.9, 10.9, 48.3, 11.3, func(a *geodata.Area) { a.Kind = geodata.AreaKindBBox }),
	}
	got := mapDataCoverage(areas, routeBBox{MinLat: 48, MinLng: 11, MaxLat: 48.2, MaxLng: 11.2})
	if got["status"] != "overlaps_map_data" || got["completeness"] != "unknown" || got["region_count"] != 3 || got["more_regions"] != nil {
		t.Fatalf("coverage = %#v", got)
	}
	rows := got["regions"].([]map[string]any)
	if len(rows) != 3 || rows[0]["label"] != "Alpha" || rows[1]["label"] != "Beta" || rows[2]["label"] != "Rectangle" {
		t.Fatalf("rows = %#v, want Alpha, Beta, Rectangle", rows)
	}
	if rows[0]["region_id"] != "area-a" || rows[1]["region_id"] != "area-b" {
		t.Fatalf("catalogue rows without their id: %#v", rows)
	}
	if rows[1]["data_date"] != "2026-01-02T03:04:05Z" || rows[1]["kind"] != geodata.AreaKindCatalog {
		t.Fatalf("row = %#v", rows[1])
	}
	if _, ok := rows[0]["data_date"]; ok {
		t.Fatalf("row without source timestamp has a data_date: %#v", rows[0])
	}
	// A rectangle shows no id; no row shows the exact bbox or categories.
	rect := rows[2]
	if _, ok := rect["region_id"]; ok {
		t.Fatalf("rectangle row has an id: %#v", rect)
	}
	want := map[string]any{"min_lat": 47.0, "min_lng": 10.0, "max_lat": 49.0, "max_lng": 12.0}
	if !reflect.DeepEqual(rect["cells"], want) {
		t.Fatalf("rectangle cells = %#v, want %#v", rect["cells"], want)
	}
	for _, r := range rows {
		for _, key := range []string{"bbox", "categories", "features", "status"} {
			if _, ok := r[key]; ok {
				t.Fatalf("row has %q: %#v", key, r)
			}
		}
	}
	if got := mapDataCoverage(areas, routeBBox{MinLat: -10, MinLng: -10, MaxLat: -9, MaxLng: -9}); got["status"] != "no_map_data" || got["regions"] != nil {
		t.Fatalf("coverage outside every area = %#v", got)
	}
	areas = append(areas, area("area-c", "Gamma", 47, 10, 49, 12, nil))
	got = mapDataCoverage(areas, routeBBox{MinLat: 48, MinLng: 11, MaxLat: 48.2, MaxLng: 11.2})
	if rows := got["regions"].([]map[string]any); len(rows) != 3 || got["region_count"] != 4 || got["more_regions"] != true {
		t.Fatalf("coverage with four areas = %#v", got)
	}
}
