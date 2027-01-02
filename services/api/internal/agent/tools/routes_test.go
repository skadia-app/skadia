package tools

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/calendar"
	"github.com/skadia-app/skadia/services/api/internal/database"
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
		_, _ = w.Write([]byte(serviceLine(shortLine, shortSums)))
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
	if answer := result.(*routeAnswer); answer.Status != routeStatusCalculated || answer.ProfileKey != "hiking-mountain" || answer.Engine != "brouter" {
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

	kept := &memoryReferences{}
	deps := previewDeps(t, server.URL)
	deps.services = &readServices{references: kept}
	result, err := executePlanRoute(context.Background(), deps, "", json.RawMessage(`{
		"waypoints": [[11.576124,48.137154],[11.576413,48.137263]],
		"profile": "hiking-mountain"
	}`))
	if err != nil {
		t.Fatalf("executePlanRoute returned error: %v", err)
	}
	if !strings.Contains(gotQuery, "profile%3AprocessUnusedTags=1") {
		t.Fatalf("query missing processUnusedTags=1 in %q", gotQuery)
	}
	preview := storedPreview(t, kept, result.(*routeAnswer).PreviewToken)
	var segments []map[string]any
	if err := json.Unmarshal(preview.Route.Segments[0].SubSegments, &segments); err != nil || len(segments) != 2 {
		t.Fatalf("segments = %v, %v; want 2", segments, err)
	}
	if segments[0]["highway"] != "footway" || segments[0]["surface"] != "paving_stones" || segments[0]["sac_scale"] != "T2" {
		t.Fatalf("first segment tags = %#v", segments[0])
	}
	if segments[1]["highway"] != "path" || segments[1]["surface"] != "ground" || segments[1]["mtb_scale"] != "S2" || segments[1]["trail_visibility"] != "good" {
		t.Fatalf("second segment tags = %#v", segments[1])
	}
	if enrichment := string(preview.Route.Enrichment); !strings.Contains(enrichment, `"sac_ranges"`) || !strings.Contains(enrichment, `"mtb_ranges"`) || !strings.Contains(enrichment, `"enrichment_version":1`) {
		t.Fatalf("enrichment = %s", enrichment)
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
		_, _ = w.Write([]byte(serviceLine(shortLine, shortSums)))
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

// fixtureRoutes is the query of executeSearchRoutes without corrected zones.
func fixtureRoutes(userID string, args searchRoutesArgs, now time.Time) (string, []any, error) {
	dates, err := args.period(func() (time.Time, error) { return calendar.Day(now), nil })
	if err != nil {
		return "", nil, err
	}
	sql, params := buildSearchRoutesSQL(userID, args, dates, database.OutingCalendar{})
	return sql, params, nil
}

func TestBuildSearchRoutesSQLAppliesUserAndActivityFilters(t *testing.T) {
	commute := true
	limitArg := 200
	args := searchRoutesArgs{LocationName: "Innsbruck", SportType: "cycling", IsCommute: &commute, Limit: &limitArg}
	sql, params, err := fixtureRoutes("00000000-0000-0000-0000-000000000001", args, fixedAgentToolNow())
	if err != nil {
		t.Fatalf("buildSearchRoutesSQL returned error: %v", err)
	}
	for _, want := range []string{
		"FROM activities a",
		"a.user_id = $1",
		"(a.start_city ILIKE $4 OR a.start_state ILIKE $4)",
		"a.sport_type = $5",
		database.CommuteSQL(true),
		"LIMIT 50",
	} {
		if !strings.Contains(sql, want) {
			t.Fatalf("SQL missing %q:\n%s", want, sql)
		}
	}
	if want := []any{"00000000-0000-0000-0000-000000000001", "2025-05-13", "2026-05-12", "%Innsbruck%", "cycling"}; !slices.Equal(params, want) {
		t.Fatalf("params = %v, want %v", params, want)
	}
}

func TestBuildSearchRoutesSQLFiltersByVisitedCountryCodes(t *testing.T) {
	args := searchRoutesArgs{CountryCodes: []string{"CH", "IT"}}
	sql, _, err := fixtureRoutes("00000000-0000-0000-0000-000000000001", args, fixedAgentToolNow())
	if err != nil {
		t.Fatalf("buildSearchRoutesSQL returned error: %v", err)
	}
	if !strings.Contains(sql, "a.visited_country_codes &&") {
		t.Fatalf("SQL missing visited-country filter:\n%s", sql)
	}
}

func TestBuildSearchRoutesSQLReadsEveryFormOfAnID(t *testing.T) {
	const id = "00000000-0000-4000-8000-000000000001"
	for _, given := range []string{id, " urn:uuid:" + id, "{" + id + "}"} {
		_, params, err := fixtureRoutes(id, searchRoutesArgs{ActivityID: given}, fixedAgentToolNow())
		if err != nil || !slices.Contains(params, any(uuid.MustParse(id))) {
			t.Errorf("%q: %v, %v", given, params, err)
		}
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
