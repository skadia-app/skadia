package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
)

type ToolExecutionRequest struct {
	UserID     string
	SessionID  string
	ToolCallID string
	ToolName   string
	Args       json.RawMessage
	Confirmed  bool
	AuditMode  AuditMode
	IsAdmin    bool
}

type PreparedConfirmation struct {
	Summary       string
	SummaryParams map[string]any
	ExpiresAt     time.Time
	Cached        *json.RawMessage
	Response      <-chan agent.ConfirmResponse
}

type ExecutionEnvelope struct {
	Registry *Registry
	Deps     *Deps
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
		Caller:     CallerContext{Transport: "internal_chat", IsAdmin: req.IsAdmin},
	})
	if err != nil {
		return nil, err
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

func (e *ExecutionEnvelope) ExecutePreview(ctx context.Context, req ToolExecutionRequest) (any, error) {
	tool, ok := e.Registry.Get(req.ToolName)
	if !ok {
		return nil, fmt.Errorf("unknown tool: %s", req.ToolName)
	}
	if tool.AuditMode != AuditPreview || tool.ExecutePreview == nil {
		return nil, fmt.Errorf("tool is not a preview tool: %s", req.ToolName)
	}
	if err := requireAdminAccess(ctx, e.Deps, req.UserID, req.IsAdmin, tool); err != nil {
		return nil, err
	}
	if err := validateArgs(tool.Name, tool.InputSchema, req.Args); err != nil {
		return nil, err
	}
	detail, executed, err := e.audit().WithAuditSlot(ctx, database.AgentAuditRow{
		UserID:     req.UserID,
		SessionID:  req.SessionID,
		ToolCallID: req.ToolCallID,
		ToolName:   tool.Name,
		Args:       auditArgsJSON(req.Args),
	}, func(ctx context.Context, tx pgx.Tx) (json.RawMessage, error) {
		deps := &PreviewExecutionDeps{
			Readonly:          e.Deps.Readonly,
			SQLAgent:          e.Deps.SQLAgent,
			StoredRuleSegment: inSavepoint(tx, database.StoredRuleSegment),
			NewRuleSegment:    inSavepoint(tx, database.NewRuleSegment),
		}
		result, err := tool.ExecutePreview(ctx, deps, req.UserID, req.Args)
		if err != nil {
			detail, _ := json.Marshal(map[string]string{"error": sanitizeAuditError(err.Error())})
			return detail, err
		}
		return json.Marshal(sanitizeAuditValue(result))
	})
	// A preview must describe this request, even when a provider reuses
	// an ID belonging to a different tool or a finished operation.
	if errors.Is(err, agent.ErrAuditInFlight) || (err == nil && !executed) {
		return nil, agent.ErrReadAuditConflict
	}
	if err != nil {
		return nil, err
	}
	var out any
	if len(detail) > 0 {
		if err := json.Unmarshal(detail, &out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// inSavepoint runs the check on the connection that already holds the audit
// entry. If the check fails, the entry can still be written.
func inSavepoint(tx pgx.Tx, check func(database.Querier) database.SegmentCheck) database.SegmentCheck {
	return func(ctx context.Context, userID, segmentID string) (ok bool, err error) {
		err = pgx.BeginFunc(ctx, tx, func(savepoint pgx.Tx) error {
			ok, err = check(savepoint)(ctx, userID, segmentID)
			return err
		})
		return ok, err
	}
}

func (e *ExecutionEnvelope) ExecuteConfirmed(ctx context.Context, req ToolExecutionRequest) (any, error) {
	if e == nil || e.Deps == nil || e.Deps.DB == nil {
		return nil, fmt.Errorf("database is not configured")
	}
	var actionID string
	err := e.Deps.DB.WithUserTx(ctx, req.UserID, func(tx pgx.Tx) error {
		row, err := loadAuditSlot(ctx, tx, req.UserID, req.SessionID, req.ToolCallID)
		if err != nil {
			return err
		}
		if row.ToolName != req.ToolName {
			return fmt.Errorf("audit row tool mismatch: got %s, want %s", row.ToolName, req.ToolName)
		}
		actionID = formatActionID(row.ID)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return e.ExecuteConfirmedAction(ctx, actionID, req.UserID)
}

func (e *ExecutionEnvelope) RecordDeclined(ctx context.Context, req ToolExecutionRequest, reason string) error {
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
	detail, _ := json.Marshal(map[string]string{"reason": reason})
	if err := e.Deps.DB.CompletePendingAuditWithSource(ctx, tx, auditRow.ID, status, declinedAuditSource(reason), detail); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	}
	if e.Deps != nil && e.Deps.Confirm != nil {
		e.Deps.Confirm.CancelAction(formatActionID(auditRow.ID))
	}
	return tx.Commit(ctx)
}

func (e *ExecutionEnvelope) writeTool(name string) (*Tool, error) {
	if e == nil || e.Registry == nil {
		return nil, fmt.Errorf("registry is not configured")
	}
	tool, ok := e.Registry.Get(name)
	if !ok {
		return nil, fmt.Errorf("unknown tool: %s", name)
	}
	if tool.Permission == PermissionRead {
		return nil, fmt.Errorf("tool is not a write tool: %s", name)
	}
	if tool.ExecuteWrite == nil {
		return nil, fmt.Errorf("write tool has no executor: %s", name)
	}
	return tool, nil
}

func (e *ExecutionEnvelope) writeAllowed(ctx context.Context, userID, toolName string) error {
	if e == nil || e.Deps == nil || e.Deps.Preferences == nil {
		return fmt.Errorf("write tools are disabled")
	}
	prefs, err := e.Deps.Preferences.LoadChatPreferences(ctx, userID)
	if err != nil {
		return err
	}
	if prefs == nil || !prefs.ChatWriteToolsEnabled {
		return fmt.Errorf("write tools are disabled")
	}
	if slices.Contains(prefs.ChatAllowedWriteTools, toolName) {
		return nil
	}
	return fmt.Errorf("write tool is not allowed: %s", toolName)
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
	tx, err := e.Deps.DB.Pool.Begin(ctx)
	if err != nil {
		return nil, nil, err
	}
	if _, err := tx.Exec(ctx, "SELECT set_config('app.current_user_id', $1, true)", req.UserID); err != nil {
		_ = tx.Rollback(ctx)
		return nil, nil, err
	}
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext($1))", req.UserID+":"+req.SessionID+":"+req.ToolCallID); err != nil {
		_ = tx.Rollback(ctx)
		return nil, nil, err
	}
	row, err := loadAuditSlot(ctx, tx, req.UserID, req.SessionID, req.ToolCallID)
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

func loadAuditSlot(ctx context.Context, tx pgx.Tx, userID, sessionID, toolCallID string) (*database.AgentAuditRow, error) {
	var row database.AgentAuditRow
	err := tx.QueryRow(ctx, `
		SELECT id, user_id::text, session_id::text, tool_call_id, tool_name, args, result_status,
		       result_detail, requested_at, completed_at
		FROM agent_audit_log
		WHERE user_id = $1 AND session_id = $2 AND tool_call_id = $3
	`, userID, sessionID, toolCallID).Scan(
		&row.ID,
		&row.UserID,
		&row.SessionID,
		&row.ToolCallID,
		&row.ToolName,
		&row.Args,
		&row.ResultStatus,
		&row.ResultDetail,
		&row.RequestedAt,
		&row.CompletedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("pending audit row not found")
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

func validateArgs(toolName string, schema json.RawMessage, args json.RawMessage) error {
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	}
	if err := validateSchema(toolName, schema); err != nil {
		return err
	}
	var schemaDoc any
	if err := json.Unmarshal(schema, &schemaDoc); err != nil {
		return err
	}
	compiler := jsonschema.NewCompiler()
	url := fmt.Sprintf("agent/tools/%s.args.schema.json", toolName)
	if err := compiler.AddResource(url, schemaDoc); err != nil {
		return err
	}
	compiled, err := compiler.Compile(url)
	if err != nil {
		return err
	}
	instance, err := jsonschema.UnmarshalJSON(bytes.NewReader(args))
	if err == nil {
		err = compiled.Validate(instance)
	}
	if toolName == "run_sql" && (err != nil || agent.SQLArgument(args) == "") {
		return agent.ErrSQLArguments
	}
	return err
}
