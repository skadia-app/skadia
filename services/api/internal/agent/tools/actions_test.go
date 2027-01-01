package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestPrepareActionCreatesPendingAuditWithoutMutationAndRetainsCallerContext(t *testing.T) {
	calls := 0
	reg := NewRegistry()
	reg.Register(testWriteTool("update_activity_title", func(ctx context.Context, deps *WriteExecutionDeps, userID string, args json.RawMessage) (any, error) {
		calls++
		return map[string]any{"updated": true}, nil
	}))
	db, userID := strictEnvelopeDB(t)
	envelope := NewExecutionEnvelope(reg, actionDeps(t, db, userID))
	sessionID := uuid.NewString()

	prepared, err := envelope.PrepareAction(context.Background(), ConfirmableActionRequest{
		UserID:     userID,
		SessionID:  sessionID,
		ToolCallID: "call-prepare",
		ToolName:   "update_activity_title",
		Args:       json.RawMessage(`{"id":"a1"}`),
		Caller:     CallerContext{Access: agent.Assistant(), Transport: "local_mcp", ClientID: "codex-cli", HostApprovalID: "host-ok"},
	})
	if err != nil {
		t.Fatalf("PrepareAction: %v", err)
	}
	if calls != 0 {
		t.Fatalf("write calls before confirmation = %d, want 0", calls)
	}
	if prepared.ActionID == "" || prepared.Status != ActionStatusPending || prepared.ConfirmationURL != "" {
		t.Fatalf("prepared action = %#v", prepared)
	}
	if prepared.Impact != (agent.WriteImpact{Objects: 1, ObjectsKnown: true}) {
		t.Fatalf("write on one object reports impact %+v", prepared.Impact)
	}
	preview, ok := prepared.Preview.(map[string]any)
	if !ok || preview["tool"] != "update_activity_title" {
		t.Fatalf("preview = %#v, want tool metadata", prepared.Preview)
	}
	status, err := envelope.GetActionStatus(context.Background(), prepared.ActionID, userID)
	if err != nil {
		t.Fatalf("GetActionStatus: %v", err)
	}
	if status.Status != ActionStatusPending || status.Caller.Transport != "local_mcp" || status.Caller.HostApprovalID != "host-ok" {
		t.Fatalf("status = %#v, want pending caller metadata", status)
	}
}

func TestPrepareActionReportsAffectedObjects(t *testing.T) {
	reg := NewRegistry()
	tool := testWriteTool("update_activity_title", func(ctx context.Context, deps *WriteExecutionDeps, userID string, args json.RawMessage) (any, error) {
		return map[string]any{"updated": true}, nil
	})
	tool.InputSchema = json.RawMessage(`{"type":"object","properties":{"ids":{"type":"array","items":{"type":"string"}}},"required":["ids"],"additionalProperties":false}`)
	tool.Impact = Impact{Objects: ObjectsDynamic, CountObjects: func(args json.RawMessage) (int, error) {
		var in struct {
			IDs []string `json:"ids"`
		}
		if err := json.Unmarshal(args, &in); err != nil {
			return 0, err
		}
		return len(in.IDs), nil
	}, BroadWhen: func(args json.RawMessage) bool {
		return strings.Contains(string(args), `"broad"`)
	}}
	registerWorking(reg, tool)
	db, userID := strictEnvelopeDB(t)
	envelope := NewExecutionEnvelope(reg, actionDeps(t, db, userID))
	prepared, err := envelope.PrepareAction(context.Background(), ConfirmableActionRequest{
		Caller:     CallerContext{Access: agent.Assistant()},
		UserID:     userID,
		SessionID:  uuid.NewString(),
		ToolCallID: "call-objects",
		ToolName:   "update_activity_title",
		Args:       json.RawMessage(`{"ids":["a1","a2","a3"]}`),
	})
	if err != nil {
		t.Fatalf("PrepareAction: %v", err)
	}
	if prepared.Impact != (agent.WriteImpact{Objects: 3, ObjectsKnown: true}) {
		t.Fatalf("impact = %+v, want 3 known objects, not broad", prepared.Impact)
	}
	broad, err := envelope.PrepareAction(context.Background(), ConfirmableActionRequest{
		Caller:     CallerContext{Access: agent.Assistant()},
		UserID:     userID,
		SessionID:  uuid.NewString(),
		ToolCallID: "call-objects-broad",
		ToolName:   "update_activity_title",
		Args:       json.RawMessage(`{"ids":["broad"]}`),
	})
	if err != nil {
		t.Fatalf("PrepareAction: %v", err)
	}
	if !broad.Impact.Broad {
		t.Fatal("prepared action does not report the per-call broad impact")
	}
}

