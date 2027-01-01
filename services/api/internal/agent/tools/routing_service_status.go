package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/geosearch"
)

type getAgentServiceStatusArgs struct {
	Services   []string     `json:"services,omitempty"`
	Points     []routePoint `json:"points,omitempty"`
	BBox       *routeBBox   `json:"bbox,omitempty"`
	ProfileKey string       `json:"profile_key,omitempty"`
}

func executeGetAgentServiceStatus(ctx context.Context, deps *Deps, userID string, raw json.RawMessage) (any, error) {
	var args getAgentServiceStatusArgs
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &args); err != nil {
			return nil, fmt.Errorf("decode get_agent_service_status args: %w", err)
		}
	}
	// Every argument is checked before any service is asked.
	area, err := resolveCoverageArea(ctx, deps, getRoutingCoverageArgs{Points: args.Points, BBox: args.BBox})
	if err != nil {
		return nil, err
	}
	serviceSet := selectedStatusServices(args.Services)
	result := map[string]any{
		"blocking_reasons":      []string{},
		"recommended_next_step": "resolve locations, analyze route points, then check coverage before planning",
		"long_distance_policy":  longDistancePolicyStatus(),
		"difficulty_support":    difficultySupportStatus(),
	}
	if serviceSet["geocoding"] {
		result["geocoding"] = geocodingStatus(ctx, deps, userID)
	}
	if serviceSet["weather"] {
		result["weather"] = weatherStatus(ctx, deps, userID)
	}
	if serviceSet["routing"] {
		result["routing"] = routingStatus(ctx, deps)
	}
	if serviceSet["coverage"] {
		coverage := map[string]any{"status": "not_checked", "reason": "points_or_bbox_not_supplied"}
		if !area.empty() {
			if coverage, err = routingCoverage(ctx, deps, userID, area, args.ProfileKey, "diagnostics"); err != nil {
				return nil, err
			}
			if reasons, blocked := coverageBlocks(coverage); len(reasons) > 0 {
				result["blocking_reasons"] = reasons
				result["recommended_next_step"] = "read coverage before promising a route; blocked: " + strings.Join(blocked, ", ")
			}
		}
		result["coverage"] = coverage
	}
	return result, nil
}

func selectedStatusServices(values []string) map[string]bool {
	if len(values) == 0 {
		return map[string]bool{"geocoding": true, "weather": true, "routing": true, "coverage": true}
	}
	out := map[string]bool{}
	for _, value := range values {
		switch value {
		case "geocoding", "weather", "routing", "coverage":
			out[value] = true
		}
	}
	return out
}

func geocodingStatus(ctx context.Context, deps *Deps, userID string) map[string]any {
	localStatus := "unavailable"
	if geocodePlaceQueryer(deps) != nil {
		localStatus = "available"
	}
	externalStatus := "disabled"
	consentStatus := "policy_owned_by_tool"
	switch geocodePlacePolicy(deps) {
	case geosearch.ExternalPolicyAllowed:
		externalStatus = "unconfigured"
		if geocodePlaceExternal(deps) != nil {
			externalStatus = "configured"
		}
	case geosearch.ExternalPolicyManualConfirm:
		externalStatus = "unconfigured"
		if geocodePlaceExternal(deps) != nil {
			externalStatus, consentStatus = confirmationStatus(ctx)
		}
	}
	quota := geocodePlaceQuota(deps).Check(ctx, userID)
	status := "unavailable"
	if localStatus == "available" || externalStatus == "configured" || externalStatus == "manual_confirm" {
		status = "ok"
	}
	if quota.Status == geosearch.QuotaStatusRateLimited {
		status = "rate_limited"
	}
	return map[string]any{
		"status":                       status,
		"capabilities":                 geocodingCapabilities(localStatus, externalStatus),
		"lookup_order":                 []string{"user_locations", "local_map", "external"},
		"local_status":                 localStatus,
		"local_search_status":          "available_when_osm_imported",
		"external_status":              externalStatus,
		"privacy_policy":               string(geocodePlacePolicy(deps)),
		"external_read_consent_status": consentStatus,
		"rate_limit":                   geosearchQuotaStatusMap(quota),
		"next_action":                  geocodingNextAction(localStatus, externalStatus, quota),
	}
}

// confirmationStatus describes a service that is asked only with the consent
// of the user.
func confirmationStatus(ctx context.Context) (service, consent string) {
	if calledFromOutside(ctx) {
		return "manual_confirmation_not_supported", consentNotPossible
	}
	return "manual_confirm", "interactive_confirmation"
}

