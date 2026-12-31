package tools

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/agent"
)

func TestRegisterRouteToolsOwnershipSplit(t *testing.T) {
	reg := NewRegistry()
	RegisterRouteTools(reg)

	tests := map[string]bool{
		"search_routes":         true,
		"list_routing_profiles": false,
		"plan_route":            false,
		"search_pois_on_route":  false,
		"get_isochrone":         false,
		"query_coverage":        false,
	}
	for name, wantUserOwned := range tests {
		tool := reg.tools[name]
		if tool == nil {
			t.Fatalf("tool %q was not registered", name)
		}
		if tool.Permission != PermissionRead {
			t.Fatalf("%s permission = %q, want read", name, tool.Permission)
		}
		if tool.IsUserOwned != wantUserOwned {
			t.Fatalf("%s IsUserOwned = %v, want %v", name, tool.IsUserOwned, wantUserOwned)
		}
		if err := validateSchema(name, tool.InputSchema); err != nil {
			t.Fatalf("%s schema invalid: %v", name, err)
		}
	}
}

// previewDeps has every routing segment and the hiking profile.
func previewDeps(t *testing.T, url string) *Deps {
	deps := (&routeFileLog{}).deps(t)
	deps.BRouterURL = url
	return deps
}

func TestPlanRouteUsesSharedHTTPClientWithThirtySecondTimeout(t *testing.T) {
	if routeHTTPClient == nil {
		t.Fatal("routeHTTPClient is nil")
	}
	if routeHTTPClient.Timeout != 30*time.Second {
		t.Fatalf("routeHTTPClient.Timeout = %s, want 30s", routeHTTPClient.Timeout)
	}
}

func TestExecutePlanRouteHTTP(t *testing.T) {
	var gotPath, gotQuery string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		_ = json.NewEncoder(w).Encode(map[string]any{"type": "FeatureCollection", "features": []any{}})
	}))
	defer server.Close()

	result, err := executePlanRoute(context.Background(), previewDeps(t, server.URL), "", json.RawMessage(`{
		"waypoints": [[11.394,47.259],[11.450,47.280]],
		"profile": "hiking-mountain",
		"profile_params": {"SAC_scale_limit": "2"}
	}`))
	if err != nil {
		t.Fatalf("executePlanRoute returned error: %v", err)
	}
	if gotPath != "/brouter" {
		t.Fatalf("path = %q, want /brouter", gotPath)
	}
	for _, want := range []string{
		"lonlats=11.394000%2C47.259000%7C11.450000%2C47.280000",
		"profile=hiking-mountain",
		"format=geojson",
		"profile%3ASAC_scale_limit=2",
	} {
		if !strings.Contains(gotQuery, want) {
			t.Fatalf("query missing %q in %q", want, gotQuery)
		}
	}
	if result.(map[string]any)["type"] != "FeatureCollection" {
		t.Fatalf("unexpected result: %#v", result)
	}
}

func TestExecutePlanRouteAddsWayTagMetadata(t *testing.T) {
	var gotQuery string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		_ = json.NewEncoder(w).Encode(map[string]any{
			"type": "FeatureCollection",
			"features": []any{map[string]any{
				"type": "Feature",
				"properties": map[string]any{
					"messages": []any{
						[]any{"Longitude", "Latitude", "Elevation", "Distance", "WayTags"},
						[]any{"11576298", "48137118", "523", "14", "highway=footway surface=paving_stones sac_scale=mountain_hiking"},
						[]any{"11576413", "48137263", "523", "19", "highway=path surface=ground mtb:scale=2 mtb:scale:uphill=1 trail_visibility=good"},
					},
				},
				"geometry": map[string]any{
					"type": "LineString",
					"coordinates": []any{
						[]any{11.576124, 48.137154, 523},
						[]any{11.576298, 48.137118, 523},
						[]any{11.576413, 48.137263, 523},
					},
				},
			}},
		})
	}))
	defer server.Close()

	result, err := executePlanRoute(context.Background(), previewDeps(t, server.URL), "", json.RawMessage(`{
		"waypoints": [[11.576124,48.137154],[11.576413,48.137263]],
		"profile": "hiking-mountain"
	}`))
	if err != nil {
		t.Fatalf("executePlanRoute returned error: %v", err)
	}
	if !strings.Contains(gotQuery, "profile%3AprocessUnusedTags=1") {
		t.Fatalf("query missing processUnusedTags=1 in %q", gotQuery)
	}

	got := result.(map[string]any)
	if got["routing_engine"] != "brouter" {
		t.Fatalf("routing_engine = %#v, want brouter", got["routing_engine"])
	}
	if got["route_preview_token"] == "" || got["geometry_geojson"] == "" {
		t.Fatalf("route preview token/geometry missing from %#v", got)
	}
	props := got["features"].([]any)[0].(map[string]any)["properties"].(map[string]any)
	segments, ok := props["segments"].([]map[string]any)
	if !ok {
		t.Fatalf("segments type = %T, want []map[string]any", props["segments"])
	}
	if len(segments) != 2 {
		t.Fatalf("segments len = %d, want 2", len(segments))
	}
	if segments[0]["highway"] != "footway" || segments[0]["surface"] != "paving_stones" || segments[0]["sac_scale"] != "T2" {
		t.Fatalf("first segment tags = %#v", segments[0])
	}
	if segments[1]["highway"] != "path" || segments[1]["surface"] != "ground" || segments[1]["mtb_scale"] != "S2" || segments[1]["trail_visibility"] != "good" {
		t.Fatalf("second segment tags = %#v", segments[1])
	}
	if _, ok := props["sac_ranges"]; !ok {
		t.Fatalf("sac_ranges missing from %#v", props)
	}
	if _, ok := props["mtb_ranges"]; !ok {
		t.Fatalf("mtb_ranges missing from %#v", props)
	}
}

