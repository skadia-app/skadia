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
	"github.com/skadia-app/skadia/services/api/internal/osm/osmtest"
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

func TestBuildResolveRoutePlaceSQLUsesImportedMapDataAndNamedCoordinateOrder(t *testing.T) {
	limit := 30
	nearLat, nearLng := 48.0, 11.0
	sql, params := buildResolveRoutePlaceSQL("Synthetic", "all", &routePoint{Lat: &nearLat, Lng: &nearLng}, &routeBBox{
		MinLat: 47.9,
		MinLng: 10.9,
		MaxLat: 48.2,
		MaxLng: 11.3,
	}, limit)

	for _, want := range []string{
		"FROM osm_ways",
		"FROM osm_pois",
		"ST_PointOnSurface(p.geom)",
		"ST_SetSRID(ST_Point($2,$3),4326)",
		"ST_MakeEnvelope($4,$5,$6,$7,4326)",
		"ORDER BY distance_m NULLS LAST",
		"LIMIT $8",
	} {
		if !strings.Contains(sql, want) {
			t.Fatalf("SQL missing %q:\n%s", want, sql)
		}
	}
	if len(params) != 8 {
		t.Fatalf("params len = %d, want query + near lng/lat + bbox lng/lat + limit", len(params))
	}
	if params[1] != nearLng || params[2] != nearLat {
		t.Fatalf("near params = %#v, want lng then lat", params[1:3])
	}
	if params[3] != 10.9 || params[4] != 47.9 || params[5] != 11.3 || params[6] != 48.2 {
		t.Fatalf("bbox params = %#v, want min_lng,min_lat,max_lng,max_lat", params[3:7])
	}
	if params[7] != limit {
		t.Fatalf("limit param = %#v, want %d", params[7], limit)
	}
}

func TestBuildResolveRouteFeatureSQLFiltersSemanticFeatureKinds(t *testing.T) {
	sql, params := buildResolveRouteFeatureSQL("Synthetic Lake", "lake", nil, nil, 5)
	if !strings.Contains(sql, "category = 'still_water'") {
		t.Fatalf("feature SQL missing lake filter:\n%s", sql)
	}
	if !strings.Contains(sql, "ST_PointOnSurface(p.geom)") || !strings.Contains(sql, "ele AS ele_m") || !strings.Contains(sql, "geometry_kind") {
		t.Fatalf("feature SQL missing elevation or geometry metadata:\n%s", sql)
	}
	if len(params) != 2 {
		t.Fatalf("params len = %d, want query and limit", len(params))
	}
}

func TestBuildResolveRouteFeatureSQLIncludesNamedTrailRelations(t *testing.T) {
	sql, params := buildResolveRouteFeatureSQL("Synthetic Trail", "trail", nil, nil, 5)
	for _, want := range []string{
		"FROM osm_routes",
		"route AS subtype",
		"route IN ('hiking','bicycle','mtb','foot','running','via_ferrata')",
		"'trail' AS kind",
	} {
		if !strings.Contains(sql, want) {
			t.Fatalf("trail feature SQL missing %q:\n%s", want, sql)
		}
	}
	if len(params) != 2 {
		t.Fatalf("params len = %d, want query and limit", len(params))
	}
}

