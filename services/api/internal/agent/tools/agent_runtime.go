package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
	"github.com/skadia-app/skadia/services/api/internal/database"
)

type AgentToolRuntime struct {
	Registry *Registry
	Deps     *Deps
	Envelope *ExecutionEnvelope
	Limiter  *ToolQuotaLimiter
}

func NewAgentToolRuntime(reg *Registry, deps *Deps, envelope *ExecutionEnvelope) *AgentToolRuntime {
	if envelope == nil {
		envelope = NewExecutionEnvelope(reg, deps)
	}
	var db *database.DB
	if deps != nil {
		db = deps.DB
	}
	return &AgentToolRuntime{Registry: reg, Deps: deps, Envelope: envelope, Limiter: NewToolQuotaLimiterWithDB(db)}
}

func (r *AgentToolRuntime) AddEnabledWriteTools(filter []string, prefs *agent.ChatPreferences) []string {
	if r == nil || r.Registry == nil {
		return filter
	}
	return r.capabilityFilteredNames(context.Background(), r.Registry.AddEnabledWriteTools(filter, prefs), false)
}

func (r *AgentToolRuntime) Definitions(filter []string, prefs *agent.ChatPreferences) []llmwire.ToolDefinition {
	return r.DefinitionsForUser(filter, prefs, false)
}

// DefinitionsForUser returns visible tool definitions for the caller,
// respecting capabilities, write preferences, and RequiresAdmin fail-closed.
func (r *AgentToolRuntime) DefinitionsForUser(filter []string, prefs *agent.ChatPreferences, isAdmin bool) []llmwire.ToolDefinition {
	if r == nil || r.Registry == nil {
		return nil
	}
	filter = r.capabilityFilteredNames(context.Background(), filter, true)
	if r.Deps != nil && r.Deps.CapabilityProvider != nil && len(filter) == 0 {
		return nil
	}
	return r.Registry.DefinitionsForUser(filter, prefs, isAdmin)
}

