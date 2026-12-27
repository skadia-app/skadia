package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/rules"
)

type ActionStatus string

const (
	ActionStatusPending  ActionStatus = "pending"
	ActionStatusExecuted ActionStatus = "executed"
	ActionStatusDeclined ActionStatus = "declined"
	ActionStatusTimeout  ActionStatus = "timeout"
	ActionStatusError    ActionStatus = "error"
)

type CallerContext struct {
	Transport      string   `json:"transport,omitempty"`
	ClientID       string   `json:"client_id,omitempty"`
	AuthSubject    string   `json:"auth_subject,omitempty"`
	Scopes         []string `json:"scopes,omitempty"`
	RequestID      string   `json:"request_id,omitempty"`
	HostApprovalID string   `json:"host_approval_id,omitempty"`
	IsAdmin        bool     `json:"is_admin,omitempty"`
}

type ConfirmableActionRequest struct {
	UserID     string
	SessionID  string
	ToolCallID string
	ToolName   string
	Args       json.RawMessage
	Caller     CallerContext
}

type PreparedAction struct {
	// ImmediateResult is set only for a newly completed, unchanged assignment.
	ImmediateResult map[string]any
	ActionID        string
	ToolName        string
	Summary         string
	SummaryParams   map[string]any
	Preview         any
	ConfirmationURL string
	ExpiresAt       time.Time
	Status          ActionStatus
	Caller          CallerContext
	Response        <-chan agent.ConfirmResponse
	// Impact is the resolved impact of the prepared write
	// (Tool.WriteImpactFor over the prepared arguments). It is set only for
	// a pending action.
	Impact agent.WriteImpact
}

type ActionStatusResult struct {
	CompletedAt *time.Time
	ActionID    string
	ToolName    string
	Status      ActionStatus
	Detail      json.RawMessage
	ExpiresAt   time.Time
	Caller      CallerContext
}

type actionDetail struct {
	Caller CallerContext `json:"caller"`
	Reason string        `json:"reason,omitempty"`
	Error  string        `json:"error,omitempty"`
	Result any           `json:"result,omitempty"`
}

