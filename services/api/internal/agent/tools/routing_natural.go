package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
)

type suggestRouteGoalArgs struct {
	Start              routePoint     `json:"start"`
	End                *routePoint    `json:"end,omitempty"`
	RoundTrip          *bool          `json:"round_trip,omitempty"`
	TargetDistanceM    *float64       `json:"target_distance_m,omitempty"`
	TargetAscentM      *float64       `json:"target_ascent_m,omitempty"`
	AscentTolerancePct *float64       `json:"ascent_tolerance_pct,omitempty"`
	ElevationMode      string         `json:"elevation_mode,omitempty"`
	SportQuery         string         `json:"sport_query,omitempty"`
	ProfileKey         string         `json:"profile_key,omitempty"`
	Preferences        map[string]any `json:"preferences,omitempty"`
	Difficulty         map[string]any `json:"difficulty,omitempty"`
	AlongFeatureRefs   []string       `json:"along_feature_refs,omitempty"`
	AvoidFeatureRefs   []string       `json:"avoid_feature_refs,omitempty"`
	NearFeatureRefs    []string       `json:"near_feature_refs,omitempty"`
	TargetFeatureRefs  []string       `json:"target_feature_refs,omitempty"`
	LandscapePrefs     map[string]any `json:"landscape_prefs,omitempty"`
	SurfaceTendency    string         `json:"surface_tendency,omitempty"`
	Modifiers          map[string]any `json:"modifiers,omitempty"`
	MaxVariants        *int           `json:"max_variants,omitempty"`
}

func ResolveRoutePlaceTool() *Tool {
	return &Tool{
		Name:        "resolve_route_place",
		Description: "Resolve a named place, street, or POI from Skadia's imported map data into candidate route points. Use before asking the user for coordinates. A candidate with orientation_only is one point on a street or area: ask for an access point before planning.",
		InputSchema: json.RawMessage(`{"type":"object","required":["query"],"properties":{"query":{"type":"string","minLength":2},"kind":{"type":"string","enum":["all","place","street","poi"]},"near":{"type":"object","properties":{"ref":{"type":"string"},"lat":{"type":"number"},"lng":{"type":"number"}},"additionalProperties":false},"bbox":{"type":"object","required":["min_lat","min_lng","max_lat","max_lng"],"properties":{"min_lat":{"type":"number"},"min_lng":{"type":"number"},"max_lat":{"type":"number"},"max_lng":{"type":"number"}},"additionalProperties":false},"limit":{"type":"integer","minimum":1,"maximum":20}},"additionalProperties":false}`),
		Permission:  PermissionRead,
		IsUserOwned: false,
		ExecuteRead: executeResolveRoutePlace,
		RequiredCapabilities: []string{
			capabilities.KeyLocalPOISearch,
		},
	}
}

