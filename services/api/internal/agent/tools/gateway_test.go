package tools

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/geosearch"
)

// changingAccess is an access whose rights a test changes between two calls.
type changingAccess struct {
	settings agent.AccessSettings
	err      error
}

func (a *changingAccess) load(context.Context, string, agent.AccessRef) (*agent.AccessSettings, error) {
	return &a.settings, a.err
}

func (a *changingAccess) revoke(scopes ...agent.ReadScope) {
	a.settings.ReadScopes = slices.DeleteFunc(slices.Clone(a.settings.ReadScopes), func(scope agent.ReadScope) bool {
		return slices.Contains(scopes, scope)
	})
}

// refusedWithout lists, for every scope, the tools that cannot be used once
// the user takes it away.
var refusedWithout = map[agent.ReadScope][]string{
	agent.ScopeActivities: {
		"aggregate_stats", "aggregate_time_series", "apply_automation_rule_retroactively", "batch_set_activity_gear",
		"bulk_tag_activities", "compare_periods", "dry_run_rule", "get_activity_detail", "get_activity_tags", "get_background_job_status",
		"preview_activity_selection", "query_activities", "query_activity_geo_context", "query_activity_terrain_summary",
		"query_geo_features", "query_records", "query_segments", "query_weather_at_point_time", "rename_activity",
		"search_routes", "start_recompute_activities", "tag_activity", "update_activity_metadata",
	},
	agent.ScopeHealth: {"get_health_status", "get_training_load", "record_health_metric"},
	agent.ScopeGear: {
		"add_gear_component", "batch_set_activity_gear", "create_chain_rotation", "create_gear", "find_gear",
		"gear_component_detail", "gear_list", "gear_service_events", "gear_summary", "get_gear_for_activity",
		"get_gear_stats", "query_gear_maintenance", "record_gear_service_event", "retire_gear", "set_activity_gear",
		"update_gear_component_status", "update_gear_default_predicates", "update_gear_metadata",
		"workshop_costs", "workshop_mounts", "workshop_parts", "workshop_places",
	},
	agent.ScopeDocuments:     {"get_gear_documents", "search_documents", "workshop_costs"},
	agent.ScopeDocumentsText: {},
	agent.ScopePhotos:        {"search_photos_by_content"},
	agent.ScopePlanning: {
		"analyze_route_points", "create_routing_profile_variant", "list_routing_profiles", "plan_route",
		"plan_route_between", "save_planned_route", "suggest_route_goal",
	},
	agent.ScopeRoutes: {"geocode_place", "resolve_user_location", "save_planned_route"},
	agent.ScopeTags: {
		"apply_automation_rule_retroactively", "create_automation_rule", "create_tag", "delete_automation_rule",
		"delete_tag", "disable_automation_rule", "dry_run_rule", "enable_automation_rule", "get_activity_tags", "list_automation_rules", "list_tags", "merge_tags",
		"update_automation_rule", "update_tag",
	},
	agent.ScopeSQL: {"run_sql"},
}

// recordingRegistry holds every tool with its own rights and dependencies but
// executors that only count their calls. Tools whose arguments decide the
// area keep their input schema.
func recordingRegistry() (*Registry, map[string]int) {
	real := catalogTestRegistry()
	calls := map[string]int{}
	reg := NewRegistry()
	for _, name := range real.Names() {
		original, _ := real.Get(name)
		tool := *original
		if len(tool.Rights.ByValue) == 0 {
			tool.InputSchema = json.RawMessage(`{"type":"object"}`)
		}
		tool.RequiresAdmin, tool.RequiredCapabilities, tool.RateLimitPerHour = false, nil, 0
		tool.AuditMode, tool.PrepareWrite, tool.ExecutePreview, tool.SummaryForUser = AuditNone, nil, nil, nil
		if tool.Permission == PermissionRead {
			tool.ExecuteRead = func(context.Context, *Deps, string, json.RawMessage) (any, error) {
				calls[name]++
				return map[string]any{"status": "ok"}, nil
			}
		} else {
			tool.AuditMode = AuditWrite
			if tool.Bound != nil {
				tool.Bound = &BoundWrite{Request: func(args json.RawMessage) (json.RawMessage, error) { return args, nil }}
			}
			tool.ExecuteWrite = func(context.Context, *WriteExecutionDeps, string, json.RawMessage) (any, error) {
				calls[name]++
				return map[string]any{"status": "ok"}, nil
			}
		}
		reg.Register(&tool)
	}
	return reg, calls
}