func (e *ExecutionEnvelope) PrepareAction(ctx context.Context, req ConfirmableActionRequest) (*PreparedAction, error) {
	tool, err := e.writeTool(req.ToolName)
	if err != nil {
		return nil, err
	}
	ctx, no := e.authorize(ctx, ToolExecutionRequest{UserID: req.UserID, ToolName: req.ToolName, Args: req.Args, IsAdmin: req.Caller.IsAdmin})
	if no != nil {
		return nil, no.err
	}
	preparedPayload, err := e.prepareWritePayload(ctx, tool, req)
	if err != nil {
		return nil, err
	}
	impact := tool.WriteImpactFor(preparedPayload.Args)
	impact.RequireManualConfirm = impact.RequireManualConfirm || preparedPayload.RequireManualConfirm
	actionReq := req
	actionReq.Args = preparedPayload.Args
	auditRow := auditRowFromAction(actionReq, tool.Name)
	var claimed bool
	var existing *database.AgentAuditRow
	if result := preparedPayload.ImmediateResult; result != nil {
		claimed, existing, err = e.audit().ClaimFinishedAssignment(ctx, auditRow, actionDetailJSON(req.Caller, "", "", result))
	} else {
		claimed, existing, err = e.audit().ClaimPendingChecked(ctx, auditRow, preparedPayload.checkPending)
	}
	if err != nil {
		return nil, err
	}
	if existing == nil {
		return nil, fmt.Errorf("pending audit row missing")
	}
	actionID := formatActionID(existing.ID)
	if claimed && preparedPayload.ImmediateResult != nil {
		return &PreparedAction{
			ActionID: actionID, ToolName: tool.Name, Status: ActionStatusExecuted, Caller: req.Caller,
			ImmediateResult: preparedPayload.ImmediateResult,
		}, nil
	}
	if !claimed {
		comparable := preparedPayload.Args
		if existing.ResultStatus == string(ActionStatusPending) {
			comparable = auditRow.Args
		}
		same := jsonEqualRaw(existing.Args, comparable)
		if existing.ResultStatus != string(ActionStatusPending) && isTagAssignment(tool.Name) {
			same = sameFinishedAssignment(existing.Args, comparable)
		}
		if existing.ToolName != tool.Name || !same {
			return nil, fmt.Errorf("audit slot already exists with different arguments (different tool or arguments)")
		}
		if existing.ResultStatus == string(ActionStatusPending) {
			if e.Deps == nil || e.Deps.Confirm == nil {
				return nil, fmt.Errorf("pending action exists without live confirmation")
			}
			pending, ok := e.Deps.Confirm.PendingAction(actionID)
			if !ok {
				return nil, fmt.Errorf("pending action exists without live confirmation")
			}
			if !jsonEqualRaw(pending.Args, preparedPayload.Args) {
				return nil, fmt.Errorf("pending action already exists with different arguments")
			}
			response, ok := e.Deps.Confirm.PendingActionResponse(actionID)
			if !ok {
				return nil, fmt.Errorf("pending action exists without response channel")
			}
			return &PreparedAction{
				ActionID:      actionID,
				ToolName:      tool.Name,
				Summary:       pending.Summary,
				SummaryParams: preparedPayload.SummaryParams,
				Preview:       previewFromPreparedOrArgs(preparedPayload.Preview, tool.Name, pending.Args),
				ExpiresAt:     pending.ExpiresAt,
				Status:        ActionStatusPending,
				Caller:        callerFromDetail(pending.Metadata),
				Response:      response,
				Impact:        impact,
			}, nil
		}
		return &PreparedAction{
			ActionID:      actionID,
			ToolName:      tool.Name,
			Summary:       preparedPayload.Summary,
			SummaryParams: preparedPayload.SummaryParams,
			Preview:       preparedPayload.Preview,
			Status:        ActionStatus(existing.ResultStatus),
			Caller:        callerFromDetail(existing.ResultDetail),
		}, nil
	}
	if e.Deps == nil || e.Deps.Confirm == nil {
		_ = e.audit().CompletePending(ctx, req.UserID, existing.ID, string(ActionStatusError), actionDetailJSON(req.Caller, "", "confirmation manager is not configured", nil))
		return nil, fmt.Errorf("confirmation manager is not configured")
	}
	expiresAt := time.Now().Add(5 * time.Minute)
	response, err := e.Deps.Confirm.Register(ctx, &agent.PendingConfirm{
		UserID:     req.UserID,
		ActionID:   actionID,
		SessionID:  req.SessionID,
		ToolCallID: req.ToolCallID,
		Tool:       tool.Name,
		Args:       preparedPayload.Args,
		Summary:    preparedPayload.Summary,
		ExpiresAt:  expiresAt,
		Metadata:   actionDetailJSON(req.Caller, "", "", nil),
	})
	if err != nil {
		_ = e.audit().CompletePending(ctx, req.UserID, existing.ID, string(ActionStatusError), actionDetailJSON(req.Caller, "", "confirmation registration failed", nil))
		return nil, err
	}
	return &PreparedAction{
		ActionID:      actionID,
		ToolName:      tool.Name,
		Summary:       preparedPayload.Summary,
		SummaryParams: preparedPayload.SummaryParams,
		Preview:       preparedPayload.Preview,
		ExpiresAt:     expiresAt,
		Status:        ActionStatusPending,
		Caller:        req.Caller,
		Response:      response,
		Impact:        impact,
	}, nil
}

func auditRowFromAction(req ConfirmableActionRequest, toolName string) database.AgentAuditRow {
	return database.AgentAuditRow{
		UserID:     req.UserID,
		SessionID:  req.SessionID,
		ToolCallID: req.ToolCallID,
		ToolName:   toolName,
		Args:       auditArgsJSON(req.Args),
	}
}

func (e *ExecutionEnvelope) ExecuteConfirmedAction(ctx context.Context, actionID, userID string) (any, error) {
	return e.executeAction(ctx, actionID, userID, decodeAuditResult)
}

type existingActionFunc func(*database.AgentAuditRow) (any, error)

