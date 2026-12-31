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

	result, err := executePlanRouteBetween(context.Background(), &Deps{BRouterURL: server.URL, BRouterSegmentsDir: segmentsDir, BRouterProfilesDir: directProfilesDir(t, "hiking-mountain")}, "user-1", json.RawMessage(`{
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

	result, err := executePlanRouteBetween(reading(t.Context()), &Deps{BRouterURL: server.URL, BRouterSegmentsDir: segmentsDir, BRouterProfilesDir: directProfilesDir(t, "hiking-mountain")}, userID, json.RawMessage(`{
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
