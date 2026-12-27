package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
)

// AgentToolRuntime connects the chat stream to the Gateway: it applies the
// offer of the running turn, asks the user through the stream, and leaves
// every decision about rights and every execution to the Gateway.
type AgentToolRuntime struct {
	*Gateway
}

func NewAgentToolRuntime(gateway *Gateway) *AgentToolRuntime {
	return &AgentToolRuntime{Gateway: gateway}
}

// ToolCatalog implements agent.ToolRuntime.
func (r *AgentToolRuntime) ToolCatalog(ctx context.Context, req agent.ToolCatalogRequest) agent.ToolCatalog {
	return r.Catalog(ctx, req)
}

func (r *AgentToolRuntime) Execute(ctx context.Context, req agent.ToolRuntimeRequest, sink agent.SSESink) (agent.ToolRuntimeResult, error) {
	if r == nil || r.Gateway == nil || r.Registry == nil {
		return agent.ToolRuntimeResult{}, fmt.Errorf("tool registry is not configured")
	}
	tool, ok := r.Registry.Get(req.ToolName)
	if !ok {
		return agent.ToolRuntimeResult{}, fmt.Errorf("unknown tool: %s", req.ToolName)
	}
	result, err := r.executeTool(ctx, req, sink, tool)
	result.PreviewOnly = tool.isPreview()
	return result, err
}

func (r *AgentToolRuntime) executeTool(ctx context.Context, req agent.ToolRuntimeRequest, sink agent.SSESink, tool *Tool) (agent.ToolRuntimeResult, error) {
	if err := CheckToolAdmission(req); err != nil {
		return runtimeResult(nil, agent.OutcomeBlocked, "unavailable"), err
	}
	if tool.Permission != PermissionRead {
		return r.executeConfirmedWrite(ctx, req, sink)
	}
	return r.executeRead(ctx, req, sink, tool)
}

// CheckToolAdmission applies the per-turn admission rule for a tool call
// before capability, admin, and executor checks: only tools offered or loaded
// in this turn are executable. Write tools additionally pass the user's write
// permission check in the executor. Test runtimes use it so they admit
// exactly the calls the production runtime admits.
func CheckToolAdmission(req agent.ToolRuntimeRequest) error {
	if req.EnforceTools && !stringInList(req.AllowedTools, req.ToolName) {
		return fmt.Errorf("tool is not available for this turn: %s", req.ToolName)
	}
	return nil
}

func stringInList(values []string, want string) bool {
	return slices.Contains(values, want)
}

func (r *AgentToolRuntime) executeRead(ctx context.Context, req agent.ToolRuntimeRequest, sink agent.SSESink, tool *Tool) (agent.ToolRuntimeResult, error) {
	call := ReadRequest{
		ToolExecutionRequest: toExecutionRequest(req, tool.AuditMode),
		CanAsk:               sink != nil && r.Deps.Confirm != nil,
	}
	call.Args = stripExternalReadConsentArgs(req.Args)
	if tool.ExternalRead != nil && tool.ExternalRead.Policy == ExternalReadPolicyManualConfirm {
		released, result, err := r.releaseDeclaredExternalRead(ctx, req, call, sink, tool)
		if released == nil {
			return result, err
		}
		ctx = released
	}
	outcome, err := r.Read(ctx, call)
	if err != nil || outcome.Question == nil {
		return outcome.Result, err
	}
	question := outcome.Question
	reason, confirmed, err := r.confirmExternalRead(ctx, req, question.Purpose, question.Summary, question.Preview, sink)
	switch {
	case err != nil:
		return unansweredExternalRead(ctx, err)
	case !confirmed:
		return question.Decline(reason)
	}
	outcome, err = question.Approve(ctx)
	return outcome.Result, err
}

