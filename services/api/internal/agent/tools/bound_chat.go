package tools

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
)

// decideBoundWrite asks the user, or trusts the model, and reports what the
// slot of the write says afterwards. The chat never concludes an outcome from
// its own timer, a lost notification or a card that is gone.
func (r *AgentToolRuntime) decideBoundWrite(ctx, wait context.Context, sink agent.SSESink, prepared *PreparedAction, event agent.SSEEvent, decision agent.AutoConfirmDecision, req agent.ToolRuntimeRequest) (agent.ToolRuntimeResult, error) {
	id, err := parseActionID(prepared.ActionID)
	if err != nil {
		return agent.ToolRuntimeResult{}, err
	}
	row := &database.AgentAuditRow{ID: id, UserID: agent.CanonicalConfirmationID(req.UserID), SessionID: agent.CanonicalConfirmationID(req.SessionID), ToolCallID: req.ToolCallID}
	resp, err := requestWriteDecision(ctx, wait, sink, prepared.registration, event, decision, func(agent.ConfirmResponse) agent.ConfirmResponse {
		return r.savedAnswer(ctx, row)
	})
	if err == nil && resp.Confirmed {
		result, runErr := r.executeOwnedWrite(ctx, prepared.ActionID, req.UserID, prepared.registration)
		if runErr == nil {
			return result, nil
		}
		err = runErr
	}
	settled, settleErr := r.settleCleanup(ctx, row, settlement{withdraw: true})
	if settleErr != nil {
		slog.Warn("assistant change: the outcome could not be read", "action", id, "error", settleErr)
		return unknownDecision(), ctx.Err()
	}
	return boundOutcome(ctx, settled, err)
}

// savedAnswer closes the entry on the proof its card holds and returns what
// was saved. An entry that stays open has no answer to announce.
func (r *AgentToolRuntime) savedAnswer(ctx context.Context, row *database.AgentAuditRow) agent.ConfirmResponse {
	unknown := agent.ConfirmResponse{Source: "unknown"}
	settled, err := r.settleCleanup(ctx, row, settlement{})
	if err != nil {
		return unknown
	}
	switch ActionStatus(settled.ResultStatus) {
	case ActionStatusTimeout:
		return agent.ConfirmResponse{Source: agent.ConfirmSourceTimeout}
	case ActionStatusDeclined:
		return agent.ConfirmResponse{Source: savedReason(settled)}
	}
	return unknown
}

func savedReason(row *database.AgentAuditRow) string {
	var detail actionDetail
	_ = json.Unmarshal(row.ResultDetail, &detail)
	return detail.Reason
}

// boundOutcome reports a settled entry to the call that reserved it. cause is
// why that call did not finish itself; it only counts for an entry which this
// very call closed as failed.
func boundOutcome(ctx context.Context, row *database.AgentAuditRow, cause error) (agent.ToolRuntimeResult, error) {
	switch ActionStatus(row.ResultStatus) {
	case ActionStatusPending:
		return unknownDecision(), ctx.Err()
	case ActionStatusDeclined, ActionStatusTimeout:
		return declinedWrite(savedReason(row)), ctx.Err()
	case ActionStatusError:
		if outcomeUnknown(row.ResultDetail) {
			return unknownOutcome(), nil
		}
		if cause != nil && !errors.Is(cause, errDecisionUnknown) {
			return agent.ToolRuntimeResult{}, cause
		}
	}
	return priorActionResult(row.ToolName, ActionStatus(row.ResultStatus), row.ResultDetail, row.CompletedAt), nil
}
