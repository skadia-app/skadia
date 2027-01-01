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
	case "plan_route", "plan_route_between", "get_routing_coverage", "analyze_route_points", "query_coverage", "get_agent_service_status",
		"list_routing_profiles", "suggest_route_goal", "create_routing_profile_variant":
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
	case "list_routing_profiles":
		return fitRoutingProfiles(obj, try), true
	case "suggest_route_goal":
		return fitRoundTrips(obj, try), true
	case "create_routing_profile_variant":
		return fitCreatedProfile(obj, try), true
	default:
		return fitServiceStatus(obj, try), true
	}
}

// tryRouteBlock keeps the reason with the next step and, if it fits, the
// point or field concerned and what to choose instead.
func tryRouteBlock(obj map[string]any, try func(any) bool) bool {
	full := pickFields(obj, "reason", "next_step", "point", "fields", "suggested_waypoint_count", "profile_limits", "candidates")
	if try(full) {
		return true
	}
	if candidates, ok := obj["candidates"].([]any); ok {
		full["candidates"] = pickRows(candidates, "key", "source")
		if try(full) {
			return true
		}
	}
	return try(pickFields(obj, "reason", "next_step", "point", "fields", "suggested_waypoint_count")) ||
		try(pickFields(obj, "reason", "next_step", "point")) ||
		try(pickFields(obj, "reason", "next_step"))
}

func pickRows(rows []any, keys ...string) []any {
	out := make([]any, 0, len(rows))
	for _, item := range rows {
		if row, ok := item.(map[string]any); ok {
			out = append(out, pickFields(row, keys...))
		}
	}
	return out
}

// fitRoutingProfiles keeps for each profile what it suits and what is still to
// be asked before using it.
func fitRoutingProfiles(obj map[string]any, try func(any) bool) bool {
	rows, _ := obj["profiles"].([]any)
	page := pickFields(obj, "count", "direct_routes")
	page["profiles"] = pickRows(rows, "key", "label", "suited_for", "needs_clarification")
	return len(rows) > 0 && fitCountedRows(page, "profiles", "shown", 1, try) || try(pickFields(obj, "count"))
}

// fitRoundTrips leaves out the lines of the loops, then the request, then
// loops. What a loop misses and that the search was cut off stay with it.
func fitRoundTrips(obj map[string]any, try func(any) bool) bool {
	rows, _ := obj["variants"].([]any)
	rated := []string{"variant", "distance_m", "distance_target_achieved", "ascent_m", "ascent_target_achieved", "substitute"}
	full := maps.Clone(obj)
	full["variants"] = pickRows(rows, append(rated, "loop_quality", "overlap_pct", "descent_m")...)
	full["geometry_omitted"] = true
	if try(full) {
		return true
	}
	page := pickFields(obj, "partial_search", "saveable", "profile_key")
	page["variants"] = pickRows(rows, rated...)
	if len(rows) == 0 {
		return try(pickFields(obj, "count", "partial_search"))
	}
	return fitCountedRows(page, "variants", "shown", 1, try) || try(pickFields(obj, "count", "partial_search"))
}

// fitCreatedProfile keeps which profile was created. A repeated call wraps the
// result.
func fitCreatedProfile(obj map[string]any, try func(any) bool) bool {
	created, repeated := obj["result"].(map[string]any)
	if !repeated {
		created = obj
	}
	fit := func(keys ...string) bool {
		if repeated {
			return try(map[string]any{"result": pickFields(created, keys...)})
		}
		return try(pickFields(created, keys...))
	}
	return fit("profile_key", "name", "active_as_default") || fit("profile_key", "active_as_default") || fit("profile_key")
}

// fitRoutePreview leaves out names and lists, then everything but the measures
// and whether the route can be saved. A token stays whole or goes.
func fitRoutePreview(obj map[string]any, try func(any) bool) bool {
	rest := maps.Clone(obj)
	for key, value := range rest {
		if _, list := value.([]any); list && key != "computed_from_line" || key == "geometry_geojson" || key == "name_hint" {
			delete(rest, key)
		}
	}
	// Results of earlier versions hold the line itself.
	if obj["features"] != nil || obj["geometry_geojson"] != nil {
		rest["geometry_omitted"] = true
	}
	saving := []string{"saveable", "was_saveable", "save_obstacle", "route_preview_token", "route_preview_status"}
	measures := []string{"segment_version_check", "distance_m"}
	return try(rest) ||
		try(pickFields(obj, slices.Concat(measures, saving, []string{"status", "preview", "ascent_m", "descent_m", "computed_from_line", "profile_key", "save_limit", "route_label", "expires_at"})...)) ||
		try(pickFields(obj, slices.Concat(measures, saving, []string{"route_label"})...)) ||
		try(pickFields(obj, slices.Concat(measures, saving)...)) ||
		try(pickFields(obj, saving...)) ||
		try(pickFields(obj, measures...))
}

// describePastRoute keeps a stored answer from promising that the route can
// still be saved. Its token may be used up or expired by now.
func describePastRoute(data map[string]any) {
	if data["saveable"] == true {
		delete(data, "saveable")
		data["was_saveable"] = true
	}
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
	if profile, ok := obj["profile"].(map[string]any); ok && profile["status"] == OutcomeBlocked {
		compact["profile"] = pickFields(profile, "status", "reason", "next_step")
	}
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
		plan, _ := plans[key].(map[string]any)
		switch plan["status"] {
		case OutcomeBlocked:
			return 0
		case "not_applicable":
			return 2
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
		if plan["status"] == OutcomeBlocked || plan["status"] == "not_applicable" && plan["next_step"] != nil {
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
		// Without the blocked kind of planning, the other would seem blocked
		// too. The answer may be shortened again, so the field can be there.
		brief := pickFields(obj, "blocking_reasons", "blocked_planning")
		coverage, _ := obj["coverage"].(map[string]any)
		var blocked []any
		for _, key := range routePlanKeys {
			if plan, _ := coverage[key].(map[string]any); plan["status"] == OutcomeBlocked {
				blocked = append(blocked, key)
			}
		}
		if len(blocked) > 0 {
			brief["blocked_planning"] = blocked
		}
		return try(brief) || try(pickFields(obj, "blocking_reasons"))
	}
	brief := map[string]any{}
	for key, value := range compact {
		if service, ok := value.(map[string]any); ok && service["status"] != nil {
			brief[key] = service["status"]
		}
	}
	return len(brief) > 0 && try(brief)
}
