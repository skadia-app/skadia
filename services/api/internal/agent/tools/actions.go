package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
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
	// Access is the access the change comes through; its rights count until
	// the change starts.
	Access         agent.AccessRef `json:"access"`
	Transport      string          `json:"transport,omitempty"`
	ClientID       string          `json:"client_id,omitempty"`
	AuthSubject    string          `json:"auth_subject,omitempty"`
	Scopes         []string        `json:"scopes,omitempty"`
	RequestID      string          `json:"request_id,omitempty"`
	HostApprovalID string          `json:"host_approval_id,omitempty"`
	IsAdmin        bool            `json:"is_admin,omitempty"`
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
	registration *agent.ChatRegistration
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
	Interactive bool          `json:"interactive,omitempty"`
	Caller      CallerContext `json:"caller"`
	Reason      string        `json:"reason,omitempty"`
	Error       string        `json:"error,omitempty"`
	Result      any           `json:"result,omitempty"`
}

func (e *ExecutionEnvelope) PrepareAction(ctx context.Context, req ConfirmableActionRequest) (*PreparedAction, error) {
	return e.prepareAction(ctx, req, false)
}

func (e *ExecutionEnvelope) prepareAction(ctx context.Context, req ConfirmableActionRequest, interactive bool) (*PreparedAction, error) {
	if database.IsOperationCall(req.ToolCallID) {
		return nil, agent.ErrToolForbidden
	}
	req.UserID = agent.CanonicalConfirmationID(req.UserID)
	req.SessionID = agent.CanonicalConfirmationID(req.SessionID)

	tool, err := e.writeTool(req.ToolName)
	if err != nil {
		return nil, err
	}
	ctx, no := e.authorize(ctx, ToolExecutionRequest{UserID: req.UserID, Access: req.Caller.Access, ToolName: req.ToolName, Args: req.Args, IsAdmin: req.Caller.IsAdmin})
	if no != nil {
		if tool.Bound != nil {
			if earlier, err := e.repeatEarlierInput(ctx, tool, req, interactive); earlier != nil || err != nil {
				return earlier, err
			}
		}
		return nil, no.err
	}
	if tool.Bound != nil {
		return e.prepareBoundWrite(ctx, tool, req, interactive)
	}
	if finished, err := e.finishedRepeat(ctx, tool, req); err != nil || finished != nil {
		return finished, err
	}
	preparedPayload, err := e.withServices(ctx, req.UserID).prepareWritePayload(dbaccount.AsReadOnly(ctx), tool, req)
	if err != nil {
		return nil, err
	}
	impact := tool.WriteImpactFor(preparedPayload.Args)
	impact.RequireManualConfirm = impact.RequireManualConfirm || preparedPayload.RequireManualConfirm
	actionReq := req
	actionReq.Args = preparedPayload.Args
	auditRow := auditRowFromAction(actionReq, tool.Name)
	// Retain the access and the transport marker. The marker distinguishes a
	// lost non-chat preparation from an orphaned interactive audit slot; an
	// entry without an access would belong to the assistant.
	if interactive || req.Caller.Transport != "" || !req.Caller.Access.IsAssistant() {
		auditRow.ResultDetail, _ = json.Marshal(actionDetail{Caller: CallerContext{Transport: req.Caller.Transport, Access: req.Caller.Access}, Interactive: interactive})
	}
	var claimed bool
	var existing *database.AgentAuditRow
	if result := preparedPayload.ImmediateResult; result != nil {
		claimed, existing, err = e.audit().ClaimFinishedAssignment(ctx, auditRow, actionDetailJSON(req.Caller, "", "", result))
	} else {
		claimed, existing, err = e.claimPending(ctx, auditRow, preparedPayload.checkPending)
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
		return e.existingPreparation(ctx, req, existing, auditRow.Args, preparedPayload, impact, interactive)
	}
	if e.Deps == nil || e.Deps.Confirm == nil {
		_ = e.audit().CompletePending(ctx, req.UserID, existing.ID, string(ActionStatusError), actionDetailJSON(req.Caller, "", "confirmation manager is not configured", nil))
		return nil, fmt.Errorf("confirmation manager is not configured")
	}
	pending := agent.PendingConfirm{
		UserID:     req.UserID,
		ActionID:   actionID,
		SessionID:  req.SessionID,
		ToolCallID: req.ToolCallID,
		Tool:       tool.Name,
		Args:       preparedPayload.Args,
		Summary:    preparedPayload.Summary,
		Metadata:   actionDetailJSON(req.Caller, "", "", nil),
	}
	var registration *agent.ChatRegistration
	var response <-chan agent.ConfirmResponse
	if interactive {
		registration, err = e.Deps.Confirm.RegisterChat(ctx, pending)
		if err == nil {
			response = registration.Response()
			pending.ExpiresAt = registration.ExpiresAt()
		}
	} else {
		response, err = e.Deps.Confirm.Register(ctx, &pending)
	}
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
		ExpiresAt:     pending.ExpiresAt,
		registration:  registration,
		Status:        ActionStatusPending,
		Caller:        req.Caller,
		Response:      response,
		Impact:        impact,
	}, nil
}