func TestPrepareActionPreviewRedactsSecrets(t *testing.T) {
	db, userID := strictEnvelopeDB(t)
	envelope := NewExecutionEnvelope(writeRightsTestRegistry(), actionDeps(t, db, userID))
	prepared, err := envelope.PrepareAction(context.Background(), ConfirmableActionRequest{
		UserID:     userID,
		SessionID:  uuid.NewString(),
		ToolCallID: "call-secret-preview",
		ToolName:   "update_activity",
		Args:       json.RawMessage(`{"title":"Morning","api_key":"secret","nested":{"access_token":"token"}}`),
		Caller:     CallerContext{Access: agent.Assistant(), Transport: "local_mcp"},
	})
	if err != nil {
		t.Fatalf("PrepareAction: %v", err)
	}
	raw, err := json.Marshal(prepared.Preview)
	if err != nil {
		t.Fatalf("Marshal preview: %v", err)
	}
	got := string(raw)
	if strings.Contains(got, `"api_key":"secret"`) || strings.Contains(got, `"access_token":"token"`) {
		t.Fatalf("preview leaked sensitive value: %s", got)
	}
	if !strings.Contains(got, "Morning") || !strings.Contains(got, "[redacted]") {
		t.Fatalf("preview = %s, want visible safe field and redaction", got)
	}
}

