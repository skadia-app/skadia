package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/agent"
)

// internalErrors quote what must never leave the core. Some of them read like
// another reason.
var internalErrors = []error{
	&pgconn.PgError{Code: "42P01", Message: `relation "secret_table" does not exist`, TableName: "secret_table"},
	&pgconn.PgError{Code: "42501", Message: "permission denied for table secret_table"},
	&net.OpError{Op: "dial", Net: "tcp", Addr: &net.TCPAddr{IP: net.IPv4(192, 0, 2, 7), Port: 5432}, Err: errors.New("connection refused")},
	&fs.PathError{Op: "open", Path: "/srv/secret/file", Err: fs.ErrNotExist},
	errors.New("invalid admin schema at /srv/secret: validation of secret_table failed, permission needed, TAG_NOT_FOUND"),
}

// An internal error leaves the core as one, without its text, on every way to
// a tool. The error itself stays available for the log.
func TestInternalErrorsStayInside(t *testing.T) {
	db, userID := executionEnvelopeTestDB(t)
	var cause error
	reg := NewRegistry()
	read := func(name string) *Tool {
		return &Tool{Name: name, Group: GroupOther, ForeignText: ForeignTextNone, Rights: rightsIn(agent.ScopePublic), Description: "Read", Permission: PermissionRead, InputSchema: json.RawMessage(`{"type":"object"}`),
			ExecuteRead: func(context.Context, *Deps, string, json.RawMessage) (any, error) {
				return nil, fmt.Errorf("read: %w", cause)
			}}
	}
	reg.Register(read("plain_read"))
	lookup := read("external_lookup")
	lookup.ExternalRead = &ExternalReadRequirement{Policy: ExternalReadPolicyManualConfirm}
	reg.Register(lookup)
	audited := read("run_sql")
	audited.AuditMode = AuditRead
	reg.Register(audited)
	preview := read("preview")
	preview.AuditMode = AuditPreview
	preview.ExecutePreview = func(context.Context, *PreviewExecutionDeps, string, json.RawMessage) (any, error) { return nil, cause }
	reg.Register(preview)
	reg.Register(testWriteTool("update_activity", func(context.Context, *WriteExecutionDeps, string, json.RawMessage) (any, error) {
		return nil, cause
	}))
	prepare := testWriteTool("update_activity_title", nil)
	prepare.PrepareWrite = func(context.Context, *Deps, string, json.RawMessage) (*PreparedWrite, error) { return nil, cause }
	prepare.Rights, prepare.ExternalWrite = rightsIn(agent.ScopeTags), ExternalWritePolicy{Mode: ExternalDirect}
	reg.Register(prepare)

	deps := actionDeps(t, db, userID)
	assistant := deps.Access
	deps.Access = func(ctx context.Context, user string, access agent.AccessRef) (*agent.AccessSettings, error) {
		if access.IsExternal() {
			settings := changing(agent.ScopeTags)
			return &settings, nil
		}
		return assistant(ctx, user, access)
	}
	gateway := NewGateway(reg, deps)
	runtime := NewAgentToolRuntime(gateway)
	for _, cause = range internalErrors {
		results := map[string]agent.ToolRuntimeResult{}
		keep := func(way string, result agent.ToolRuntimeResult, err error) {
			if !errors.Is(err, cause) {
				t.Errorf("%s lost the error: %v", way, err)
			}
			results[way] = result
		}
		for _, name := range []string{"plain_read", "run_sql", "preview"} {
			for _, access := range bothAccesses {
				outcome, err := gateway.Read(t.Context(), ReadRequest{Access: access, UserID: userID, SessionID: uuid.NewString(), ToolCallID: "call", ToolName: name, Args: json.RawMessage(`{"sql":"SELECT 1"}`)})
				keep(access.String()+" "+name, outcome.Result, err)
			}
		}
		asked, err := gateway.Read(t.Context(), ReadRequest{Access: agent.Assistant(), UserID: userID, ToolName: "external_lookup", Args: json.RawMessage(`{}`), CanAsk: true})
		if err != nil || asked.Question == nil {
			t.Fatalf("no question: %+v, %v", asked, err)
		}
		answered, err := asked.Question.Approve(t.Context())
		keep("approved lookup", answered.Result, err)
		program := ToolExecutionRequest{Access: bothAccesses[1], UserID: userID, SessionID: uuid.NewString(), ToolCallID: "write", ToolName: "update_activity_title", Args: json.RawMessage(`{"id":"a"}`)}
		_, err = gateway.PrepareAction(t.Context(), ConfirmableActionRequest{UserID: program.UserID, SessionID: program.SessionID, ToolCallID: program.ToolCallID, ToolName: program.ToolName, Args: program.Args, Caller: CallerContext{Access: program.Access}})
		keep("change of a program", gateway.Finish(program, agent.ToolRuntimeResult{}, err), err)
		for _, name := range []string{"plain_read", "update_activity", "update_activity_title"} {
			req := agent.ToolRuntimeRequest{UserID: userID, SessionID: uuid.NewString(), ToolCallID: "write", ToolName: name, Args: json.RawMessage(`{"id":"a"}`)}
			sink := &guardrailCaptureSink{onSend: func(e agent.SSEEvent) {
				if e.Type == agent.EventToolConfirmRequest {
					go gateway.Deps.Confirm.ResolveChat(context.Background(), userID, req.SessionID, agent.ChatAnswer{ToolCallID: "write", ConfirmationID: e.ConfirmationID, Confirmed: true})
				}
			}}
			result, err := runtime.Execute(t.Context(), req, sink)
			keep("chat "+name, result, err)
		}
		for way, result := range results {
			raw, _ := json.Marshal(result)
			for _, secret := range []string{"secret", "192.0.2.7", "5432", "permission", "42P01", "refused", "TAG_NOT_FOUND"} {
				if strings.Contains(string(raw), secret) {
					t.Errorf("%s: %q shows %s", way, raw, secret)
				}
			}
			if result.Outcome != agent.OutcomeFailed || result.ReasonCode != "execution_failed" || result.Reason != agent.ReasonInternal || result.Summary == "" {
				t.Errorf("%s: %v became %+v", way, cause, result)
			}
		}
	}
}