func (e *ExecutionEnvelope) executeAction(ctx context.Context, actionID, userID string, existing existingActionFunc) (any, error) {
	id, err := parseActionID(actionID)
	if err != nil {
		return nil, err
	}
	row, err := e.loadActionAuditRow(ctx, id, userID)
	if err != nil {
		return nil, err
	}
	if row.ResultStatus != string(ActionStatusPending) {
		return existing(row)
	}
	if e == nil || e.Deps == nil || e.Deps.Confirm == nil {
		return nil, fmt.Errorf("confirmation manager is not configured")
	}
	confirm, args, ok := e.Deps.Confirm.PeekConfirmedAction(actionID)
	if !ok || !confirm.Confirmed {
		return nil, errors.New("action requires Skadia confirmation")
	}
	if len(bytes.TrimSpace(args)) == 0 {
		err := errors.New("confirmed action is missing prepared arguments")
		_ = e.completePendingActionError(ctx, row, actionID, callerFromConfirmOrDetail(confirm, row.ResultDetail), confirmedAuditSource(confirm), err)
		return nil, err
	}
	req := ToolExecutionRequest{
		UserID:     row.UserID,
		SessionID:  row.SessionID,
		ToolCallID: row.ToolCallID,
		ToolName:   row.ToolName,
		Args:       args,
		AuditMode:  AuditWrite,
	}
	return e.executeConfirmedAuditRow(ctx, actionID, req, row, callerFromConfirmOrDetail(confirm, row.ResultDetail), confirmedAuditSource(confirm), existing)
}

// confirmedAuditSource is the audit confirmation source of a confirmed
// action: the automatic source it was confirmed with, else user.
func confirmedAuditSource(resp agent.ConfirmResponse) string {
	if agent.IsAutoConfirmSource(resp.Source) {
		return resp.Source
	}
	return agent.ConfirmSourceUser
}

// declinedAuditSource is the audit confirmation source of an action that
// did not run: timeout, cancelled, or declined for everything else.
func declinedAuditSource(reason string) string {
	switch reason {
	case agent.ConfirmSourceTimeout:
		return agent.ConfirmSourceTimeout
	case agent.ConfirmSourceCancelled:
		return agent.ConfirmSourceCancelled
	}
	return agent.ConfirmSourceDeclined
}

func (e *ExecutionEnvelope) GetActionStatus(ctx context.Context, actionID, userID string) (*ActionStatusResult, error) {
	id, err := parseActionID(actionID)
	if err != nil {
		return nil, err
	}
	row, err := e.loadActionAuditRow(ctx, id, userID)
	if err != nil {
		return nil, err
	}
	status := ActionStatus(row.ResultStatus)
	caller := callerFromPendingOrDetail(nil, "", row.ResultDetail)
	expiresAt := time.Time{}
	if e != nil && e.Deps != nil && e.Deps.Confirm != nil {
		if pending, ok := e.Deps.Confirm.PendingAction(actionID); ok {
			caller = callerFromDetail(pending.Metadata)
			expiresAt = pending.ExpiresAt
			if status == ActionStatusPending && !pending.ExpiresAt.IsZero() && !pending.ExpiresAt.After(time.Now()) {
				_ = e.RecordDeclinedAction(ctx, actionID, userID, "timeout")
				status = ActionStatusTimeout
			}
		}
	}
	if status == ActionStatusPending && expiresAt.IsZero() && !row.RequestedAt.IsZero() && row.RequestedAt.Add(5*time.Minute).Before(time.Now()) {
		_ = e.RecordDeclinedAction(ctx, actionID, userID, "timeout")
		status = ActionStatusTimeout
		expiresAt = row.RequestedAt.Add(5 * time.Minute)
	}
	return &ActionStatusResult{
		CompletedAt: row.CompletedAt,
		ActionID:    actionID,
		ToolName:    row.ToolName,
		Status:      status,
		Detail:      row.ResultDetail,
		ExpiresAt:   expiresAt,
		Caller:      caller,
	}, nil
}

