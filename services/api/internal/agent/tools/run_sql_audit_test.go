package tools

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func auditedReadFixture(t *testing.T, execute func(context.Context) (any, error)) (*AgentToolRuntime, agent.ToolRuntimeRequest) {
	t.Helper()
	db := &database.DB{Pool: testdb.Open(t)}
	userID := uuid.NewString()
	if _, err := db.Pool.Exec(t.Context(),
		`INSERT INTO users (id, username, email, registration_source) VALUES ($1, $2, $3, 'test')`,
		userID, "audit-read-"+userID[:8], userID+"@example.test"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = db.Pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID) })
	reg := NewRegistry()
	tool := RunSQLTool()
	tool.ExecuteRead = func(ctx context.Context, _ *Deps, _ string, _ json.RawMessage) (any, error) {
		return execute(ctx)
	}
	reg.Register(tool)
	runtime := NewAgentToolRuntime(NewGateway(reg, &Deps{DB: db, Audit: agent.NewAuditWriter(db), Access: grantedAccess()}))
	return runtime, agent.ToolRuntimeRequest{
		UserID: userID, SessionID: uuid.NewString(), MessageID: "first", ToolCallID: "read",
		ToolName: tool.Name, Args: json.RawMessage(`{"sql":"SELECT 1"}`),
	}
}

func TestAuditedReadRejectsOccupiedSlot(t *testing.T) {
	var calls atomic.Int32
	runtime, req := auditedReadFixture(t, func(context.Context) (any, error) {
		calls.Add(1)
		return "new result", nil
	})
	runtime.Registry.Register(&Tool{
		Name: "test_preview", Group: GroupOther, ForeignText: ForeignTextNone, Rights: rightsIn(agent.ScopePublic), Description: "Preview", Permission: PermissionRead, AuditMode: AuditPreview,
		InputSchema: json.RawMessage(`{"type":"object"}`),
		ExecutePreview: func(context.Context, *PreviewExecutionDeps, string, json.RawMessage) (any, error) {
			calls.Add(1)
			return "new preview", nil
		},
	})
	ctx := t.Context()
	audit := runtime.Deps.Audit
	snapshot := func(t *testing.T, id int64) string {
		t.Helper()
		var value string
		if err := audit.DB.Pool.QueryRow(ctx, `SELECT to_jsonb(a)::text FROM agent_audit_log a WHERE id = $1`, id).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	for _, tool := range []string{"run_sql", "create_gear"} {
		for _, status := range []string{"pending", "executed", "error", "timeout", "declined"} {
			t.Run(tool+"/"+status, func(t *testing.T) {
				req.ToolCallID = uuid.NewString()
				args := json.RawMessage(`{"name":"Sample"}`)
				if tool == "run_sql" {
					args, _ = runSQLAuditArgs(req.Args)
				}
				claimed, row, err := audit.ClaimPending(ctx, database.AgentAuditRow{
					UserID: req.UserID, SessionID: req.SessionID, ToolCallID: req.ToolCallID, ToolName: tool, Args: args,
				})
				if err != nil || !claimed {
					t.Fatalf("seed audit slot: claimed=%v, err=%v", claimed, err)
				}
				if status != "pending" {
					if err := audit.CompletePending(ctx, req.UserID, row.ID, status, json.RawMessage(`{"result":"earlier"}`)); err != nil {
						t.Fatal(err)
					}
				}
				before := snapshot(t, row.ID)
				for _, message := range []string{"first", "next"} {
					duplicate := req
					duplicate.MessageID = message
					if message == "next" {
						duplicate.Args = json.RawMessage(`{"sql":"SELECT 2"}`)
					}
					result, err := runtime.Execute(ctx, duplicate, nil)
					if !errors.Is(err, agent.ErrReadAuditConflict) || result.Result != nil {
						t.Errorf("%s: occupied slot returned result=%v, err=%v", message, result.Result, err)
					}
					duplicate.ToolName = "test_preview"
					duplicate.Args = json.RawMessage(`{}`)
					result, err = runtime.Execute(ctx, duplicate, nil)
					if !errors.Is(err, agent.ErrReadAuditConflict) || result.Result != nil {
						t.Errorf("%s: occupied preview returned result=%v, err=%v", message, result.Result, err)
					}
					if snapshot(t, row.ID) != before {
						t.Errorf("%s: existing audit entry changed", message)
					}
				}
			})
		}
	}
	if calls.Load() != 0 {
		t.Errorf("occupied slots executed %d reads", calls.Load())
	}
}

func TestAuditedReadCancellationCompletesReservation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	runtime, req := auditedReadFixture(t, func(execCtx context.Context) (any, error) {
		cancel()
		return nil, execCtx.Err()
	})
	// Execute the worker directly so we wait for cleanup even after cancellation.
	tool, _ := runtime.Registry.Get(req.ToolName)
	result, err := runtime.auditedRead(ctx, tool, toExecutionRequest(req, tool.AuditMode))
	if !errors.Is(err, context.Canceled) || result != nil {
		t.Fatalf("cancelled read returned result=%v, err=%v", result, err)
	}
	var status string
	var completed bool
	if err := runtime.Deps.DB.Pool.QueryRow(t.Context(), `
		SELECT result_status, completed_at IS NOT NULL FROM agent_audit_log
		WHERE user_id = $1 AND session_id = $2 AND tool_call_id = $3
	`, req.UserID, req.SessionID, req.ToolCallID).Scan(&status, &completed); err != nil {
		t.Fatal(err)
	}
	if status != "error" || !completed {
		t.Fatalf("cancelled read audit: status=%q, completed=%v", status, completed)
	}
}

func TestAuditedReadConcurrentRequestsExecuteOnce(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	started, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	runtime, req := auditedReadFixture(t, func(context.Context) (any, error) {
		if calls.Add(1) == 1 {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
		return "result", nil
	})
	first := make(chan error, 1)
	go func() {
		_, err := runtime.Execute(ctx, req, nil)
		first <- err
	}()
	select {
	case <-started:
	case err := <-first:
		t.Fatalf("first request did not reach executor: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	result, err := runtime.Execute(ctx, req, nil)
	close(release)
	if firstErr := <-first; firstErr != nil {
		t.Fatalf("reservation owner failed: %v", firstErr)
	}
	if !errors.Is(err, agent.ErrReadAuditConflict) || result.Result != nil || calls.Load() != 1 {
		t.Fatalf("concurrent duplicate reached executor: calls=%d, result=%v, err=%v", calls.Load(), result.Result, err)
	}
}