func outsideAssistant(t *testing.T, gateway *Gateway, catalog agent.ToolCatalog, tool *Tool) bool {
	t.Helper()
	if tool.Audience != AudienceExternal {
		return false
	}
	err := gateway.Authorize(t.Context(), ToolExecutionRequest{Access: agent.Assistant(), UserID: "user", ToolName: tool.Name, Args: validArgs(tool)})
	if !errors.Is(err, agent.ErrToolNotForAccess) || catalog.Unavailable[tool.Name] != agent.ToolUnavailableNotForAccess || offers(catalog, tool.Name) {
		t.Errorf("%s must stay unavailable to the assistant: %v", tool.Name, err)
	}
	return true
}

func TestRevokedScopeClosesItsToolsInCatalogAndCall(t *testing.T) {
	reg, calls := recordingRegistry()
	for _, scope := range agent.ReadScopes() {
		t.Run(string(scope.ID), func(t *testing.T) {
			refused, listed := refusedWithout[scope.ID]
			if !listed {
				t.Fatalf("no expectation for scope %s", scope.ID)
			}
			access := &changingAccess{settings: defaultSettings(writeToolNames(reg)...)}
			access.settings.ReadScopes = append(access.settings.ReadScopes, agent.ScopeDocumentsText)
			access.revoke(scope.ID)
			gateway := NewGateway(reg, &Deps{Access: access.load})
			catalog := NewAgentToolRuntime(gateway).ToolCatalog(t.Context(), agent.ToolCatalogRequest{Profile: largeProfile, UserID: "user", SQLEnabled: true})
			var closedAreas []agent.ReadScope
			if scope.Kind == agent.ScopeKindArea {
				closedAreas = []agent.ReadScope{scope.ID}
			}
			// Writes that only lack the area belong to the hint about areas.
			if !slices.Equal(catalog.DisabledAreas, closedAreas) || catalog.DisabledWrites != 0 || catalog.RightsUnavailable {
				t.Errorf("catalog reports areas %v and %d writes as switched off", catalog.DisabledAreas, catalog.DisabledWrites)
			}
			clear(calls)
			for _, name := range reg.Names() {
				tool, _ := reg.Get(name)
				if outsideAssistant(t, gateway, catalog, tool) {
					continue
				}
				closed := slices.Contains(refused, name)
				reason := ""
				if closed {
					reason = agent.ToolUnavailableDisabledByUser
				}
				if catalog.Unavailable[name] != reason || offers(catalog, name) == closed {
					t.Errorf("%s: reason %q, visible %t; want reason %q", name, catalog.Unavailable[name], offers(catalog, name), reason)
				}
				if len(tool.Rights.ByValue) > 0 {
					continue // decided per call, see TestAreaPerCallFollowsArguments
				}
				call := ToolExecutionRequest{Access: agent.Assistant(), UserID: "user", SessionID: "s", ToolCallID: "c", ToolName: name, Args: validArgs(tool)}
				var err error
				if tool.Permission == PermissionRead {
					_, err = gateway.Read(t.Context(), ReadRequest{ToolExecutionRequest: call})
				} else if err = gateway.Authorize(t.Context(), call); closed {
					_, err = gateway.PrepareAction(t.Context(), ConfirmableActionRequest{Caller: CallerContext{Access: agent.Assistant()}, UserID: "user", SessionID: "s", ToolCallID: "c", ToolName: name, Args: call.Args})
				}
				if !closed {
					if err != nil {
						t.Errorf("%s: %v, want it allowed", name, err)
					}
					continue
				}
				denied, ok := errors.AsType[*agent.AccessDeniedError](err)
				if !ok || !slices.Contains(denied.Areas, scope.ID) || denied.Reason != agent.ToolUnavailableDisabledByUser || denied.WriteDisabled {
					t.Errorf("%s: %v, want a refusal that names %s", name, err, scope.ID)
				}
				if calls[name] != 0 {
					t.Errorf("%s ran although it was refused", name)
				}
			}
		})
	}
	if len(refusedWithout) != len(agent.ReadScopes()) {
		t.Errorf("%d expectations for %d scopes", len(refusedWithout), len(agent.ReadScopes()))
	}
}