func weatherStatus(ctx context.Context, deps *Deps, userID string) map[string]any {
	cfg := liveWeatherConfigFromEnv()
	liveStatus := "disabled"
	consentStatus := "policy_owned_by_tool"
	switch cfg.Policy {
	case "allowed":
		liveStatus = "unconfigured"
		if cfg.ProviderEnabled {
			liveStatus = "configured"
		}
	case "manual_confirm":
		liveStatus = "unconfigured"
		if cfg.ProviderEnabled {
			liveStatus, consentStatus = confirmationStatus(ctx)
		}
	case "blocked":
		liveStatus = "skipped_by_privacy_policy"
	}
	status := "degraded"
	if liveStatus == "configured" || liveStatus == "manual_confirm" {
		status = "ok"
	}
	missing := weatherStatusMissing(cfg, liveStatus)
	return map[string]any{
		"status":                       status,
		"capabilities":                 []string{"stored_activity_weather", "activity_point_time", "current_place", "dated_place"},
		"query_kinds":                  []string{"stored_activity_weather", "activity_point_time", "current_place", "dated_place"},
		"place_date_status":            liveStatus,
		"stored_read_status":           "available_for_owned_activity_weather",
		"live_status":                  liveStatus,
		"privacy_policy":               cfg.Policy,
		"external_read_consent_status": consentStatus,
		"missing":                      missing,
		"rate_limit":                   liveWeatherStatusRateLimit(ctx, deps, userID, cfg),
		"user_message":                 weatherStatusUserMessage(status, liveStatus),
	}
}

func geosearchQuotaStatusMap(quota geosearch.QuotaState) map[string]any {
	return map[string]any{
		"status":          quota.Status,
		"limit_per_hour":  quota.LimitPerHour,
		"remaining":       quota.Remaining,
		"reset_at":        quota.ResetAt,
		"blocking_reason": quota.BlockingReason,
	}
}

func liveWeatherStatusRateLimit(ctx context.Context, deps *Deps, userID string, cfg liveWeatherConfig) map[string]any {
	if cfg.LimitPerHour <= 0 {
		return map[string]any{"status": "unlimited", "limit_per_hour": nil, "remaining": nil, "reset_at": nil}
	}
	peek := peekLiveWeatherQuota(ctx, deps, userID, cfg, time.Now().UTC())
	return map[string]any{
		"status":         peek["status"],
		"limit_per_hour": peek["limit_per_hour"],
		"remaining":      peek["remaining"],
		"reset_at":       peek["reset_at"],
	}
}

func geocodingCapabilities(localStatus, externalStatus string) []string {
	out := []string{"user_locations"}
	if localStatus == "available" {
		out = append(out, "local_place_search")
	}
	if externalStatus == "configured" || externalStatus == "manual_confirm" {
		out = append(out, "external_place_search")
	}
	return out
}

func geocodingNextAction(localStatus, externalStatus string, quota geosearch.QuotaState) string {
	if quota.Status == geosearch.QuotaStatusRateLimited {
		return "report_external_place_search_rate_limit"
	}
	if localStatus == "available" || externalStatus == "configured" || externalStatus == "manual_confirm" {
		return "run_user_local_then_external_place_lookup_before_asking_for_coordinates"
	}
	if externalStatus == "unconfigured" {
		return "report_external_place_search_not_configured"
	}
	return "report_place_search_unavailable_or_limited_to_saved_user_locations"
}

func weatherStatusMissing(cfg liveWeatherConfig, liveStatus string) []string {
	missing := []string{}
	switch liveStatus {
	case "disabled":
		missing = append(missing, "live_weather_policy")
	case "unconfigured":
		missing = append(missing, "weather_provider_config")
	case "manual_confirmation_not_supported":
		missing = append(missing, "external_weather_confirmation_flow")
	case "skipped_by_privacy_policy":
		missing = append(missing, "external_weather_policy")
	}
	if cfg.LimitPerHour < 0 {
		missing = append(missing, "weather_rate_limit_config")
	}
	return missing
}

func weatherStatusUserMessage(status, liveStatus string) string {
	if liveStatus == "manual_confirm" {
		return "Live weather lookups are available with manual confirmation; stored activity weather data remains available locally."
	}
	if status == "ok" {
		return "Weather lookups for places and times are configured; stored activity weather data remains available locally."
	}
	switch liveStatus {
	case "unconfigured":
		return "Weather lookups for places and times are not configured. This installation can evaluate stored activity weather data."
	case "manual_confirmation_not_supported":
		return "External weather lookups need a confirmation that this tool cannot run yet. Stored activity weather data remains available."
	case "skipped_by_privacy_policy":
		return "External weather lookups are blocked by the privacy policy. Stored activity weather data remains available."
	default:
		return "Live weather lookups are disabled. Stored activity weather data remains available."
	}
}