func TestGetRoutingCoverageUsesResolverRefsAndComputesTilesAndDEMCells(t *testing.T) {
	segmentsDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(segmentsDir, "E10_N45.rd5"), []byte("x"), 0o644); err != nil {
		t.Fatalf("write rd5 fixture: %v", err)
	}
	demDir := t.TempDir()
	for _, cell := range []string{"N47E010", "N47E011", "N48E010", "N48E011"} {
		cellDir := filepath.Join(demDir, "sonny-05")
		if err := os.MkdirAll(cellDir, 0o755); err != nil {
			t.Fatalf("mkdir DEM fixture: %v", err)
		}
		if err := os.WriteFile(filepath.Join(cellDir, cell+".hgt"), []byte("x"), 0o644); err != nil {
			t.Fatalf("write DEM fixture: %v", err)
		}
	}
	t.Setenv("BROUTER_SEGMENTS_DIR", segmentsDir)
	t.Setenv("DEM_DATA_DIR", demDir)

	ref := encodeRouteResolverRef("", routeResolverRef{Kind: "settlement", Source: "osm_pois", Name: "Synthetic Start", Lat: 48.0, Lng: 11.0})
	result, err := executeGetRoutingCoverage(context.Background(), nil, "", json.RawMessage(`{
		"place_refs": ["`+ref+`"],
		"intent": "direct"
	}`))
	if err != nil {
		t.Fatalf("executeGetRoutingCoverage: %v", err)
	}
	got := result.(map[string]any)
	// Without a database no area with map data can be verified, so place
	// search is reported unavailable; direct planning only needs segments.
	if got["can_resolve_place"] != false || got["can_plan_direct"] != true {
		t.Fatalf("unexpected coverage status: %#v", got)
	}
	brouter := got["brouter"].(map[string]any)
	tiles := brouter["required_rd5_tiles"].([]string)
	if len(tiles) != 1 || tiles[0] != "E10_N45" {
		t.Fatalf("tiles = %#v, want E10_N45", tiles)
	}
	if missing := brouter["missing_rd5_tiles"].([]string); len(missing) != 0 {
		t.Fatalf("missing rd5 tiles = %#v, want none", missing)
	}
	dem := got["dem"].(map[string]any)
	cells := dem["required_hgt_cells"].([]string)
	for _, want := range []string{"N47E010", "N47E011", "N48E010", "N48E011"} {
		if !containsRoutingTestString(cells, want) {
			t.Fatalf("DEM cells = %#v, want %s", cells, want)
		}
	}
	if dem["status"] != "complete" {
		t.Fatalf("DEM status = %#v, want complete", dem["status"])
	}
	if missing := dem["missing_hgt_cells"].([]string); len(missing) != 0 {
		t.Fatalf("missing DEM cells = %#v, want none", missing)
	}
}

func TestGetRoutingCoverageReportsMissingLocalRoutingData(t *testing.T) {
	t.Setenv("BROUTER_SEGMENTS_DIR", t.TempDir())
	t.Setenv("DEM_DATA_DIR", t.TempDir())

	result, err := executeGetRoutingCoverage(context.Background(), nil, "", json.RawMessage(`{
		"points": [{"lat": 48.0, "lng": 11.0}],
		"intent": "direct"
	}`))
	if err != nil {
		t.Fatalf("executeGetRoutingCoverage: %v", err)
	}
	got := result.(map[string]any)
	if got["can_plan_direct"] != false || got["blocking_reason"] != "missing_brouter_segments" {
		t.Fatalf("unexpected coverage status: %#v", got)
	}
	brouter := got["brouter"].(map[string]any)
	if missing := brouter["missing_rd5_tiles"].([]string); len(missing) != 1 || missing[0] != "E10_N45" {
		t.Fatalf("missing rd5 tiles = %#v, want E10_N45", missing)
	}
}

