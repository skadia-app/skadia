package tools

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/geosearch"
)

func TestReadOutcomeAdapters(t *testing.T) {
	for _, tc := range []struct {
		tool    string
		data    map[string]any
		outcome string
	}{
		{"run_sql", map[string]any{"rows": []any{map[string]any{"status": "blocked", "outcome": "failed"}}}, agent.OutcomeSucceeded},
		{"gear_component_detail", map[string]any{"components": []any{}}, agent.OutcomeSucceeded},
		{"get_background_job_status", map[string]any{"job": map[string]any{"status": "failed", "error": "private detail"}}, agent.OutcomeSucceeded},
		{"get_agent_service_status", map[string]any{"coverage": map[string]any{"status": "blocked"}}, agent.OutcomeSucceeded},
		{"get_routing_coverage", map[string]any{"direct_planning": map[string]any{"status": "blocked"}}, agent.OutcomeSucceeded},
		{"get_routing_coverage", map[string]any{"status": "blocked", "reason": "area_too_large"}, agent.OutcomeBlocked},
		{"plan_route", map[string]any{"status": "blocked", "reason": "missing_segments"}, agent.OutcomeBlocked},
		{"plan_route_between", map[string]any{"status": "blocked", "reason": "missing_segments"}, agent.OutcomeBlocked},
		{"suggest_route_goal", map[string]any{"status": "blocked", "reason": "missing_route_graph"}, agent.OutcomeBlocked},
		{"query_coverage", map[string]any{"status": "partial"}, agent.OutcomeSucceeded},
		{"query_coverage", map[string]any{"status": "unavailable"}, agent.OutcomeBlocked},
		{"search_photos_by_content", map[string]any{"reason": "not_indexed"}, agent.OutcomeBlocked},
		{"query_weather_at_point_time", map[string]any{"status": "not_found", "detail_status": "no_stored_weather"}, agent.OutcomeSucceeded},
		{"query_weather_at_point_time", map[string]any{"status": "unavailable", "detail_status": "live_weather_unreachable"}, agent.OutcomeFailed},
		{"query_weather_at_point_time", map[string]any{"status": "unavailable", "detail_status": "confirmation_outdated"}, agent.OutcomeBlocked},
		{"geocode_place", map[string]any{"status": "not_found"}, agent.OutcomeSucceeded},
	} {
		got := completedRead(&Tool{Name: tc.tool}, tc.data)
		if got.Outcome != tc.outcome || strings.Contains(got.Summary, "private detail") {
			t.Errorf("%s: %+v", tc.tool, got)
		}
	}
}

// The place search keeps the status of the external service in a type of its own.
func TestPlaceSearchNamesTheMissingConsent(t *testing.T) {
	for _, status := range []any{geosearch.ExternalStatusRequiresUserConfirmation, string(geosearch.ExternalStatusRequiresUserConfirmation)} {
		got := completedRead(GeocodePlaceTool(), map[string]any{"status": "unavailable", "detail_status": "requires_user_confirmation", "external_status": status})
		if got.Outcome != agent.OutcomeBlocked || got.Reason != agent.ReasonConsentNeeded {
			t.Errorf("%T: %+v", status, got)
		}
	}
}

func TestRuntimeRouteObstacles(t *testing.T) {
	t.Setenv("SKADIA_AGENT_MAX_DIRECT_LEG_M", "100000")
	reg := NewRegistry()
	RegisterRouteTools(reg)
	log := routeFileLog{absent: named("E0_N0")}
	runtime := NewAgentToolRuntime(NewGateway(reg, &Deps{routeFiles: log.files(), BRouterProfilesDir: directProfilesDir(t, "hiking-mountain"), Access: grantedAccess()}))
	for _, tc := range []struct {
		name, tool, args string
		outcome          string
		want             string
	}{
		{
			"long leg", "plan_route_between",
			`{"from":{"lat":1,"lng":2},"to":{"lat":3,"lng":2},"profile_key":"hiking-mountain"}`,
			agent.OutcomeBlocked, `"reason":"leg_too_long"`,
		},
		{
			"direct constraints", "plan_route_between",
			`{"from":{"lat":1,"lng":2},"to":{"lat":1.1,"lng":2},"profile_key":"hiking-mountain","constraints":{"private":60}}`,
			agent.OutcomeFailed, "not supported: constraints",
		},
		{
			"missing segment", "plan_route_between",
			`{"from":{"lat":1,"lng":2},"to":{"lat":1.1,"lng":2},"profile_key":"hiking-mountain"}`,
			agent.OutcomeBlocked, `"reason":"missing_segments"`,
		},
		{
			"missing segment for number pairs", "plan_route",
			`{"waypoints":[[2,1],[2,1.1]],"profile":"hiking-mountain"}`,
			agent.OutcomeBlocked, `"reason":"missing_segments"`,
		},
		{
			"invalid start", "suggest_route_goal",
			`{"start":{"ref":"private"},"profile_key":"x"}`,
			agent.OutcomeFailed, "start has a reference that is unknown or expired",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := runtime.Execute(t.Context(), agent.ToolRuntimeRequest{
				UserID: "user-1", ToolName: tc.tool, Args: json.RawMessage(tc.args),
			}, nil)
			if tc.outcome == agent.OutcomeFailed {
				if text := inputError(t, err); !strings.Contains(text, tc.want) || strings.Contains(text, "private") {
					t.Fatalf("input error %q, want %q", text, tc.want)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.Outcome != tc.outcome || got.ReasonCode != "unavailable" || !strings.Contains(got.Summary, tc.want) || strings.Contains(got.Summary, "/") {
				t.Fatalf("got %+v, want %s with %s", got, tc.outcome, tc.want)
			}
		})
	}
}

func TestPriorActionOnlyReturnsPublicExecutionResult(t *testing.T) {
	completed := time.Date(2026, 1, 1, 8, 0, 0, 0, time.UTC)
	detail := json.RawMessage(`{"caller":"private","error":"private","result":{"id":"original"}}`)
	for status, want := range map[ActionStatus]string{
		ActionStatusExecuted: agent.OutcomeSucceeded, ActionStatusError: agent.OutcomeFailed,
		ActionStatusTimeout: agent.OutcomeFailed, ActionStatusDeclined: agent.OutcomeDeclined,
	} {
		got := priorActionResult("rename_activity", status, detail, &completed)
		if got.Source != agent.SourcePriorAction || got.Outcome != want || !strings.Contains(got.Summary, completed.Format(time.RFC3339)) || strings.Contains(got.Summary, "private") || strings.Contains(got.Summary, "original") != (status == ActionStatusExecuted) {
			t.Errorf("%s: %+v", status, got)
		}
	}
}

func TestPriorDeclinedActionDistinguishesCancellation(t *testing.T) {
	completed := time.Date(2026, 1, 1, 8, 0, 0, 0, time.UTC)
	for _, tc := range []struct{ reason, outcome, code string }{
		{agent.ConfirmSourceCancelled, agent.OutcomeFailed, "cancelled"},
		{"private", agent.OutcomeDeclined, "declined"},
	} {
		detail := actionDetailJSON(CallerContext{Access: agent.Assistant(), RequestID: "private"}, tc.reason, "private", "private")
		got := priorActionResult("rename_activity", ActionStatusDeclined, detail, &completed)
		if got.Source != agent.SourcePriorAction || got.Outcome != tc.outcome || got.ReasonCode != tc.code ||
			got.Summary != `{"completed_at":"2026-01-01T08:00:00Z"}` {
			t.Errorf("%s: %+v", tc.reason, got)
		}
	}
}