func routingStatus(ctx context.Context, deps *Deps) map[string]any {
	brouterStatus, brouterError := probeBRouterStatus(ctx, routingServiceURL(deps))
	badrouterStatus := "unconfigured_in_agent_runtime"
	routeSuggestionStatus := "not_injected"
	if deps != nil && deps.RouteGoalSuggester != nil {
		badrouterStatus = "configured_via_route_suggester"
		routeSuggestionStatus = "configured_round_trip_only"
	}
	status, missing, needs, nextAction := routingOverallStatus(brouterStatus, routeSuggestionStatus)
	return map[string]any{
		"status":                  status,
		"missing":                 missing,
		"needs":                   needs,
		"next_action":             nextAction,
		"brouter_status":          brouterStatus,
		"brouter_probe_error":     brouterError,
		"badrouter_status":        badrouterStatus,
		"route_suggestion_status": routeSuggestionStatus,
		"profile_support_summary": "list_routing_profiles names the profiles and what each suits",
	}
}

func routingOverallStatus(brouterStatus, routeSuggestionStatus string) (string, []string, []string, string) {
	missing := []string{}
	needs := []string{}
	if brouterStatus != "reachable" {
		missing = append(missing, "brouter_reachable")
		needs = append(needs, "routing_service")
	}
	if routeSuggestionStatus == "not_injected" {
		missing = append(missing, "route_goal_suggester")
		needs = append(needs, "route_suggestion_service")
	}
	switch {
	case len(missing) == 0:
		return "ok", missing, needs, "route planning tools can be used after place and coverage checks"
	case brouterStatus == "reachable":
		return "degraded", missing, needs, "point-to-point routing may work, but goal route suggestions are unavailable"
	case routeSuggestionStatus != "not_injected":
		return "degraded", missing, needs, "goal route suggestions may work, but point-to-point routing service is unavailable"
	default:
		return "unavailable", missing, needs, "report routing service unavailability before promising route generation"
	}
}

func probeBRouterStatus(ctx context.Context, brouterURL string) (string, string) {
	probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, strings.TrimRight(brouterURL, "/"), nil)
	if err != nil {
		return "configured_unverified", "invalid_probe_request"
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		if probeCtx.Err() != nil {
			return "unreachable", "probe_timeout"
		}
		return "unreachable", "probe_failed"
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 200 && resp.StatusCode < 500 {
		return "reachable", ""
	}
	return "unreachable", fmt.Sprintf("http_%d", resp.StatusCode)
}

func longDistancePolicyStatus() map[string]any {
	return map[string]any{
		"max_direct_leg_m":         float64(maxDirectRouteLegM()),
		"waypoint_insertion":       "user_supplied_only",
		"blocks_long_direct_route": true,
		"model_override_allowed":   false,
	}
}

func difficultySupportStatus() map[string]any {
	return map[string]any{
		"sac":                   map[string]any{"status": "supported_when_tagged_coverage_exists", "backend_field": "max_sac_scale"},
		"mtb":                   map[string]any{"status": "supported_when_tagged_coverage_exists", "backend_field": "max_mtb_scale"},
		"via_ferrata":           map[string]any{"status": "unsupported_in_agent_goal_request", "backend_field": nil},
		"climbing":              map[string]any{"status": "metadata_only_not_route_optimization"},
		"coverage_verification": "area_dependent_file_presence_only",
	}
}

// coverageBlocks lists what blocks planning in a coverage result and the kinds
// of planning it blocks.
func coverageBlocks(coverage map[string]any) (reasons, blocked []string) {
	if coverage["status"] == routeStatusBlocked {
		return []string{stringValue(coverage["reason"])}, []string{"any route here"}
	}
	for _, kind := range []string{"direct_planning", "goal_planning"} {
		plan, _ := coverage[kind].(map[string]any)
		if plan["status"] != routeStatusBlocked {
			continue
		}
		blocked = append(blocked, kind)
		if reason := stringValue(plan["reason"]); !slices.Contains(reasons, reason) {
			reasons = append(reasons, reason)
		}
	}
	return reasons, blocked
}