// A present segment the router cannot read (another format version than
// lookups.dat) blocks direct planning; a matching one does not.
func TestGetRoutingCoverageReportsIncompatibleBRouterSegments(t *testing.T) {
	for _, tc := range []struct {
		version int
		canPlan bool
	}{{10, true}, {11, false}} {
		segmentsDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(segmentsDir, "E10_N45.rd5"), osmtest.SegmentBody(tc.version, 200, 0), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv("BROUTER_SEGMENTS_DIR", segmentsDir)
		t.Setenv("BROUTER_PROFILES_DIR", osmtest.ProfilesDir(t, 10))
		t.Setenv("DEM_DATA_DIR", t.TempDir())

		result, err := executeGetRoutingCoverage(context.Background(), nil, "", json.RawMessage(`{
			"points": [{"lat": 48.0, "lng": 11.0}],
			"intent": "direct"
		}`))
		if err != nil {
			t.Fatalf("executeGetRoutingCoverage: %v", err)
		}
		got := result.(map[string]any)
		brouter := got["brouter"].(map[string]any)
		if got["can_plan_direct"] != tc.canPlan || brouter["verification"] != "format_version" {
			t.Fatalf("version %d: %#v", tc.version, got)
		}
		incompatible := brouter["incompatible_rd5_tiles"].([]string)
		if tc.canPlan && len(incompatible) != 0 {
			t.Fatalf("version %d: incompatible %v", tc.version, incompatible)
		}
		if !tc.canPlan && (got["blocking_reason"] != "incompatible_brouter_segments" || len(incompatible) != 1 || incompatible[0] != "E10_N45") {
			t.Fatalf("version %d: %#v", tc.version, got)
		}
	}
}

func TestGetRoutingCoverageUsesConfiguredDirsForBadRouterAndCoverageLayers(t *testing.T) {
	segmentsDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(segmentsDir, "E10_N45.rd5"), []byte("x"), 0o644); err != nil {
		t.Fatalf("write rd5 fixture: %v", err)
	}
	demDir := t.TempDir()
	demCellDir := filepath.Join(demDir, "sonny-05")
	if err := os.MkdirAll(demCellDir, 0o755); err != nil {
		t.Fatalf("mkdir DEM fixture: %v", err)
	}
	if err := os.WriteFile(filepath.Join(demCellDir, "N48E011.hgt"), []byte("x"), 0o644); err != nil {
		t.Fatalf("write DEM fixture: %v", err)
	}
	routingTileDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(routingTileDir, "tile_48_11.bin"), []byte("x"), 0o644); err != nil {
		t.Fatalf("write routing tile fixture: %v", err)
	}
	coverageDir := t.TempDir()
	for _, layer := range []string{"forest", "water"} {
		if err := os.MkdirAll(filepath.Join(coverageDir, layer), 0o755); err != nil {
			t.Fatalf("mkdir coverage layer fixture: %v", err)
		}
		if err := os.WriteFile(filepath.Join(coverageDir, layer, "48_11.bin"), []byte("x"), 0o644); err != nil {
			t.Fatalf("write coverage layer fixture: %v", err)
		}
	}

	result, err := executeGetRoutingCoverage(context.Background(), &Deps{
		BRouterSegmentsDir: segmentsDir,
		DEMDataDir:         demDir,
		RoutingTilesDir:    routingTileDir,
		CoverageBaseDir:    coverageDir,
		RouteGoalSuggester: func(context.Context, string, RouteGoalSuggestionRequest) (RouteGoalSuggestionResponse, error) {
			return RouteGoalSuggestionResponse{}, nil
		},
	}, "", json.RawMessage(`{
		"bbox": {"min_lat": 48.1, "min_lng": 11.1, "max_lat": 48.2, "max_lng": 11.2},
		"intent": "goal"
	}`))
	if err != nil {
		t.Fatalf("executeGetRoutingCoverage: %v", err)
	}
	got := result.(map[string]any)
	if got["can_suggest_goal"] != true {
		t.Fatalf("can_suggest_goal = %#v, want true when route suggester and tiles are present: %#v", got["can_suggest_goal"], got)
	}
	badrouter := got["badrouter"].(map[string]any)
	if badrouter["available"] != true {
		t.Fatalf("badrouter = %#v, want available", badrouter)
	}
	if badrouter["verification"] != "file_presence_only" || badrouter["tile_list_truncated"] != false {
		t.Fatalf("badrouter diagnostic metadata = %#v, want file presence and not truncated", badrouter)
	}
	coverageLayers := got["coverage_layers"].(map[string]any)
	if coverageLayers["verification"] != "file_presence_only" || coverageLayers["tile_list_truncated"] != false {
		t.Fatalf("coverage layer diagnostic metadata = %#v, want file presence and not truncated", coverageLayers)
	}
	present := coverageLayers["present_layers"].([]string)
	for _, want := range []string{"forest", "water"} {
		if !containsRoutingTestString(present, want) {
			t.Fatalf("present coverage layers = %#v, want %s", present, want)
		}
	}
}

