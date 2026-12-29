package tools

import (
	"context"
	"encoding/json"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
)

func runtimeResult(data any, outcome, reason string) agent.ToolRuntimeResult {
	return agent.ToolRuntimeResult{Outcome: outcome, ReasonCode: reason, Result: data, Summary: marshalToolResult(data)}
}

func interruptedRead(status string) agent.ToolRuntimeResult {
	reason := "cancelled"
	if status == "timed_out" {
		reason = "timeout"
	}
	return runtimeResult(map[string]any{"status": status, "blocking_reason": status}, agent.OutcomeFailed, reason)
}

func declinedRead(value any) agent.ToolRuntimeResult {
	data, _ := value.(map[string]any)
	reason, _ := data["reason"].(string)
	return refusedResult(value, reason)
}

func declinedWrite(reason string) agent.ToolRuntimeResult {
	return refusedResult(map[string]string{"status": "USER_DECLINED", "reason": reason}, reason)
}

func refusedResult(data any, reason string) agent.ToolRuntimeResult {
	outcome, code := refusalStatus(reason)
	return runtimeResult(data, outcome, code)
}

func refusalStatus(reason string) (string, string) {
	switch reason {
	case agent.ConfirmSourceTimeout, agent.ConfirmSourceCancelled:
		return agent.OutcomeFailed, reason
	default:
		return agent.OutcomeDeclined, "declined"
	}
}

// Only interpret fields for readers with a documented non-error return
// path for refusals or failures. In particular, SQL rows are opaque.
func completedRead(tool *Tool, value any) agent.ToolRuntimeResult {
	data, _ := value.(map[string]any)
	outcome, reason := agent.OutcomeSucceeded, ""
	switch tool.Name {
	case "search_documents":
		if data["reason"] == "document_text_not_enabled" {
			outcome, reason = agent.OutcomeBlocked, "unavailable"
		}
	case "get_background_job_status":
		// Looking up a failed job can itself succeed. The worker's error
		// string is private, even when the status is available.
		job, _ := data["job"].(map[string]any)
		delete(job, "error")
	case "get_agent_service_status", "get_routing_coverage":
		coverage := data
		if tool.Name == "get_agent_service_status" {
			coverage, _ = data["coverage"].(map[string]any)
			delete(coverage, "error")
		}
		profile, _ := coverage["profile"].(map[string]any)
		delete(profile, "error")
	case "plan_route_between", "suggest_route_goal":
		if hints := routeBlockHints(tool.Name, data); hints != nil {
			return runtimeResult(hints, agent.OutcomeBlocked, "unavailable")
		}
		if data["error"] != nil {
			return runtimeResult(nil, agent.OutcomeFailed, "execution_failed")
		}
		if data["fallback"] == true {
			return runtimeResult(nil, agent.OutcomeBlocked, "unavailable")
		}
		if tool.Name == "suggest_route_goal" && data["status"] != "ok" {
			outcome = agent.OutcomeUnknown
		}
	case "gear_service_events", "get_activity_detail", "get_isochrone", "query_coverage", "plan_route", "search_photos_by_content":
		switch {
		case data["error"] != nil:
			return runtimeResult(nil, agent.OutcomeFailed, "execution_failed")
		case data["reason"] == "not_indexed" || data["fallback"] == true:
			outcome, reason = agent.OutcomeBlocked, "unavailable"
		}
	case "query_weather_at_point_time", "geocode_place":
		switch data["status"] {
		case "ok", "not_found":
		case "rate_limited":
			outcome, reason = agent.OutcomeBlocked, "rate_limited"
		case "unavailable":
			switch data["detail_status"] {
			case "no_stored_weather":
			case "requires_user_confirmation":
				outcome, reason = agent.OutcomeBlocked, "confirmation_required"
			case "live_weather_unreachable":
				outcome, reason = agent.OutcomeFailed, "execution_failed"
			default:
				outcome, reason = agent.OutcomeBlocked, "unavailable"
			}
		default:
			outcome = agent.OutcomeUnknown
		}
	}
	return runtimeResult(value, outcome, reason)
}

