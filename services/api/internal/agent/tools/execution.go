package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

type ToolExecutionRequest struct {
	UserID string
	// Access is the access the call comes through. Without it nothing is allowed.
	Access     agent.AccessRef
	SessionID  string
	ToolCallID string
	ToolName   string
	Args       json.RawMessage
	Confirmed  bool
	AuditMode  AuditMode
	IsAdmin    bool
}

type PreparedConfirmation struct {
	// ImmediateResult is set only for a newly completed, unchanged assignment.
	ImmediateResult map[string]any
	Summary         string
	SummaryParams   map[string]any
	ExpiresAt       time.Time
	Cached          *json.RawMessage
	Response        <-chan agent.ConfirmResponse
}

type ExecutionEnvelope struct {
	launchSaved func(func()) // nil starts a goroutine per callback.
	Registry    *Registry
	Deps        *Deps
}

func NewExecutionEnvelope(reg *Registry, deps *Deps) *ExecutionEnvelope {
	return &ExecutionEnvelope{Registry: reg, Deps: deps}
}

func (e *ExecutionEnvelope) PrepareConfirmation(ctx context.Context, req ToolExecutionRequest) (*PreparedConfirmation, error) {
	prepared, err := e.PrepareAction(ctx, ConfirmableActionRequest{
		UserID:     req.UserID,
		SessionID:  req.SessionID,
		ToolCallID: req.ToolCallID,
		ToolName:   req.ToolName,
		Args:       req.Args,
		Caller:     CallerContext{Transport: "internal_chat", Access: req.Access, IsAdmin: req.IsAdmin},
	})
	if err != nil {
		return nil, err
	}
	if prepared.ImmediateResult != nil {
		return &PreparedConfirmation{ImmediateResult: prepared.ImmediateResult}, nil
	}
	if prepared.Status != ActionStatusPending {
		status, err := e.GetActionStatus(ctx, prepared.ActionID, req.UserID)
		if err != nil {
			return nil, err
		}
		cached := append(json.RawMessage(nil), status.Detail...)
		return &PreparedConfirmation{Cached: &cached}, nil
	}
	return &PreparedConfirmation{Summary: prepared.Summary, SummaryParams: prepared.SummaryParams, ExpiresAt: prepared.ExpiresAt, Response: prepared.Response}, nil
}

// executePreview runs an authorized call of a preview tool. A calculation can
// need both pools, so the connection of the audit entry is free meanwhile.
func (e *ExecutionEnvelope) executePreview(ctx context.Context, tool *Tool, req ToolExecutionRequest) (any, error) {
	args, deps := req.Args, &PreviewExecutionDeps{Readonly: e.Deps.Readonly, SQLAgent: e.Deps.SQLAgent}
	finish := func(detail json.RawMessage, _ int64) (any, error) { return decodePreview(detail) }
	switch tool.Name {
	case "dry_run_rule":
		args, deps.rules = agent.PublicRulePreviewArgs(args), bindRulePreviewReads(e.Deps, req.UserID)
	case previewSelectionTool:
		// The reference names the entry, which is completed before it gets out.
		deps.today, finish = bindReadServices(ctx, e.Deps, req.UserID).day, publicSelectionPreview
	}
	return e.runReserved(ctx, previewAuditRow(tool, req, args), func(id int64) (any, json.RawMessage, error) {
		detail, err := e.preview(ctx, tool, req, deps)
		if err != nil {
			return nil, detail, err
		}
		out, err := finish(detail, id)
		return out, detail, err
	})
}

func previewAuditRow(tool *Tool, req ToolExecutionRequest, args json.RawMessage) database.AgentAuditRow {
	return database.AgentAuditRow{
		UserID:     req.UserID,
		SessionID:  req.SessionID,
		ToolCallID: req.ToolCallID,
		ToolName:   tool.Name,
		Args:       auditArgsJSON(args),
	}
}

// preview returns the detail for the audit entry, also for an error.
func (e *ExecutionEnvelope) preview(ctx context.Context, tool *Tool, req ToolExecutionRequest, deps *PreviewExecutionDeps) (json.RawMessage, error) {
	result, err := tool.ExecutePreview(dbaccount.AsReadOnly(ctx), deps, req.UserID, req.Args)
	if err != nil {
		detail, _ := json.Marshal(map[string]string{"error": sanitizeAuditError(err.Error())})
		return detail, err
	}
	return json.Marshal(sanitizeAuditValue(result))
}