// releaseDeclaredExternalRead gets the consent for a tool that declares an
// ExternalRead policy before the tool runs. It returns the context to run in,
// or the result that stands in for the call.
func (r *AgentToolRuntime) releaseDeclaredExternalRead(ctx context.Context, req agent.ToolRuntimeRequest, call ReadRequest, sink agent.SSESink, tool *Tool) (context.Context, agent.ToolRuntimeResult, error) {
	if _, no := r.authorize(ctx, call.ToolExecutionRequest); no != nil {
		return nil, refusedCall(no.err), no.err
	}
	if !call.CanAsk || (tool.AuditMode != "" && tool.AuditMode != AuditNone) {
		consent, needed, err := r.requireExternalReadConsent(ctx, req, tool, call.Args, req.Args)
		if needed || err != nil {
			return nil, runtimeResult(consent, agent.OutcomeBlocked, "confirmation_required"), err
		}
		return ctx, agent.ToolRuntimeResult{}, nil
	}
	purpose := tool.ExternalRead.Purpose
	if purpose == "" {
		purpose = tool.Name
	}
	var args any
	if len(call.Args) > 0 {
		var parsed any
		if json.Unmarshal(call.Args, &parsed) == nil {
			args = sanitizeAuditValue(parsed)
		}
	}
	reason, confirmed, err := r.confirmExternalRead(ctx, req, purpose,
		fmt.Sprintf("Run external query for %s (%s)?", tool.Name, purpose),
		map[string]any{"kind": "external_read", "purpose": purpose, "tool": tool.Name, "args": args}, sink)
	switch {
	case err != nil:
		result, err := unansweredExternalRead(ctx, err)
		return nil, result, err
	case !confirmed:
		return nil, declinedRead(declinedExternalRead(reason, purpose)), nil
	}
	return withExternalReadApproval(ctx, tool.Name, purpose), agent.ToolRuntimeResult{}, nil
}

func unansweredExternalRead(ctx context.Context, err error) (agent.ToolRuntimeResult, error) {
	if status := contextBlockStatus(ctx, err); status != "" {
		return interruptedRead(status), nil
	}
	return agent.ToolRuntimeResult{}, err
}

// confirmExternalRead asks the user through the stream and waits for the
// answer. reason says why a lookup was not released.
func (r *AgentToolRuntime) confirmExternalRead(
	ctx context.Context,
	req agent.ToolRuntimeRequest,
	purpose, summary string,
	preview map[string]any,
	sink agent.SSESink,
) (reason string, confirmed bool, err error) {
	expiresAt := time.Now().Add(5 * time.Minute)
	// For external_read confirmations, the waiting goroutine retains cleanArgs
	// in memory; persist empty args '{}' and a neutral summary so location
	// coordinates or search queries are never stored in agent_confirmations.
	respCh, regErr := r.Deps.Confirm.Register(ctx, &agent.PendingConfirm{
		UserID:     req.UserID,
		SessionID:  req.SessionID,
		ToolCallID: req.ToolCallID,
		Kind:       agent.ConfirmKindExternalRead,
		Tool:       req.ToolName,
		Args:       json.RawMessage(`{}`),
		Summary:    purpose,
		ExpiresAt:  expiresAt,
	})
	if regErr != nil {
		return "", false, regErr
	}

	cancelPending := func() {
		detachCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		r.Deps.Confirm.Cancel(detachCtx, req.SessionID, req.ToolCallID)
	}

	if sendErr := sink.Send(agent.SSEEvent{
		Type:       agent.EventToolConfirmRequest,
		ID:         req.MessageID,
		ToolCallID: req.ToolCallID,
		Tool:       req.ToolName,
		Summary:    summary,
		Preview:    preview,
		ExpiresAt:  &expiresAt,
	}); sendErr != nil {
		cancelPending()
		return "", false, sendErr
	}

	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			cancelPending()
			return "", false, ctx.Err()
		case <-ticker.C:
			_ = sink.WriteRaw(": waiting_for_confirmation\n\n")
		case resp := <-respCh:
			if resp.Confirmed {
				if sendErr := sink.Send(agent.SSEEvent{
					Type:       agent.EventToolConfirmed,
					ID:         req.MessageID,
					ToolCallID: req.ToolCallID,
					Tool:       req.ToolName,
				}); sendErr != nil {
					cancelPending()
					return "", false, sendErr
				}
				detachCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				r.Deps.Confirm.MarkConsumed(detachCtx, req.SessionID, req.ToolCallID)
				cancel()
				return "", true, nil
			}
			reason := resp.Source
			if reason == "" {
				reason = "declined"
			}
			if sendErr := sink.Send(agent.SSEEvent{
				Type:       agent.EventToolDeclined,
				ID:         req.MessageID,
				ToolCallID: req.ToolCallID,
				Tool:       req.ToolName,
				Reason:     reason,
			}); sendErr != nil {
				return "", false, sendErr
			}
			return reason, false, nil
		}
	}
}

