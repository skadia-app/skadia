package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
)

func runtimeResult(data any, outcome, code string) agent.ToolRuntimeResult {
	return agent.ToolRuntimeResult{Outcome: outcome, ReasonCode: code, Reason: reasonForCode(outcome, code), Result: data, Summary: marshalToolResult(data)}
}

// reasonForCode gives the reason of a result a tool returned without an error.
func reasonForCode(outcome, code string) agent.ToolReason {
	if outcome == agent.OutcomeSucceeded {
		return ""
	}
	switch code {
	case "invalid_input", "route_preview_gone":
		return agent.ReasonInvalidInput
	case "unavailable":
		return agent.ReasonNoData
	case "confirmation_required":
		return agent.ReasonConsentNeeded
	case "declined":
		return agent.ReasonDeclined
	case "rate_limited":
		return agent.ReasonQuotaExhausted
	case "timeout":
		return agent.ReasonTimedOut
	case "cancelled":
		return agent.ReasonCancelled
	case "execution_failed":
		return agent.ReasonInternal
	}
	return ""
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
	if route, ok := value.(*routeAnswer); ok {
		// The route was calculated, also if it can only be shown.
		return runtimeResult(route, agent.OutcomeSucceeded, string(route.SaveObstacle))
	}
	data, _ := value.(map[string]any)
	outcome, reason := agent.OutcomeSucceeded, ""
	switch tool.Name {
	case "search_documents":
		if data["reason"] == "document_text_not_enabled" {
			result := runtimeResult(value, agent.OutcomeBlocked, "unavailable")
			result.Reason = agent.ReasonAreaDisabled
			return result
		}
	case "get_background_job_status":
		// Looking up a failed job can itself succeed. The worker's error
		// string is private, even when the status is available.
		job, _ := data["job"].(map[string]any)
		delete(job, "error")
	case "get_routing_coverage", "query_coverage", "plan_route", "plan_route_between", "suggest_route_goal":
		switch data["status"] {
		case routeStatusBlocked, "unavailable":
			outcome, reason = agent.OutcomeBlocked, "unavailable"
		}
	case "search_photos_by_content":
		if data["reason"] == "not_indexed" {
			outcome, reason = agent.OutcomeBlocked, "unavailable"
		}
	case "get_isochrone":
		switch data["status"] {
		case "ok", "no_area", "not_measurable":
		case isochroneNoNetwork:
			outcome, reason = agent.OutcomeBlocked, "unavailable"
		default:
			outcome = agent.OutcomeUnknown
		}
	case "query_weather_at_point_time", "geocode_place":
		switch data["status"] {
		case "ok", "not_found":
		case "rate_limited":
			outcome, reason = agent.OutcomeBlocked, "rate_limited"
		case "unavailable":
			switch data["detail_status"] {
			case "requires_user_confirmation", "confirmation_outdated":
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
	result := runtimeResult(value, outcome, reason)
	// The place search keeps the status in a type of its own.
	if outcome == agent.OutcomeBlocked && fmt.Sprint(data["external_status"]) == "requires_user_confirmation" {
		result.Reason = agent.ReasonConsentNeeded
	}
	return result
}

// unknownOutcome says that nothing proves whether a change was saved. It is
// never reported as a failure, which would invite a second attempt.
func unknownOutcome() agent.ToolRuntimeResult {
	return runtimeResult(map[string]string{
		"status":  "unknown",
		"message": "It is unknown whether this change was saved. Do not repeat it, not even with a new call. Tell the user to check it in Skadia.",
	}, agent.OutcomeUnknown, reasonOutcomeUnknown)
}

func outcomeUnknown(detail json.RawMessage) bool {
	var stored struct {
		Reason string `json:"reason"`
	}
	return json.Unmarshal(detail, &stored) == nil && stored.Reason == reasonOutcomeUnknown
}

// The audit record can contain a caller, internal diagnostics and consent
// details. Only the original execution status, time and public result travel.
func priorActionResult(tool string, status ActionStatus, detail json.RawMessage, completed *time.Time) agent.ToolRuntimeResult {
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
			// Some entries claim a start that nothing proves.
			if tool == "start_recompute_activities" {
				var old struct {
					JobID string `json:"job_id"`
					Count int    `json:"activity_count"`
				}
				_ = json.Unmarshal(payload.Result, &old)
				data["result"] = recomputeAccepted(old.JobID, old.Count)
			}
		}
	case ActionStatusError:
		if outcomeUnknown(detail) {
			result := unknownOutcome()
			result.Source = agent.SourcePriorAction
			return result
		}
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
		return priorActionResult(prior.ToolName, ActionStatus(prior.ResultStatus), prior.ResultDetail, prior.CompletedAt), nil
	}
	return runtimeResult(result, agent.OutcomeSucceeded, ""), nil
}
