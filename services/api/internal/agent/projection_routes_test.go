package agent

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// Small budgets keep the block with its next step, and what was found only
// together with its restriction. The shorter replay starts from the shorter
// answer.
func TestRouteResultsAtSmallBudgets(t *testing.T) {
	long := strings.Repeat("synthetic detail ", 200)
	cells := map[string]any{"status": "missing", "count": 60, "examples": []any{long}}
	free := map[string]any{"status": "available", "route_guaranteed": false, "segment_version_check": "open"}
	blockedPlan := map[string]any{"status": "blocked", "reason": "missing_route_graph", "next_step": "ask_admin_for_map_data", "missing": cells}
	block := map[string]any{"status": "blocked", "reason": "orientation_point", "next_step": "ask_for_an_access_point", "point": 3, "fields": []any{long}}
	preview := map[string]any{"preview": true, "segment_version_check": "open", "distance_m": 1200.5, "ascent_m": 34, "features": []any{long}, "resolved_points": []any{long}, "profile_key": "synthetic", "name_hint": long}
	const token = "00000000-0000-4000-8000-0000000000aa"
	saveable := map[string]any{"status": "calculated", "segment_version_check": "open", "profile_key": "synthetic", "routing_profile": long, "routing_engine": "synthetic", "waypoint_count": 25, "line_point_count": 1999, "distance_m": 199999.9, "ascent_m": 1234.5, "descent_m": 1234.5, "computed_from_line": []any{"ascent_m", "descent_m"}, "start_offset_m": 12.3, "saveable": true, "route_label": "K47", "route_preview_token": token, "expires_at": "2026-05-01T08:30:00Z", "resolved_points": []any{long}, "name_hint": long}
	tooLong := map[string]any{"status": "calculated", "segment_version_check": "open", "profile_key": "synthetic", "routing_profile": long, "distance_m": 234567.8, "ascent_m": 1234.5, "descent_m": 1234.5, "saveable": false, "save_obstacle": "route_too_long", "save_limit": map[string]any{"length_m": 234000, "max_length_m": 200000}, "resolved_points": []any{long}}
	const profileKey = "00000000-0000-4000-8000-000000000001"
	profiles := []any{
		map[string]any{"key": profileKey, "label": "Sample", "suited_for": []any{"round_trip"}, "needs_clarification": []any{"is_electric"}, "own_values": long},
		map[string]any{"key": "hiking-mountain", "label": "hiking-mountain", "suited_for": []any{"direct"}, "profile_params": []any{long}},
	}
	loop := map[string]any{"variant": 1, "distance_m": 14321, "distance_target_achieved": false, "ascent_m": 640, "ascent_target_achieved": true, "substitute": "out_and_back", "geojson": long}
	loops := map[string]any{"status": "ok", "start": long, "applied": map[string]any{"target_distance_m": 10000}, "variants": []any{loop, loop}, "count": 2, "partial_search": true, "saveable": false, "profile_key": profileKey}
	created := map[string]any{"status": "ok", "profile_key": profileKey, "name": "Sample", "changes": []any{long}, "active_as_default": false}
	for _, tc := range []struct {
		name, tool, outcome string
		data                map[string]any
		want                map[int][]string
		absent              []string
	}{
		{"block", "plan_route", OutcomeBlocked, block, map[int][]string{
			500: {`"reason":"orientation_point"`, `"next_step":"ask_for_an_access_point"`, `"point":3`},
			200: {`"reason":"orientation_point"`, `"next_step":"ask_for_an_access_point"`},
		}, nil},
		{"preview", "plan_route_between", OutcomeSucceeded, preview, map[int][]string{
			500: {`"preview":true`, `"segment_version_check":"open"`, `"distance_m":1200.5`, `"details_limited":true`},
			200: {`"preview":true`, `"segment_version_check":"open"`, `"distance_m":1200.5`, `"details_limited":true`},
		}, nil},
		{"route", "plan_route_between", OutcomeSucceeded, saveable, map[int][]string{
			500: {`"distance_m":199999.9`, `"saveable":true`, `"route_preview_token":"` + token + `"`, `"route_label":"K47"`, `"expires_at"`, `"computed_from_line"`, `"details_limited":true`},
			200: {`"saveable":true`, `"route_preview_token":"` + token + `"`, `"details_limited":true`},
		}, nil},
		{"route that is too long", "plan_route", OutcomeSucceeded, tooLong, map[int][]string{
			500: {`"distance_m":234567.8`, `"saveable":false`, `"save_obstacle":"route_too_long"`, `"max_length_m":200000`},
			200: {`"saveable":false`, `"save_obstacle":"route_too_long"`},
		}, nil},
		{"diagnosis", "get_routing_coverage", OutcomeSucceeded, map[string]any{"segments": cells, "route_graph": cells, "elevation": cells, "coverage_layers": cells, "place_search": cells, "legs": []any{long}, "direct_planning": free, "goal_planning": blockedPlan}, map[int][]string{
			500: {`"reason":"missing_route_graph"`, `"next_step":"ask_admin_for_map_data"`, `"route_guaranteed":false`},
			200: {`"reason":"missing_route_graph"`, `"next_step":"ask_admin_for_map_data"`},
		}, nil},
		{"diagnosis of a direct route", "get_routing_coverage", OutcomeSucceeded, map[string]any{"intent": "direct", "segments": cells, "direct_planning": free, "goal_planning": blockedPlan}, map[int][]string{
			500: {`"direct_planning":{`, `"route_guaranteed":false`, `"segment_version_check":"open"`},
		}, []string{`"data":{"goal_planning"`}},
		{"diagnosis without a place", "get_routing_coverage", OutcomeSucceeded, map[string]any{"intent": long, "status": "not_checked", "reason": "no_points_or_bbox", "next_step": "give_points_or_a_bbox"}, map[int][]string{
			500: {`"reason":"no_points_or_bbox"`, `"next_step":"give_points_or_a_bbox"`},
			200: {`"reason":"no_points_or_bbox"`, `"next_step":"give_points_or_a_bbox"`},
		}, []string{`"data":{}`}},
		{"diagnosis with a direct profile", "get_routing_coverage", OutcomeSucceeded, map[string]any{"intent": "diagnostics", "segments": cells, "direct_planning": free, "goal_planning": map[string]any{"status": "not_applicable", "reason": "profile_not_for_round_trip", "detail": long}}, map[int][]string{
			330: {`"direct_planning":{`, `"route_guaranteed":false`},
		}, []string{`"data":{"goal_planning"`}},
		{"unknown profile without a place", "get_routing_coverage", OutcomeSucceeded, map[string]any{"intent": "diagnostics", "status": "not_checked", "reason": "no_points_or_bbox", "next_step": "give_points_or_a_bbox", "profile": map[string]any{"status": "blocked", "reason": "unknown_profile", "next_step": "choose_from_list_routing_profiles", "detail": long}}, map[int][]string{
			500: {`"reason":"unknown_profile"`, `"next_step":"choose_from_list_routing_profiles"`, `"reason":"no_points_or_bbox"`},
			200: {`"reason":"no_points_or_bbox"`},
		}, []string{`"data":{}`}},
		{"diagnosis with an unsuited profile", "get_routing_coverage", OutcomeSucceeded, map[string]any{"intent": "round_trip", "segments": cells, "direct_planning": free, "goal_planning": map[string]any{"status": "not_applicable", "reason": "profile_not_for_round_trip", "next_step": "ask_for_one_of_the_candidates", "candidates": []any{long}}}, map[int][]string{
			500: {`"reason":"profile_not_for_round_trip"`, `"next_step":"ask_for_one_of_the_candidates"`},
			200: {`"reason":"profile_not_for_round_trip"`, `"next_step":"ask_for_one_of_the_candidates"`},
		}, nil},
		{"service status with a block", "get_agent_service_status", OutcomeSucceeded, map[string]any{"blocking_reasons": []any{"missing_segments"}, "recommended_next_step": "read coverage before promising a route; blocked: direct_planning", "weather": map[string]any{"status": "ok", "detail": long}, "coverage": map[string]any{"segments": cells, "direct_planning": map[string]any{"status": "blocked", "reason": "missing_segments", "next_step": "ask_admin_for_map_data", "missing": cells}, "goal_planning": map[string]any{"status": "data_present", "route_guaranteed": false}}}, map[int][]string{
			500: {`"blocking_reasons":["missing_segments"]`, `blocked: direct_planning"`},
			200: {`"blocking_reasons":["missing_segments"]`, `"blocked_planning":["direct_planning"]`},
		}, nil},
		{"raw codes", "query_coverage", OutcomeSucceeded, map[string]any{"status": "partial", "raw_codes": map[string]any{"forest": 0}, "unknown_layers": []any{"noise"}, "note": "raw codes; 0 does not prove absence", "layers": []any{long}}, map[int][]string{
			500: {`"forest":0`, `"unknown_layers":["noise"]`, "does not prove"},
		}, nil},
		{"profile choice", "suggest_route_goal", OutcomeBlocked, map[string]any{"status": "blocked", "reason": "ambiguous_profile", "next_step": "ask_which_profile_key", "candidates": []any{
			map[string]any{"key": profileKey, "source": "user", "label": long}, map[string]any{"key": "hiking-mountain", "source": "filesystem", "label": long},
		}}, map[int][]string{
			500: {`"reason":"ambiguous_profile"`, `"key":"` + profileKey + `","source":"user"`, `"key":"hiking-mountain"`},
			200: {`"reason":"ambiguous_profile"`, `"next_step":"ask_which_profile_key"`},
		}, nil},
		{"profiles", "list_routing_profiles", OutcomeSucceeded, map[string]any{"profiles": profiles, "count": 2}, map[int][]string{
			500: {`"key":"` + profileKey + `"`, `"needs_clarification":["is_electric"]`, `"suited_for":["round_trip"]`, `"suited_for":["direct"]`, `"count":2`, `"shown":2`},
			330: {`"key":"` + profileKey + `"`, `"count":2`, `"shown":1`},
			200: {`"data":{"count":2}`},
		}, []string{`"profiles":[]`}},
		{"round trips", "suggest_route_goal", OutcomeSucceeded, loops, map[int][]string{
			500: {`"distance_m":14321`, `"distance_target_achieved":false`, `"substitute":"out_and_back"`, `"partial_search":true`, `"saveable":false`},
			200: {`"partial_search":true`},
		}, []string{`"variants":[]`}},
		{"new profile", "create_routing_profile_variant", OutcomeSucceeded, created, map[int][]string{
			500: {`"profile_key":"` + profileKey + `"`, `"active_as_default":false`},
			200: {`"profile_key":"` + profileKey + `"`},
		}, nil},
		{"new profile again", "create_routing_profile_variant", OutcomeSucceeded, map[string]any{"completed_at": "2026-01-02T03:04:05Z", "result": created}, map[int][]string{
			500: {`"profile_key":"` + profileKey + `"`},
			200: {`"result":{`, `"profile_key":"` + profileKey + `"`},
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newProjection(tc.tool, marshalReplay(tc.data), ResultStatus{Outcome: tc.outcome})
			for _, budget := range []int{500, 330, 200} {
				p = p.fitBudget(tc.tool, budget)
				raw := marshalReplay(p)
				if n := utf8.RuneCountInString(raw); n > budget {
					t.Fatalf("budget %d: %d characters: %s", budget, n, raw)
				}
				for _, want := range tc.want[budget] {
					if !strings.Contains(raw, want) {
						t.Errorf("budget %d: %s lacks %s", budget, raw, want)
					}
				}
				for _, absent := range tc.absent {
					if strings.Contains(raw, absent) {
						t.Errorf("budget %d: %s must not say %s", budget, raw, absent)
					}
				}
				if strings.Contains(raw, "synthetic detail") || !p.DetailsLimited {
					t.Errorf("budget %d: %s, want the details left out and marked", budget, raw)
				}
				if strings.Contains(raw, `"available"`) && !strings.Contains(raw, "missing_route_graph") && tc.data["intent"] == nil {
					t.Errorf("budget %d: %s praises one kind of planning without the block", budget, raw)
				}
				if strings.Contains(raw, `"forest":0`) && !strings.Contains(raw, "unknown_layers") {
					t.Errorf("budget %d: %s hides the gaps", budget, raw)
				}
			}
		})
	}
}

// A stored answer keeps its token and the reason why a route could not be
// saved, but promises nothing about today.
func TestPastRouteIsNotCalledSaveable(t *testing.T) {
	for _, tc := range []struct{ data, reason, want string }{
		{`{"distance_m":1200,"saveable":true,"route_preview_token":"00000000-0000-4000-8000-0000000000aa"}`, "", `"route_preview_token":"00000000-0000-4000-8000-0000000000aa","was_saveable":true`},
		{`{"distance_m":1200,"saveable":false,"save_obstacle":"route_too_long"}`, "route_too_long", `"reason_code":"route_too_long"`},
	} {
		stored := marshalReplay(newProjection("plan_route", tc.data, ResultStatus{Outcome: OutcomeSucceeded, ReasonCode: tc.reason}))
		got := marshalReplay(historicalProjection(HistoryToolCall{Tool: "plan_route", Result: stored, Structured: true}))
		if !strings.Contains(got, tc.want) || strings.Contains(got, `"saveable":true`) {
			t.Errorf("replayed as %s", got)
		}
	}
}
