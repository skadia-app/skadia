package tools

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/geosearch"
)

const syntheticAccess = "00000000-0000-4000-8000-0000000000a1"

// fromOutside is a call through an external access that may read everything.
func fromOutside(ctx context.Context) context.Context {
	return agent.WithAccess(agent.WithAccessRights(ctx, defaultRights()), agent.ExternalAccess(syntheticAccess))
}

func outsideDeps(deps Deps) *Deps {
	unbound := deps
	deps.services = bindReadServices(fromOutside(context.Background()), &unbound, "user")
	return &deps
}

// Places say whether their coordinates lead to them. No reference is handed
// out or accepted, and nothing looks like a failed store.
func TestPlacesFromOutside(t *testing.T) {
	deps := outsideDeps(Deps{})
	match := func(kind string) placeCandidate {
		return placeCandidate{map[string]any{"lat": 48.1, "lng": 11.2}, routeResolverRef{Name: "Synthetic", GeometryKind: kind, Lat: 48.1, Lng: 11.2}}
	}
	for _, tc := range []struct {
		kinds []string
		want  []string
		next  string
	}{
		{[]string{geosearch.GeometryPoint}, []string{routePointUsable}, "pass_lat_and_lng_then_check_routing_coverage"},
		{[]string{geosearch.GeometryLine, geosearch.GeometryPolygon, "", "unknown"}, []string{routePointNeedsAccess, routePointNeedsAccess, routePointNeedsAccess, routePointNeedsAccess}, "ask_for_an_access_point"},
		{[]string{geosearch.GeometryLine, geosearch.GeometryPoint}, []string{routePointNeedsAccess, routePointUsable}, "pass_lat_and_lng_then_check_routing_coverage"},
	} {
		var candidates []placeCandidate
		for _, kind := range tc.kinds {
			candidates = append(candidates, match(kind))
		}
		result := map[string]any{}
		handOutPlaces(deps, result, candidates)
		rows := result["candidates"].([]map[string]any)
		for i, want := range tc.want {
			if _, ref := rows[i]["ref"]; ref || rows[i]["route_point"] != want || rows[i]["lat"] != 48.1 {
				t.Errorf("%v: match %d = %v", tc.kinds, i, rows[i])
			}
		}
		if _, failed := result["refs_unavailable"]; failed || result["next_action"] != tc.next || result["route_points_note"] != routePointsNote {
			t.Errorf("%v: %v", tc.kinds, result)
		}
	}

	// A reference of the assistant is unknown here.
	for _, ref := range []string{routeRefPrefix + uuid.NewString(), "made-up"} {
		_, err := resolveNamedRoutePoints(fromOutside(t.Context()), deps, []namedRoutePoint{{field: "from", point: routePoint{Ref: ref}}})
		if told, ok := err.(agent.ToolInputError); !ok || !strings.Contains(string(told), "lat and lng") {
			t.Errorf("%s: %v", ref, err)
		}
	}
	if _, err := resolveRoutePoint(fromOutside(t.Context()), deps, routePoint{}); err != errRoutePointCoordinates {
		t.Errorf("empty point: %v", err)
	}
	for _, args := range []string{`{"preview_token":"` + uuid.NewString() + `"}`, `{}`} {
		if _, err := executeSearchPOIsOnRoute(fromOutside(t.Context()), deps, "user", json.RawMessage(args)); err != errPreviewNoRefs {
			t.Errorf("%s: %v", args, err)
		}
	}
}