// Route previews also use "error" for correctable obstacles. Rebuild only
// their public hints, since analysis and coverage can include local paths
// and backend errors. A fallback alone can still be a technical failure.
func routeBlockHints(tool string, data map[string]any) map[string]any {
	if data["fallback"] == true && data["needs_resolution"] == true {
		return map[string]any{"fallback": true, "needs_resolution": true}
	}
	reason, _ := data["blocking_reason"].(string)
	switch reason {
	case "invalid_or_expired_resolver_ref", "no_points_or_bbox", "invalid_or_incompatible_profile",
		"missing_brouter_segments", "incompatible_brouter_segments", "route_suggester_unavailable", "missing_badrouter_tiles", "max_direct_leg_exceeded":
	default:
		reason = ""
	}
	hints := map[string]any{}
	if tool == "plan_route_between" {
		if data["fallback"] != true || (reason == "" && data["unsupported_constraint"] != true) {
			return nil
		}
		hints["fallback"] = true
		if data["unsupported_constraint"] == true {
			hints["unsupported_constraint"] = true
		}
		if data["requires_waypoints"] == true {
			hints["requires_waypoints"] = true
			hints["long_route_status"] = "requires_waypoints"
			if count, ok := data["suggested_waypoint_count"].(int); ok && count > 0 {
				hints["suggested_waypoint_count"] = count
			}
		}
	} else {
		switch data["status"] {
		case "unsupported_constraint":
			if constraints := publicRouteConstraints(data["unsupported_constraints"]); len(constraints) > 0 {
				hints["unsupported_constraints"] = constraints
			}
		case "unsupported_backend_path", "coverage_blocked":
		default:
			return nil
		}
		hints["status"] = data["status"]
	}
	if reason != "" {
		hints["blocking_reason"] = reason
	}
	return hints
}

func publicRouteConstraints(raw any) []string {
	var constraints []string
	for _, key := range anyStringSlice(raw) {
		switch key {
		case "fixed_end_goal", "max_direct_leg_exceeded", "target_duration_min", "elevation_mode", "preferences",
			"target_feature_refs", "near_feature_refs", "along_feature_refs", "avoid_feature_refs", "max_via_ferrata", "climbing_grade":
			constraints = append(constraints, key)
		}
	}
	return constraints
}

// The audit record can contain a caller, internal diagnostics and consent
// details. Only the original execution status, time and public result travel.
func priorActionResult(status ActionStatus, detail json.RawMessage, completed *time.Time) agent.ToolRuntimeResult {
	var payload struct {
		Result json.RawMessage `json:"result"`
	}
	data := map[string]any{}
	if completed != nil {
		data["completed_at"] = completed.UTC()
	}
	outcome, reason := agent.OutcomeUnknown, ""
	switch status {
	case ActionStatusExecuted:
		outcome = agent.OutcomeSucceeded
		if json.Unmarshal(detail, &payload) == nil && len(payload.Result) > 0 {
			data["result"] = payload.Result
		}
	case ActionStatusError:
		outcome, reason = agent.OutcomeFailed, "execution_failed"
	case ActionStatusDeclined:
		var refusal struct {
			Reason string `json:"reason"`
		}
		outcome, reason = agent.OutcomeDeclined, "declined"
		if json.Unmarshal(detail, &refusal) == nil {
			outcome, reason = refusalStatus(refusal.Reason)
		}
	case ActionStatusTimeout:
		outcome, reason = agent.OutcomeFailed, "timeout"
	}
	result := runtimeResult(data, outcome, reason)
	result.Source = agent.SourcePriorAction
	return result
}

func (r *AgentToolRuntime) executeWrite(ctx context.Context, id, user string) (agent.ToolRuntimeResult, error) {
	return r.executeOwnedWrite(ctx, id, user, nil)
}
func (r *AgentToolRuntime) executeOwnedWrite(ctx context.Context, id, user string, owner *agent.ChatRegistration) (agent.ToolRuntimeResult, error) {
	var prior *database.AgentAuditRow
	result, err := r.executeAction(ctx, id, user, owner, func(row *database.AgentAuditRow) (any, error) {
		prior = row
		return nil, nil
	})
	if err != nil {
		return agent.ToolRuntimeResult{}, err
	}
	if prior != nil {
		return priorActionResult(ActionStatus(prior.ResultStatus), prior.ResultDetail, prior.CompletedAt), nil
	}
	return runtimeResult(result, agent.OutcomeSucceeded, ""), nil
}