func TestAreaPerCallFollowsArguments(t *testing.T) {
	reg, calls := recordingRegistry()
	arguments := map[string]string{"resolve_entity": `{"query":"synthetic",%s}`, "get_analytics": `{%s}`}
	call := func(t *testing.T, gateway *Gateway, name, value string) error {
		t.Helper()
		tool, _ := reg.Get(name)
		args := strings.Replace(arguments[name], "%s", `"`+tool.Rights.Property+`":"`+value+`"`, 1)
		_, err := gateway.Read(t.Context(), ReadRequest{Access: agent.Assistant(), UserID: "user", ToolName: name, Args: json.RawMessage(args)})
		return err
	}
	for name := range arguments {
		tool, _ := reg.Get(name)
		areas := map[agent.ReadScope]bool{}
		granted := NewGateway(reg, &Deps{Access: grantedAccess()})
		for value, area := range tool.Rights.ByValue {
			areas[area] = true
			if err := call(t, granted, name, value); err != nil {
				t.Errorf("%s %s with the default rights: %v", name, value, err)
			}
		}
		if err := call(t, granted, name, "invented"); err == nil || errors.As(err, new(*agent.AccessDeniedError)) {
			t.Errorf("%s with an invalid value: %v, want the error of the input schema", name, err)
		}
		for area := range areas {
			access := &changingAccess{settings: defaultSettings()}
			access.revoke(area)
			gateway := NewGateway(reg, &Deps{Access: access.load})
			if !offers(NewAgentToolRuntime(gateway).ToolCatalog(t.Context(), agent.ToolCatalogRequest{UserID: "user"}), name) {
				t.Errorf("%s is hidden without %s although it has other areas", name, area)
			}
			for value, needed := range tool.Rights.ByValue {
				clear(calls)
				err := call(t, gateway, name, value)
				if refused := needed == area; refused != errors.As(err, new(*agent.AccessDeniedError)) || refused == (calls[name] == 1) {
					t.Errorf("%s %s without %s: %v, %d runs", name, value, area, err, calls[name])
				}
			}
		}
		access := &changingAccess{settings: defaultSettings()}
		for area := range areas {
			access.revoke(area)
		}
		catalog := NewAgentToolRuntime(NewGateway(reg, &Deps{Access: access.load})).ToolCatalog(t.Context(), agent.ToolCatalogRequest{UserID: "user"})
		if catalog.Unavailable[name] != agent.ToolUnavailableDisabledByUser {
			t.Errorf("%s stays listed without any of its areas", name)
		}
	}
}

func TestSavedPlaceReferenceNeedsRoutes(t *testing.T) {
	const userID, place = "user-saved-place", "Synthetic Depot"
	reg := catalogTestRegistry()
	access := &changingAccess{settings: defaultSettings()}
	gateway := NewGateway(reg, &Deps{Access: access.load, BRouterSegmentsDir: t.TempDir(), BRouterProfilesDir: directProfilesDir(t, "hiking-mountain")})
	deps, refs := withReferences(gateway.Deps, userID,
		routeResolverRef{Kind: "location_tag", Source: routeRefSourceUserLocation, Name: place, Lat: 48.123, Lng: 11.456},
		routeResolverRef{Kind: "place", Source: "osm", Name: "Synthetic Pass", Lat: 48.1, Lng: 11.1})
	ref := refs[0]
	calls := map[string]string{
		"get_routing_coverage": `{"place_refs":["` + ref + `"]}`,
		"analyze_route_points": `{"points":[{"ref":"` + ref + `"},{"lat":48.2,"lng":11.2}],"intent":"direct_route"}`,
		"plan_route_between":   `{"from":{"ref":"` + ref + `"},"to":{"lat":48.2,"lng":11.2},"profile_key":"hiking-mountain"}`,
		"suggest_route_goal":   `{"start":{"ref":"` + ref + `"},"profile_key":"x"}`,
	}
	run := func(name string) string {
		tool, _ := reg.Get(name)
		rights, _ := gateway.rights(t.Context(), userID, agent.Assistant())
		ctx := agent.WithAccessRights(t.Context(), rights)
		var value any
		var err error
		if tool.ExecutePreview != nil {
			value, err = tool.ExecutePreview(ctx, &PreviewExecutionDeps{}, userID, json.RawMessage(calls[name]))
		} else {
			value, err = tool.ExecuteRead(ctx, deps, userID, json.RawMessage(calls[name]))
		}
		raw, _ := json.Marshal(value)
		if err != nil {
			return string(raw) + err.Error()
		}
		return string(raw)
	}
	resolved := map[string]string{}
	for name := range calls {
		resolved[name] = run(name)
	}
	access.revoke(agent.ScopeRoutes)
	for name := range calls {
		got := run(name)
		if got == resolved[name] {
			t.Errorf("%s gives the same answer with and without saved places: %s", name, got)
		}
		if strings.Contains(got, place) || strings.Contains(got, "48.123") {
			t.Errorf("%s resolves a saved place without the right to it: %s", name, got)
		}
	}
	rights, _ := gateway.rights(t.Context(), userID, agent.Assistant())
	ctx := agent.WithAccessRights(t.Context(), rights)
	if _, err := loadReadablePlace(ctx, deps, refs[1]); err != nil {
		t.Errorf("a reference to a map feature needs no right to saved places: %v", err)
	}
}