func (r *AgentToolRuntime) requireExternalReadConsent(ctx context.Context, req agent.ToolRuntimeRequest, tool *Tool, cleanArgs, originalArgs json.RawMessage) (any, bool, error) {
	if tool.ExternalRead == nil || tool.ExternalRead.Policy != ExternalReadPolicyManualConfirm {
		return nil, false, nil
	}
	manager := r.externalConsentManager()
	consentReq := agentExternalReadConsentRequest{
		UserID:    req.UserID,
		SessionID: req.SessionID,
		ToolName:  tool.Name,
		Purpose:   tool.ExternalRead.Purpose,
		TTL:       tool.ExternalRead.TTL,
		Args:      cleanArgs,
	}
	token := externalReadConsentToken(originalArgs)
	if token != "" && manager.Consume(ctx, consentReq, token) {
		return nil, false, nil
	}
	request, err := manager.Request(ctx, consentReq)
	if err != nil {
		return nil, true, err
	}
	return map[string]any{
		"status":                            "requires_user_confirmation",
		"external_status":                   "requires_user_confirmation",
		"blocking_reason":                   "requires_user_confirmation",
		"consent_request":                   request,
		"confirmed_followup_requires_token": true,
	}, true, nil
}

func (r *AgentToolRuntime) PublicToolCallArgs(toolName string, args json.RawMessage) (json.RawMessage, bool) {
	if r == nil || r.Gateway == nil || r.Registry == nil {
		return nil, false
	}
	tool, ok := r.Registry.Get(toolName)
	if !ok {
		return nil, false
	}
	if tool.Permission == PermissionRead {
		clean := stripExternalReadConsentArgs(args)
		var parsed any
		if err := json.Unmarshal(clean, &parsed); err == nil {
			if sanitized, err := json.Marshal(sanitizeAuditValue(parsed)); err == nil {
				return sanitized, true
			}
		}
		return clean, true
	}
	return nil, false
}

func (r *AgentToolRuntime) executeConfirmedWrite(ctx context.Context, req agent.ToolRuntimeRequest, sink agent.SSESink) (agent.ToolRuntimeResult, error) {
	prepared, err := r.PrepareAction(ctx, ConfirmableActionRequest{
		UserID:     req.UserID,
		SessionID:  req.SessionID,
		ToolCallID: req.ToolCallID,
		ToolName:   req.ToolName,
		Args:       req.Args,
		Caller:     CallerContext{Transport: "internal_chat", IsAdmin: req.IsAdmin},
	})
	if err != nil {
		if strings.Contains(err.Error(), "TAG_NOT_FOUND") {
			question, params := tagNotFoundQuestion(req.Args)
			return agent.ToolRuntimeResult{
				AskUser:        true,
				Question:       question,
				QuestionCode:   agent.CodeCreateMissingObject,
				QuestionParams: params,
			}, nil
		}
		return refusedCall(err), err
	}
	if prepared.ImmediateResult != nil {
		return runtimeResult(prepared.ImmediateResult, agent.OutcomeSucceeded, ""), nil
	}
	if prepared.Status != ActionStatusPending {
		status, err := r.GetActionStatus(ctx, prepared.ActionID, req.UserID)
		if err != nil {
			return agent.ToolRuntimeResult{}, err
		}
		return priorActionResult(status.Status, status.Detail, status.CompletedAt), nil
	}

	decision := DecideWriteTrust(ctx, req, prepared.Impact)
	if decision.Auto {
		if result, handled, err := r.autoConfirmWrite(ctx, req, sink, prepared, decision.Source); handled {
			return result, err
		}
		decision = agent.AutoConfirmDecision{Reason: agent.AutoConfirmUnavailable}
	}

	expiresAt := prepared.ExpiresAt
	if err := sink.Send(agent.SSEEvent{
		Type:                    agent.EventToolConfirmRequest,
		ID:                      req.MessageID,
		ToolCallID:              req.ToolCallID,
		Tool:                    req.ToolName,
		Summary:                 prepared.Summary,
		SummaryParams:           prepared.SummaryParams,
		Preview:                 prepared.Preview,
		ExpiresAt:               &expiresAt,
		AutoConfirmReason:       decision.Reason,
		SessionAutoConfirmOffer: decision.SessionGrantOffer,
		ModelIdentityHash:       decision.ModelIdentityHash,
	}); err != nil {
		detachCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = r.RecordDeclinedAction(detachCtx, prepared.ActionID, req.UserID, "cancelled")
		return agent.ToolRuntimeResult{}, err
	}

	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			detachCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			_ = r.RecordDeclined(detachCtx, toExecutionRequest(req, AuditWrite), "cancelled")
			return agent.ToolRuntimeResult{}, ctx.Err()
		case <-ticker.C:
			_ = sink.WriteRaw(": waiting_for_confirmation\n\n")
		case resp := <-prepared.Response:
			if resp.Confirmed {
				if err := sink.Send(agent.SSEEvent{Type: agent.EventToolConfirmed, ID: req.MessageID, ToolCallID: req.ToolCallID, Tool: req.ToolName}); err != nil {
					detachCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
					defer cancel()
					if r.Deps != nil && r.Deps.Confirm != nil {
						r.Deps.Confirm.CancelAction(prepared.ActionID)
					}
					_ = r.RecordDeclinedAction(detachCtx, prepared.ActionID, req.UserID, "cancelled")
					return agent.ToolRuntimeResult{}, err
				}
				return r.executeWrite(ctx, prepared.ActionID, req.UserID)
			}
			reason := resp.Source
			if reason == "" {
				reason = "declined"
			}
			if err := r.RecordDeclinedAction(ctx, prepared.ActionID, req.UserID, reason); err != nil {
				return agent.ToolRuntimeResult{}, err
			}
			if err := sink.Send(agent.SSEEvent{Type: agent.EventToolDeclined, ID: req.MessageID, ToolCallID: req.ToolCallID, Tool: req.ToolName, Reason: reason}); err != nil {
				return agent.ToolRuntimeResult{}, err
			}
			return declinedWrite(reason), nil
		}
	}
}