func (r *AgentToolRuntime) Execute(ctx context.Context, req agent.ToolRuntimeRequest, sink agent.SSESink) (agent.ToolRuntimeResult, error) {
	if r == nil || r.Registry == nil {
		return agent.ToolRuntimeResult{}, fmt.Errorf("tool registry is not configured")
	}
	tool, ok := r.Registry.Get(req.ToolName)
	if !ok {
		return agent.ToolRuntimeResult{}, fmt.Errorf("unknown tool: %s", req.ToolName)
	}
	if err := CheckToolAdmission(req); err != nil {
		return agent.ToolRuntimeResult{}, err
	}
	if err := requireAdminAccess(ctx, r.Deps, req.UserID, req.IsAdmin, tool); err != nil {
		return agent.ToolRuntimeResult{}, err
	}
	if err := requireToolCapabilities(ctx, r.Deps, tool); err != nil {
		return agent.ToolRuntimeResult{}, err
	}

	switch {
	case tool.AuditMode == AuditPreview && tool.ExecutePreview != nil:
		result, err := r.executeGuardedRead(ctx, req, tool, req.Args, sink, func(execCtx context.Context, args json.RawMessage) (any, error) {
			execReq := toExecutionRequest(req, tool.AuditMode)
			execReq.Args = args
			return r.Envelope.ExecutePreview(execCtx, execReq)
		})
		return agent.ToolRuntimeResult{Result: result, Summary: marshalToolResult(result)}, err
	case tool.AuditMode == AuditRead && tool.Permission == PermissionRead:
		result, err := r.executeGuardedRead(ctx, req, tool, req.Args, sink, func(execCtx context.Context, args json.RawMessage) (any, error) {
			execReq := req
			execReq.Args = args
			return r.executeAuditedRead(withAdminReadAccess(execCtx, req.IsAdmin), execReq, tool)
		})
		return agent.ToolRuntimeResult{Result: result, Summary: marshalToolResult(result)}, err
	case tool.Permission == PermissionRead:
		result, err := r.executeGuardedRead(ctx, req, tool, req.Args, sink, func(execCtx context.Context, args json.RawMessage) (any, error) {
			return r.Registry.ExecuteRead(withAdminReadAccess(execCtx, req.IsAdmin), r.Deps, req.UserID, req.ToolName, args)
		})
		return agent.ToolRuntimeResult{Result: result, Summary: marshalToolResult(result)}, err
	default:
		return r.executeConfirmedWrite(ctx, req, sink, tool)
	}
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

// ValidateToolArgs validates call arguments against the tool's input schema.
func ValidateToolArgs(tool *Tool, args json.RawMessage) error {
	return validateArgs(tool.Name, tool.InputSchema, args)
}

func stringInList(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func (r *AgentToolRuntime) capabilityFilteredNames(ctx context.Context, filter []string, expandEmpty bool) []string {
	if r == nil || r.Registry == nil || r.Deps == nil || r.Deps.CapabilityProvider == nil {
		return filter
	}
	names := filter
	if len(names) == 0 && expandEmpty {
		names = r.Registry.sortedNames()
	}
	out := make([]string, 0, len(names))
	seen := map[string]bool{}
	for _, name := range names {
		if seen[name] {
			continue
		}
		seen[name] = true
		tool, ok := r.Registry.Get(name)
		if !ok {
			continue
		}
		if reason, _ := toolCapabilityUnavailableReason(ctx, r.Deps, tool); reason == "" {
			out = append(out, name)
		}
	}
	return out
}

func (r *AgentToolRuntime) executeGuardedRead(ctx context.Context, req agent.ToolRuntimeRequest, tool *Tool, args json.RawMessage, sink agent.SSESink, exec func(context.Context, json.RawMessage) (any, error)) (any, error) {
	cleanArgs := stripExternalReadConsentArgs(args)
	interactive := sink != nil && r.Deps != nil && r.Deps.Confirm != nil && (tool.AuditMode == "" || tool.AuditMode == AuditNone)

	// Non-SSE fallback for declarative Tool.ExternalRead policies.
	if !interactive {
		if consentResult, ok, err := r.requireExternalReadConsent(ctx, req, tool, cleanArgs, args); ok || err != nil {
			return consentResult, err
		}
	}

	// Atomically consume Tool.RateLimitPerHour ONCE before Pass 1 (never again in Pass 2).
	var quota *ToolQuotaState
	if tool.RateLimitPerHour > 0 {
		state := r.toolQuotaLimiter().AllowContext(ctx, req.UserID, tool.Name, tool.RateLimitPerHour)
		quota = &state
		if !state.Allowed {
			return map[string]any{
				"status":          "rate_limited",
				"blocking_reason": "rate_limited",
				"rate_limit":      state,
			}, nil
		}
	}

	// Interactive confirmation for declarative Tool.ExternalRead policies.
	if interactive && tool.ExternalRead != nil && tool.ExternalRead.Policy == ExternalReadPolicyManualConfirm {
		purpose := tool.ExternalRead.Purpose
		if purpose == "" {
			purpose = tool.Name
		}
		var sanitizedArgs any
		if len(cleanArgs) > 0 {
			var parsed any
			if err := json.Unmarshal(cleanArgs, &parsed); err == nil {
				sanitizedArgs = sanitizeAuditValue(parsed)
			}
		}
		needed := &errExternalReadConfirmNeeded{
			ToolName: tool.Name,
			Purpose:  purpose,
			Summary:  fmt.Sprintf("Run external query for %s (%s)?", tool.Name, purpose),
			Preview: map[string]any{
				"kind":    "external_read",
				"purpose": purpose,
				"tool":    tool.Name,
				"args":    sanitizedArgs,
			},
		}
		declined, confirmed, err := r.confirmExternalRead(ctx, req, needed, sink)
		if err != nil {
			if status := contextBlockStatus(ctx, err); status != "" {
				return map[string]any{
					"status":          status,
					"blocking_reason": status,
				}, nil
			}
			return nil, err
		}
		if !confirmed {
			if quota != nil {
				return withToolQuotaState(declined, *quota), nil
			}
			return declined, nil
		}
		ctx = withExternalReadApproval(ctx, tool.Name, purpose)
	}

	// Pass 1: run with short tool I/O timeout; local hits return immediately with no prompt.
	pass1Ctx := ctx
	if interactive {
		pass1Ctx = withInteractiveExternalConfirm(ctx)
	}
	result, err := r.executeReadWithTimeout(pass1Ctx, tool, cleanArgs, exec)

	// Two-phase interactive confirmation if Pass 1 signaled an external read requiring consent.
	var confirmNeeded *errExternalReadConfirmNeeded
	if interactive && errors.As(err, &confirmNeeded) && confirmNeeded != nil {
		declined, confirmed, confirmErr := r.confirmExternalRead(ctx, req, confirmNeeded, sink)
		if confirmErr != nil {
			if status := contextBlockStatus(ctx, confirmErr); status != "" {
				return map[string]any{
					"status":          status,
					"blocking_reason": status,
				}, nil
			}
			return nil, confirmErr
		}
		if !confirmed {
			if quota != nil {
				return withToolQuotaState(declined, *quota), nil
			}
			return declined, nil
		}
		// Pass 2: run with one-shot approval and a fresh tool I/O timeout (no second ToolQuotaLimiter burn).
		pass2Ctx := withExternalReadApproval(ctx, req.ToolName, confirmNeeded.Purpose)
		result, err = r.executeReadWithTimeout(pass2Ctx, tool, cleanArgs, exec)
	}

	if status := contextBlockStatus(ctx, err); status != "" {
		return map[string]any{
			"status":          status,
			"blocking_reason": status,
		}, nil
	}
	if err != nil {
		return nil, err
	}
	if quota != nil {
		return withToolQuotaState(result, *quota), nil
	}
	return result, nil
}

func (r *AgentToolRuntime) confirmExternalRead(
	ctx context.Context,
	req agent.ToolRuntimeRequest,
	needed *errExternalReadConfirmNeeded,
	sink agent.SSESink,
) (declinedResult any, confirmed bool, err error) {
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
		Summary:    needed.Purpose,
		ExpiresAt:  expiresAt,
	})
	if regErr != nil {
		return nil, false, regErr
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
		Summary:    needed.Summary,
		Preview:    needed.Preview,
		ExpiresAt:  &expiresAt,
	}); sendErr != nil {
		cancelPending()
		return nil, false, sendErr
	}

	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			cancelPending()
			return nil, false, ctx.Err()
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
					return nil, false, sendErr
				}
				detachCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				r.Deps.Confirm.MarkConsumed(detachCtx, req.SessionID, req.ToolCallID)
				cancel()
				return nil, true, nil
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
				return nil, false, sendErr
			}
			return map[string]any{
				"status":          "declined",
				"detail_status":   "user_declined_external_read",
				"blocking_reason": "user_declined",
				"reason":          reason,
				"purpose":         needed.Purpose,
			}, false, nil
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