func geocodeGateway(access agent.AccessLoader) (*Gateway, *geocodePlaceForwardProvider) {
	reg := NewRegistry()
	registerWorking(reg, GeocodePlaceTool())
	provider := &geocodePlaceForwardProvider{}
	return NewGateway(reg, &Deps{
		Access:            access,
		GeoSearchExternal: provider,
		GeoSearchPolicy:   geosearch.ExternalPolicyManualConfirm,
		GeoSearchCache:    geosearch.NewCache(time.Minute),
		GeoSearchQuota:    geosearch.NewLimiter(10, time.Hour, geocodePlaceFixedClock()),
	}), provider
}

func geocodeRequest(canAsk bool) ReadRequest {
	return ReadRequest{Access: agent.Assistant(), CanAsk: canAsk,
		UserID: "user-geocode", ToolName: "geocode_place", Args: json.RawMessage(`{"query":"Alpine Pass","sources":"external"}`)}
}

func TestReadQuestion(t *testing.T) {
	quotaUsed := func(t *testing.T, gateway *Gateway) int {
		t.Helper()
		tool, _ := gateway.Registry.Get("geocode_place")
		state := gateway.Limiter.Allow("user-geocode", tool.Name, tool.RateLimitPerHour)
		return tool.RateLimitPerHour - state.Remaining - 1
	}
	ask := func(t *testing.T, gateway *Gateway) *ReadQuestion {
		t.Helper()
		outcome, err := gateway.Read(t.Context(), geocodeRequest(true))
		if err != nil || outcome.Question == nil {
			t.Fatalf("Read = %+v, %v; want a question", outcome, err)
		}
		return outcome.Question
	}

	t.Run("approved once", func(t *testing.T) {
		gateway, provider := geocodeGateway(grantedAccess())
		question := ask(t, gateway)
		if provider.calls != 0 {
			t.Fatal("the lookup ran before the answer")
		}
		outcome, err := question.Approve(t.Context())
		if err != nil || provider.calls != 1 {
			t.Fatalf("Approve = %+v, %v with %d lookups", outcome, err, provider.calls)
		}
		if quota, _ := toolResultMap(t, outcome.Result)["tool_rate_limit"].(map[string]any); quota["remaining"] != float64(59) {
			t.Fatalf("tool_rate_limit = %v, want 59 calls left", quota)
		}
		if _, err := question.Approve(t.Context()); err == nil || provider.calls != 1 {
			t.Fatalf("a second Approve = %v with %d lookups", err, provider.calls)
		}
		if _, err := question.Decline("declined"); err == nil {
			t.Fatal("an answered question could be declined")
		}
		if used := quotaUsed(t, gateway); used != 1 {
			t.Fatalf("the call used the quota %d times", used)
		}
	})
	t.Run("declined", func(t *testing.T) {
		gateway, provider := geocodeGateway(grantedAccess())
		question := ask(t, gateway)
		result, err := question.Decline("declined")
		if err != nil || provider.calls != 0 {
			t.Fatalf("Decline = %v with %d lookups", err, provider.calls)
		}
		assertToolStatus(t, result, "declined")
		assertRateLimitState(t, result, true, 60, 59)
		if _, err := question.Approve(t.Context()); err == nil || provider.calls != 0 {
			t.Fatal("a declined question could be approved")
		}
	})
	t.Run("right taken away before the answer", func(t *testing.T) {
		access := &changingAccess{settings: defaultSettings()}
		gateway, provider := geocodeGateway(access.load)
		question := ask(t, gateway)
		access.revoke(agent.ScopeRoutes)
		_, err := question.Approve(t.Context())
		denied, ok := errors.AsType[*agent.AccessDeniedError](err)
		if !ok || !slices.Equal(denied.Areas, []agent.ReadScope{agent.ScopeRoutes}) || provider.calls != 0 {
			t.Fatalf("Approve = %v with %d lookups, want a refusal", err, provider.calls)
		}
		if used := quotaUsed(t, gateway); used != 1 {
			t.Fatalf("the call used the quota %d times", used)
		}
	})
	t.Run("caller that cannot ask", func(t *testing.T) {
		gateway, provider := geocodeGateway(grantedAccess())
		outcome, err := gateway.Read(t.Context(), geocodeRequest(false))
		if err != nil || outcome.Question != nil || provider.calls != 0 {
			t.Fatalf("Read = %+v, %v with %d lookups", outcome, err, provider.calls)
		}
		if status := toolResultMap(t, outcome.Result)["status"]; status == "ok" {
			t.Fatalf("status = %v without a lookup", status)
		}
	})
}