func TestExecutePlanRouteCapsResponseSize(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"payload":"` + strings.Repeat("x", maxPlanRouteResponseBytes) + `"}`))
	}))
	defer server.Close()

	_, err := executePlanRoute(context.Background(), previewDeps(t, server.URL), "", json.RawMessage(`{
		"waypoints": [[11.394,47.259],[11.450,47.280]],
		"profile": "hiking-mountain"
	}`))
	if err == nil || !strings.Contains(err.Error(), "response too large") {
		t.Fatalf("oversized answer: %v", err)
	}
}

// Failures of the service are failed calls. Their text holds neither the
// address nor the coordinates.
func TestExecutePlanRouteReportsServiceFailures(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("lonlats") == "1.000000,2.000000|1.100000,2.100000" {
			w.WriteHeader(http.StatusTeapot)
			return
		}
		_, _ = w.Write([]byte("not json"))
	}))
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	defer server.Close()
	for _, tc := range []struct{ url, waypoints, want string }{
		{server.URL, "[[1,2],[1.1,2.1]]", "HTTP 418"},
		{server.URL, "[[3,2],[3.1,2.1]]", "unreadable"},
		{closed.URL, "[[1,2],[1.1,2.1]]", "routing service"},
	} {
		_, err := executePlanRoute(t.Context(), previewDeps(t, tc.url), "", json.RawMessage(`{"waypoints":`+tc.waypoints+`,"profile":"hiking-mountain"}`))
		if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "lonlats") {
			t.Errorf("%s: %v, want %q", tc.waypoints, err, tc.want)
		}
	}
}

func TestExecutePlanRoutePreviewDoesNotUseSaveMethod(t *testing.T) {
	var gotMethod string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		_ = json.NewEncoder(w).Encode(map[string]any{"type": "FeatureCollection", "features": []any{}})
	}))
	defer server.Close()

	_, err := executePlanRoute(context.Background(), previewDeps(t, server.URL), "", json.RawMessage(`{
		"waypoints": [[11.394,47.259],[11.450,47.280]],
		"profile": "hiking-mountain"
	}`))
	if err != nil {
		t.Fatalf("executePlanRoute returned error: %v", err)
	}
	if gotMethod != http.MethodGet {
		t.Fatalf("method = %q, want GET preview/no-save request", gotMethod)
	}
}

func TestGetIsochroneSchemaDoesNotAcceptProfile(t *testing.T) {
	reg := NewRegistry()
	RegisterRouteTools(reg)
	tool := reg.tools["get_isochrone"]
	if tool == nil {
		t.Fatal("get_isochrone not registered")
	}
	if err := validateArgs("get_isochrone", tool.InputSchema, json.RawMessage(`{"lat":47.2,"lng":11.4,"profile":"mtb"}`)); err == nil {
		t.Fatal("get_isochrone schema accepted ignored profile")
	}
}

func TestBuildSearchPOIsOnRouteRejectsInvalidAndOversizedGeometry(t *testing.T) {
	if _, _, _, err := buildSearchPOIsOnRouteSQL(searchPOIsOnRouteArgs{
		RouteGeometry: `{"type":"Point","coordinates":[11.4,47.2]}`,
	}); err == nil {
		t.Fatal("buildSearchPOIsOnRouteSQL accepted non-line geometry")
	}
	if _, _, _, err := buildSearchPOIsOnRouteSQL(searchPOIsOnRouteArgs{
		RouteGeometry: `{"type":"LineString","coordinates":[[11.4,47.2],[181,47.3]]}`,
	}); err == nil {
		t.Fatal("buildSearchPOIsOnRouteSQL accepted out-of-range coordinate")
	}
	coords := make([]string, maxRouteGeometryVertices+1)
	for i := range coords {
		coords[i] = `[11.4,47.2]`
	}
	if _, _, _, err := buildSearchPOIsOnRouteSQL(searchPOIsOnRouteArgs{
		RouteGeometry: `{"type":"LineString","coordinates":[` + strings.Join(coords, ",") + `]}`,
	}); err == nil {
		t.Fatal("buildSearchPOIsOnRouteSQL accepted too many vertices")
	}
}

func TestBuildIsochroneQueryCapsReachablePoints(t *testing.T) {
	_, distanceSQL, _ := buildIsochroneSQL()
	if !strings.Contains(distanceSQL, "LIMIT 1000") {
		t.Fatalf("distance SQL missing point cap:\n%s", distanceSQL)
	}
}

func insertRouteToolUser(t *testing.T, pool *pgxpool.Pool, prefix string) string {
	t.Helper()
	userID := uuid.NewString()
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO users (id, username, email, email_verified, registration_source)
		VALUES ($1, $2, $3, true, 'test')`,
		userID, prefix+"-"+userID[:8], prefix+"-"+userID[:8]+"@example.com"); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	return userID
}