// claimPending reserves the entry of a call and runs the optional check on it.
func (e *ExecutionEnvelope) claimPending(ctx context.Context, row database.AgentAuditRow, open openPendingCheck) (bool, *database.AgentAuditRow, error) {
	if open == nil {
		return e.audit().ClaimPending(ctx, row)
	}
	check, done, err := open(dbaccount.AsReadOnly(ctx))
	if err != nil {
		return false, nil, err
	}
	defer done()
	return e.audit().ClaimPendingChecked(ctx, row, func(call context.Context) error { return check(dbaccount.AsReadOnly(call)) })
}

// finishedRepeat returns the finished action a call repeats, nil if there is
// none.
func (e *ExecutionEnvelope) finishedRepeat(ctx context.Context, tool *Tool, req ConfirmableActionRequest) (*PreparedAction, error) {
	if tool.RepeatsFinished == nil || e.Deps == nil || e.Deps.DB == nil {
		return nil, nil
	}
	row, err := e.readAudit(ctx, req.UserID, func(q database.Querier) (*database.AgentAuditRow, error) {
		row, err := e.loadAuditSlot(ctx, q, req.UserID, req.SessionID, req.ToolCallID)
		if errors.Is(err, errNoAuditSlot) {
			return nil, nil
		}
		return row, err
	})
	if err != nil || row == nil || row.ResultStatus == string(ActionStatusPending) || row.ToolName != tool.Name || !tool.RepeatsFinished(row.Args, req.Args) {
		return nil, err
	}
	return &PreparedAction{
		ActionID: formatActionID(row.ID), ToolName: row.ToolName, Status: ActionStatus(row.ResultStatus),
		Caller: callerFromDetail(row.ResultDetail),
	}, nil
}

func (e *ExecutionEnvelope) existingPreparation(ctx context.Context, req ConfirmableActionRequest, existing *database.AgentAuditRow, auditArgs json.RawMessage, preparedPayload *PreparedWrite, impact agent.WriteImpact, interactive bool) (*PreparedAction, error) {
	actionID := formatActionID(existing.ID)

	comparable := preparedPayload.Args
	if existing.ResultStatus == string(ActionStatusPending) {
		comparable = auditArgs
	}
	same := jsonEqualRaw(existing.Args, comparable)
	if existing.ResultStatus != string(ActionStatusPending) && existing.ToolName == "tag_activity" {
		same = sameFinishedAssignment(existing.Args, comparable)
	}
	if existing.ToolName != req.ToolName || !same {
		return nil, fmt.Errorf("%w: audit slot already exists with different arguments (different tool or arguments)", agent.ErrConfirmationConflict)
	}
	if existing.ResultStatus == string(ActionStatusPending) {
		return e.repeatPendingAction(ctx, req, actionID, preparedPayload, impact, interactive)
	}
	return &PreparedAction{
		ActionID:      actionID,
		ToolName:      existing.ToolName,
		Summary:       preparedPayload.Summary,
		SummaryParams: preparedPayload.SummaryParams,
		Preview:       preparedPayload.Preview,
		Status:        ActionStatus(existing.ResultStatus),
		Caller:        callerFromDetail(existing.ResultDetail),
	}, nil
}