func TestUnreadableRightsLeaveOnlyPublicTools(t *testing.T) {
	reg, calls := recordingRegistry()
	access := &changingAccess{settings: defaultSettings(writeToolNames(reg)...), err: errors.New("synthetic failure")}
	for name, loader := range map[string]agent.AccessLoader{"failing": access.load, "missing": nil} {
		t.Run(name, func(t *testing.T) {
			gateway := NewGateway(reg, &Deps{Access: loader})
			catalog := NewAgentToolRuntime(gateway).ToolCatalog(t.Context(), agent.ToolCatalogRequest{Profile: largeProfile, UserID: "user", IsAdmin: true, SQLEnabled: true})
			if !catalog.RightsUnavailable || catalog.DisabledWrites != 0 || len(catalog.DisabledAreas) != 0 {
				t.Errorf("catalog blames the user: %d writes, areas %v", catalog.DisabledWrites, catalog.DisabledAreas)
			}
			clear(calls)
			for _, name := range reg.Names() {
				tool, _ := reg.Get(name)
				if outsideAssistant(t, gateway, catalog, tool) {
					continue
				}
				public := slices.Equal(tool.Rights.Areas, []agent.ReadScope{agent.ScopePublic})
				err := gateway.Authorize(t.Context(), ToolExecutionRequest{Access: agent.Assistant(), UserID: "user", ToolName: name, Args: validArgs(tool)})
				if public {
					if err != nil || !offers(catalog, name) {
						t.Errorf("public tool %s is closed: %v", name, err)
					}
					continue
				}
				denied, ok := errors.AsType[*agent.AccessDeniedError](err)
				if !ok || denied.Reason != agent.ToolUnavailableRights || catalog.Unavailable[name] != agent.ToolUnavailableRights {
					t.Errorf("%s: %v, catalog reason %q", name, err, catalog.Unavailable[name])
				}
			}
			if len(calls) != 0 {
				t.Errorf("tools ran: %v", calls)
			}
		})
	}
}

// validArgs are arguments the schemas of recordingRegistry accept.
func validArgs(tool *Tool) json.RawMessage {
	switch tool.Name {
	case "resolve_entity":
		return json.RawMessage(`{"entity_type":"gear","query":"synthetic"}`)
	case weatherToolName:
		return json.RawMessage(`{"activity_id":"00000000-0000-4000-8000-000000000001"}`)
	case "get_analytics":
		return json.RawMessage(`{"analysis":"readiness"}`)
	case "run_sql":
		return json.RawMessage(`{"sql":"SELECT 1"}`)
	case "record_health_metric":
		return json.RawMessage(`{"metric_kind":"weight_kg","date_iso":"2026-05-12","kg":70}`)
	}
	return json.RawMessage(`{}`)
}

