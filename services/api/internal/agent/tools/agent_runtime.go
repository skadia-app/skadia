package tools

import (
	"context"
	"encoding/json"
	"errors"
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
// every decision about rights and every execution to the Gateway. Everything it
// asks for comes through the access of the assistant.
type AgentToolRuntime struct {
	*Gateway
}

func NewAgentToolRuntime(gateway *Gateway) *AgentToolRuntime {
	return &AgentToolRuntime{Gateway: gateway}
}

// ToolCatalog implements agent.ToolRuntime. The rights in it also decide which
// earlier results are replayed. When they cannot be loaded, the chat goes on
// with what is left and says so (ToolCatalog.RightsUnavailable).
func (r *AgentToolRuntime) ToolCatalog(ctx context.Context, req agent.ToolCatalogRequest) agent.ToolCatalog {
	req.Access = agent.Assistant()
	catalog, _ := r.Catalog(ctx, req)
	return catalog
}

func (r *AgentToolRuntime) Execute(ctx context.Context, req agent.ToolRuntimeRequest, sink agent.SSESink) (agent.ToolRuntimeResult, error) {
	if r == nil || r.Gateway == nil || r.Registry == nil {
		return agent.ToolRuntimeResult{}, errNoRegistry
	}
	tool, ok := r.Registry.Get(req.ToolName)
	if !ok {
		return agent.ToolRuntimeResult{}, fmt.Errorf("%w: %s", agent.ErrUnknownTool, req.ToolName)
	}
	ctx, err := r.account(ctx, req.UserID)
	if err != nil {
		return refusedCall(err), err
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
		return fmt.Errorf("%w: %s", agent.ErrToolNotOffered, req.ToolName)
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
	switch tool.Name {
	case "dry_run_rule", previewSelectionTool, "get_activity_detail", "get_activity_tags", "get_isochrone", weatherToolName:
		// Validate the original keys and numbers before any consent stripping or rounding.
	default:
		call.Args = stripExternalReadConsentArgs(req.Args)
	}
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
		if parsed, err := decodeReadArgs(call.Args); err == nil {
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
	return withExternalReadApproval(ctx, tool.Name, purpose, nil), agent.ToolRuntimeResult{}, nil
}

func unansweredExternalRead(ctx context.Context, err error) (agent.ToolRuntimeResult, error) {
	if errors.Is(err, errDecisionUnknown) {
		return unknownDecision(), nil
	}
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
	owner, err := r.Deps.Confirm.RegisterChat(ctx, agent.PendingConfirm{
		UserID: req.UserID, SessionID: req.SessionID, ToolCallID: req.ToolCallID, Kind: agent.ConfirmKindExternalRead, Tool: req.ToolName, Summary: purpose,
	})
	if err != nil {
		return "", false, err
	}
	defer owner.Detach()
	resp, err := askForConfirmation(ctx, sink, owner, agent.SSEEvent{
		ID: req.MessageID, ToolCallID: req.ToolCallID, Tool: req.ToolName, Summary: summary, Preview: preview,
	}, nil)
	if err == nil && resp.Confirmed {
		if _, _, ok := owner.Consume(ctx); !ok {
			cancelConfirmation(ctx, owner)
			err = errDecisionUnknown
		}
	}
	if err != nil {
		if errors.Is(err, errDecisionUnknown) {
			return "", false, err
		}
		cancelConfirmation(ctx, owner)
		return "", false, err
	}
	return resp.Source, resp.Confirmed, nil
}

func (r *AgentToolRuntime) requireExternalReadConsent(ctx context.Context, req agent.ToolRuntimeRequest, tool *Tool, cleanArgs, originalArgs json.RawMessage) (any, bool, error) {
	if tool.ExternalRead == nil || tool.ExternalRead.Policy != ExternalReadPolicyManualConfirm {
		return nil, false, nil
	}
	manager := r.Deps.ExternalConsent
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
		if toolName == "dry_run_rule" {
			return agent.PublicRulePreviewArgs(args), true
		}
		clean := stripExternalReadConsentArgs(args)
		if parsed, err := decodeReadArgs(clean); err == nil {
			if toolName == previewSelectionTool {
				limitEnteredActivityIDs(parsed)
			}
			if sanitized, err := json.Marshal(sanitizeAuditValue(parsed)); err == nil {
				return sanitized, true
			}
		}
		return clean, true
	}
	return nil, false
}

func (r *AgentToolRuntime) executeConfirmedWrite(ctx context.Context, req agent.ToolRuntimeRequest, sink agent.SSESink) (agent.ToolRuntimeResult, error) {
	prepared, err := r.prepareAction(ctx, ConfirmableActionRequest{
		UserID:     req.UserID,
		SessionID:  req.SessionID,
		ToolCallID: req.ToolCallID,
		ToolName:   req.ToolName,
		Args:       req.Args,
		Caller:     CallerContext{Transport: "internal_chat", Access: agent.Assistant(), IsAdmin: req.IsAdmin},
	}, true)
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
		if errors.Is(err, errDecisionUnknown) {
			return unknownDecision(), nil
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
		return priorActionResult(status.ToolName, status.Status, status.Detail, status.CompletedAt), nil
	}

	owner := prepared.registration
	if owner == nil {
		return runtimeResult(map[string]string{"status": "pending"}, agent.OutcomeUnknown, "in_progress"), nil
	}
	defer owner.Detach()
	wait, stop := context.WithDeadline(ctx, owner.WaitUntil())
	defer stop()
	decision := DecideWriteTrust(wait, req, prepared.Impact)
	event := agent.SSEEvent{ID: req.MessageID, ToolCallID: req.ToolCallID, Tool: req.ToolName, Summary: prepared.Summary, SummaryParams: prepared.SummaryParams, Preview: prepared.Preview, ConfirmationID: owner.ID()}
	if r.boundWrite(req.ToolName) != nil {
		return r.decideBoundWrite(ctx, wait, sink, prepared, event, decision, req)
	}
	resp, err := requestWriteDecision(ctx, wait, sink, owner, event, decision, nil)
	if errors.Is(err, errDecisionUnknown) {
		return unknownDecision(), nil
	}
	if err == nil && resp.Confirmed {
		return r.executeApprovedChatWrite(ctx, prepared, req.UserID)
	}
	cleanup, cancel := confirmationCleanup(ctx, owner)
	defer cancel()
	if err != nil && (resp.Confirmed || resp.Source == "") {
		if finishErr := r.cancelChatWrite(cleanup, prepared, req.UserID); finishErr != nil {
			err = errors.Join(err, finishErr)
		}
		return agent.ToolRuntimeResult{}, err
	}
	if finishErr := r.finishDeclinedChatWrite(cleanup, prepared, req.UserID, resp.Source); finishErr != nil {
		return agent.ToolRuntimeResult{}, errors.Join(err, finishErr)
	}
	return declinedWrite(resp.Source), err
}

func (r *AgentToolRuntime) executeApprovedChatWrite(ctx context.Context, prepared *PreparedAction, user string) (agent.ToolRuntimeResult, error) {
	result, err := r.executeOwnedWrite(ctx, prepared.ActionID, user, prepared.registration)
	if err == nil {
		return result, nil
	}
	// Cancellation and its audit completion share one cleanup budget,
	// even if the decision deadline passed while acquiring the slot.
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if finishErr := r.cancelChatWrite(cleanup, prepared, user); finishErr != nil {
		return result, errors.Join(err, finishErr)
	}
	if errors.Is(err, errDecisionUnknown) {
		return unknownDecision(), nil
	}
	return result, err
}

func (r *AgentToolRuntime) cancelChatWrite(ctx context.Context, prepared *PreparedAction, user string) error {
	before, cancelled := prepared.registration.Cancel(ctx)
	if !cancelled {
		if before.Source != "" {
			return r.finishDeclinedChatWrite(ctx, prepared, user, before.Source)
		}
		// Consumption may have won. Only the winner can complete the audit.
		return nil
	}
	if before.Confirmed {
		return r.finishChatAction(ctx, prepared, user, ActionStatusError, before.Source, "cancelled")
	}
	return r.finishDeclinedChatWrite(ctx, prepared, user, agent.ConfirmSourceCancelled)
}

func (r *AgentToolRuntime) finishDeclinedChatWrite(ctx context.Context, prepared *PreparedAction, user, reason string) error {
	status := ActionStatusDeclined
	if reason == agent.ConfirmSourceTimeout {
		status = ActionStatusTimeout
	}
	return r.finishChatAction(ctx, prepared, user, status, declinedAuditSource(reason), reason)
}

func (r *AgentToolRuntime) finishChatAction(ctx context.Context, p *PreparedAction, user string, status ActionStatus, source, reason string) error {
	id, err := parseActionID(p.ActionID)
	if err != nil {
		return err
	}
	// Only the pending-row update is retried, within the same cleanup budget.
	detail := actionDetailJSON(p.Caller, reason, "", nil)
	for range actionCompletionAttempts {
		err = r.audit().CompletePendingWithSource(ctx, user, id, string(status), source, detail)
		if err == nil || ctx.Err() != nil {
			break
		}
	}
	if err != nil {
		return fmt.Errorf("complete chat action audit: %w", err)
	}
	return nil
}

func toExecutionRequest(req agent.ToolRuntimeRequest, mode AuditMode) ToolExecutionRequest {
	return ToolExecutionRequest{
		UserID:     req.UserID,
		Access:     agent.Assistant(),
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