func TestPlanRouteBetweenConvertsNamedLatLngToLegacyLonLatPreview(t *testing.T) {
	segmentsDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(segmentsDir, "E10_N45.rd5"), []byte("x"), 0o644); err != nil {
		t.Fatalf("write rd5 fixture: %v", err)
	}
	startRef := encodeRouteResolverRef("", routeResolverRef{Kind: "settlement", Source: "osm_pois", Name: "Synthetic Start", Lat: 48.0, Lng: 11.0})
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
	startRef := encodeRouteResolverRef(userID, routeResolverRef{Kind: "location_tag", Source: "user_location", UserID: userID, Name: "Saved Start", Lat: 48.0, Lng: 11.0})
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

func TestPlanRouteBetweenRejectsUnsupportedSemanticConstraintsBeforeHTTP(t *testing.T) {
	called := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
	}))
	defer server.Close()

	result, err := executePlanRouteBetween(context.Background(), &Deps{BRouterURL: server.URL}, "user-1", json.RawMessage(`{
		"from": {"lat": 48.0, "lng": 11.0},
		"to": {"lat": 48.1, "lng": 11.2},
		"profile_key": "hiking-mountain",
		"constraints": {"minimum_forest_share": 60}
	}`))
	if err != nil {
		t.Fatalf("executePlanRouteBetween: %v", err)
	}
	if called {
		t.Fatal("unsupported semantic constraints should be rejected before HTTP")
	}
	got := result.(map[string]any)
	if got["unsupported_constraint"] != true || got["fallback"] != true {
		t.Fatalf("unexpected result: %#v", got)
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

func containsRoutingTestString(values []string, want string) bool {
	return slices.Contains(values, want)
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

func TestAreasForBBoxListsImportedIntersectingAreas(t *testing.T) {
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
	// Every elevation cell of area-b is in place.
	dem := map[string]geodata.Artifact{}
	for _, c := range geodata.CellIDsFor(geodata.KindDEMCell, areas[0].BBox) {
		dem[c] = geodata.Artifact{Kind: geodata.KindDEMCell, Cell: c, State: geodata.ArtifactPresent}
	}
	arts := map[geodata.CellKind]map[string]geodata.Artifact{geodata.KindDEMCell: dem}

	rows := areasForBBox(areas, arts, routeBBox{MinLat: 48, MinLng: 11, MaxLat: 48.2, MaxLng: 11.2})
	if len(rows) != 3 || rows[0]["label"] != "Alpha" || rows[1]["label"] != "Beta" || rows[2]["label"] != "Rectangle" {
		t.Fatalf("rows = %#v, want Alpha, Beta, Rectangle", rows)
	}
	if rows[0]["region_id"] != "area-a" || rows[1]["region_id"] != "area-b" {
		t.Fatalf("catalogue rows without their id: %#v", rows)
	}
	if rows[1]["data_date"] != "2026-01-02T03:04:05Z" || rows[1]["verified"] != true || rows[1]["kind"] != geodata.AreaKindCatalog {
		t.Fatalf("row = %#v", rows[1])
	}
	if got := rows[1]["features"]; !slices.Equal(got.([]string), []string{"osm_data", "elevation"}) {
		t.Fatalf("features = %#v", got)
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
		for _, key := range []string{"bbox", "categories"} {
			if _, ok := r[key]; ok {
				t.Fatalf("row has %q: %#v", key, r)
			}
		}
	}
	if got := areasForBBox(areas, arts, routeBBox{MinLat: -10, MinLng: -10, MaxLat: -9, MaxLng: -9}); len(got) != 0 {
		t.Fatalf("rows outside every area = %#v", got)
	}
}