func (e *ExecutionEnvelope) repeatPendingAction(ctx context.Context, req ConfirmableActionRequest, actionID string, preparedPayload *PreparedWrite, impact agent.WriteImpact, interactive bool) (*PreparedAction, error) {
	if e.Deps == nil || e.Deps.Confirm == nil {
		return nil, fmt.Errorf("%w: pending action exists without live confirmation", agent.ErrConfirmationConflict)
	}
	pending, err := e.Deps.Confirm.PendingAction(ctx, actionID)
	if err != nil {
		return nil, err
	}
	if pending == nil {
		return nil, fmt.Errorf("%w: pending action exists without live confirmation", agent.ErrConfirmationConflict)
	}
	if pending.Interactive() != interactive || pending.UserID != req.UserID || pending.SessionID != req.SessionID || pending.ToolCallID != req.ToolCallID || pending.Tool != req.ToolName || !jsonEqualRaw(pending.Args, preparedPayload.Args) {
		return nil, fmt.Errorf("%w: pending action already exists with different arguments", agent.ErrConfirmationConflict)
	}
	if interactive {
		return &PreparedAction{ActionID: actionID, ToolName: req.ToolName, Status: ActionStatusPending}, nil
	}
	response, err := e.Deps.Confirm.PendingActionResponse(ctx, actionID)
	if err != nil {
		return nil, err
	}
	if response == nil {
		return nil, fmt.Errorf("pending action exists without response channel")
	}
	return &PreparedAction{
		ActionID:      actionID,
		ToolName:      req.ToolName,
		Summary:       pending.Summary,
		SummaryParams: preparedPayload.SummaryParams,
		Preview:       previewFromPreparedOrArgs(preparedPayload.Preview, req.ToolName, pending.Args),
		ExpiresAt:     pending.ExpiresAt,
		Status:        ActionStatusPending,
		Caller:        callerFromDetail(pending.Metadata),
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
	return e.executeAction(ctx, actionID, userID, nil, decodeAuditResult)
}

type existingActionFunc func(*database.AgentAuditRow) (any, error)

func (e *ExecutionEnvelope) executeAction(ctx context.Context, actionID, userID string, owner *agent.ChatRegistration, existing existingActionFunc) (any, error) {
	ctx, row, err := e.accountAction(ctx, actionID, userID)
	if err != nil {
		return nil, err
	}
	return e.executeLoadedAction(ctx, actionID, row, owner, existing)
}

// The initial lookup identifies the call. Before consuming confirmation,
// recheck the audit status under the lock.
func (e *ExecutionEnvelope) executeLoadedAction(ctx context.Context, actionID string, row *database.AgentAuditRow, owner *agent.ChatRegistration, existing existingActionFunc) (any, error) {
	if row.ResultStatus != string(ActionStatusPending) {
		return existing(row)
	}
	if e == nil || e.Deps == nil || e.Deps.Confirm == nil {
		return nil, fmt.Errorf("confirmation manager is not configured")
	}
	if tool, ok := e.Registry.Get(row.ToolName); ok && tool.Bound != nil {
		return e.executeBoundWrite(ctx, tool, row, owner, existing)
	}
	var confirm agent.ConfirmResponse
	var args json.RawMessage
	if owner != nil {
		var ok bool
		confirm, args, ok = owner.PreparedWrite(ctx, row.UserID, row.SessionID, row.ToolCallID, row.ToolName, actionID)
		if !ok {
			return nil, errDecisionUnknown
		}
	} else {
		var err error
		confirm, args, err = e.Deps.Confirm.PeekConfirmedAction(ctx, actionID)
		if err != nil {
			return nil, err
		}
	}
	if !confirm.Confirmed {
		latest, err := e.loadActionAuditRow(ctx, row.ID, row.UserID)
		if err != nil {
			return nil, err
		}
		if latest.ResultStatus != string(ActionStatusPending) {
			return existing(latest)
		}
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
	return e.executeConfirmedAuditRow(ctx, actionID, req, row, callerFromConfirmOrDetail(confirm, row.ResultDetail), confirmedAuditSource(confirm), owner, existing)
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
	ctx, row, err := e.accountAction(ctx, actionID, userID)
	if err != nil {
		return nil, err
	}
	out := &ActionStatusResult{CompletedAt: row.CompletedAt, ActionID: actionID, ToolName: row.ToolName,
		Status: ActionStatus(row.ResultStatus), Detail: row.ResultDetail, Caller: callerFromDetail(row.ResultDetail)}
	// The audit row alone answers for a finished action.
	if out.Status != ActionStatusPending {
		return out, nil
	}
	if e.boundWrite(row.ToolName) != nil {
		if row, err = e.settleWrite(ctx, row, settlement{}); err != nil {
			return nil, err
		}
		bound, _ := boundRequestOf(row)
		out.CompletedAt, out.Status, out.Detail, out.ExpiresAt = row.CompletedAt, ActionStatus(row.ResultStatus), row.ResultDetail, bound.ExpiresAt
		return out, nil
	}
	registration, err := e.Deps.Confirm.ActionRegistration(ctx, actionID)
	if err != nil {
		return nil, err
	}
	if registration != nil {
		out.Caller = callerFromDetail(registration.Metadata)
		out.ExpiresAt = registration.ExpiresAt
	} else if abandonedAction(row) {
		if err := e.RecordDeclinedAction(ctx, actionID, userID, "timeout"); err != nil {
			return nil, err
		}
		out.Status = ActionStatusTimeout
		out.ExpiresAt = row.RequestedAt.Add(5 * time.Minute)
	}
	return out, nil
}

func abandonedAction(row *database.AgentAuditRow) bool {
	var detail actionDetail
	_ = json.Unmarshal(row.ResultDetail, &detail)
	return !detail.Interactive && detail.Caller.Transport != "" && detail.Caller.Transport != "internal_chat" && !row.RequestedAt.IsZero() && row.RequestedAt.Add(5*time.Minute).Before(time.Now())
}

func (e *ExecutionEnvelope) RecordDeclinedAction(ctx context.Context, actionID, userID, reason string) error {
	ctx, row, err := e.accountAction(ctx, actionID, userID)
	if err != nil {
		return err
	}
	if row.ResultStatus != string(ActionStatusPending) {
		return nil
	}
	if err := checkNonInteractive(row); err != nil {
		return err
	}
	if e.boundWrite(row.ToolName) != nil {
		_, err := e.settleWrite(ctx, row, declinedSettlement(reason))
		return err
	}
	caller := callerFromDetail(row.ResultDetail)
	pending, err := e.Deps.Confirm.ActionRegistration(ctx, actionID)
	if err != nil {
		return err
	}
	if pending != nil {
		caller = callerFromDetail(pending.Metadata)
	}
	status := ActionStatusDeclined
	if reason == string(ActionStatusTimeout) || reason == "timeout" {
		status = ActionStatusTimeout
	}
	err = e.audit().CompletePendingWithSource(ctx, userID, row.ID, string(status), declinedAuditSource(reason), actionDetailJSON(caller, reason, "", nil))
	if err == nil && e != nil && e.Deps != nil && e.Deps.Confirm != nil {
		e.Deps.Confirm.CancelAction(ctx, actionID)
	}
	return err
}

func (e *ExecutionEnvelope) accountAction(ctx context.Context, actionID, userID string) (context.Context, *database.AgentAuditRow, error) {
	ctx, err := e.account(ctx, userID)
	if err != nil {
		return ctx, nil, err
	}
	id, err := parseActionID(actionID)
	if err != nil {
		return ctx, nil, err
	}
	row, err := e.loadActionAuditRow(ctx, id, userID)
	return ctx, row, err
}

func (e *ExecutionEnvelope) loadActionAuditRow(ctx context.Context, id int64, userID string) (*database.AgentAuditRow, error) {
	if e == nil || e.Deps == nil || e.Deps.DB == nil {
		return nil, fmt.Errorf("database is not configured")
	}
	return e.readAudit(ctx, userID, func(q database.Querier) (*database.AgentAuditRow, error) {
		return e.scanActionAuditRow(q.QueryRow(ctx, actionAuditSelect+" WHERE id=$1 AND user_id=$2", id, userID))
	})
}

const actionAuditSelect = `SELECT id, user_id::text, session_id::text, tool_call_id, tool_name, args, result_status,
	result_detail, requested_at, completed_at FROM agent_audit_log`

// A single lookup can use the connection's account binding directly.
// Legacy connections need a transaction for the local account setting.
func (e *ExecutionEnvelope) readAudit(ctx context.Context, userID string, read func(database.Querier) (*database.AgentAuditRow, error)) (*database.AgentAuditRow, error) {
	db := e.Deps.DB
	if db.Accounts.Enabled() {
		return read(db.Pool)
	}
	var row *database.AgentAuditRow
	err := db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		var err error
		row, err = read(tx)
		return err
	})
	return row, err
}