// A route comes with its line, which the search along a route takes as it is.
// Measures are the ones the assistant names.
func TestRouteFromOutside(t *testing.T) {
	points := positionsAt([2]float64{11, shortStart}, [2]float64{11, shortEnd})
	inside, _ := withReferences(&Deps{}, "user")
	own, err := calculate(t, inside, serviceLine(shortLine, shortSums), points)
	if err != nil {
		t.Fatal(err)
	}
	lines := `{"type":"FeatureCollection","features":[{"type":"Feature","geometry":{"type":"MultiLineString","coordinates":[[[11,48],[11,48.001]],[[11,48.002],[11,48.003]]]},"properties":` + shortSums + `}]}`
	for raw, kind := range map[string]string{serviceLine(shortLine, shortSums): "LineString", lines: "MultiLineString"} {
		answer, err := calculate(t, outsideDeps(Deps{}), raw, points)
		if err != nil {
			t.Fatal(err)
		}
		if answer.Saveable || answer.SaveObstacle != obstacleAccess || answer.PreviewToken != "" || answer.RouteLabel != "" || answer.Note != routeNotSaved {
			t.Errorf("%s: %+v", kind, answer)
		}
		if kind == "LineString" && (answer.DistanceM != own.DistanceM || *answer.AscentM != *own.AscentM) {
			t.Errorf("measures %v and %v, the assistant names %v and %v", answer.DistanceM, *answer.AscentM, own.DistanceM, *own.AscentM)
		}
		if answer.Geometry["type"] != kind {
			t.Errorf("geometry = %v, want a %s", answer.Geometry, kind)
		}
		geometry, _ := json.Marshal(answer.Geometry)
		if err := validateRouteGeometry(string(geometry)); err != nil {
			t.Errorf("%s: %v", kind, err)
		}
	}
	// The assistant gets neither the line nor the note.
	raw, _ := json.Marshal(own)
	if !own.Saveable || strings.Contains(string(raw), "geometry") || strings.Contains(string(raw), `"note"`) {
		t.Errorf("answer of the assistant: %s", raw)
	}
}