func decodePreview(detail json.RawMessage) (any, error) {
	var out any
	if len(detail) > 0 {
		if err := json.Unmarshal(detail, &out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// runReserved commits the audit entry before the call runs and its outcome
// afterwards. No connection stays checked out in between. The result is only
// returned once its outcome is recorded.
func (e *ExecutionEnvelope) runReserved(ctx context.Context, entry database.AgentAuditRow, run func(id int64) (any, json.RawMessage, error)) (any, error) {
	if e.Deps.DB == nil || e.Deps.Audit == nil {
		return nil, fmt.Errorf("audited read tool requires audit storage")
	}
	claimed, row, err := e.Deps.Audit.ClaimPending(ctx, entry)
	if err != nil {
		return nil, err
	}
	// Reads and previews never reuse an earlier call, even with identical arguments.
	if !claimed || row == nil || row.ResultStatus != "pending" {
		return nil, agent.ErrReadAuditConflict
	}
	result, detail, execErr := run(row.ID)
	status := "executed"
	if execErr != nil {
		status = "error"
	}
	// The reservation is already committed, even if the read was cancelled.
	auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := e.Deps.Audit.CompleteRead(auditCtx, entry.UserID, row.ID, status, detail); err != nil {
		return nil, err
	}
	return result, execErr
}

func (e *ExecutionEnvelope) ExecuteConfirmed(ctx context.Context, req ToolExecutionRequest) (any, error) {
	ctx, err := e.account(ctx, req.UserID)
	if err != nil {
		return nil, err
	}
	if e == nil || e.Deps == nil || e.Deps.DB == nil {
		return nil, fmt.Errorf("database is not configured")
	}
	row, err := e.readAudit(ctx, req.UserID, func(q database.Querier) (*database.AgentAuditRow, error) {
		return e.loadAuditSlot(ctx, q, req.UserID, req.SessionID, req.ToolCallID)
	})
	if err != nil {
		return nil, err
	}
	if row.ToolName != req.ToolName {
		return nil, fmt.Errorf("audit row tool mismatch: got %s, want %s", row.ToolName, req.ToolName)
	}
	return e.executeLoadedAction(ctx, formatActionID(row.ID), row, nil, decodeAuditResult)
}

func (e *ExecutionEnvelope) RecordDeclined(ctx context.Context, req ToolExecutionRequest, reason string) error {
	ctx, err := e.account(ctx, req.UserID)
	if err != nil {
		return err
	}
	if e.boundWrite(req.ToolName) != nil {
		row, err := e.readAudit(ctx, req.UserID, func(q database.Querier) (*database.AgentAuditRow, error) {
			return e.loadAuditSlot(ctx, q, req.UserID, req.SessionID, req.ToolCallID)
		})
		if err != nil {
			return err
		}
		return e.RecordDeclinedAction(ctx, formatActionID(row.ID), req.UserID, reason)
	}
	status := "declined"
	if reason == "timeout" {
		status = "timeout"
	}
	tx, auditRow, err := e.beginPendingAuditTx(ctx, req)
	if err != nil {
		return err
	}
	if tx == nil {
		return nil
	}
	defer tx.Rollback(ctx)
	if err := checkNonInteractive(auditRow); err != nil {
		return err
	}
	detail, _ := json.Marshal(map[string]string{"reason": reason})
	if err := e.Deps.DB.CompletePendingAuditWithSource(ctx, tx, auditRow.ID, status, declinedAuditSource(reason), detail); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	}
	if e.Deps != nil && e.Deps.Confirm != nil {
		e.Deps.Confirm.CancelAction(ctx, formatActionID(auditRow.ID))
	}
	return tx.Commit(ctx)
}

func (e *ExecutionEnvelope) writeTool(name string) (*Tool, error) {
	if e == nil || e.Registry == nil {
		return nil, fmt.Errorf("registry is not configured")
	}
	tool, ok := e.Registry.Get(name)
	if !ok {
		return nil, fmt.Errorf("%w: %s", agent.ErrUnknownTool, name)
	}
	if tool.Permission == PermissionRead {
		return nil, fmt.Errorf("tool is not a write tool: %s", name)
	}
	if tool.ExecuteWrite == nil {
		return nil, fmt.Errorf("write tool has no executor: %s", name)
	}
	return tool, nil
}

func (e *ExecutionEnvelope) audit() *agent.AuditWriter {
	if e == nil || e.Deps == nil {
		return nil
	}
	return e.Deps.Audit
}

func (e *ExecutionEnvelope) beginPendingAuditTx(ctx context.Context, req ToolExecutionRequest) (pgx.Tx, *database.AgentAuditRow, error) {
	if e == nil || e.Deps == nil || e.Deps.DB == nil || e.Deps.DB.Pool == nil {
		return nil, nil, fmt.Errorf("database is not configured")
	}
	tx, err := e.Deps.DB.BeginAuditSlot(ctx, req.UserID, req.SessionID, req.ToolCallID, true)
	if err != nil {
		return nil, nil, err
	}
	row, err := e.loadAuditSlot(ctx, tx, req.UserID, req.SessionID, req.ToolCallID)
	if err != nil {
		_ = tx.Rollback(ctx)
		return nil, nil, err
	}
	if row.ResultStatus != "pending" {
		if err := tx.Commit(ctx); err != nil {
			_ = tx.Rollback(ctx)
			return nil, nil, err
		}
		return nil, row, nil
	}
	return tx, row, nil
}

func decodeAuditResult(row *database.AgentAuditRow) (any, error) {
	if row == nil {
		return nil, fmt.Errorf("audit row is missing")
	}
	if row.ResultStatus == "error" {
		return nil, fmt.Errorf("cached write tool error: %s", string(row.ResultDetail))
	}
	var out any
	if len(row.ResultDetail) > 0 {
		if err := json.Unmarshal(row.ResultDetail, &out); err != nil {
			return nil, err
		}
		var detail actionDetail
		if err := json.Unmarshal(row.ResultDetail, &detail); err == nil && detail.Result != nil {
			return detail.Result, nil
		}
	}
	return out, nil
}

var errNoAuditSlot = errors.New("pending audit row not found")

func (e *ExecutionEnvelope) loadAuditSlot(ctx context.Context, q database.Querier, userID, sessionID, toolCallID string) (*database.AgentAuditRow, error) {
	row, err := e.scanActionAuditRow(q.QueryRow(ctx, actionAuditSelect+" WHERE user_id=$1 AND session_id=$2 AND tool_call_id=$3", userID, sessionID, toolCallID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoAuditSlot
	}
	return row, err
}
