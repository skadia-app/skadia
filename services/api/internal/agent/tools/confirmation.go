package tools

import (
	"context"
	"errors"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/agent"
)

var errDecisionUnknown = errors.New("confirmation decision unknown")

func unknownDecision() agent.ToolRuntimeResult {
	return runtimeResult(map[string]string{"status": "unknown"}, agent.OutcomeUnknown, "")
}

func confirmationCleanup(ctx context.Context, owner *agent.ChatRegistration) (context.Context, context.CancelFunc) {
	start := time.Now()
	if owner.WaitUntil().Before(start) {
		start = owner.WaitUntil()
	}
	return context.WithDeadline(context.WithoutCancel(ctx), start.Add(5*time.Second))
}

func cancelConfirmation(ctx context.Context, owner *agent.ChatRegistration) (agent.ConfirmResponse, bool) {
	cleanup, stop := confirmationCleanup(ctx, owner)
	defer stop()
	return owner.Cancel(cleanup)
}

// The local timer bounds waiting. Only the authoritative state can prove
// expiry or a decision. A failed final read leaves the outcome unknown.
//
// settle, when set, turns an answer that is no yes into the saved outcome
// before it is announced.
func askForConfirmation(ctx context.Context, sink agent.SSESink, owner *agent.ChatRegistration, event agent.SSEEvent, settle settleAnswer) (agent.ConfirmResponse, error) {
	wait, stop := context.WithDeadline(ctx, owner.WaitUntil())
	defer stop()
	expires := owner.ExpiresAt()
	event.Type = agent.EventToolConfirmRequest
	event.ConfirmationID = owner.ID()
	event.ExpiresAt = &expires
	if err := agent.WriteConfirmation(wait, func() error { return sink.Send(event) }); err != nil {
		return agent.ConfirmResponse{}, err
	}
	resp, err := waitForDecision(ctx, wait, sink, owner)
	if err != nil {
		return resp, err
	}
	if settle != nil && !resp.Confirmed {
		resp = settle(resp)
	}
	if resp.Source == "unknown" || resp.Source == agent.ConfirmSourceCancelled {
		return resp, errDecisionUnknown
	}
	result := agent.SSEEvent{Type: agent.EventToolConfirmed, ID: event.ID, ToolCallID: event.ToolCallID, Tool: event.Tool, ConfirmationID: owner.ID()}
	if !resp.Confirmed {
		result.Type = agent.EventToolDeclined
		result.Reason = resp.Source
	}
	output, cancel := context.WithDeadline(ctx, owner.WaitUntil().Add(5*time.Second))
	defer cancel()
	return resp, agent.WriteConfirmation(output, func() error { return sink.Send(result) })
}

type settleAnswer func(agent.ConfirmResponse) agent.ConfirmResponse

func waitForDecision(ctx, wait context.Context, sink agent.SSESink, owner *agent.ChatRegistration) (agent.ConfirmResponse, error) {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case resp := <-owner.Response():
			return resp, nil
		case <-wait.Done():
			if ctx.Err() != nil {
				return agent.ConfirmResponse{}, ctx.Err()
			}
			final, cancel := context.WithDeadline(ctx, owner.WaitUntil().Add(5*time.Second))
			defer cancel()
			resp := owner.FinalCheck(final)
			if resp.Source == "unknown" && ctx.Err() != nil {
				return agent.ConfirmResponse{}, ctx.Err()
			}
			return resp, nil
		case <-ticker.C:
			if err := agent.WriteConfirmation(wait, func() error { return sink.WriteRaw(": waiting_for_confirmation\n\n") }); err != nil {
				return agent.ConfirmResponse{}, err
			}
		}
	}
}

func requestWriteDecision(ctx, wait context.Context, sink agent.SSESink, owner *agent.ChatRegistration, event agent.SSEEvent, decision agent.AutoConfirmDecision, settle settleAnswer) (agent.ConfirmResponse, error) {
	if decision.Auto {
		if owner.AutoConfirm(wait, decision.Source) {
			event.Type = agent.EventToolAutoConfirmed
			event.ConfirmationSource = decision.Source
			resp := agent.ConfirmResponse{Confirmed: true, Source: decision.Source}
			return resp, agent.WriteConfirmation(wait, func() error { return sink.Send(event) })
		}
		if !owner.Pending(wait) {
			if ctx.Err() != nil {
				return agent.ConfirmResponse{}, ctx.Err()
			}
			return agent.ConfirmResponse{}, errDecisionUnknown
		}
		decision = agent.AutoConfirmDecision{Reason: agent.AutoConfirmUnavailable}
	}
	event.AutoConfirmReason = decision.Reason
	event.SessionAutoConfirmOffer = decision.SessionGrantOffer
	event.ModelIdentityHash = decision.ModelIdentityHash
	return askForConfirmation(ctx, sink, owner, event, settle)
}
