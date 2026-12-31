package agent

import (
	"cmp"
	"maps"
	"slices"
	"strings"
)

// The routing tools say what blocks a route, what is unchecked and what is
// there. When space is short, the block and the next step stay longest, and a
// positive statement never travels without its restriction: rather nothing.

// fitRouteResult shortens the result of a routing tool. The second value is
// false for every other result.
func fitRouteResult(tool string, status ResultStatus, obj map[string]any, try func(any) bool) (bool, bool) {
	if obj == nil {
		return false, false
	}
	switch tool {
	case "plan_route", "plan_route_between", "get_routing_coverage", "analyze_route_points", "query_coverage", "get_agent_service_status":
	default:
		return false, false
	}
	switch {
	case status.Outcome == OutcomeBlocked:
		return tryRouteBlock(obj, try), true
	case status.Outcome != OutcomeSucceeded:
		return false, false
	}
	switch tool {
	case "plan_route", "plan_route_between":
		return fitRoutePreview(obj, try), true
	case "get_routing_coverage", "analyze_route_points":
		return fitRouteDiagnosis(obj, try), true
	case "query_coverage":
		return try(pickFields(obj, "status", "raw_codes", "unknown_layers", "note")), true
	default:
		return fitServiceStatus(obj, try), true
	}
}

// tryRouteBlock keeps the reason with the next step and, if it fits, the
// point or field concerned.
func tryRouteBlock(obj map[string]any, try func(any) bool) bool {
	return try(pickFields(obj, "reason", "next_step", "point", "fields", "suggested_waypoint_count")) ||
		try(pickFields(obj, "reason", "next_step", "point")) ||
		try(pickFields(obj, "reason", "next_step"))
}

// fitRoutePreview leaves out the geometry, then everything but the measures.
func fitRoutePreview(obj map[string]any, try func(any) bool) bool {
	rest := maps.Clone(obj)
	for key, value := range rest {
		if _, list := value.([]any); list || key == "geometry_geojson" {
			delete(rest, key)
		}
	}
	rest["geometry_omitted"] = true
	return try(rest) ||
		try(pickFields(obj, "preview", "segment_version_check", "distance_m", "ascent_m", "profile_key", "route_preview_token")) ||
		try(pickFields(obj, "preview", "segment_version_check", "distance_m"))
}

func fitRouteDiagnosis(obj map[string]any, try func(any) bool) bool {
	rest := maps.Clone(obj)
	for _, key := range []string{"legs", "coverage_layers", "elevation", "route_graph", "segments", "place_search"} {
		if _, ok := rest[key]; !ok {
			continue
		}
		delete(rest, key)
		if try(rest) {
			return true
		}
	}
	plans := routePlans(obj)
	compact := pickFields(obj, "intent", "status", "reason", "next_step", "long_route_status", "max_leg_m", "suggested_intermediate_point_count")
	maps.Copy(compact, plans)
	if len(compact) == 0 {
		return false
	}
	if len(plans) == 0 {
		return try(compact) || compact["reason"] != nil && try(pickFields(obj, "status", "reason", "next_step"))
	}
	// The intent stays, because the answer may be shortened again.
	brief := pickFields(obj, "intent")
	maps.Copy(brief, plans)
	return try(compact) || try(brief) || fitOnePlan(plans, obj["intent"], try)
}

var routePlanKeys = [...]string{"direct_planning", "goal_planning"}

func routePlans(obj map[string]any) map[string]any {
	plans := map[string]any{}
	for _, key := range routePlanKeys {
		if plan, ok := obj[key].(map[string]any); ok {
			plans[key] = pickFields(plan, "status", "reason", "next_step", "route_guaranteed", "segment_version_check", "leg_lengths")
		}
	}
	return plans
}

// fitOnePlan shows one kind of planning: only the one asked about, otherwise a
// blocked one first.
func fitOnePlan(plans map[string]any, intent any, try func(any) bool) bool {
	rank := func(key string) int {
		if plan, _ := plans[key].(map[string]any); plan["status"] == OutcomeBlocked {
			return 0
		}
		return 1
	}
	keys := slices.SortedFunc(maps.Keys(plans), func(a, b string) int {
		return cmp.Or(cmp.Compare(rank(a), rank(b)), strings.Compare(a, b))
	})
	if asked := routePlanOf(intent); plans[asked] != nil {
		keys = []string{asked}
	}
	for _, key := range keys {
		plan := plans[key].(map[string]any)
		if plan["status"] == OutcomeBlocked {
			plan = pickFields(plan, "reason", "next_step")
		}
		if try(map[string]any{key: plan}) {
			return true
		}
	}
	return false
}

// routePlanOf is the kind of planning a diagnosis was asked about, "" for none
// in particular.
func routePlanOf(intent any) string {
	switch intent {
	case "direct", "direct_route":
		return "direct_planning"
	case "round_trip", "goal", "goal_route":
		return "goal_planning"
	default:
		return ""
	}
}

func fitServiceStatus(obj map[string]any, try func(any) bool) bool {
	compact := pickFields(obj, "blocking_reasons", "recommended_next_step")
	for _, key := range []string{"geocoding", "weather", "routing", "coverage"} {
		service, ok := obj[key].(map[string]any)
		if !ok {
			continue
		}
		row := pickFields(service, "status", "next_action", "reason", "next_step")
		maps.Copy(row, routePlans(service))
		compact[key] = row
	}
	if try(compact) {
		return true
	}
	reasons, _ := obj["blocking_reasons"].([]any)
	if len(reasons) > 0 {
		return try(pickFields(obj, "blocking_reasons"))
	}
	brief := map[string]any{}
	for key, value := range compact {
		if service, ok := value.(map[string]any); ok && service["status"] != nil {
			brief[key] = service["status"]
		}
	}
	return len(brief) > 0 && try(brief)
}