// Lookups that need consent are not made, and the answer says why instead of
// asking for a question that cannot be put. Without the need they run.
func TestConsentFromOutside(t *testing.T) {
	confirmLiveWeather(t, "5")
	status := func(ctx context.Context, deps *Deps) map[string]any {
		t.Helper()
		out, err := executeGetAgentServiceStatus(ctx, deps, "user", json.RawMessage(`{"services":["geocoding","weather"]}`))
		if err != nil {
			t.Fatal(err)
		}
		return out.(map[string]any)
	}
	for policy, asked := range map[geosearch.ExternalPolicy]int{geosearch.ExternalPolicyManualConfirm: 0, geosearch.ExternalPolicyAllowed: 1} {
		provider := &geocodePlaceForwardProvider{results: []geosearch.Result{{Name: "Synthetic Place", Type: "address", Lat: 48.3, Lng: 11.3, Source: geosearch.SourceExternal}}}
		deps := outsideDeps(Deps{
			GeoSearchExternal: provider, GeoSearchPolicy: policy,
			GeoSearchCache: geosearch.NewCache(time.Minute), GeoSearchQuota: geosearch.NewLimiter(10, time.Hour, geocodePlaceFixedClock()),
		})
		out, err := executeGeocodePlace(fromOutside(t.Context()), deps, "user", json.RawMessage(`{"query":"Synthetic Place","sources":"external"}`))
		if err != nil || provider.calls != asked {
			t.Fatalf("%s: %d lookups, %v", policy, provider.calls, err)
		}
		got := out.(map[string]any)
		if asked == 1 {
			if got["count"] != 1 || got["user_message"] != nil {
				t.Errorf("%s: %v", policy, got)
			}
			continue
		}
		_, request := got["consent_request"]
		result := completedRead(GeocodePlaceTool(), got)
		if request || got["next_action"] != consentNotPossibleNext || got["user_message"] != consentNotPossibleText || result.Reason != agent.ReasonConsentNeeded {
			t.Errorf("%s: %v, reason %q", policy, got, result.Reason)
		}
		geocoding := status(fromOutside(t.Context()), deps)["geocoding"].(map[string]any)
		if geocoding["external_read_consent_status"] != consentNotPossible || containsAnyString(geocoding["capabilities"], "external_place_search") {
			t.Errorf("place search: %v", geocoding)
		}
	}
	weather := status(fromOutside(t.Context()), &Deps{})["weather"].(map[string]any)
	if weather["external_read_consent_status"] != consentNotPossible || strings.Contains(weather["user_message"].(string), "are available with") {
		t.Errorf("weather: %v", weather)
	}
	out, err := executeQueryWeatherAtPointTime(fromOutside(t.Context()), outsideDeps(Deps{}), "user", json.RawMessage(`{"lat":48,"lng":11,"mode":"fetch_only","query_kind":"current_place"}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := out.(map[string]any); got["next_action"] != consentNotPossibleNext || got["user_message"] != consentNotPossibleText || got["blocking_reason"] != "requires_user_confirmation" {
		t.Errorf("weather lookup: %v", got)
	}
}

// Nothing offered to an external access speaks of references or of changes
// it does not have, and the assistant keeps its own texts.
func TestDescriptionsForExternalAccesses(t *testing.T) {
	settings := defaultSettings()
	for _, scope := range agent.ReadScopes() {
		settings.ReadScopes = append(settings.ReadScopes, scope.ID)
	}
	gateway := NewGateway(catalogTestRegistry(), &Deps{Access: func(context.Context, string, agent.AccessRef) (*agent.AccessSettings, error) { return &settings, nil }})
	foreign := regexp.MustCompile(`(?i)\brefs?\b|route_label|preview_token|can be saved|write tools|before edits|new variant|create_`)
	for _, access := range []agent.AccessRef{agent.Assistant(), agent.ExternalAccess(syntheticAccess)} {
		catalog, err := gateway.Catalog(t.Context(), agent.ToolCatalogRequest{Access: access, UserID: "user", SQLEnabled: true})
		if err != nil || len(catalog.Visible) == 0 {
			t.Fatalf("%s: %d tools, %v", access, len(catalog.Visible), err)
		}
		for _, info := range catalog.Visible {
			tool, _ := gateway.Registry.Get(info.Name)
			if access.IsExternal() {
				if found := foreign.FindString(info.Definition.Description); found != "" {
					t.Errorf("%s speaks of %q", info.Name, found)
				}
			} else if info.Definition.Description != tool.Description {
				t.Errorf("%s has another text for the assistant", info.Name)
			}
		}
	}
}

// The hourly limit of a tool counts all external accesses together, apart
// from the assistant.
func TestHourlyLimitFromOutside(t *testing.T) {
	db, userID := strictEnvelopeDB(t)
	first, second := storedAccess(t, userID, "activities"), storedAccess(t, userID, "activities")
	reg, calls := NewRegistry(), 0
	tool := countedRead("limited", &calls)
	tool.RateLimitPerHour = 2
	reg.Register(tool)
	gateway := NewGateway(reg, &Deps{DB: db, Access: agent.StoredAccess(db)})
	for i, step := range []struct {
		access agent.AccessRef
		reason agent.ToolReason
	}{{first, ""}, {second, ""}, {first, agent.ReasonQuotaExhausted}, {second, agent.ReasonQuotaExhausted}, {agent.Assistant(), ""}, {agent.Assistant(), ""}, {agent.Assistant(), agent.ReasonQuotaExhausted}} {
		out, err := gateway.Read(t.Context(), ReadRequest{UserID: userID, Access: step.access, ToolName: "limited", Args: json.RawMessage(`{}`)})
		if err != nil || out.Result.Reason != step.reason {
			t.Errorf("call %d of %s: %q, %v", i+1, step.access, out.Result.Reason, err)
		}
	}
	if calls != 4 {
		t.Errorf("%d runs", calls)
	}
}

// A change stays closed whatever its arguments say, and leaves nothing behind.
func TestNoChangeFromOutside(t *testing.T) {
	db, userID := strictEnvelopeDB(t)
	access := storedAccess(t, userID, "activities", "gear", "tags", "health", "routes", "planning")
	reg := catalogTestRegistry()
	gateway := NewGateway(reg, &Deps{DB: db, Audit: agent.NewAuditWriter(db), Access: agent.StoredAccess(db)})
	entries := func() (n int) {
		t.Helper()
		if err := testdb.Open(t).QueryRow(t.Context(), `SELECT count(*) FROM agent_audit_log WHERE user_id = $1`, userID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := entries()
	for _, name := range reg.Names() {
		tool, _ := reg.Get(name)
		if tool.Permission == PermissionRead {
			continue
		}
		for _, args := range []json.RawMessage{validArgs(tool), json.RawMessage(`{}`), json.RawMessage(`[]`)} {
			out, err := gateway.Read(t.Context(), ReadRequest{UserID: userID, Access: access, SessionID: uuid.NewString(), ToolCallID: "call", ToolName: name, Args: args})
			text, reason := "cannot make this change", agent.ReasonToolUnavailable
			if area := tool.externalArea(); area != "" {
				text, reason = "may not change this area: "+string(area), agent.ReasonAreaDisabled
			}
			told := isAccessDenied(err) && strings.Contains(out.Result.Summary, text)
			// A change that needs a tool of the chat does not exist here at all.
			if errors.Is(err, agent.ErrToolNotForAccess) {
				told, reason = strings.Contains(out.Result.Summary, "not available for this access"), agent.ReasonToolUnavailable
			}
			if !told || out.Result.Reason != reason {
				t.Errorf("%s with %s: %v, %q", name, args, err, out.Result.Summary)
			}
		}
	}
	if after := entries(); after != before {
		t.Errorf("%d new entries", after-before)
	}
}