// The chat answers as soon as a call is cancelled or out of time. Any other
// caller gets its answer only when the work is over.
func TestReturnAfterTheWork(t *testing.T) {
	const limit, after = time.Minute, time.Hour
	for _, access := range bothAccesses {
		for _, cancelled := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s cancelled %t", access, cancelled), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					reg := NewRegistry()
					reg.Register(&Tool{
						Name: "slow_read", Group: GroupOther, ForeignText: ForeignTextNone, Rights: rightsIn(agent.ScopePublic), Description: "Read slowly", Permission: PermissionRead,
						InputSchema: json.RawMessage(`{"type":"object"}`), Timeout: limit,
						ExecuteRead: func(ctx context.Context, _ *Deps, _ string, _ json.RawMessage) (any, error) {
							<-ctx.Done()
							time.Sleep(after)
							return map[string]any{"status": "ok"}, nil
						},
					})
					ctx, cancel := context.WithCancel(t.Context())
					defer cancel()
					want, reason := limit, agent.ReasonTimedOut
					if cancelled {
						want, reason = time.Second, agent.ReasonCancelled
						time.AfterFunc(want, cancel)
					}
					if !access.IsAssistant() {
						want += after
					}
					start := time.Now()
					outcome, err := NewGateway(reg, &Deps{Access: grantedAccess()}).Read(ctx, ReadRequest{Access: access, UserID: "user", ToolName: "slow_read", Args: json.RawMessage(`{}`)})
					if took := time.Since(start); err != nil || took != want || outcome.Result.Reason != reason || outcome.Result.Outcome != agent.OutcomeFailed {
						t.Errorf("after %s: %+v, %v; want %s after %s", took, outcome.Result, err, reason, want)
					}
					time.Sleep(after) // let the work of the chat end
				})
			})
		}
	}
}

// Every result says whether third parties can have written part of it, a
// refusal and a failure included. What is unknown counts as such.
func TestResultsNameForeignText(t *testing.T) {
	reg, _ := recordingRegistry()
	gateway := NewGateway(reg, &Deps{Access: grantedAccess()})
	for _, access := range append(bothAccesses, agent.AccessRef{}) {
		for name, own := range map[string]bool{"query_activities": true, "gear_list": true, "get_gear_documents": false, "run_sql": false, "unknown_tool": false} {
			outcome, err := gateway.Read(t.Context(), ReadRequest{Access: access, UserID: "user", ToolName: name, Args: json.RawMessage(`{"sql":"SELECT 1"}`)})
			if outcome.Result.NoForeignText != own {
				t.Errorf("%s through %q: own text %t, %v", name, access, outcome.Result.NoForeignText, err)
			}
		}
	}
	if result, err := NewAgentToolRuntime(gateway).Execute(t.Context(), agent.ToolRuntimeRequest{UserID: "user", ToolName: "get_gear_documents", Args: json.RawMessage(`{}`)}, nil); err != nil || result.NoForeignText {
		t.Errorf("documents in the chat: %+v, %v", result, err)
	}
}
