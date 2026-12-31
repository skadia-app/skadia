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
		{"raw codes", "query_coverage", OutcomeSucceeded, map[string]any{"status": "partial", "raw_codes": map[string]any{"forest": 0}, "unknown_layers": []any{"noise"}, "note": "raw codes; 0 does not prove absence", "layers": []any{long}}, map[int][]string{
			500: {`"forest":0`, `"unknown_layers":["noise"]`, "does not prove"},
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newProjection(tc.tool, marshalReplay(tc.data), ResultStatus{Outcome: tc.outcome})
			for _, budget := range []int{500, 200} {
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
				if strings.Contains(raw, "synthetic detail") || !p.DetailsLimited {
					t.Errorf("budget %d: %s, want the details left out and marked", budget, raw)
				}
				if strings.Contains(raw, `"available"`) && !strings.Contains(raw, "missing_route_graph") && tc.data["intent"] != "direct" {
					t.Errorf("budget %d: %s praises one kind of planning without the block", budget, raw)
				}
				if strings.Contains(raw, `"forest":0`) && !strings.Contains(raw, "unknown_layers") {
					t.Errorf("budget %d: %s hides the gaps", budget, raw)
				}
			}
		})
	}
}