// TestOnlyTheGatewayRunsTools keeps every other way to a tool closed: no other
// production code calls an executor, and no tool looks up rights itself.
func TestOnlyTheGatewayRunsTools(t *testing.T) {
	executor := regexp.MustCompile(`\.(ExecuteRead|ExecutePreview|ExecuteWrite|PrepareWrite)\(`)
	storedRights := regexp.MustCompile(`agent_accesses|AgentAccess\b|(Assistant|Stored|External)Access\b|[dD]eps\.Access\b|\.Rights\(`)
	core := []string{"actions.go", "execution.go", "gateway.go"}
	runs := 0
	for _, root := range []string{"../../../internal", "../../../cmd"} {
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			source, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			inTools := filepath.Dir(path) == filepath.Join(root, "agent", "tools")
			calls := len(executor.FindAll(source, -1))
			if inTools && slices.Contains(core, entry.Name()) {
				runs += calls
				return nil
			}
			if calls > 0 {
				t.Errorf("%s runs a tool past the gateway", path)
			}
			if inTools && storedRights.Match(source) {
				t.Errorf("%s looks up rights itself", path)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if runs == 0 {
		t.Error("no executor call found, the pattern is out of date")
	}
}

func TestReplayFollowsRightsNow(t *testing.T) {
	reg := catalogTestRegistry()
	deps, refs := withReferences(&Deps{}, "user",
		routeResolverRef{Source: routeRefSourceUserLocation, Name: "Synthetic Depot", Lat: 48.1, Lng: 11.1},
		routeResolverRef{Source: "osm", Name: "Synthetic Pass", Lat: 48.1, Lng: 11.1})
	saved, public := refs[0], refs[1]
	check := savedPlaces(deps)
	replays := func(t *testing.T, name, args string, revoked ...agent.ReadScope) bool {
		t.Helper()
		rights := defaultRights()
		for _, scope := range revoked {
			rights = rights.Without(scope)
		}
		for _, info := range reg.catalog(agent.ToolCatalogRequest{Access: agent.Assistant(), SQLEnabled: true}, rights, nil, check).Visible {
			if info.Name == name {
				return info.ReplayCall(json.RawMessage(args))
			}
		}
		t.Fatalf("%s is not offered", name)
		return false
	}
	for _, tc := range []struct {
		name, tool, args string
		revoked          []agent.ReadScope
		want             bool
	}{
		{"entity of a closed area", "resolve_entity", `{"entity_type":"gear","query":"synthetic"}`, []agent.ReadScope{agent.ScopeGear}, false},
		{"entity of an open area", "resolve_entity", `{"entity_type":"tag","query":"synthetic"}`, []agent.ReadScope{agent.ScopeGear}, true},
		{"analysis of a closed area", "get_analytics", `{"analysis":"readiness"}`, []agent.ReadScope{agent.ScopeHealth}, false},
		{"analysis of an open area", "get_analytics", `{"analysis":"clustering"}`, []agent.ReadScope{agent.ScopeHealth}, true},
		{"withdrawn analysis with every area", "get_analytics", `{"analysis":"anomaly"}`, nil, false},
		{"withdrawn analysis without health", "get_analytics", `{"analysis":"anomaly"}`, []agent.ReadScope{agent.ScopeHealth}, false},
		{"unknown analysis with every area", "get_analytics", `{"analysis":"dfa_alpha1"}`, nil, false},
		{"no analysis with every area", "get_analytics", `{}`, nil, false},
		{"query with every area", "run_sql", `{"sql":"SELECT 1"}`, nil, true},
		{"query without one area", "run_sql", `{"sql":"SELECT 1"}`, []agent.ReadScope{agent.ScopePhotos}, false},
		{"saved place without routes", "get_routing_coverage", `{"place_refs":["` + saved + `"]}`, []agent.ReadScope{agent.ScopeRoutes}, false},
		{"unknown reference without routes", "get_routing_coverage", `{"place_refs":["` + routeRefPrefix + `gone"]}`, []agent.ReadScope{agent.ScopeRoutes}, false},
		{"map place without routes", "get_routing_coverage", `{"place_refs":["` + public + `"]}`, []agent.ReadScope{agent.ScopeRoutes}, true},
		{"saved place without photos", "get_routing_coverage", `{"place_refs":["` + saved + `"]}`, []agent.ReadScope{agent.ScopePhotos}, true},
		{"search along a preview", "search_pois_on_route", `{"preview_token":"00000000-0000-4000-8000-0000000000aa"}`, nil, false},
		{"search along a line", "search_pois_on_route", `{"route_geometry":"{}"}`, nil, true},
		{"tool of an open area", "gear_list", `{}`, []agent.ReadScope{agent.ScopeHealth}, true},
	} {
		if got := replays(t, tc.tool, tc.args, tc.revoked...); got != tc.want {
			t.Errorf("%s: replay = %t, want %t", tc.name, got, tc.want)
		}
	}
	check = nil
	if replays(t, "get_routing_coverage", `{"place_refs":["`+public+`"]}`, agent.ScopeRoutes) {
		t.Error("a reference nobody can look up is replayed without the right to saved places")
	}
}

func TestCapabilityManifestLeavesOutClosedTools(t *testing.T) {
	reg := catalogTestRegistry()
	access := &changingAccess{settings: defaultSettings()}
	gateway := NewGateway(reg, &Deps{Access: access.load})
	manifest := func() string {
		outcome, err := gateway.Read(t.Context(), ReadRequest{Access: agent.Assistant(), UserID: "user", ToolName: "get_agent_capability_manifest", Args: json.RawMessage(`{}`)})
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(outcome.Result.Result)
		return string(raw)
	}
	full := manifest()
	if strings.Contains(full, "disabled_data_areas") || !strings.Contains(full, `"get_health_status"`) {
		t.Fatalf("manifest with the default rights: %s", full)
	}
	access.revoke(agent.ScopeHealth)
	limited := manifest()
	if !strings.Contains(limited, `"disabled_data_areas":["health"]`) || strings.Contains(limited, `"get_health_status"`) || !strings.Contains(limited, `"gear_list"`) {
		t.Fatalf("manifest without health: %s", limited)
	}
}

func TestRevokedAreaStopsPreparedWrite(t *testing.T) {
	db, userID := executionEnvelopeTestDB(t)
	reg, calls := recordingRegistry()
	const tool = "batch_set_activity_gear"
	for _, area := range []agent.ReadScope{agent.ScopeGear, agent.ScopeActivities} {
		t.Run(string(area), func(t *testing.T) {
			clear(calls)
			access := &changingAccess{settings: defaultSettings(tool)}
			deps := actionDeps(t, db, userID)
			deps.Access = access.load
			gateway := NewGateway(reg, deps)
			sessionID := uuid.NewString()
			prepare := func(callID string) (*PreparedAction, error) {
				return gateway.PrepareAction(t.Context(), ConfirmableActionRequest{Caller: CallerContext{Access: agent.Assistant()}, UserID: userID, SessionID: sessionID, ToolCallID: callID, ToolName: tool, Args: json.RawMessage(`{}`)})
			}
			confirmed, err := prepare("confirmed")
			if err != nil {
				t.Fatal(err)
			}
			waiting, err := prepare("waiting")
			if err != nil {
				t.Fatal(err)
			}
			confirmEnvelopeTool(t, gateway.ExecutionEnvelope, sessionID, "confirmed")
			access.revoke(area)
			if _, err := gateway.ExecuteConfirmedAction(t.Context(), confirmed.ActionID, userID); !errors.As(err, new(*agent.AccessDeniedError)) {
				t.Errorf("confirmed write after the right was taken away: %v", err)
			}
			if _, err := prepare("late"); !errors.As(err, new(*agent.AccessDeniedError)) {
				t.Errorf("write prepared without the right: %v", err)
			}
			if status, err := gateway.GetActionStatus(t.Context(), waiting.ActionID, userID); err != nil || status.Status != ActionStatusPending {
				t.Errorf("status of the open question = %+v, %v", status, err)
			}
			if err := gateway.RecordDeclinedAction(t.Context(), waiting.ActionID, userID, "declined"); err != nil {
				t.Errorf("declining without the right: %v", err)
			}
			var audit string
			if err := db.Pool.QueryRow(t.Context(), `SELECT result_status FROM agent_audit_log WHERE user_id = $1 AND session_id = $2 AND tool_call_id = 'waiting'`, userID, sessionID).Scan(&audit); err != nil || audit != "declined" {
				t.Errorf("audit of the declined write = %q, %v", audit, err)
			}
			if len(calls) != 0 {
				t.Errorf("a write ran: %v", calls)
			}
		})
	}
}