func TestPrepareActionAuditArgsRedactSecrets(t *testing.T) {
	db, userID := strictEnvelopeDB(t)
	envelope := NewExecutionEnvelope(writeRightsTestRegistry(), actionDeps(t, db, userID))
	prepared, err := envelope.PrepareAction(context.Background(), ConfirmableActionRequest{
		UserID:     userID,
		SessionID:  uuid.NewString(),
		ToolCallID: "call-secret-audit",
		ToolName:   "update_activity",
		Args:       json.RawMessage(`{"title":"Morning","api_key":"secret","nested":{"access_token":"token"}}`),
		Caller:     CallerContext{Access: agent.Assistant(), Transport: "local_mcp"},
	})
	if err != nil {
		t.Fatalf("PrepareAction: %v", err)
	}
	id, err := parseActionID(prepared.ActionID)
	if err != nil {
		t.Fatalf("parse action id: %v", err)
	}
	err = db.WithUserTx(dbaccount.As(t.Context(), userID), userID, func(tx pgx.Tx) error {
		var argsText string
		if err := tx.QueryRow(context.Background(), `SELECT args::text FROM agent_audit_log WHERE id = $1`, id).Scan(&argsText); err != nil {
			return err
		}
		if strings.Contains(argsText, `"secret"`) || strings.Contains(argsText, `:"token"`) {
			t.Fatalf("audit args leaked secret: %s", argsText)
		}
		if !strings.Contains(argsText, "[redacted]") || !strings.Contains(argsText, "Morning") {
			t.Fatalf("audit args = %s, want redacted secret and safe title", argsText)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("read audit args: %v", err)
	}
}

func TestExecutePreviewAuditRedactsArgsAndDetail(t *testing.T) {
	reg := NewRegistry()
	reg.Register(&Tool{
		Name:        "dry_run_secret_preview",
		Group:       GroupOther,
		ForeignText: ForeignTextNone,
		Rights:      rightsIn(agent.ScopePublic),
		Description: "Preview secret",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"},"api_key":{"type":"string"}},"required":["id"],"additionalProperties":false}`),
		Permission:  PermissionRead,
		AuditMode:   AuditPreview,
		ExecutePreview: func(ctx context.Context, deps *PreviewExecutionDeps, userID string, args json.RawMessage) (any, error) {
			return map[string]any{"status": "ok", "access_token": "result-token"}, nil
		},
	})
	db, userID := strictEnvelopeDB(t)
	gateway := NewGateway(reg, &Deps{DB: db, Audit: agent.NewAuditWriter(db)})
	req := ToolExecutionRequest{
		Access:     agent.Assistant(),
		UserID:     userID,
		SessionID:  uuid.NewString(),
		ToolCallID: "call-preview-redaction",
		ToolName:   "dry_run_secret_preview",
		Args:       json.RawMessage(`{"id":"a1","api_key":"secret"}`),
	}
	result, err := readPreview(context.Background(), gateway, req)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if got := result.(map[string]any)["access_token"]; got != "[redacted]" {
		t.Fatalf("preview result access_token = %#v, want redacted", got)
	}
	err = db.WithUserTx(dbaccount.As(t.Context(), userID), userID, func(tx pgx.Tx) error {
		var argsText, detailText string
		if err := tx.QueryRow(context.Background(), `
			SELECT args::text, COALESCE(result_detail::text, '')
			FROM agent_audit_log
			WHERE user_id = $1 AND session_id = $2 AND tool_call_id = $3
		`, userID, req.SessionID, req.ToolCallID).Scan(&argsText, &detailText); err != nil {
			return err
		}
		for _, text := range []string{argsText, detailText} {
			if strings.Contains(text, `"secret"`) || strings.Contains(text, `"result-token"`) {
				t.Fatalf("preview audit leaked sensitive value: args=%s detail=%s", argsText, detailText)
			}
		}
		if !strings.Contains(argsText, "[redacted]") || !strings.Contains(detailText, "[redacted]") {
			t.Fatalf("preview audit missing redaction: args=%s detail=%s", argsText, detailText)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("read audit row: %v", err)
	}
}

func TestPrepareActionDuplicatePendingIsIdempotent(t *testing.T) {
	db, userID := strictEnvelopeDB(t)
	confirm := agent.NewConfirmationManager(time.Minute)
	t.Cleanup(confirm.Close)
	envelope := NewExecutionEnvelope(writeRightsTestRegistry(), actionDepsWithConfirm(db, userID, confirm))
	req := ConfirmableActionRequest{
		UserID:     userID,
		SessionID:  uuid.NewString(),
		ToolCallID: "call-duplicate-prepare",
		ToolName:   "update_activity",
		Args:       json.RawMessage(`{"id":"a1"}`),
		Caller:     CallerContext{Access: agent.Assistant(), Transport: "local_mcp"},
	}
	first, err := envelope.PrepareAction(context.Background(), req)
	if err != nil {
		t.Fatalf("first PrepareAction: %v", err)
	}
	second, err := envelope.PrepareAction(context.Background(), req)
	if err != nil {
		t.Fatalf("second PrepareAction: %v", err)
	}
	if first.ActionID != second.ActionID || second.Status != ActionStatusPending || second.Response == nil {
		t.Fatalf("duplicate prepare = %#v, first = %#v", second, first)
	}
	status, err := envelope.GetActionStatus(context.Background(), first.ActionID, userID)
	if err != nil {
		t.Fatalf("GetActionStatus: %v", err)
	}
	if status.Status != ActionStatusPending {
		t.Fatalf("status = %s, want pending", status.Status)
	}
}

func TestPrepareActionDuplicatePendingRejectsDifferentArgs(t *testing.T) {
	db, userID := strictEnvelopeDB(t)
	envelope := NewExecutionEnvelope(writeRightsTestRegistry(), actionDeps(t, db, userID))
	req := ConfirmableActionRequest{
		UserID:     userID,
		SessionID:  uuid.NewString(),
		ToolCallID: "call-duplicate-prepare-mismatch",
		ToolName:   "update_activity",
		Args:       json.RawMessage(`{"id":"a1"}`),
		Caller:     CallerContext{Access: agent.Assistant(), Transport: "local_mcp"},
	}
	if _, err := envelope.PrepareAction(context.Background(), req); err != nil {
		t.Fatalf("first PrepareAction: %v", err)
	}
	req.Args = json.RawMessage(`{"id":"a2"}`)
	if _, err := envelope.PrepareAction(context.Background(), req); err == nil || !strings.Contains(err.Error(), "different arguments") {
		t.Fatalf("second PrepareAction error = %v, want argument mismatch", err)
	}
}

func TestPrepareActionCompletedAuditRejectsDifferentArgs(t *testing.T) {
	db, userID := strictEnvelopeDB(t)
	confirm := agent.NewConfirmationManager(time.Minute)
	t.Cleanup(confirm.Close)
	envelope := NewExecutionEnvelope(writeRightsTestRegistry(), actionDepsWithConfirm(db, userID, confirm))
	sessionID := uuid.NewString()
	req := ConfirmableActionRequest{
		UserID:     userID,
		SessionID:  sessionID,
		ToolCallID: "call-completed-prepare-mismatch",
		ToolName:   "update_activity",
		Args:       json.RawMessage(`{"id":"a1"}`),
		Caller:     CallerContext{Access: agent.Assistant(), Transport: "local_mcp"},
	}
	prepared, err := envelope.PrepareAction(context.Background(), req)
	if err != nil {
		t.Fatalf("PrepareAction: %v", err)
	}
	if !confirm.Resolve(t.Context(), sessionID, req.ToolCallID, agent.ConfirmResponse{Confirmed: true, Source: "user"}) {
		t.Fatal("Resolve returned false")
	}
	if _, err := envelope.ExecuteConfirmedAction(context.Background(), prepared.ActionID, userID); err != nil {
		t.Fatalf("ExecuteConfirmedAction: %v", err)
	}
	req.Args = json.RawMessage(`{"id":"a2"}`)
	if _, err := envelope.PrepareAction(context.Background(), req); err == nil || !strings.Contains(err.Error(), "different tool or arguments") {
		t.Fatalf("PrepareAction error = %v, want completed argument mismatch", err)
	}
}

func TestPrepareActionCompletedRedactedWebhookRejectsSameCallIDWithDifferentSecret(t *testing.T) {
	db, userID := strictEnvelopeDB(t)
	confirm := agent.NewConfirmationManager(time.Minute)
	t.Cleanup(confirm.Close)
	reg := NewRegistry()
	tool := testWriteTool("create_automation_rule", func(ctx context.Context, deps *WriteExecutionDeps, userID string, args json.RawMessage) (any, error) {
		return map[string]any{"status": "ok"}, nil
	})
	tool.InputSchema = json.RawMessage(`{"type":"object","properties":{"action":{"type":"string"},"params":{"type":"object"}},"required":["action","params"],"additionalProperties":false}`)
	tool.Rights = rightsIn(agent.ScopePublic)
	registerWorking(reg, tool)
	deps := actionDepsWithConfirm(db, userID, confirm)
	deps.Access = grantedAccess("create_automation_rule")
	envelope := NewExecutionEnvelope(reg, deps)
	sessionID := uuid.NewString()
	callID := "call-webhook-secret"

	reqA := ConfirmableActionRequest{
		UserID:     userID,
		SessionID:  sessionID,
		ToolCallID: callID,
		ToolName:   "create_automation_rule",
		Args:       json.RawMessage(`{"action":"webhook","params":{"url":"https://example.com/hook?token=secret-a","secret":"sec-a"}}`),
		Caller:     CallerContext{Access: agent.Assistant(), Transport: "local_mcp"},
	}
	prepared, err := envelope.PrepareAction(context.Background(), reqA)
	if err != nil {
		t.Fatalf("PrepareAction A: %v", err)
	}
	if !confirm.Resolve(t.Context(), sessionID, callID, agent.ConfirmResponse{Confirmed: true, Source: "user"}) {
		t.Fatal("Resolve returned false")
	}
	if _, err := envelope.ExecuteConfirmedAction(context.Background(), prepared.ActionID, userID); err != nil {
		t.Fatalf("ExecuteConfirmedAction A: %v", err)
	}

	reqB := reqA
	reqB.Args = json.RawMessage(`{"action":"webhook","params":{"url":"https://example.com/hook?token=secret-b","secret":"sec-b"}}`)
	if _, err := envelope.PrepareAction(context.Background(), reqB); err == nil || !strings.Contains(err.Error(), "different tool or arguments") {
		t.Fatalf("PrepareAction B error = %v, want completed argument mismatch", err)
	}
}

func TestExecuteConfirmedActionRequiresSkadiaConfirmation(t *testing.T) {
	calls := 0
	reg := NewRegistry()
	reg.Register(testWriteTool("update_activity_title", func(ctx context.Context, deps *WriteExecutionDeps, userID string, args json.RawMessage) (any, error) {
		calls++
		return map[string]any{"updated": true}, nil
	}))
	db, userID := strictEnvelopeDB(t)
	confirm := agent.NewConfirmationManagerWithPool(db.Pool, time.Minute)
	defer confirm.Close()
	own := dbaccount.As(t.Context(), userID)
	envelope := NewExecutionEnvelope(reg, actionDepsWithConfirm(db, userID, confirm))
	sessionID := uuid.NewString()
	toolCallID := "call-confirm"

	prepared, err := envelope.PrepareAction(context.Background(), ConfirmableActionRequest{
		UserID:     userID,
		SessionID:  sessionID,
		ToolCallID: toolCallID,
		ToolName:   "update_activity_title",
		Args:       json.RawMessage(`{"id":"a1"}`),
		Caller:     CallerContext{Access: agent.Assistant(), Transport: "local_mcp", HostApprovalID: "approved-by-host"},
	})
	if err != nil {
		t.Fatalf("PrepareAction: %v", err)
	}
	if _, err := envelope.ExecuteConfirmedAction(context.Background(), prepared.ActionID, userID); err == nil {
		t.Fatal("ExecuteConfirmedAction succeeded without Skadia confirmation")
	}
	if calls != 0 {
		t.Fatalf("write calls without confirmation = %d, want 0", calls)
	}
	_, stale, err := envelope.accountAction(own, prepared.ActionID, userID)
	if err != nil {
		t.Fatal(err)
	}
	if !confirm.ResolveForUser(own, userID, sessionID, toolCallID, agent.ConfirmResponse{Confirmed: true, Source: "user"}) {
		t.Fatal("Resolve returned false")
	}
	alias := strings.Replace(prepared.ActionID, "audit:", "audit:0", 1)
	if _, err := envelope.GetActionStatus(own, alias, userID); err == nil {
		t.Fatal("noncanonical action id accepted")
	}
	broken := agent.NewConfirmationManagerWithPool(testdb.OpenFailing(t, "FROM agent_confirmations WHERE action_id"), time.Minute)
	defer broken.Close()
	envelope.Deps.Confirm = broken
	if _, err := envelope.ExecuteConfirmedAction(own, prepared.ActionID, userID); !errors.Is(err, context.Canceled) {
		t.Fatalf("peek: %v", err)
	}
	if _, _, err := envelope.consumeWrite(own, prepared.ActionID, stale, stale, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("consume: %v", err)
	}
	if _, err := envelope.repeatPendingAction(own, ConfirmableActionRequest{Caller: CallerContext{Access: agent.Assistant()}}, prepared.ActionID, nil, agent.WriteImpact{}, false); !errors.Is(err, context.Canceled) {
		t.Fatalf("repeat: %v", err)
	}
	envelope.Deps.Confirm = confirm
	result, err := envelope.ExecuteConfirmedAction(context.Background(), prepared.ActionID, userID)
	if err != nil {
		t.Fatalf("ExecuteConfirmedAction after confirmation: %v", err)
	}
	if calls != 1 || result.(map[string]any)["updated"] != true {
		t.Fatalf("calls=%d result=%#v, want one update", calls, result)
	}
	replay, err := envelope.executeLoadedAction(own, prepared.ActionID, stale, nil, decodeAuditResult)
	if err != nil || replay.(map[string]any)["updated"] != true || calls != 1 {
		t.Fatalf("replayed result %v, calls=%d, err=%v", replay, calls, err)
	}
	envelope.Deps.Confirm = broken
	status, err := envelope.GetActionStatus(context.Background(), prepared.ActionID, userID)
	if err != nil {
		t.Fatalf("GetActionStatus executed: %v", err)
	}
	if status.Status != ActionStatusExecuted {
		t.Fatalf("status = %#v, want executed", status)
	}
}

func TestExecuteConfirmedActionPreflightFailureCompletesAuditAndCancelsConfirmation(t *testing.T) {
	db, userID := strictEnvelopeDB(t)
	confirm := agent.NewConfirmationManager(time.Minute)
	t.Cleanup(confirm.Close)
	envelope := NewExecutionEnvelope(writeRightsTestRegistry(), actionDepsWithConfirm(db, userID, confirm))
	sessionID := uuid.NewString()
	toolCallID := "call-confirm-preflight-error"
	prepared, err := envelope.PrepareAction(context.Background(), ConfirmableActionRequest{
		UserID:     userID,
		SessionID:  sessionID,
		ToolCallID: toolCallID,
		ToolName:   "update_activity",
		Args:       json.RawMessage(`{"id":"a1"}`),
		Caller:     CallerContext{Access: agent.Assistant(), Transport: "local_mcp"},
	})
	if err != nil {
		t.Fatalf("PrepareAction: %v", err)
	}
	if !confirm.Resolve(t.Context(), sessionID, toolCallID, agent.ConfirmResponse{Confirmed: true, Source: "user"}) {
		t.Fatal("Resolve returned false")
	}
	envelope.Deps.Access = grantedAccess()
	if _, err := envelope.ExecuteConfirmedAction(context.Background(), prepared.ActionID, userID); err == nil {
		t.Fatal("ExecuteConfirmedAction succeeded after write tool was disallowed")
	}
	status, err := envelope.GetActionStatus(context.Background(), prepared.ActionID, userID)
	if err != nil {
		t.Fatalf("GetActionStatus: %v", err)
	}
	if status.Status != ActionStatusError {
		t.Fatalf("status = %#v, want error", status)
	}
	if r, _, lookupErr := confirm.ConsumeConfirmedAction(t.Context(), prepared.ActionID); lookupErr != nil || r.Confirmed {
		t.Fatal("confirmation remained consumable after preflight failure")
	}
}

func TestRecordDeclinedActionDoesNotOverwriteExecutedAction(t *testing.T) {
	db, userID := strictEnvelopeDB(t)
	confirm := agent.NewConfirmationManager(time.Minute)
	t.Cleanup(confirm.Close)
	envelope := NewExecutionEnvelope(writeRightsTestRegistry(), actionDepsWithConfirm(db, userID, confirm))
	sessionID := uuid.NewString()
	toolCallID := "call-decline-after-execute"
	prepared, err := envelope.PrepareAction(context.Background(), ConfirmableActionRequest{
		UserID:     userID,
		SessionID:  sessionID,
		ToolCallID: toolCallID,
		ToolName:   "update_activity",
		Args:       json.RawMessage(`{}`),
		Caller:     CallerContext{Access: agent.Assistant(), Transport: "local_mcp"},
	})
	if err != nil {
		t.Fatalf("PrepareAction: %v", err)
	}
	if !confirm.Resolve(t.Context(), sessionID, toolCallID, agent.ConfirmResponse{Confirmed: true, Source: "user"}) {
		t.Fatal("Resolve returned false")
	}
	if _, err := envelope.ExecuteConfirmedAction(context.Background(), prepared.ActionID, userID); err != nil {
		t.Fatalf("ExecuteConfirmedAction: %v", err)
	}
	if err := envelope.RecordDeclinedAction(context.Background(), prepared.ActionID, userID, "declined"); err != nil {
		t.Fatalf("RecordDeclinedAction: %v", err)
	}
	status, err := envelope.GetActionStatus(context.Background(), prepared.ActionID, userID)
	if err != nil {
		t.Fatalf("GetActionStatus: %v", err)
	}
	if status.Status != ActionStatusExecuted {
		t.Fatalf("status = %#v, want executed", status)
	}
}

func TestRecordDeclinedActionCancelsPendingConfirmation(t *testing.T) {
	db, userID := strictEnvelopeDB(t)
	confirm := agent.NewConfirmationManager(time.Minute)
	t.Cleanup(confirm.Close)
	envelope := NewExecutionEnvelope(writeRightsTestRegistry(), actionDepsWithConfirm(db, userID, confirm))
	sessionID := uuid.NewString()
	toolCallID := "call-decline-cancel"
	prepared, err := envelope.PrepareAction(context.Background(), ConfirmableActionRequest{
		UserID:     userID,
		SessionID:  sessionID,
		ToolCallID: toolCallID,
		ToolName:   "update_activity",
		Args:       json.RawMessage(`{}`),
		Caller:     CallerContext{Access: agent.Assistant(), Transport: "local_mcp"},
	})
	if err != nil {
		t.Fatalf("PrepareAction: %v", err)
	}
	if err := envelope.RecordDeclinedAction(context.Background(), prepared.ActionID, userID, "cancelled"); err != nil {
		t.Fatalf("RecordDeclinedAction: %v", err)
	}
	if confirm.Resolve(t.Context(), sessionID, toolCallID, agent.ConfirmResponse{Confirmed: true, Source: "late-click"}) {
		t.Fatal("late confirmation resolved after cancellation")
	}
}

func TestGetActionStatusExpiresAbandonedPendingAuditRow(t *testing.T) {
	db, userID := strictEnvelopeDB(t)
	envelope := NewExecutionEnvelope(writeRightsTestRegistry(), actionDeps(t, db, userID))
	prepared, err := envelope.PrepareAction(context.Background(), ConfirmableActionRequest{
		UserID:     userID,
		SessionID:  uuid.NewString(),
		ToolCallID: "call-abandoned-expiry",
		ToolName:   "update_activity",
		Args:       json.RawMessage(`{}`),
		Caller:     CallerContext{Access: agent.Assistant(), Transport: "local_mcp"},
	})
	if err != nil {
		t.Fatalf("PrepareAction: %v", err)
	}
	// A local manager alone cannot prove account isolation or distinguish
	// an unavailable confirmation database from a missing registration.
	id, err := parseActionID(prepared.ActionID)
	if err != nil {
		t.Fatalf("parse action id: %v", err)
	}
	if _, err := db.Pool.Exec(dbaccount.As(t.Context(), userID), `UPDATE agent_audit_log SET requested_at = now() - interval '6 minutes' WHERE id = $1`, id); err != nil {
		t.Fatalf("age audit row: %v", err)
	}
	broken := agent.NewConfirmationManagerWithPool(testdb.OpenFailing(t, "FROM agent_confirmations WHERE action_id"), time.Minute)
	defer broken.Close()
	envelope.Deps.Confirm = broken
	if status, err := envelope.GetActionStatus(t.Context(), prepared.ActionID, userID); err == nil || status != nil {
		t.Fatalf("lookup failure: %v, %v", status, err)
	}
	live := agent.NewConfirmationManagerWithPool(db.Pool, time.Minute)
	defer live.Close()
	envelope.Deps.Confirm = live
	original := envelope.Deps.DB
	envelope.Deps.DB = &database.DB{Pool: testdb.OpenFailing(t, "UPDATE agent_audit_log")}
	envelope.Deps.Audit = agent.NewAuditWriter(envelope.Deps.DB)
	if status, err := envelope.GetActionStatus(t.Context(), prepared.ActionID, userID); err == nil || status != nil {
		t.Fatalf("update failure: %v, %v", status, err)
	}
	envelope.Deps.DB = original
	envelope.Deps.Audit = agent.NewAuditWriter(original)
	status, err := envelope.GetActionStatus(context.Background(), prepared.ActionID, userID)
	if err != nil {
		t.Fatalf("GetActionStatus: %v", err)
	}
	if status.Status != ActionStatusTimeout {
		t.Fatalf("status = %#v, want timeout", status)
	}
}

func TestCallerContextCannotBypassWriteAllowList(t *testing.T) {
	db, userID := strictEnvelopeDB(t)
	envelope := NewExecutionEnvelope(writeRightsTestRegistry(), &Deps{
		DB:      db,
		Audit:   agent.NewAuditWriter(db),
		Confirm: agent.NewConfirmationManager(time.Minute),
		Access:  grantedAccess("update_activity"),
	})
	t.Cleanup(envelope.Deps.Confirm.Close)

	_, err := envelope.PrepareAction(context.Background(), ConfirmableActionRequest{
		UserID:     userID,
		SessionID:  uuid.NewString(),
		ToolCallID: "call-disallowed",
		ToolName:   "delete_activity",
		Args:       json.RawMessage(`{}`),
		Caller:     CallerContext{Access: agent.Assistant(), Transport: "local_mcp", HostApprovalID: "approved-by-host", Scopes: []string{"write:*"}},
	})
	if err == nil {
		t.Fatal("PrepareAction allowed caller context to bypass per-tool allow-list")
	}
}

func TestExecuteConfirmedActionRejectsForgedAndForeignActionIDs(t *testing.T) {
	db, userID := strictEnvelopeDB(t)
	envelope := NewExecutionEnvelope(writeRightsTestRegistry(), actionDeps(t, db, userID))

	if _, err := envelope.ExecuteConfirmedAction(context.Background(), "audit:999999999", userID); err == nil {
		t.Fatal("forged action id succeeded")
	}
	otherUser := uuid.NewString()
	setup := testdb.Open(t)
	if _, err := setup.Exec(context.Background(),
		`INSERT INTO users (id, username, email, email_verified, registration_source)
		 VALUES ($1, $2, $3, true, 'test')`,
		otherUser, "foreign-action-"+otherUser[:8], "foreign-action-"+otherUser[:8]+"@example.com"); err != nil {
		t.Fatalf("insert foreign user: %v", err)
	}
	t.Cleanup(func() { _, _ = setup.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, otherUser) })

	prepared, err := envelope.PrepareAction(context.Background(), ConfirmableActionRequest{
		UserID:     userID,
		SessionID:  uuid.NewString(),
		ToolCallID: "call-foreign",
		ToolName:   "update_activity",
		Args:       json.RawMessage(`{}`),
		Caller:     CallerContext{Access: agent.Assistant(), Transport: "local_mcp"},
	})
	if err != nil {
		t.Fatalf("PrepareAction: %v", err)
	}
	if _, err := envelope.GetActionStatus(context.Background(), prepared.ActionID, otherUser); err == nil {
		t.Fatal("foreign user read action status")
	}
}

func TestRecordDeclinedActionStoresCallerMetadata(t *testing.T) {
	db, userID := strictEnvelopeDB(t)
	envelope := NewExecutionEnvelope(writeRightsTestRegistry(), actionDeps(t, db, userID))
	prepared, err := envelope.PrepareAction(context.Background(), ConfirmableActionRequest{
		UserID:     userID,
		SessionID:  uuid.NewString(),
		ToolCallID: "call-decline-action",
		ToolName:   "update_activity",
		Args:       json.RawMessage(`{}`),
		Caller:     CallerContext{Access: agent.Assistant(), Transport: "local_mcp", RequestID: "req-1"},
	})
	if err != nil {
		t.Fatalf("PrepareAction: %v", err)
	}
	if err := envelope.RecordDeclinedAction(context.Background(), prepared.ActionID, userID, "declined"); err != nil {
		t.Fatalf("RecordDeclinedAction: %v", err)
	}
	status, err := envelope.GetActionStatus(context.Background(), prepared.ActionID, userID)
	if err != nil {
		t.Fatalf("GetActionStatus: %v", err)
	}
	if status.Status != ActionStatusDeclined || status.Caller.RequestID != "req-1" {
		t.Fatalf("status = %#v, want declined caller metadata", status)
	}
}

func TestRequiresAdminWriteToolBlocksNonAdminAndMidSessionDemotion(t *testing.T) {
	db, userID := strictEnvelopeDB(t)
	ctx := context.Background()
	setup := testdb.Open(t)

	reg := NewRegistry()
	writeCalls := 0
	reg.Register(&Tool{
		Name:                 "admin_write_action",
		Group:                GroupOther,
		ForeignText:          ForeignTextNone,
		Impact:               impactSingle,
		Rights:               rightsIn(agent.ScopePublic),
		Description:          "Admin write",
		InputSchema:          json.RawMessage(`{"type":"object","properties":{"v":{"type":"string"}},"additionalProperties":false}`),
		Permission:           PermissionWriteSafe,
		AuditMode:            AuditWrite,
		RequiresConfirmation: true,
		RequiresAdmin:        true,
		ExecuteWrite: func(context.Context, *WriteExecutionDeps, string, json.RawMessage) (any, error) {
			writeCalls++
			return map[string]any{"ok": true}, nil
		},
	})

	confirm := agent.NewConfirmationManager(time.Minute)
	defer confirm.Close()
	deps := &Deps{
		DB:      db,
		Audit:   agent.NewAuditWriter(db),
		Confirm: confirm,
		Access:  grantedAccess("admin_write_action"),
	}
	envelope := NewExecutionEnvelope(reg, deps)

	// 1. Non-admin user fails PrepareAction.
	if _, err := envelope.PrepareAction(ctx, ConfirmableActionRequest{
		UserID:     userID,
		SessionID:  uuid.NewString(),
		ToolCallID: "call-non-admin",
		ToolName:   "admin_write_action",
		Args:       json.RawMessage(`{"v":"x"}`),
		Caller:     CallerContext{Access: agent.Assistant(), Transport: "internal_chat", IsAdmin: false},
	}); err == nil || !strings.Contains(err.Error(), "admin privileges required") {
		t.Fatalf("PrepareAction(non-admin) err = %v, want admin privileges required", err)
	}

	// 2. Promote user to admin -> PrepareAction succeeds -> demote user before ExecuteConfirmedAction -> execution blocked fail-closed!
	if _, err := setup.Exec(ctx, `UPDATE users SET is_admin = true WHERE id = $1::uuid`, userID); err != nil {
		t.Fatalf("promote admin: %v", err)
	}
	sessID := uuid.NewString()
	prepared, err := envelope.PrepareAction(ctx, ConfirmableActionRequest{
		UserID:     userID,
		SessionID:  sessID,
		ToolCallID: "call-demote",
		ToolName:   "admin_write_action",
		Args:       json.RawMessage(`{"v":"y"}`),
		Caller:     CallerContext{Access: agent.Assistant(), Transport: "internal_chat", IsAdmin: true},
	})
	if err != nil {
		t.Fatalf("PrepareAction(admin): %v", err)
	}
	if !confirm.ResolveForUser(ctx, userID, sessID, "call-demote", agent.ConfirmResponse{Confirmed: true, Source: "user"}) {
		t.Fatal("ResolveForUser returned false")
	}

	// Demote in DB before confirmed execution.
	if _, err := setup.Exec(ctx, `UPDATE users SET is_admin = false WHERE id = $1::uuid`, userID); err != nil {
		t.Fatalf("demote admin: %v", err)
	}
	if _, err := envelope.ExecuteConfirmedAction(ctx, prepared.ActionID, userID); err == nil || !strings.Contains(err.Error(), "admin privileges required") {
		t.Fatalf("ExecuteConfirmedAction after demotion err = %v, want admin privileges required", err)
	}
	if writeCalls != 0 {
		t.Fatalf("writeCalls = %d, want 0 after demotion", writeCalls)
	}
	if r, _, lookupErr := confirm.ConsumeConfirmedAction(t.Context(), prepared.ActionID); lookupErr != nil || r.Confirmed {
		t.Fatal("confirmation remained consumable after admin demotion failure")
	}
}

func actionDeps(t testing.TB, db *database.DB, userID string) *Deps {
	t.Helper()
	confirm := agent.NewConfirmationManager(time.Minute)
	t.Cleanup(confirm.Close)
	return actionDepsWithConfirm(db, userID, confirm)
}

func actionDepsWithConfirm(db *database.DB, userID string, confirm *agent.ConfirmationManager) *Deps {
	return &Deps{
		DB:      db,
		Audit:   agent.NewAuditWriter(db),
		Confirm: confirm,
		Access:  grantedAccess("update_activity", "update_activity_title"),
	}
}