func TestBuildSearchRoutesSQLAppliesUserAndActivityFilters(t *testing.T) {
	commute := true
	limitArg := 200
	args := searchRoutesArgs{LocationName: "Innsbruck", SportType: "cycling", IsCommute: &commute, Limit: &limitArg}
	sql, params, limit, err := buildSearchRoutesSQL("00000000-0000-0000-0000-000000000001", args, fixedAgentToolNow())
	if err != nil {
		t.Fatalf("buildSearchRoutesSQL returned error: %v", err)
	}
	for _, want := range []string{
		"FROM activities a",
		"a.user_id = $1",
		"(a.start_city ILIKE $3 OR a.start_state ILIKE $3)",
		"a.sport_type = $4",
		"a.is_commute = $5",
	} {
		if !strings.Contains(sql, want) {
			t.Fatalf("SQL missing %q:\n%s", want, sql)
		}
	}
	if limit != 50 {
		t.Fatalf("limit = %d, want clamp to 50", limit)
	}
	if len(params) != 5 {
		t.Fatalf("params len = %d, want 5", len(params))
	}
}

func TestBuildSearchRoutesSQLFiltersByVisitedCountryCodes(t *testing.T) {
	args := searchRoutesArgs{CountryCodes: []string{"CH", "IT"}}
	sql, _, _, err := buildSearchRoutesSQL("00000000-0000-0000-0000-000000000001", args, fixedAgentToolNow())
	if err != nil {
		t.Fatalf("buildSearchRoutesSQL returned error: %v", err)
	}
	if !strings.Contains(sql, "a.visited_country_codes &&") {
		t.Fatalf("SQL missing visited-country filter:\n%s", sql)
	}
}

func TestBuildSearchPOIsOnRouteSQLIsRouteScopedAndUserOwnedByMetadata(t *testing.T) {
	buffer := 500
	limitArg := 200
	sql, params, limit, err := buildSearchPOIsOnRouteSQL(searchPOIsOnRouteArgs{
		RouteGeometry: `{"type":"LineString","coordinates":[[11.4,47.2],[11.5,47.3]]}`,
		BufferM:       &buffer,
		Category:      "shelter",
		Limit:         &limitArg,
	})
	if err != nil {
		t.Fatalf("buildSearchPOIsOnRouteSQL returned error: %v", err)
	}
	if strings.Contains(sql, "user_id") {
		t.Fatalf("route geometry POI SQL should not add a user_id filter:\n%s", sql)
	}
	for _, want := range []string{"FROM osm_pois", "ST_PointOnSurface(p.geom)", "ST_GeomFromGeoJSON($1)", "category = $3"} {
		if !strings.Contains(sql, want) {
			t.Fatalf("SQL missing %q:\n%s", want, sql)
		}
	}
	if limit != 50 {
		t.Fatalf("limit = %d, want clamp to 50", limit)
	}
	if len(params) != 4 {
		t.Fatalf("params len = %d, want 4", len(params))
	}
}

func TestBuildIsochroneQueriesUsePgRoutingOnly(t *testing.T) {
	nearestSQL, distanceSQL, hullSQL := buildIsochroneSQL()
	for name, sql := range map[string]string{"nearest": nearestSQL, "distance": distanceSQL, "hull": hullSQL} {
		if strings.Contains(strings.ToLower(sql), "http") || strings.Contains(strings.ToLower(sql), "coverage") {
			t.Fatalf("%s SQL must be pure DB work, got:\n%s", name, sql)
		}
	}
	if !strings.Contains(distanceSQL, "pgr_drivingDistance") {
		t.Fatalf("distance SQL must use pgr_drivingDistance:\n%s", distanceSQL)
	}
}

// Only an absent or empty vertex table means that the topology is missing;
// a refused or failed read stays an error of the call.
func TestIsMissingTopology(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"no vertex", pgx.ErrNoRows, true},
		{"no vertex table", &pgconn.PgError{Code: "42P01"}, true},
		{"read refused", &pgconn.PgError{Code: "42501"}, false},
		{"no read access", agent.ReaderUnavailableError{}, false},
		{"connection lost", errors.New("unexpected EOF"), false},
		{"no error", nil, false},
	}
	for _, tc := range cases {
		if got := isMissingTopology(tc.err); got != tc.want {
			t.Errorf("%s: isMissingTopology = %v, want %v", tc.name, got, tc.want)
		}
	}
}