// scanActionAuditRow treats the entries of reads and previews as missing. They
// are not write requests: nobody may confirm, decline or expire them, or learn
// their content through an action.
func (e *ExecutionEnvelope) scanActionAuditRow(row pgx.Row) (*database.AgentAuditRow, error) {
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
	if e.readsOnly(r.ToolName) || database.IsOperationCall(r.ToolCallID) {
		return nil, pgx.ErrNoRows
	}
	return &r, nil
}

func (e *ExecutionEnvelope) readsOnly(toolName string) bool {
	if toolName == "dry_run_rule" {
		return true
	}
	if e.Registry == nil {
		return false
	}
	tool, known := e.Registry.Get(toolName)
	return known && tool.Permission == PermissionRead
}

const (
	actionCompletionAttempts = 3
	actionCompletionTimeout  = 10 * time.Second
)

// maxConcurrentActions bounds the confirmed actions that run at once in this
// process, well below the size of the connection pool.
const maxConcurrentActions = 8

// actionSlots admits confirmed actions. An action holds the transaction that
// records its outcome while its tool reads over another
// connection. Without a bound, enough actions
// at once would hold every connection and wait for each other forever.
var actionSlots = make(chan struct{}, maxConcurrentActions)

func admitAction(ctx context.Context) (func(), error) {
	select {
	case actionSlots <- struct{}{}:
		return func() { <-actionSlots }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (e *ExecutionEnvelope) consumeWrite(ctx context.Context, actionID string, row, locked *database.AgentAuditRow, owner *agent.ChatRegistration) (agent.ConfirmResponse, json.RawMessage, error) {
	if owner != nil {
		if locked.ID == row.ID && locked.ToolName == row.ToolName {
			if resp, args, ok := owner.Consume(ctx); ok {
				return resp, args, nil
			}
		}
		return agent.ConfirmResponse{}, nil, errDecisionUnknown
	}
	if e != nil && e.Deps != nil && e.Deps.Confirm != nil {
		resp, args, err := e.Deps.Confirm.ConsumeConfirmedAction(ctx, actionID)
		if err != nil {
			return agent.ConfirmResponse{}, nil, err
		}
		if resp.Confirmed {
			return resp, args, nil
		}
	}
	return agent.ConfirmResponse{}, nil, errors.New("action requires Skadia confirmation")
}

func (e *ExecutionEnvelope) executeConfirmedAuditRow(ctx context.Context, actionID string, req ToolExecutionRequest, row *database.AgentAuditRow, caller CallerContext, source string, owner *agent.ChatRegistration, existing existingActionFunc) (any, error) {
	tool, err := e.writeTool(row.ToolName)
	if err != nil {
		_ = e.completePendingActionError(ctx, row, actionID, caller, source, err)
		return nil, err
	}
	// The user can take a right back while the confirmation is open.
	ctx, no := e.authorize(ctx, ToolExecutionRequest{UserID: row.UserID, Access: caller.Access, ToolName: tool.Name, Args: req.Args, IsAdmin: caller.IsAdmin})
	if no != nil {
		_ = e.completePendingActionError(ctx, row, actionID, caller, source, no.err)
		return nil, no.err
	}
	// A decision cannot wait indefinitely for capacity or the audit lock.
	// Once consumed, the write keeps its original authorized request context.
	admission := ctx
	if owner != nil {
		var stop context.CancelFunc
		admission, stop = context.WithDeadline(ctx, owner.WaitUntil())
		defer stop()
	}
	releaseSlot, err := admitAction(admission)
	if err != nil {
		return nil, err
	}
	defer releaseSlot()
	tx, auditRow, err := e.beginPendingAuditTx(admission, req)
	if err != nil {
		return nil, err
	}
	if tx == nil {
		return existing(auditRow)
	}
	defer tx.Rollback(ctx)
	consumed, consumedArgs, err := e.consumeWrite(admission, actionID, row, auditRow, owner)
	if err != nil {
		return nil, err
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
	return e.executeConsumedWrite(ctx, tx, tool, row, req, caller, source, existing)
}

// A retry takes a fresh slot transaction without consuming the confirmation again.
func (e *ExecutionEnvelope) executeConsumedWrite(ctx context.Context, tx pgx.Tx, tool *Tool, row *database.AgentAuditRow, req ToolExecutionRequest, caller CallerContext, source string, existing existingActionFunc) (any, error) {
	var auditRow *database.AgentAuditRow
	var err error
	done := e.completeWrite(ctx, tx, tool, row, req.Args, nil, caller, source)
	for attempts, unclear := 1, 0; ctx.Err() == nil; attempts++ {
		if tool.retryWorkshop(done.execErr, done.err) {
			if attempts >= database.WorkshopAttempts {
				done.execErr, done.err = workshopToolError(database.ErrWorkshopBusy), nil
				break
			}
		} else if done.err != nil {
			unclear++
			if unclear >= actionCompletionAttempts {
				break
			}
		} else {
			break
		}
		if tx, auditRow, err = e.beginPendingAuditTx(ctx, req); err != nil {
			done.err = err
			continue
		}
		if tx == nil {
			e.startUnreported(ctx, done)
			return existing(auditRow)
		}
		done = e.completeWrite(ctx, tx, tool, row, req.Args, nil, caller, source)
	}
	if done.execErr != nil {
		_ = e.audit().CompletePendingWithSource(ctx, row.UserID, row.ID, string(ActionStatusError), source, actionDetailJSON(caller, "", done.execErr.Error(), nil))
		return nil, done.execErr
	}
	if done.err != nil {
		return nil, done.err
	}
	return done.result, done.saved.start(e.Deps.DB.Accounts, e.launchSaved)
}

// completedWrite is one attempt: execErr when the write itself failed, err when
// its outcome could not be saved. Both undo the write.
type completedWrite struct {
	result       any
	saved        savedActions
	execErr, err error
	// transaction names the attempt if work is waiting for its commit.
	transaction string
}

// runWrite lends the transaction to the tool and reserves any follow-up job
// before either kind of caller saves the outcome.
func (e *ExecutionEnvelope) runWrite(ctx context.Context, tx pgx.Tx, tool *Tool, row *database.AgentAuditRow, payload *PreparedWrite, taken []byte, operation *operationCall) (out completedWrite) {
	deps := &WriteExecutionDeps{imports: payload.imports, Deps: e.Deps, Tx: tx, Taken: taken, AfterCommit: &out.saved.hooks}
	out.execErr = e.Deps.DB.Accounts.InAgent(ctx, tx, func(call context.Context) error {
		out.saved.call = call
		request := database.WithWorkshopRequest(call, fmt.Sprintf("assistant-action:%d", row.ID))
		execute := func() (any, error) {
			return tool.ExecuteWrite(request, deps, row.UserID, payload.Args)
		}
		var runErr error
		if operation != nil && tool.Workshop {
			out.result, runErr = operation.runWorkshop(call, deps, execute)
		} else {
			out.result, runErr = execute()
		}
		return runErr
	})
	if out.execErr != nil {
		return out
	}
	out.execErr = deps.ruleJob.reserve(ctx, e.Deps.DB, tx, row.UserID)
	return out
}

// completeWrite runs the write in tx and saves it together with its outcome.
func (e *ExecutionEnvelope) completeWrite(ctx context.Context, tx pgx.Tx, tool *Tool, row *database.AgentAuditRow, args json.RawMessage, taken []byte, caller CallerContext, source string) (out completedWrite) {
	defer tx.Rollback(context.WithoutCancel(ctx))
	// The user can take a right back while the write waits for its turn. A bound
	// write has asked again itself.
	if tool.Bound == nil {
		rights, denied := e.recheckRights(ctx, tx, tool, row.UserID, caller.Access, args)
		if denied != nil {
			out.execErr = denied
			return out
		}
		ctx = agent.WithAccessRights(ctx, rights)
	}
	out = e.runWrite(ctx, tx, tool, row, &PreparedWrite{Args: args}, taken, nil)
	if out.execErr != nil {
		return out
	}
	// The write is done; a caller that left must not undo its record.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), actionCompletionTimeout)
	defer cancel()
	if out.err = e.Deps.DB.CompletePendingAuditWithSource(ctx, tx, row.ID, string(ActionStatusExecuted), source, actionDetailJSON(caller, "", "", out.result)); out.err != nil {
		return out
	}
	out.commit(ctx, tx)
	return out
}

func (out *completedWrite) commit(ctx context.Context, tx pgx.Tx) {
	if len(out.saved.hooks) > 0 {
		if out.err = tx.QueryRow(ctx, `SELECT pg_current_xact_id()::text`).Scan(&out.transaction); out.err != nil {
			return
		}
	}
	out.err = tx.Commit(ctx)
}

// startUnreported starts the follow-up work of an attempt whose commit
// reported an error although the change was saved. The caller has found the
// entry finished under its lock, so the attempt has ended. If its transaction
// was rolled back, another call made the change and starts the work itself.
func (e *ExecutionEnvelope) startUnreported(ctx context.Context, attempt completedWrite) {
	if attempt.transaction == "" {
		return
	}
	// The change is saved, so a caller that left does not matter any more.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), actionCompletionTimeout)
	defer cancel()
	var saved bool
	err := e.Deps.DB.Pool.QueryRow(ctx, `SELECT COALESCE(pg_xact_status($1::text::xid8)='committed', false)`, attempt.transaction).Scan(&saved)
	if err == nil && saved {
		err = attempt.saved.start(e.Deps.DB.Accounts, e.launchSaved)
	}
	if err != nil {
		slog.Error("assistant change: the follow-up work of a saved change did not start", "error", err)
	}
}

type savedActions struct {
	call  context.Context
	hooks []func(context.Context)
}

func (a savedActions) start(accounts *dbaccount.Switch, launch func(func())) error {
	if len(a.hooks) == 0 {
		return nil
	}
	work, err := accounts.SavedWork(a.call)
	if err != nil {
		return err
	}
	if launch == nil {
		launch = func(callback func()) { dbaccount.Go(work, func(context.Context) { callback() }) }
	}
	for _, hook := range a.hooks {
		if hook != nil {
			launch(func() { hook(work) })
		}
	}
	return nil
}

func (e *ExecutionEnvelope) completePendingActionError(ctx context.Context, row *database.AgentAuditRow, actionID string, caller CallerContext, source string, err error) error {
	if row == nil {
		return nil
	}
	completeErr := e.audit().CompletePendingWithSource(ctx, row.UserID, row.ID, string(ActionStatusError), source, actionDetailJSON(caller, "", err.Error(), nil))
	if e != nil && e.Deps != nil && e.Deps.Confirm != nil {
		e.Deps.Confirm.CancelAction(ctx, actionID)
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
	return e.preparePayload(ctx, tool, tool.PrepareWrite, req)
}

type prepareWriteFunc = func(ctx context.Context, deps *Deps, userID string, args json.RawMessage) (*PreparedWrite, error)

func (e *ExecutionEnvelope) preparePayload(ctx context.Context, tool *Tool, prepare prepareWriteFunc, req ConfirmableActionRequest) (*PreparedWrite, error) {
	out := &PreparedWrite{Args: append(json.RawMessage(nil), req.Args...)}
	if prepare != nil {
		prepared, err := prepare(ctx, e.Deps, req.UserID, req.Args)
		if err != nil {
			return nil, err
		}
		if prepared != nil {
			if len(prepared.Args) > 0 {
				out.Args = append(json.RawMessage(nil), prepared.Args...)
				if err := tool.checkPreparedArgs(out.Args); err != nil {
					return nil, err
				}
			}
			out.Summary = prepared.Summary
			out.SummaryParams = prepared.SummaryParams
			out.Preview = prepared.Preview
			out.ExternalScopes = prepared.ExternalScopes
			out.imports = prepared.imports
			out.ExternalApproval = prepared.ExternalApproval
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

// checkPreparedArgs validates what the preparation made of a request.
func (t *Tool) checkPreparedArgs(args json.RawMessage) error {
	if t.Bound != nil && len(t.Bound.PreparedSchema) > 0 {
		return validateArgs(t.Name, t.Input, t.Bound.PreparedSchema, args)
	}
	return validateArgs(t.Name, t.Input, t.InputSchema, args)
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
	if err != nil || id <= 0 || formatActionID(id) != actionID {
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
	decoded, _ := jsonschema.UnmarshalJSON(bytes.NewReader(args))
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

// Database JSON can change number spelling. Compare exact values without
// rounding large identifiers through a floating-point representation.
func jsonEqualRaw(a, b json.RawMessage) bool {
	if len(a) == 0 {
		a = json.RawMessage("{}")
	}
	if len(b) == 0 {
		b = json.RawMessage("{}")
	}
	if bytes.Equal(a, b) {
		return true
	}
	left, err := jsonschema.UnmarshalJSON(bytes.NewReader(a))
	if err != nil || hasExtremeExponent(left) {
		return false
	}
	right, err := jsonschema.UnmarshalJSON(bytes.NewReader(b))
	if err != nil || hasExtremeExponent(right) {
		return false
	}
	return reflect.DeepEqual(exactJSONNumbers(left), exactJSONNumbers(right))
}

func exactJSONNumbers(value any) any {
	switch v := value.(type) {
	case json.Number:
		if n, ok := new(big.Rat).SetString(v.String()); ok {
			return json.Number(n.RatString())
		}
	case map[string]any:
		for k, item := range v {
			v[k] = exactJSONNumbers(item)
		}
	case []any:
		for i, item := range v {
			v[i] = exactJSONNumbers(item)
		}
	}
	return value
}

// callerFromDetail returns who asked for a stored change. An entry without an
// access is from before there was any other than the assistant. One that cannot
// be read names none.
func callerFromDetail(raw json.RawMessage) CallerContext {
	detail := actionDetail{Caller: CallerContext{Access: agent.Assistant()}}
	if len(raw) > 0 && json.Unmarshal(raw, &detail) != nil {
		detail.Caller.Access = agent.AccessRef{}
	}
	return detail.Caller
}

func callerFromConfirmOrDetail(resp agent.ConfirmResponse, detail json.RawMessage) CallerContext {
	if len(resp.Metadata) > 0 {
		return callerFromDetail(resp.Metadata)
	}
	return callerFromDetail(detail)
}

func checkNonInteractive(row *database.AgentAuditRow) error {
	var detail actionDetail
	_ = json.Unmarshal(row.ResultDetail, &detail)
	if detail.Interactive {
		return errors.New("interactive action belongs to its registering chat")
	}
	return nil
}