func ResolveUserLocationTool() *Tool {
	return &Tool{
		Name:        "resolve_user_location",
		Description: "Resolve the current user's saved location tags into route-point refs with coordinates. Only user-owned location tags are returned.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"},"category":{"type":"string"},"near":{"type":"object","properties":{"lat":{"type":"number"},"lng":{"type":"number"},"ref":{"type":"string"}},"additionalProperties":false},"limit":{"type":"integer","minimum":1,"maximum":20}},"additionalProperties":false}`),
		Permission:  PermissionRead,
		IsUserOwned: true,
		ExecuteRead: executeResolveUserLocation,
	}
}

func ResolveRouteFeatureTool() *Tool {
	return &Tool{
		Name:        "resolve_route_feature",
		Description: "Find a summit, pass, signed trail or point of interest in the imported map data by name. A trail is a line: its point only shows where it lies, ask for an access point before planning. Lakes, rivers and forests cannot be searched.",
		InputSchema: json.RawMessage(`{"type":"object","required":["query"],"properties":{"query":{"type":"string","minLength":2},"feature_kind":{"type":"string","enum":["all","summit","pass","trail","poi"]},"near":{"type":"object","properties":{"ref":{"type":"string"},"lat":{"type":"number"},"lng":{"type":"number"}},"additionalProperties":false},"bbox":{"type":"object","required":["min_lat","min_lng","max_lat","max_lng"],"properties":{"min_lat":{"type":"number"},"min_lng":{"type":"number"},"max_lat":{"type":"number"},"max_lng":{"type":"number"}},"additionalProperties":false},"limit":{"type":"integer","minimum":1,"maximum":20}},"additionalProperties":false}`),
		Permission:  PermissionRead,
		IsUserOwned: false,
		ExecuteRead: executeResolveRouteFeature,
		RequiredCapabilities: []string{
			capabilities.KeyLocalPOISearch,
		},
	}
}

func GetRoutingCoverageTool() *Tool {
	return &Tool{
		Name:             "get_routing_coverage",
		Description:      "Check which local map and routing data lies under route points or a bbox. Use before promising a route. Give either points and refs (at most 25) or a bbox. Data in place does not guarantee a route.",
		InputSchema:      json.RawMessage(`{"type":"object","properties":{"place_refs":{"type":"array","maxItems":25,"items":{"type":"string"}},"feature_refs":{"type":"array","maxItems":25,"items":{"type":"string"}},"points":{"type":"array","maxItems":25,"items":{"type":"object","properties":{"ref":{"type":"string"},"lat":{"type":"number"},"lng":{"type":"number"}},"additionalProperties":false}},"bbox":{"type":"object","required":["min_lat","min_lng","max_lat","max_lng"],"properties":{"min_lat":{"type":"number"},"min_lng":{"type":"number"},"max_lat":{"type":"number"},"max_lng":{"type":"number"}},"additionalProperties":false},"profile_key":{"type":"string"},"intent":{"type":"string","enum":["resolve_only","direct","round_trip","goal","diagnostics"]}},"additionalProperties":false}`),
		Permission:       PermissionRead,
		RateLimitPerHour: 120,
		Timeout:          5 * time.Second,
		IsUserOwned:      false,
		ExecuteRead:      executeGetRoutingCoverage,
		RequiredCapabilities: []string{
			capabilities.KeyCoverage,
		},
	}
}

func AnalyzeRoutePointsTool() *Tool {
	return &Tool{
		Name:             "analyze_route_points",
		Description:      "Measure the straight-line legs between 2 to 25 points and tell where waypoints are needed. Intents direct_route and goal_route also check the local routing data.",
		InputSchema:      json.RawMessage(`{"type":"object","required":["points"],"properties":{"points":{"type":"array","minItems":2,"maxItems":25,"items":{"type":"object","properties":{"ref":{"type":"string"},"lat":{"type":"number"},"lng":{"type":"number"}},"additionalProperties":false}},"intent":{"type":"string","enum":["distance_only","direct_route","goal_route"]}},"additionalProperties":false}`),
		Permission:       PermissionRead,
		RateLimitPerHour: 120,
		Timeout:          5 * time.Second,
		IsUserOwned:      true,
		ExecuteRead:      executeAnalyzeRoutePoints,
	}
}

func GetAgentServiceStatusTool() *Tool {
	return &Tool{
		Name:             "get_agent_service_status",
		Description:      "Return cheap status for agent geocoding, weather, routing, coverage, long-distance policy, and difficulty support before promising route work.",
		InputSchema:      json.RawMessage(`{"type":"object","properties":{"services":{"type":"array","items":{"type":"string","enum":["geocoding","weather","routing","coverage"]}},"points":{"type":"array","maxItems":25,"items":{"type":"object","properties":{"ref":{"type":"string"},"lat":{"type":"number"},"lng":{"type":"number"}},"additionalProperties":false}},"bbox":{"type":"object","required":["min_lat","min_lng","max_lat","max_lng"],"properties":{"min_lat":{"type":"number"},"min_lng":{"type":"number"},"max_lat":{"type":"number"},"max_lng":{"type":"number"}},"additionalProperties":false},"profile_key":{"type":"string"}},"additionalProperties":false}`),
		Permission:       PermissionRead,
		RateLimitPerHour: 120,
		Timeout:          5 * time.Second,
		IsUserOwned:      true,
		Capability:       &ToolCapability{Area: "routing", PlannerSelectable: true},
		ExecuteRead:      executeGetAgentServiceStatus,
	}
}

func PlanRouteBetweenTool() *Tool {
	return &Tool{
		Name:        "plan_route_between",
		Description: "Preview an A-to-B route using resolver refs or named lat/lng objects. The profile_key must come from list_routing_profiles.",
		InputSchema: json.RawMessage(`{"type":"object","required":["from","to","profile_key"],"properties":{"from":{"type":"object","properties":{"ref":{"type":"string"},"lat":{"type":"number"},"lng":{"type":"number"}},"additionalProperties":false},"to":{"type":"object","properties":{"ref":{"type":"string"},"lat":{"type":"number"},"lng":{"type":"number"}},"additionalProperties":false},"via":{"type":"array","maxItems":23,"items":{"type":"object","properties":{"ref":{"type":"string"},"lat":{"type":"number"},"lng":{"type":"number"}},"additionalProperties":false}},"profile_key":{"type":"string"},"profile_params":{"type":"object","additionalProperties":{"type":["string","number","boolean"]}},"name_hint":{"type":"string"}},"additionalProperties":false}`),
		Permission:  PermissionRead,
		IsUserOwned: false,
		ExecuteRead: executePlanRouteBetween,
		RequiredCapabilities: []string{
			capabilities.KeyRouting,
		},
	}
}

func SuggestRouteGoalTool() *Tool {
	return &Tool{
		Name:             "suggest_route_goal",
		Description:      "Explain whether Skadia can suggest a goal-based or round-trip route from a start point. Returns structured unsupported details when route-suggestion coverage is missing.",
		InputSchema:      json.RawMessage(`{"type":"object","required":["start"],"properties":{"start":{"type":"object","properties":{"ref":{"type":"string"},"lat":{"type":"number"},"lng":{"type":"number"}},"additionalProperties":false},"end":{"type":"object","properties":{"ref":{"type":"string"},"lat":{"type":"number"},"lng":{"type":"number"}},"additionalProperties":false},"round_trip":{"type":"boolean"},"target_distance_m":{"type":"number","minimum":1},"target_ascent_m":{"type":"number","minimum":0},"ascent_tolerance_pct":{"type":"number","minimum":0},"elevation_mode":{"type":"string","enum":["flat","moderate","climby","avoid_steep","custom"]},"sport_query":{"type":"string"},"profile_key":{"type":"string"},"preferences":{"type":"object"},"difficulty":{"type":"object","properties":{"max_sac_scale":{"oneOf":[{"type":"string","enum":["T1","T2","T3","T4","T5","T6"]},{"type":"integer","minimum":0,"maximum":6}]},"max_mtb_scale":{"oneOf":[{"type":"string","enum":["S0","S1","S2","S3","S4","S5"]},{"type":"integer","minimum":0,"maximum":5}]},"max_via_ferrata":{"oneOf":[{"type":"string","enum":["K1","K2","K3","K4","K5","K6"]},{"type":"integer","minimum":1,"maximum":6}]},"climbing_grade":{"type":"string"},"difficulty_intent":{"type":"string","enum":["avoid","allow","seek"]}},"additionalProperties":false},"target_feature_refs":{"type":"array","items":{"type":"string"}},"near_feature_refs":{"type":"array","items":{"type":"string"}},"along_feature_refs":{"type":"array","items":{"type":"string"}},"avoid_feature_refs":{"type":"array","items":{"type":"string"}},"landscape_prefs":{"type":"object"},"surface_tendency":{"type":"string"},"modifiers":{"type":"object"},"max_variants":{"type":"integer","minimum":1,"maximum":10}},"additionalProperties":false}`),
		Permission:       PermissionRead,
		RateLimitPerHour: 30,
		Timeout:          75 * time.Second,
		IsUserOwned:      false,
		ExecuteRead:      executeSuggestRouteGoal,
		RequiredCapabilities: []string{
			capabilities.KeyRouteSuggestion,
		},
	}
}

func executeSuggestRouteGoal(ctx context.Context, deps *Deps, userID string, raw json.RawMessage) (any, error) {
	if rawHasJSONKey(raw, "target_duration_min") {
		return map[string]any{
			"status":                  "unsupported_constraint",
			"unsupported_constraints": []string{"target_duration_min"},
			"unsupported_reason":      "duration is not a supported route-planning input; use distance, ascent, difficulty, route type, or profile constraints",
			"clarification_question":  "Which distance, ascent, difficulty or profile should the route have?",
			"variants":                []any{},
			"applied_constraints":     []string{},
			"post_validation":         map[string]any{"status": "not_run"},
		}, nil
	}
	var args suggestRouteGoalArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, fmt.Errorf("decode suggest_route_goal args: %w", err)
	}
	points, err := resolveNamedRoutePoints(ctx, []namedRoutePoint{{field: "start", point: args.Start}}, userID)
	if err != nil {
		return nil, err
	}
	start := points[0]
	unsupported := suggestRouteGoalUnsupportedConstraints(args)
	status := "unsupported_backend_path"
	if len(unsupported) > 0 {
		status = "unsupported_constraint"
	}
	if status == "unsupported_constraint" || deps == nil || deps.RouteGoalSuggester == nil {
		return map[string]any{
			"start":                   routeLegPoint(start),
			"profile_key":             args.ProfileKey,
			"round_trip":              valueOrDefaultBool(args.RoundTrip, true),
			"target_distance_m":       args.TargetDistanceM,
			"target_ascent_m":         args.TargetAscentM,
			"status":                  status,
			"unsupported_constraints": unsupported,
			"applied_constraints":     []string{},
			"unsupported_reason":      suggestRouteGoalUnsupportedReason(status),
			"variants":                []any{},
			"coverage":                map[string]any{"status": "not_checked"},
			"post_validation":         map[string]any{"status": "not_run"},
		}, nil
	}
	block, err := goalBlock(ctx, deps, points, []routeBBox{pointsFrame(points...)})
	if err != nil {
		return nil, err
	}
	if block != nil {
		return block.result(), nil
	}
	req, err := buildRouteGoalSuggestionRequest(ctx, deps, userID, start, args)
	if err != nil {
		return nil, err
	}
	resp, err := deps.RouteGoalSuggester(ctx, userID, req)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"start":                   routeLegPoint(start),
		"profile_key":             args.ProfileKey,
		"round_trip":              req.RoundTrip,
		"target_distance_m":       args.TargetDistanceM,
		"target_ascent_m":         args.TargetAscentM,
		"status":                  "ok",
		"unsupported_constraints": unsupported,
		"applied_constraints":     routeGoalAppliedConstraints(req),
		"saveable":                false,
		"save_note":               "goal suggestions are read-only previews here; saving a route requires a separate route save action",
		"variants":                resp.Variants,
		"coverage":                map[string]any{"available": resp.CoverageAvailable, "partial_search": resp.PartialSearch},
		"post_validation":         map[string]any{"status": "backend_validated"},
	}, nil
}

func routeResolverConfidence(similarity, distanceM float64) string {
	if similarity >= 0.8 && (distanceM == 0 || distanceM < 5000) {
		return "high"
	}
	if similarity >= 0.45 {
		return "medium"
	}
	return "low"
}

func notFoundReason(count int, reason string) any {
	if count > 0 {
		return nil
	}
	return reason
}

func defaultString(value, fallback string) string {
	if strings.TrimSpace(value) == "" {
		return fallback
	}
	return value
}

func valueOrDefaultBool(value *bool, fallback bool) bool {
	if value == nil {
		return fallback
	}
	return *value
}