func (r *AgentToolRuntime) executeReadWithTimeout(ctx context.Context, tool *Tool, args json.RawMessage, exec func(context.Context, json.RawMessage) (any, error)) (any, error) {
	execCtx := ctx
	cancel := func() {}
	if tool.Timeout > 0 {
		execCtx, cancel = context.WithTimeout(ctx, tool.Timeout)
	}
	defer cancel()

	type readResult struct {
		result any
		err    error
	}
	done := make(chan readResult, 1)
	go func() {
		result, err := exec(execCtx, args)
		done <- readResult{result: result, err: err}
	}()

	select {
	case out := <-done:
		return out.result, out.err
	case <-execCtx.Done():
		return nil, execCtx.Err()
	}
}

func contextBlockStatus(parent context.Context, err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, context.Canceled) {
		return "cancelled"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		if parent != nil && errors.Is(parent.Err(), context.Canceled) {
			return "cancelled"
		}
		return "timed_out"
	}
	return ""
}

func (r *AgentToolRuntime) PublicToolCallArgs(toolName string, args json.RawMessage) (json.RawMessage, bool) {
	if r == nil || r.Registry == nil {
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

func (r *AgentToolRuntime) executeAuditedRead(ctx context.Context, req agent.ToolRuntimeRequest, tool *Tool) (any, error) {
	if r == nil || r.Deps == nil || r.Deps.DB == nil || r.Deps.Audit == nil {
		return nil, fmt.Errorf("audited read tool requires audit storage")
	}
	args := req.Args
	var tables []string
	if tool.Name == "run_sql" {
		args, tables = runSQLAuditArgs(req.Args)
	}
	claimed, row, err := r.Deps.Audit.ClaimPending(ctx, databaseAgentAuditRow(req, tool.Name, args))
	if err != nil {
		return nil, err
	}
	// Audited reads never reuse an earlier call, even with identical arguments.
	if !claimed || row == nil || row.ResultStatus != "pending" {
		return nil, agent.ErrReadAuditConflict
	}
	result, execErr := r.Registry.ExecuteRead(ctx, r.Deps, req.UserID, req.ToolName, req.Args)
	status := "executed"
	if execErr != nil {
		status = "error"
	}
	detail := json.RawMessage(nil)
	if tool.Name == "run_sql" {
		detail = runSQLAuditDetail(tables, runSQLResultRowCount(result), execErr)
	}
	// The reservation is already committed, even if the read was cancelled.
	auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := r.Deps.Audit.CompleteRead(auditCtx, req.UserID, row.ID, status, detail); err != nil {
		return nil, err
	}
	return result, execErr
}

func (r *AgentToolRuntime) executeConfirmedWrite(ctx context.Context, req agent.ToolRuntimeRequest, sink agent.SSESink, tool *Tool) (agent.ToolRuntimeResult, error) {
	prepared, err := r.Envelope.PrepareAction(ctx, ConfirmableActionRequest{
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
		return agent.ToolRuntimeResult{}, err
	}
	if prepared.Status != ActionStatusPending {
		status, err := r.Envelope.GetActionStatus(ctx, prepared.ActionID, req.UserID)
		if err != nil {
			return agent.ToolRuntimeResult{}, err
		}
		var cached any
		_ = json.Unmarshal(status.Detail, &cached)
		return agent.ToolRuntimeResult{Result: cached, Summary: string(status.Detail)}, nil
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
		_ = r.Envelope.RecordDeclinedAction(detachCtx, prepared.ActionID, req.UserID, "cancelled")
		return agent.ToolRuntimeResult{}, err
	}

	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			detachCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			_ = r.Envelope.RecordDeclined(detachCtx, toExecutionRequest(req, AuditWrite), "cancelled")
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
					_ = r.Envelope.RecordDeclinedAction(detachCtx, prepared.ActionID, req.UserID, "cancelled")
					return agent.ToolRuntimeResult{}, err
				}
				result, err := r.Envelope.ExecuteConfirmedAction(ctx, prepared.ActionID, req.UserID)
				return agent.ToolRuntimeResult{Result: result, Summary: marshalToolResult(result)}, err
			}
			reason := resp.Source
			if reason == "" {
				reason = "declined"
			}
			if err := r.Envelope.RecordDeclinedAction(ctx, prepared.ActionID, req.UserID, reason); err != nil {
				return agent.ToolRuntimeResult{}, err
			}
			if err := sink.Send(agent.SSEEvent{Type: agent.EventToolDeclined, ID: req.MessageID, ToolCallID: req.ToolCallID, Tool: req.ToolName, Reason: reason}); err != nil {
				return agent.ToolRuntimeResult{}, err
			}
			return agent.ToolRuntimeResult{Result: map[string]string{"status": "USER_DECLINED", "reason": reason}, Summary: "USER_DECLINED: " + reason}, nil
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
		_ = r.Envelope.RecordDeclinedAction(detachCtx, prepared.ActionID, req.UserID, "cancelled")
		return agent.ToolRuntimeResult{}, true, err
	}
	result, err := r.Envelope.ExecuteConfirmedAction(ctx, prepared.ActionID, req.UserID)
	return agent.ToolRuntimeResult{Result: result, Summary: marshalToolResult(result)}, true, err
}

func databaseAgentAuditRow(req agent.ToolRuntimeRequest, toolName string, args json.RawMessage) database.AgentAuditRow {
	return database.AgentAuditRow{
		UserID:     req.UserID,
		SessionID:  req.SessionID,
		ToolCallID: req.ToolCallID,
		ToolName:   toolName,
		Args:       args,
	}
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

func (r *AgentToolRuntime) toolQuotaLimiter() *ToolQuotaLimiter {
	if r.Limiter == nil {
		var db *database.DB
		if r.Deps != nil {
			db = r.Deps.DB
		}
		r.Limiter = NewToolQuotaLimiterWithDB(db)
	}
	return r.Limiter
}

func (r *AgentToolRuntime) externalConsentManager() *ExternalReadConsentManager {
	if r.Deps == nil {
		r.Deps = &Deps{}
	}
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