// autoConfirmWrite resolves the pending confirmation of a prepared write
// server-side with an automatic source, reports it with
// chat.tool_auto_confirmed and runs the write through the same confirmed
// path as a click. handled is false when the confirmation could not be
// resolved; the caller then asks the user.
func (r *AgentToolRuntime) autoConfirmWrite(ctx context.Context, req agent.ToolRuntimeRequest, sink agent.SSESink, prepared *PreparedAction, source string) (agent.ToolRuntimeResult, bool, error) {
	if r.Deps == nil || r.Deps.Confirm == nil || !agent.IsAutoConfirmSource(source) {
		return agent.ToolRuntimeResult{}, false, nil
	}
	if !r.Deps.Confirm.ResolveForUser(ctx, req.UserID, req.SessionID, req.ToolCallID, agent.ConfirmResponse{Confirmed: true, Source: source}) {
		return agent.ToolRuntimeResult{}, false, nil
	}
	// The resolution is also delivered to the waiting channel; nobody waits
	// on it here.
	select {
	case <-prepared.Response:
	default:
	}
	if err := sink.Send(agent.SSEEvent{
		Type:               agent.EventToolAutoConfirmed,
		ID:                 req.MessageID,
		ToolCallID:         req.ToolCallID,
		Tool:               req.ToolName,
		Summary:            prepared.Summary,
		SummaryParams:      prepared.SummaryParams,
		Preview:            prepared.Preview,
		ConfirmationSource: source,
	}); err != nil {
		detachCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		r.Deps.Confirm.CancelAction(prepared.ActionID)
		_ = r.RecordDeclinedAction(detachCtx, prepared.ActionID, req.UserID, "cancelled")
		return agent.ToolRuntimeResult{}, true, err
	}
	result, err := r.executeWrite(ctx, prepared.ActionID, req.UserID)
	return result, true, err
}

func toExecutionRequest(req agent.ToolRuntimeRequest, mode AuditMode) ToolExecutionRequest {
	return ToolExecutionRequest{
		UserID:     req.UserID,
		SessionID:  req.SessionID,
		ToolCallID: req.ToolCallID,
		ToolName:   req.ToolName,
		Args:       req.Args,
		AuditMode:  mode,
		IsAdmin:    req.IsAdmin,
	}
}

func marshalToolResult(result any) string {
	raw, err := json.Marshal(result)
	if err != nil {
		return fmt.Sprint(result)
	}
	return string(raw)
}

// tagNotFoundQuestion returns the English question for a missing tag and the
// params of agent.CodeCreateMissingObject.
func tagNotFoundQuestion(args json.RawMessage) (string, map[string]any) {
	var in struct {
		TagName string `json:"tag_name"`
	}
	_ = json.Unmarshal(args, &in)
	params := map[string]any{agent.ParamObject: agent.MissingObjectTag}
	name := strings.TrimSpace(in.TagName)
	if name == "" {
		return "The tag does not exist yet. Should I create it first?", params
	}
	params[agent.ParamName] = name
	return fmt.Sprintf("The tag %q does not exist yet. Should I create it first?", name), params
}

