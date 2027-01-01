package tools

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/capabilities"
)

func ResolveRoutePlaceTool() *Tool {
	return &Tool{
		Name:        "resolve_route_place",
		Group:       GroupRouting,
		Rights:      rightsIn(agent.ScopePublic),
		ForeignText: ForeignTextExternal,
		Input:       explained,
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
		Name:                "resolve_user_location",
		Group:               GroupRouting,
		Rights:              rightsIn(agent.ScopeRoutes),
		ForeignText:         ForeignTextNone,
		Input:               explained,
		Description:         "Resolve the current user's saved location tags into route-point refs with coordinates. Only user-owned location tags are returned.",
		ExternalDescription: "Find the current user's saved location tags with their coordinates, which can be used directly as route points. Only user-owned location tags are returned.",
		InputSchema:         json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"},"category":{"type":"string"},"near":{"type":"object","properties":{"lat":{"type":"number"},"lng":{"type":"number"},"ref":{"type":"string"}},"additionalProperties":false},"limit":{"type":"integer","minimum":1,"maximum":20}},"additionalProperties":false}`),
		Permission:          PermissionRead,
		IsUserOwned:         true,
		ExecuteRead:         executeResolveUserLocation,
	}
}

func ResolveRouteFeatureTool() *Tool {
	return &Tool{
		Name:        "resolve_route_feature",
		Group:       GroupRouting,
		Rights:      rightsIn(agent.ScopePublic),
		ForeignText: ForeignTextExternal,
		Input:       InputHelp{Explain: true, Correct: correctRouteFeature},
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
		Name:   "get_routing_coverage",
		Group:  GroupRouting,
		Rights: rightsIn(agent.ScopePublic),
		// Its points can come from map data or external geocoding.
		ForeignText:         ForeignTextExternal,
		Input:               explained,
		Description:         "Check which local map and routing data lies under route points or a bbox. Use before promising a route. Give either points and refs (at most 25) or a bbox. Data in place does not guarantee a route.",
		ExternalDescription: "Check which local map and routing data lies under route points or a bbox. Use before promising a route. Give either points with lat and lng (at most 25) or a bbox. Data in place does not guarantee a route.",
		InputSchema:         json.RawMessage(`{"type":"object","properties":{"place_refs":{"type":"array","maxItems":25,"items":{"type":"string"}},"feature_refs":{"type":"array","maxItems":25,"items":{"type":"string"}},"points":{"type":"array","maxItems":25,"items":{"type":"object","properties":{"ref":{"type":"string"},"lat":{"type":"number"},"lng":{"type":"number"}},"additionalProperties":false}},"bbox":{"type":"object","required":["min_lat","min_lng","max_lat","max_lng"],"properties":{"min_lat":{"type":"number"},"min_lng":{"type":"number"},"max_lat":{"type":"number"},"max_lng":{"type":"number"}},"additionalProperties":false},"profile_key":{"type":"string"},"intent":{"type":"string","enum":["resolve_only","direct","round_trip","goal","diagnostics"]}},"additionalProperties":false}`),
		Permission:          PermissionRead,
		RateLimitPerHour:    120,
		Timeout:             5 * time.Second,
		IsUserOwned:         false,
		ExecuteRead:         executeGetRoutingCoverage,
		RequiredCapabilities: []string{
			capabilities.KeyCoverage,
		},
	}
}

func AnalyzeRoutePointsTool() *Tool {
	return &Tool{
		Name:  "analyze_route_points",
		Group: GroupRouting,
		// Planning reads the user's own routing profiles.
		Rights: rightsIn(agent.ScopePlanning),
		// Echoes resolved place names.
		ForeignText:      ForeignTextExternal,
		Requires:         []string{"get_agent_service_status", "resolve_route_place"},
		Input:            explained,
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
		Name:   "get_agent_service_status",
		Group:  GroupRouting,
		Rights: rightsIn(agent.ScopePublic),
		// The points of its coverage part can come from map data or external
		// geocoding; ForeignTextFor narrows calls without resolver refs.
		ForeignText:      ForeignTextExternal,
		ForeignTextFor:   agentServiceStatusForeignText,
		Input:            explained,
		Description:      "Return cheap status for agent geocoding, weather, routing, coverage, long-distance policy, and difficulty support before promising route work.",
		InputSchema:      json.RawMessage(`{"type":"object","properties":{"services":{"type":"array","items":{"type":"string","enum":["geocoding","weather","routing","coverage"]}},"points":{"type":"array","maxItems":25,"items":{"type":"object","properties":{"ref":{"type":"string"},"lat":{"type":"number"},"lng":{"type":"number"}},"additionalProperties":false}},"bbox":{"type":"object","required":["min_lat","min_lng","max_lat","max_lng"],"properties":{"min_lat":{"type":"number"},"min_lng":{"type":"number"},"max_lat":{"type":"number"},"max_lng":{"type":"number"}},"additionalProperties":false},"profile_key":{"type":"string"}},"additionalProperties":false}`),
		Permission:       PermissionRead,
		RateLimitPerHour: 120,
		Timeout:          5 * time.Second,
		IsUserOwned:      true,
		ExecuteRead:      executeGetAgentServiceStatus,
	}
}

func PlanRouteBetweenTool() *Tool {
	return &Tool{
		Name:        "plan_route_between",
		Group:       GroupRouting,
		Rights:      rightsIn(agent.ScopePlanning),
		ForeignText: ForeignTextExternal,
		// Service status, place resolution, coverage and profiles come before planning.
		Requires:            []string{"get_agent_service_status", "resolve_route_place", "get_routing_coverage", "list_routing_profiles"},
		Preview:             true,
		Input:               InputHelp{Explain: true, Correct: retiredInputs("constraints")},
		Description:         "Preview an A-to-B route using resolver refs or named lat/lng objects. The profile_key must come from list_routing_profiles. The answer has the measures, whether the route can be saved, or why not, and a route_label that tells routes apart.",
		ExternalDescription: "Calculate an A-to-B route between points given with lat and lng. Take the coordinates of a place search only from a match with route_point lat_lng; for any other ask for an access point. The profile_key must come from list_routing_profiles. The answer has the measures and the line as GeoJSON geometry. The route is not stored and cannot be saved through this access.",
		InputSchema:         json.RawMessage(`{"type":"object","required":["from","to","profile_key"],"properties":{"from":{"type":"object","properties":{"ref":{"type":"string"},"lat":{"type":"number"},"lng":{"type":"number"}},"additionalProperties":false},"to":{"type":"object","properties":{"ref":{"type":"string"},"lat":{"type":"number"},"lng":{"type":"number"}},"additionalProperties":false},"via":{"type":"array","maxItems":23,"items":{"type":"object","properties":{"ref":{"type":"string"},"lat":{"type":"number"},"lng":{"type":"number"}},"additionalProperties":false}},"profile_key":{"type":"string"},"profile_params":{"type":"object","additionalProperties":{"type":["string","number","boolean"]}},"name_hint":{"type":"string"}},"additionalProperties":false}`),
		Permission:          PermissionRead,
		IsUserOwned:         false,
		ExecuteRead:         executePlanRouteBetween,
		RunsAlone:           true,
		RequiredCapabilities: []string{
			capabilities.KeyRouting,
		},
	}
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