func (e *ExecutionEnvelope) RecordDeclinedAction(ctx context.Context, actionID, userID, reason string) error {
	id, err := parseActionID(actionID)
	if err != nil {
		return err
	}
	row, err := e.loadActionAuditRow(ctx, id, userID)
	if err != nil {
		return err
	}
	if row.ResultStatus != string(ActionStatusPending) {
		return nil
	}
	caller := callerFromPendingOrDetail(nil, "", row.ResultDetail)
	if e != nil && e.Deps != nil && e.Deps.Confirm != nil {
		caller = callerFromPendingOrDetail(e.Deps.Confirm, actionID, row.ResultDetail)
	}
	status := ActionStatusDeclined
	if reason == string(ActionStatusTimeout) || reason == "timeout" {
		status = ActionStatusTimeout
	}
	err = e.audit().CompletePendingWithSource(ctx, userID, row.ID, string(status), declinedAuditSource(reason), actionDetailJSON(caller, reason, "", nil))
	if err == nil && e != nil && e.Deps != nil && e.Deps.Confirm != nil {
		e.Deps.Confirm.CancelAction(actionID)
	}
	return err
}

func (e *ExecutionEnvelope) loadActionAuditRow(ctx context.Context, id int64, userID string) (*database.AgentAuditRow, error) {
	if e == nil || e.Deps == nil || e.Deps.DB == nil {
		return nil, fmt.Errorf("database is not configured")
	}
	var out *database.AgentAuditRow
	err := e.Deps.DB.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		row, err := scanActionAuditRow(tx.QueryRow(ctx, `
			SELECT id, user_id::text, session_id::text, tool_call_id, tool_name, args, result_status,
			       result_detail, requested_at, completed_at
			FROM agent_audit_log
			WHERE id = $1 AND user_id = $2
		`, id, userID))
		if err != nil {
			return err
		}
		out = row
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func scanActionAuditRow(row pgx.Row) (*database.AgentAuditRow, error) {
	var r database.AgentAuditRow
	if err := row.Scan(
		&r.ID,
		&r.UserID,
		&r.SessionID,
		&r.ToolCallID,
		&r.ToolName,
		&r.Args,
		&r.ResultStatus,
		&r.ResultDetail,
		&r.RequestedAt,
		&r.CompletedAt,
	); err != nil {
		return nil, err
	}
	return &r, nil
}

const (
	actionCompletionAttempts = 3
	actionCompletionTimeout  = 10 * time.Second
)

// maxConcurrentActions bounds the confirmed actions that run at once in this
// process, well below the size of the connection pool.
const maxConcurrentActions = 8

// actionSlots admits confirmed actions. An action holds the transaction that
// records its outcome while its tool reads, or commits a change to the
// workshop journal, over another connection. Without a bound, enough actions
// at once would hold every connection and wait for each other forever.
var actionSlots = make(chan struct{}, maxConcurrentActions)

func (e *ExecutionEnvelope) executeConfirmedAuditRow(ctx context.Context, actionID string, req ToolExecutionRequest, row *database.AgentAuditRow, caller CallerContext, source string, existing existingActionFunc) (any, error) {
	tool, err := e.writeTool(row.ToolName)
	if err != nil {
		_ = e.completePendingActionError(ctx, row, actionID, caller, source, err)
		return nil, err
	}
	// The user can take a right back while the confirmation is open.
	ctx, no := e.authorize(ctx, ToolExecutionRequest{UserID: row.UserID, ToolName: tool.Name, Args: req.Args, IsAdmin: caller.IsAdmin})
	if no != nil {
		_ = e.completePendingActionError(ctx, row, actionID, caller, source, no.err)
		return nil, no.err
	}
	select {
	case actionSlots <- struct{}{}:
		defer func() { <-actionSlots }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	tx, auditRow, err := e.beginPendingAuditTx(ctx, req)
	if err != nil {
		return nil, err
	}
	if tx == nil {
		return existing(auditRow)
	}
	defer tx.Rollback(ctx)
	if e == nil || e.Deps == nil || e.Deps.Confirm == nil {
		return nil, fmt.Errorf("confirmation manager is not configured")
	}
	consumed, consumedArgs, ok := e.Deps.Confirm.ConsumeConfirmedAction(actionID)
	if !ok {
		return nil, errors.New("action requires Skadia confirmation")
	}
	if len(bytes.TrimSpace(consumedArgs)) == 0 {
		_ = tx.Rollback(ctx)
		err := errors.New("confirmed action is missing prepared arguments")
		_ = e.completePendingActionError(ctx, row, actionID, caller, confirmedAuditSource(consumed), err)
		return nil, err
	}
	req.Args = consumedArgs
	// The consumed confirmation is authoritative for its source.
	source = confirmedAuditSource(consumed)
	// A journal entry of the workshop commits before this transaction and
	// carries the name of the action. Completing the action can therefore be
	// repeated: a write in tx was rolled back, and a workshop result from an
	// earlier attempt of this call (including an unchanged no-op) is preserved.
	actionCtx := database.WithWorkshopActionState(ctx)
	complete := func(tx pgx.Tx) (result any, hooks []func(context.Context), execErr, err error) {
		defer tx.Rollback(context.WithoutCancel(ctx))
		result, execErr = tool.ExecuteWrite(database.WithWorkshopRequest(actionCtx, fmt.Sprintf("assistant-action:%d", row.ID)), &WriteExecutionDeps{
			Deps:        e.Deps,
			Tx:          tx,
			AfterCommit: &hooks,
		}, row.UserID, req.Args)
		if execErr != nil {
			return nil, hooks, execErr, nil
		}
		// The write is done; a caller that left must not undo its record.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), actionCompletionTimeout)
		defer cancel()
		if err = e.Deps.DB.CompletePendingAuditWithSource(ctx, tx, row.ID, string(ActionStatusExecuted), source, actionDetailJSON(caller, "", "", result)); err == nil {
			err = tx.Commit(ctx)
		}
		return result, hooks, nil, err
	}
	result, hooks, execErr, err := complete(tx)
	for attempt := 1; err != nil && attempt < actionCompletionAttempts && ctx.Err() == nil; attempt++ {
		if tx, auditRow, err = e.beginPendingAuditTx(ctx, req); err != nil {
			continue
		}
		if tx == nil {
			return existing(auditRow)
		}
		result, hooks, execErr, err = complete(tx)
	}
	if execErr != nil {
		_ = e.audit().CompletePendingWithSource(ctx, row.UserID, row.ID, string(ActionStatusError), source, actionDetailJSON(caller, "", execErr.Error(), nil))
		return nil, execErr
	}
	if err != nil {
		return nil, err
	}
	for _, hook := range hooks {
		if hook != nil {
			go hook(context.Background())
		}
	}
	return result, nil
}

func (e *ExecutionEnvelope) completePendingActionError(ctx context.Context, row *database.AgentAuditRow, actionID string, caller CallerContext, source string, err error) error {
	if row == nil {
		return nil
	}
	completeErr := e.audit().CompletePendingWithSource(ctx, row.UserID, row.ID, string(ActionStatusError), source, actionDetailJSON(caller, "", err.Error(), nil))
	if e != nil && e.Deps != nil && e.Deps.Confirm != nil {
		e.Deps.Confirm.CancelAction(actionID)
	}
	return completeErr
}

func (e *ExecutionEnvelope) actionSummary(ctx context.Context, tool *Tool, req ConfirmableActionRequest) (WriteSummary, error) {
	summary := WriteSummary{Text: tool.Description}
	if tool.SummaryForUser != nil {
		got, err := tool.SummaryForUser(ctx, e.Deps, req.UserID, req.Args)
		if err != nil {
			return WriteSummary{}, err
		}
		if got.Text != "" {
			summary = got
		}
	}
	return summary, nil
}

func (e *ExecutionEnvelope) prepareWritePayload(ctx context.Context, tool *Tool, req ConfirmableActionRequest) (*PreparedWrite, error) {
	out := &PreparedWrite{Args: append(json.RawMessage(nil), req.Args...)}
	if tool.PrepareWrite != nil {
		prepared, err := tool.PrepareWrite(ctx, e.Deps, req.UserID, req.Args)
		if err != nil {
			return nil, err
		}
		if prepared != nil {
			if len(prepared.Args) > 0 {
				out.Args = append(json.RawMessage(nil), prepared.Args...)
				if err := validateArgs(tool.Name, tool.InputSchema, out.Args); err != nil {
					return nil, err
				}
			}
			out.Summary = prepared.Summary
			out.SummaryParams = prepared.SummaryParams
			out.Preview = prepared.Preview
			out.RequireManualConfirm = prepared.RequireManualConfirm
			out.checkPending = prepared.checkPending
			out.ImmediateResult = prepared.ImmediateResult
		}
	}
	if len(out.Args) == 0 {
		out.Args = json.RawMessage(`{}`)
	}
	if out.Summary == "" {
		summaryReq := req
		summaryReq.Args = out.Args
		summary, err := e.actionSummary(ctx, tool, summaryReq)
		if err != nil {
			return nil, err
		}
		out.Summary = summary.Text
		out.SummaryParams = summary.Params
	}
	if out.Preview == nil {
		out.Preview = actionPreview(tool.Name, out.Args)
	}
	return out, nil
}

func previewFromPreparedOrArgs(preview any, toolName string, args json.RawMessage) any {
	if preview != nil {
		return preview
	}
	return actionPreview(toolName, args)
}

func formatActionID(id int64) string {
	return "audit:" + strconv.FormatInt(id, 10)
}

func parseActionID(actionID string) (int64, error) {
	raw, ok := strings.CutPrefix(actionID, "audit:")
	if !ok || raw == "" {
		return 0, fmt.Errorf("invalid action id")
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("invalid action id")
	}
	return id, nil
}

func actionDetailJSON(caller CallerContext, reason, errText string, result any) json.RawMessage {
	raw, _ := json.Marshal(actionDetail{
		Caller: caller,
		Reason: reason,
		Error:  sanitizeAuditError(errText),
		Result: sanitizeAuditValue(result),
	})
	return raw
}

func auditArgsJSON(args json.RawMessage) json.RawMessage {
	var decoded any
	if len(args) > 0 {
		_ = json.Unmarshal(args, &decoded)
	}
	raw, _ := json.Marshal(sanitizeAuditValue(decoded))
	if len(raw) == 0 || string(raw) == "null" {
		return json.RawMessage(`{}`)
	}
	return raw
}

func actionPreview(toolName string, args json.RawMessage) map[string]any {
	var decoded any
	if len(args) > 0 {
		_ = json.Unmarshal(args, &decoded)
	}
	return map[string]any{
		"tool":      toolName,
		"arguments": sanitizeAuditValue(decoded),
	}
}

func sanitizeAuditValue(value any) any {
	switch v := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, child := range v {
			if sensitivePreviewKey(key) {
				out[key] = "[redacted]"
				continue
			}
			if key == "params" && v["action"] == "webhook" {
				if params, ok := child.(map[string]any); ok {
					masked := sanitizeAuditValue(params).(map[string]any)
					raw, _ := params["url"].(string)
					masked["url"], _ = rules.PreviewWebhookURL(raw)
					out[key] = masked
					continue
				}
			}
			out[key] = sanitizeAuditValue(child)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, child := range v {
			out[i] = sanitizeAuditValue(child)
		}
		return out
	default:
		return value
	}
}

func sanitizeAuditError(errText string) string {
	if errText == "" {
		return ""
	}
	return "operation failed"
}

func sensitivePreviewKey(key string) bool {
	key = strings.ToLower(key)
	for _, needle := range []string{"api_key", "apikey", "password", "secret", "serial_number", "serialnumber", "token"} {
		if strings.Contains(key, needle) {
			return true
		}
	}
	return false
}

func jsonEqualRaw(a, b json.RawMessage) bool {
	var left any
	var right any
	if len(a) == 0 {
		a = json.RawMessage(`{}`)
	}
	if len(b) == 0 {
		b = json.RawMessage(`{}`)
	}
	if err := json.Unmarshal(a, &left); err != nil {
		return string(a) == string(b)
	}
	if err := json.Unmarshal(b, &right); err != nil {
		return false
	}
	return reflect.DeepEqual(left, right)
}

func callerFromDetail(raw json.RawMessage) CallerContext {
	var detail actionDetail
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &detail)
	}
	return detail.Caller
}

func callerFromPendingOrDetail(confirm *agent.ConfirmationManager, actionID string, detail json.RawMessage) CallerContext {
	if confirm != nil {
		if pending, ok := confirm.PendingAction(actionID); ok {
			return callerFromDetail(pending.Metadata)
		}
		if resolved, ok := confirm.ResolvedAction(actionID); ok {
			return callerFromDetail(resolved.Metadata)
		}
	}
	return callerFromDetail(detail)
}

func callerFromConfirmOrDetail(resp agent.ConfirmResponse, detail json.RawMessage) CallerContext {
	if len(resp.Metadata) > 0 {
		return callerFromDetail(resp.Metadata)
	}
	return callerFromDetail(detail)
}