type ToolQuotaState struct {
	Allowed      bool      `json:"allowed"`
	LimitPerHour int       `json:"limit_per_hour"`
	Remaining    int       `json:"remaining"`
	ResetAt      time.Time `json:"reset_at"`
}

type ToolQuotaLimiter struct {
	db        *database.DB
	mu        sync.Mutex
	windows   map[string]toolQuotaWindow
	now       func() time.Time
	lastSweep time.Time
}

// toolQuotaSweepInterval spaces the sweeps that drop windows past their
// reset time. A window past its reset behaves exactly like a missing one, so
// dropping it changes no quota decision; it only keeps the map from growing
// with every (user, tool) pair ever seen.
const toolQuotaSweepInterval = time.Minute

type toolQuotaWindow struct {
	count   int
	resetAt time.Time
}

func NewToolQuotaLimiter() *ToolQuotaLimiter {
	return NewToolQuotaLimiterWithDB(nil)
}

func NewToolQuotaLimiterWithDB(db *database.DB) *ToolQuotaLimiter {
	return &ToolQuotaLimiter{db: db, windows: make(map[string]toolQuotaWindow), now: time.Now}
}

func (l *ToolQuotaLimiter) Allow(userID, toolName string, limitPerHour int) ToolQuotaState {
	return l.AllowContext(context.Background(), userID, toolName, limitPerHour)
}

func (l *ToolQuotaLimiter) AllowContext(ctx context.Context, userID, toolName string, limitPerHour int) ToolQuotaState {
	if limitPerHour <= 0 {
		return ToolQuotaState{Allowed: true}
	}
	if l == nil {
		l = NewToolQuotaLimiter()
	}
	if l.db != nil && l.db.Pool != nil {
		if _, err := uuid.Parse(userID); err == nil {
			res, err := l.db.AllowAgentRateLimit(ctx, userID, "tool:"+toolName, time.Hour, limitPerHour)
			if err == nil {
				return ToolQuotaState{
					Allowed:      res.Allowed,
					LimitPerHour: res.Limit,
					Remaining:    res.Remaining,
					ResetAt:      res.ResetAt,
				}
			}
			if ctx != nil && ctx.Err() != nil {
				return ToolQuotaState{Allowed: false, LimitPerHour: limitPerHour, Remaining: 0}
			}
			slog.Warn("tool quota DB check failed; falling back to in-memory limiter", "tool", toolName, "error", err)
		}
	}
	clock := l.now
	if clock == nil {
		clock = time.Now
	}
	now := clock().UTC()
	key := userID + "\x00" + toolName
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.windows == nil {
		l.windows = make(map[string]toolQuotaWindow)
	}
	if now.Sub(l.lastSweep) >= toolQuotaSweepInterval {
		for k, w := range l.windows {
			if !now.Before(w.resetAt) {
				delete(l.windows, k)
			}
		}
		l.lastSweep = now
	}
	window := l.windows[key]
	if window.resetAt.IsZero() || !now.Before(window.resetAt) {
		window = toolQuotaWindow{resetAt: now.Add(time.Hour)}
	}
	if window.count >= limitPerHour {
		l.windows[key] = window
		return ToolQuotaState{
			Allowed:      false,
			LimitPerHour: limitPerHour,
			Remaining:    0,
			ResetAt:      window.resetAt,
		}
	}
	window.count++
	l.windows[key] = window
	return ToolQuotaState{
		Allowed:      true,
		LimitPerHour: limitPerHour,
		Remaining:    limitPerHour - window.count,
		ResetAt:      window.resetAt,
	}
}

func (r *AgentToolRuntime) externalConsentManager() *ExternalReadConsentManager {
	if r.Deps.ExternalConsent == nil {
		r.Deps.ExternalConsent = NewExternalReadConsentManager(0)
	}
	return r.Deps.ExternalConsent
}

func withToolQuotaState(result any, quota ToolQuotaState) any {
	raw, err := json.Marshal(result)
	if err != nil {
		return map[string]any{"status": "ok", "result": result, "rate_limit": quota}
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return map[string]any{"status": "ok", "result": result, "rate_limit": quota}
	}
	// Preserve any provider-specific rate_limit already set by the tool (e.g.
	// query_weather_at_point_time or geocode_place) under its original key.
	if _, exists := obj["rate_limit"]; exists {
		obj["tool_rate_limit"] = quota
	} else {
		obj["rate_limit"] = quota
	}
	return obj
}
