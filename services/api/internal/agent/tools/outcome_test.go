package tools

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/agent"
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
		{"get_agent_service_status", map[string]any{"coverage": map[string]any{"status": "error", "error": "private detail"}}, agent.OutcomeSucceeded},
		{"get_routing_coverage", map[string]any{"profile": map[string]any{"error": "private detail"}}, agent.OutcomeSucceeded},
		{"suggest_route_goal", map[string]any{"status": "coverage_blocked", "coverage": map[string]any{"error": "private detail"}}, agent.OutcomeBlocked},
		{"suggest_route_goal", map[string]any{"status": "unsupported_constraint", "unsupported_constraints": []string{"private detail"}, "blocking_reason": "private detail"}, agent.OutcomeBlocked},
		{"gear_service_events", map[string]any{"error": "private detail"}, agent.OutcomeFailed},
		{"search_photos_by_content", map[string]any{"reason": "not_indexed"}, agent.OutcomeBlocked},
		{"query_weather_at_point_time", map[string]any{"status": "not_found", "detail_status": "no_stored_weather"}, agent.OutcomeSucceeded},
		{"query_weather_at_point_time", map[string]any{"status": "unavailable", "detail_status": "live_weather_unreachable"}, agent.OutcomeFailed},
		{"query_weather_at_point_time", map[string]any{"status": "unavailable", "detail_status": "confirmation_outdated"}, agent.OutcomeBlocked},
		{"geocode_place", map[string]any{"status": "not_found"}, agent.OutcomeSucceeded},
		{"suggest_route_goal", map[string]any{"status": "unexpected"}, agent.OutcomeUnknown},
		{"plan_route_between", map[string]any{"fallback": true}, agent.OutcomeBlocked},
		{"plan_route_between", map[string]any{"fallback": true, "unsupported_constraint": true, "requires_waypoints": true, "suggested_waypoint_count": "private detail"}, agent.OutcomeBlocked},
		{"plan_route_between", map[string]any{"fallback": true, "error": "private detail"}, agent.OutcomeFailed},
		{"suggest_route_goal", map[string]any{"status": "backend_error", "error": "private detail"}, agent.OutcomeFailed},
	} {
		got := completedRead(&Tool{Name: tc.tool}, tc.data)
		if got.Outcome != tc.outcome || strings.Contains(got.Summary, "private detail") {
			t.Errorf("%s: %+v", tc.tool, got)
		}
	}
}

func TestRuntimeRouteObstacles(t *testing.T) {
	t.Setenv("SKADIA_AGENT_MAX_DIRECT_LEG_M", "100000")
	reg := NewRegistry()
	RegisterRouteTools(reg)
	runtime := NewAgentToolRuntime(NewGateway(reg, &Deps{BRouterSegmentsDir: t.TempDir(), Access: grantedAccess()}))
	for _, tc := range []struct {
		name, tool, args string
		want             map[string]any
	}{
		{
			"long leg", "plan_route_between",
			`{"from":{"lat":1,"lng":2},"to":{"lat":3,"lng":2},"profile_key":"hiking"}`,
			map[string]any{"fallback": true, "blocking_reason": "max_direct_leg_exceeded", "long_route_status": "requires_waypoints",
				"requires_waypoints": true, "suggested_waypoint_count": 2, "unsupported_constraint": true},
		},
		{
			"direct constraints", "plan_route_between",
			`{"from":{"lat":1,"lng":2},"to":{"lat":1.1,"lng":2},"profile_key":"hiking","constraints":{"minimum_forest_share":60}}`,
			map[string]any{"fallback": true, "unsupported_constraint": true},
		},
		{
			"missing coverage", "plan_route_between",
			`{"from":{"lat":1,"lng":2},"to":{"lat":1.1,"lng":2},"profile_key":"hiking"}`,
			map[string]any{"fallback": true, "blocking_reason": "missing_brouter_segments"},
		},
		{
			"goal constraints", "suggest_route_goal",
			`{"start":{"lat":1,"lng":2},"elevation_mode":"flat","avoid_feature_refs":["private"]}`,
			map[string]any{"status": "unsupported_constraint", "unsupported_constraints": []string{"elevation_mode", "avoid_feature_refs"}},
		},
		{
			"invalid start", "suggest_route_goal",
			`{"start":{"ref":"private"}}`,
			map[string]any{"fallback": true, "needs_resolution": true},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := runtime.Execute(t.Context(), agent.ToolRuntimeRequest{
				UserID: "user-1", ToolName: tc.tool, Args: json.RawMessage(tc.args),
			}, nil)
			if err != nil {
				t.Fatal(err)
			}
			want := marshalToolResult(tc.want)
			if got.Outcome != agent.OutcomeBlocked || got.ReasonCode != "unavailable" ||
				got.Summary != want || marshalToolResult(got.Result) != want {
				t.Fatalf("got %+v, want blocked with %s", got, want)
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
		got := priorActionResult(status, detail, &completed)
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
		detail := actionDetailJSON(CallerContext{RequestID: "private"}, tc.reason, "private", "private")
		got := priorActionResult(ActionStatusDeclined, detail, &completed)
		if got.Source != agent.SourcePriorAction || got.Outcome != tc.outcome || got.ReasonCode != tc.code ||
			got.Summary != `{"completed_at":"2026-01-01T08:00:00Z"}` {
			t.Errorf("%s: %+v", tc.reason, got)
		}
	}
}
