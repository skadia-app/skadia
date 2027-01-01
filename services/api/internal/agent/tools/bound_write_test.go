package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
)

const boundSample = "bulk_sample"

// boundProcesses are two API processes on one database. setup sees everything
// and is not used by the code under test.
type boundProcesses struct {
	a, b          *AgentToolRuntime
	setup         *pgxpool.Pool
	user, session string
	writes        *int
	accounts      *dbaccount.Switch
}

func newBoundProcesses(t *testing.T, observers ...pgx.QueryTracer) *boundProcesses {
	t.Helper()
	owner, user := executionEnvelopeTestDB(t)
	pool, accounts := strict.Open(t, observers...)
	db := &database.DB{Pool: pool, Accounts: accounts}
	session, err := owner.CreateSession(t.Context(), user)
	if err != nil {
		t.Fatal(err)
	}
	p := &boundProcesses{setup: owner.Pool, user: user, session: session.ID, writes: new(int), accounts: accounts}
	reg := NewRegistry()
	tool := testWriteTool(boundSample, func(context.Context, *WriteExecutionDeps, string, json.RawMessage) (any, error) {
		*p.writes++
		return map[string]any{"status": "ok"}, nil
	})
	tool.Impact = Impact{Objects: ObjectsOne}
	tool.Bound = &BoundWrite{
		Request: func(args json.RawMessage) (json.RawMessage, error) { return args, nil },
		Earlier: &earlierInput{Schema: tool.InputSchema, Request: func(args json.RawMessage) (json.RawMessage, error) { return args, nil }},
	}
	registerWorking(reg, tool)
	process := func() *AgentToolRuntime {
		confirm := agent.NewConfirmationManagerWithPool(pool, time.Minute)
		t.Cleanup(confirm.Close)
		return NewAgentToolRuntime(NewGateway(reg, &Deps{DB: db, Audit: agent.NewAuditWriter(db), Confirm: confirm, Access: agent.StoredAccess(db)}))
	}
	p.a, p.b = process(), process()
	p.allow(t, boundSample)
	return p
}

func (p *boundProcesses) allow(t *testing.T, tools ...string) {
	t.Helper()
	err := (&database.DB{Pool: p.setup}).SaveAssistantAccess(context.Background(), p.user, database.AgentAccess{ReadScopes: []string{"activities"}, WriteEnabled: true, AllowedWriteTools: tools})
	if err != nil {
		t.Fatal(err)
	}
}

func (p *boundProcesses) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := p.setup.Exec(context.Background(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func (p *boundProcesses) call(id string) agent.ToolRuntimeRequest {
	return agent.ToolRuntimeRequest{UserID: p.user, SessionID: p.session, ToolCallID: id, ToolName: boundSample, Args: json.RawMessage(`{"id":"a1"}`)}
}

// reserve leaves an open question behind, as a process does that stops now.
func (p *boundProcesses) reserve(t *testing.T, id string) *PreparedAction {
	t.Helper()
	req := p.call(id)
	action, err := p.a.prepareAction(p.ctx(t.Context()), ConfirmableActionRequest{UserID: req.UserID, SessionID: req.SessionID, ToolCallID: id, ToolName: req.ToolName, Args: req.Args, Caller: CallerContext{Access: agent.Assistant(), Transport: "internal_chat"}}, true)
	if err != nil {
		t.Fatal(err)
	}
	return action
}

// ctx is the account of a chat request, which every caller has to bring.
func (p *boundProcesses) ctx(ctx context.Context) context.Context {
	return dbaccount.As(ctx, p.user)
}

func (p *boundProcesses) answer(t *testing.T, action *PreparedAction, yes bool) {
	t.Helper()
	if !p.b.Deps.Confirm.ResolveChat(p.ctx(t.Context()), p.user, p.session, agent.ChatAnswer{ToolCallID: action.registration.Card().ToolCallID, ConfirmationID: action.registration.ID(), Confirmed: yes}) {
		t.Fatal("the answer was not taken")
	}
}

// moveDeadline shifts the one deadline in both places that hold it.
func (p *boundProcesses) moveDeadline(t *testing.T, id, from string) {
	t.Helper()
	p.exec(t, `WITH d AS (SELECT clock_timestamp()+$3::interval AS at),
		slot AS (UPDATE agent_audit_log SET args=jsonb_set(args,'{request,expires_at}',to_jsonb(d.at)) FROM d WHERE session_id=$1 AND tool_call_id=$2)
		UPDATE agent_confirmations SET expires_at=d.at FROM d WHERE session_id=$1 AND tool_call_id=$2`, p.session, id, from)
}

func (p *boundProcesses) entry(t *testing.T, id string) (status, reason string) {
	t.Helper()
	if err := p.setup.QueryRow(t.Context(), `SELECT result_status, coalesce(result_detail->>'reason','') FROM agent_audit_log WHERE session_id=$1 AND tool_call_id=$2`, p.session, id).Scan(&status, &reason); err != nil {
		t.Fatal(err)
	}
	return status, reason
}

// repeat sends the same call to the other process.
func (p *boundProcesses) repeat(t *testing.T, id string) agent.ToolRuntimeResult {
	t.Helper()
	sink := &toolsCaptureSink{}
	got, err := p.b.Execute(t.Context(), p.call(id), sink)
	if err != nil || len(sink.events) != 0 {
		t.Fatalf("repeat: %+v %v, events %v", got, err, sink.events)
	}
	return got
}

func TestBoundWriteAfterItsProcessStopped(t *testing.T) {
	yes, no := true, false
	for name, tc := range map[string]struct {
		answer                        *bool
		before                        string // SQL on the card
		deadline                      string
		status, reason, outcome, chat string
	}{
		"approval used and card pruned": {&yes, `DELETE FROM agent_confirmations WHERE session_id=$1 AND tool_call_id=$2`, "-2 hours", "error", "outcome_unknown", agent.OutcomeUnknown, "outcome_unknown"},
		"approval used":                 {&yes, `UPDATE agent_confirmations SET consumed_at=now() WHERE session_id=$1 AND tool_call_id=$2`, "-1 second", "error", "outcome_unknown", agent.OutcomeUnknown, "outcome_unknown"},
		"approval never used":           {&yes, "", "-1 second", "timeout", "timeout", agent.OutcomeFailed, "timeout"},
		"never answered":                {nil, "", "-1 second", "timeout", "timeout", agent.OutcomeFailed, "timeout"},
		"declined":                      {&no, "", "1 minute", "declined", "user", agent.OutcomeDeclined, "declined"},
		"declined, long ago":            {&no, "", "-10 minutes", "declined", "user", agent.OutcomeDeclined, "declined"},
		"used, deadline still open":     {&yes, `UPDATE agent_confirmations SET consumed_at=now() WHERE session_id=$1 AND tool_call_id=$2`, "1 minute", "pending", "", agent.OutcomeUnknown, "in_progress"},
		"no card yet":                   {nil, `DELETE FROM agent_confirmations WHERE session_id=$1 AND tool_call_id=$2`, "1 minute", "pending", "", agent.OutcomeUnknown, "in_progress"},
		"card of another registration":  {&yes, `UPDATE agent_confirmations SET metadata=jsonb_set(metadata,'{confirmation_id}','"other"') WHERE session_id=$1 AND tool_call_id=$2`, "-1 second", "error", "outcome_unknown", agent.OutcomeUnknown, "outcome_unknown"},
		"card of another kind":          {&no, `UPDATE agent_confirmations SET kind='external_read' WHERE session_id=$1 AND tool_call_id=$2`, "-1 second", "error", "outcome_unknown", agent.OutcomeUnknown, "outcome_unknown"},
		"card of another tool":          {&no, `UPDATE agent_confirmations SET tool_name='other' WHERE session_id=$1 AND tool_call_id=$2`, "1 minute", "pending", "", agent.OutcomeUnknown, "in_progress"},
	} {
		t.Run(name, func(t *testing.T) {
			p := newBoundProcesses(t)
			action := p.reserve(t, "call")
			if tc.answer != nil {
				p.answer(t, action, *tc.answer)
			}
			if tc.before != "" {
				p.exec(t, tc.before, p.session, "call")
			}
			p.moveDeadline(t, "call", tc.deadline)
			var card string
			const read = `SELECT coalesce((SELECT md5(c::text) FROM agent_confirmations c WHERE session_id=$1 AND tool_call_id='call'),'')`
			if err := p.setup.QueryRow(t.Context(), read, p.session).Scan(&card); err != nil {
				t.Fatal(err)
			}
			for range 2 { // The answer stays the same.
				got := p.repeat(t, "call")
				if got.Outcome != tc.outcome || got.ReasonCode != tc.chat {
					t.Errorf("repeat: %s %s, want %s %s", got.Outcome, got.ReasonCode, tc.outcome, tc.chat)
				}
				if status, reason := p.entry(t, "call"); status != tc.status || reason != tc.reason {
					t.Errorf("stored %s %q, want %s %q", status, reason, tc.status, tc.reason)
				}
				status, err := p.b.GetActionStatus(t.Context(), action.ActionID, p.user)
				if err != nil || string(status.Status) != tc.status {
					t.Errorf("status: %+v %v", status, err)
				}
			}
			var after string
			if err := p.setup.QueryRow(t.Context(), read, p.session).Scan(&after); err != nil || after != card {
				t.Errorf("looking at the entry changed its card: %v", err)
			}
			if *p.writes != 0 {
				t.Errorf("a repeat ran the write %d times", *p.writes)
			}
		})
	}
}

func TestBoundWriteReadErrorClosesNothing(t *testing.T) {
	p := newBoundProcesses(t)
	action := p.reserve(t, "call")
	// A row that cannot be read is not a missing one.
	p.exec(t, `UPDATE agent_audit_log SET args=jsonb_set(args,'{request,expires_at}',to_jsonb(now()-interval '1 hour')) WHERE session_id=$1`, p.session)
	p.exec(t, `UPDATE agent_confirmations SET expires_at='infinity' WHERE session_id=$1`, p.session)
	if status, err := p.b.GetActionStatus(t.Context(), action.ActionID, p.user); err == nil {
		t.Errorf("invented an outcome: %+v", status)
	}
	if status, _ := p.entry(t, "call"); status != "pending" {
		t.Errorf("closed as %s after a read error", status)
	}
}

// holdSlot keeps the slot of a call locked, as a running write does.
func (p *boundProcesses) holdSlot(t *testing.T, id string) pgx.Tx {
	t.Helper()
	tx, err := (&database.DB{Pool: p.setup}).BeginAuditSlot(t.Context(), p.user, p.session, id, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func (p *boundProcesses) awaitSlotWaiter(t *testing.T, tx pgx.Tx) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var waiting bool
		err := p.setup.QueryRow(t.Context(), `SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE $1=ANY(pg_blocking_pids(pid)))`, tx.Conn().PgConn().PID()).Scan(&waiting)
		if err != nil {
			t.Fatal(err)
		}
		if waiting {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("nobody waits for the slot")
}

func TestBoundWriteDeadlineCountsAfterTheLock(t *testing.T) {
	for name, tc := range map[string]struct {
		deadline string
		finish   bool
		status   string
	}{
		"released before the deadline": {"1 minute", false, "pending"},
		"released after the deadline":  {"300 milliseconds", false, "timeout"},
		"saved while waiting":          {"300 milliseconds", true, "executed"},
	} {
		t.Run(name, func(t *testing.T) {
			p := newBoundProcesses(t)
			action := p.reserve(t, "call")
			p.moveDeadline(t, "call", tc.deadline)
			tx := p.holdSlot(t, "call")
			done := make(chan agent.ToolRuntimeResult, 1)
			go func() {
				got, _ := p.b.Execute(t.Context(), p.call("call"), &toolsCaptureSink{})
				done <- got
			}()
			p.awaitSlotWaiter(t, tx)
			if tc.deadline != "1 minute" {
				time.Sleep(350 * time.Millisecond)
			}
			if tc.finish {
				id, _ := parseActionID(action.ActionID)
				if err := (&database.DB{Pool: p.setup}).CompletePendingAuditWithSource(t.Context(), tx, id, "executed", "user", json.RawMessage(`{"result":{"status":"ok"}}`)); err != nil {
					t.Fatal(err)
				}
			}
			if err := tx.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			got := <-done
			if status, _ := p.entry(t, "call"); status != tc.status {
				t.Errorf("stored %s, want %s", status, tc.status)
			}
			if tc.finish && (got.Outcome != agent.OutcomeSucceeded || got.Source != agent.SourcePriorAction) {
				t.Errorf("the saved outcome was not returned: %+v", got)
			}
		})
	}
}

// run starts a chat call in the first process and returns its question.
func (p *boundProcesses) run(t *testing.T, ctx context.Context, id string) (agent.SSEEvent, *toolsCaptureSink, <-chan agent.ToolRuntimeResult) {
	t.Helper()
	return p.runCall(t, ctx, p.call(id))
}

func (p *boundProcesses) runCall(t *testing.T, ctx context.Context, call agent.ToolRuntimeRequest) (agent.SSEEvent, *toolsCaptureSink, <-chan agent.ToolRuntimeResult) {
	t.Helper()
	sink := &toolsCaptureSink{eventsCh: make(chan agent.SSEEvent, 8)}
	done := make(chan agent.ToolRuntimeResult, 1)
	go func() {
		got, err := p.a.Execute(ctx, call, sink)
		if err != nil {
			got.Summary = err.Error()
		}
		done <- got
	}()
	select {
	case event := <-sink.eventsCh:
		return event, sink, done
	case got := <-done:
		t.Fatalf("no question: %+v", got)
	case <-time.After(5 * time.Second):
		t.Fatal("no question")
	}
	return agent.SSEEvent{}, nil, nil
}

func (p *boundProcesses) confirm(t *testing.T, id string, event agent.SSEEvent) {
	t.Helper()
	if !p.b.Deps.Confirm.ResolveChat(p.ctx(t.Context()), p.user, p.session, agent.ChatAnswer{ToolCallID: id, ConfirmationID: event.ConfirmationID, Confirmed: true}) {
		t.Fatal("the answer was not taken")
	}
}

func TestBoundWriteRunsOnceForEveryCaller(t *testing.T) {
	p := newBoundProcesses(t)
	event, _, done := p.run(t, t.Context(), "call")
	if got := p.repeat(t, "call"); got.ReasonCode != "in_progress" {
		t.Errorf("repeat of an open call: %+v", got)
	}
	// Another spelling of the same IDs names the same slot.
	upper := p.call("call")
	upper.UserID, upper.SessionID = strings.ToUpper(p.user), strings.ToUpper(p.session)
	sink := &toolsCaptureSink{}
	if got, err := p.b.Execute(t.Context(), upper, sink); err != nil || got.ReasonCode != "in_progress" || len(sink.events) != 0 {
		t.Errorf("other spelling: %+v %v", got, err)
	}
	other := p.call("call")
	other.Args = json.RawMessage(`{"id":"a2"}`)
	if _, err := p.b.Execute(t.Context(), other, sink); !errors.Is(err, agent.ErrConfirmationConflict) {
		t.Errorf("other request under the same ID: %v", err)
	}
	p.confirm(t, "call", event)
	if got := <-done; got.Outcome != agent.OutcomeSucceeded || got.Source == agent.SourcePriorAction {
		t.Errorf("result: %+v", got)
	}
	if got := p.repeat(t, "call"); got.Outcome != agent.OutcomeSucceeded || got.Source != agent.SourcePriorAction {
		t.Errorf("repeat of a finished call: %+v", got)
	}
	if *p.writes != 1 {
		t.Errorf("the write ran %d times", *p.writes)
	}
}

const boundTestTTL = 1500 * time.Millisecond

func TestBoundWriteLastCheckAfterTheWait(t *testing.T) {
	for name, tc := range map[string]struct {
		during func(*testing.T, *boundProcesses)
		status string
		check  func(agent.ToolRuntimeResult) bool
	}{
		"right taken away": {func(t *testing.T, p *boundProcesses) { p.allow(t) }, "error", func(r agent.ToolRuntimeResult) bool { return r.Outcome == agent.OutcomeBlocked }},
		// The caller waits for the lock longer than the yes is good for.
		"deadline passed": {func(*testing.T, *boundProcesses) { time.Sleep(boundTestTTL + 100*time.Millisecond) }, "timeout", func(r agent.ToolRuntimeResult) bool {
			return r.Outcome != agent.OutcomeSucceeded
		}},
		"card gone": {func(t *testing.T, p *boundProcesses) {
			p.exec(t, `DELETE FROM agent_confirmations WHERE session_id=$1`, p.session)
		}, "pending", func(r agent.ToolRuntimeResult) bool { return r.Outcome == agent.OutcomeUnknown && r.ReasonCode == "" }},
	} {
		t.Run(name, func(t *testing.T) {
			p := newBoundProcesses(t)
			if name == "deadline passed" {
				short := agent.NewConfirmationManagerWithPool(p.a.Deps.DB.Pool, boundTestTTL)
				t.Cleanup(short.Close)
				p.a.Deps.Confirm = short
			}
			event, _, done := p.run(t, t.Context(), "call")
			tx := p.holdSlot(t, "call")
			p.confirm(t, "call", event)
			p.awaitSlotWaiter(t, tx)
			tc.during(t, p)
			if err := tx.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			got := <-done
			if *p.writes != 0 || !tc.check(got) {
				t.Errorf("writes %d, result %+v", *p.writes, got)
			}
			if status, _ := p.entry(t, "call"); tc.status != "" && status != tc.status {
				t.Errorf("stored %s, want %s", status, tc.status)
			}
		})
	}
}

// A lost card only wakes the receiver. It must not announce an answer that
// nobody gave.
func TestBoundWriteLostCardIsNoAnswer(t *testing.T) {
	p := newBoundProcesses(t)
	_, sink, done := p.run(t, t.Context(), "call")
	p.exec(t, `DELETE FROM agent_confirmations WHERE session_id=$1`, p.session)
	p.exec(t, `SELECT pg_notify('skadia_agent_confirm',$1)`, p.session+"|call")
	select {
	case got := <-done:
		if got.Outcome != agent.OutcomeUnknown || len(sink.events) != 1 {
			t.Errorf("result %+v, events %v", got, sink.events)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the receiver was not woken")
	}
	if status, _ := p.entry(t, "call"); status != "pending" {
		t.Errorf("stored %s", status)
	}
}

func TestBoundWriteCancelledByItsCaller(t *testing.T) {
	p := newBoundProcesses(t)
	ctx, cancel := context.WithCancel(t.Context())
	event, _, done := p.run(t, ctx, "call")
	cancel()
	<-done
	if status, reason := p.entry(t, "call"); status != "declined" || reason != "cancelled" {
		t.Errorf("stored %s %s", status, reason)
	}
	if p.b.Deps.Confirm.ResolveChat(p.ctx(t.Context()), p.user, p.session, agent.ChatAnswer{ToolCallID: "call", ConfirmationID: event.ConfirmationID, Confirmed: true}) {
		t.Error("a cancelled question took an answer")
	}
	if got := p.repeat(t, "call"); got.Outcome != agent.OutcomeFailed || got.ReasonCode != "cancelled" || *p.writes != 0 {
		t.Errorf("repeat: %+v", got)
	}
}

// An entry from before requests were bound has no deadline of its own. It is
// closed at the first look, and only for the request it provably belongs to.
func TestBoundWriteClosesOlderOpenEntries(t *testing.T) {
	for _, look := range []string{"status", "repeat", "other request", "execute"} {
		t.Run(look, func(t *testing.T) {
			p := newBoundProcesses(t)
			action := p.reserve(t, "call")
			p.answer(t, action, true)
			p.exec(t, `UPDATE agent_audit_log SET args=args-'request' WHERE session_id=$1`, p.session)
			want := "error"
			switch look {
			case "status":
				if got, err := p.b.GetActionStatus(t.Context(), action.ActionID, p.user); err != nil || got.Status != ActionStatusError {
					t.Errorf("status %+v %v", got, err)
				}
			case "repeat":
				if got := p.repeat(t, "call"); got.Outcome != agent.OutcomeUnknown || got.ReasonCode != reasonOutcomeUnknown {
					t.Errorf("repeat %+v", got)
				}
			case "other request":
				want = "pending"
				other := p.call("call")
				other.Args = json.RawMessage(`{"id":"a2"}`)
				if got, err := p.b.Execute(t.Context(), other, &toolsCaptureSink{}); !errors.Is(err, agent.ErrConfirmationConflict) || got.Result != nil {
					t.Errorf("disclosed %+v %v", got, err)
				}
			case "execute":
				if got, err := p.a.executeOwnedWrite(p.ctx(t.Context()), action.ActionID, p.user, action.registration); err != nil || got.ReasonCode != reasonOutcomeUnknown {
					t.Errorf("execute %+v %v", got, err)
				}
			}
			if status, _ := p.entry(t, "call"); status != want || *p.writes != 0 {
				t.Errorf("stored %s, writes %d", status, *p.writes)
			}
			var confirmed bool
			if err := p.setup.QueryRow(t.Context(), `SELECT status='confirmed' AND consumed_at IS NULL FROM agent_confirmations WHERE session_id=$1`, p.session).Scan(&confirmed); err != nil || !confirmed {
				t.Errorf("the old card was touched: %v", err)
			}
		})
	}
}

func TestBoundWriteDeletedSession(t *testing.T) {
	p := newBoundProcesses(t)
	event, _, done := p.run(t, t.Context(), "call")
	p.confirm(t, "call", event)
	<-done
	p.exec(t, `DELETE FROM chat_sessions WHERE id=$1`, p.session)
	if got := p.repeat(t, "call"); got.Outcome != agent.OutcomeUnknown || got.Source == agent.SourcePriorAction || strings.Contains(got.Summary, "ok") {
		t.Errorf("disclosed an outcome of a deleted session: %+v", got)
	}
}

// The outcome could not be saved once. The rollback is proven by the lock, so
// the same call may try again, with the same card.
func TestBoundWriteRetriesAfterProvenRollback(t *testing.T) {
	once := &testdb.FailStatement{Match: func(sql string, _ []any) bool { return strings.Contains(sql, "confirmation_source = $4") }}
	p := newBoundProcesses(t, once)
	event, _, done := p.run(t, t.Context(), "call")
	p.confirm(t, "call", event)
	got := <-done
	once.Require(t)
	if got.Outcome != agent.OutcomeSucceeded || *p.writes != 2 {
		t.Errorf("result %+v after %d attempts", got, *p.writes)
	}
	var used bool
	if err := p.setup.QueryRow(t.Context(), `SELECT consumed_at IS NOT NULL FROM agent_confirmations WHERE session_id=$1`, p.session).Scan(&used); err != nil || !used {
		t.Errorf("card not used up: %v", err)
	}
}

// Every connection is busy with a write that holds its slot. None of them may
// need a second one to use up its card.
func TestBoundWriteNeedsOneConnection(t *testing.T) {
	p := newBoundProcesses(t)
	single := singleToolDB(t)
	p.a.Deps.DB, p.a.Deps.Audit, p.a.Deps.Access = single, agent.NewAuditWriter(single), agent.StoredAccess(single)
	event, _, done := p.run(t, t.Context(), "call")
	p.confirm(t, "call", event)
	select {
	case got := <-done:
		if got.Outcome != agent.OutcomeSucceeded || *p.writes != 1 {
			t.Errorf("result %+v", got)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("waits for a second connection")
	}
}

func TestOutcomeUnknownIsNoFailure(t *testing.T) {
	for _, detail := range []string{`{"reason":"outcome_unknown","error":"operation failed"}`, `{"reason":"other"}`} {
		got := priorActionResult(boundSample, ActionStatusError, json.RawMessage(detail), new(time.Now()))
		want := "failed execution_failed"
		if strings.Contains(detail, reasonOutcomeUnknown) {
			want = "unknown outcome_unknown"
		}
		if fmt.Sprint(got.Outcome, " ", got.ReasonCode) != want {
			t.Errorf("%s: %+v", detail, got)
		}
	}
}

// The key of a request is masked in its entry, which still tells two requests
// apart. What the change uses up is taken before it, and the rights are read
// after that once more.
func TestBoundWriteWithKeyAndTake(t *testing.T) {
	const keyed, one, other = "keyed_sample", "10000000-0000-4000-8000-000000000001", "10000000-0000-4000-8000-000000000002"
	p := newBoundProcesses(t)
	var during func()
	var taken []string
	tool := testWriteTool(keyed, func(_ context.Context, deps *WriteExecutionDeps, _ string, _ json.RawMessage) (any, error) {
		*p.writes++
		taken = append(taken, string(deps.Taken))
		return map[string]any{"status": "ok"}, nil
	})
	tool.InputSchema = json.RawMessage(`{"type":"object","properties":{"preview_token":{"type":"string","format":"uuid"}},"required":["preview_token"],"additionalProperties":false}`)
	tool.Impact = Impact{Objects: ObjectsOne}
	tool.Bound = &BoundWrite{
		Request: func(args json.RawMessage) (json.RawMessage, error) { return args, nil },
		Take: func(ctx context.Context, _ *database.DB, tx pgx.Tx, _ string, _ json.RawMessage) ([]byte, error) {
			if during != nil {
				during()
			}
			var account string
			err := tx.QueryRow(ctx, `SELECT current_setting('app.current_user_id')`).Scan(&account)
			return []byte(account), err
		},
	}
	registerWorking(p.a.Registry, tool)
	p.allow(t, keyed)
	call := func(id, key string) agent.ToolRuntimeRequest {
		req := p.call(id)
		req.ToolName, req.Args = keyed, json.RawMessage(`{ "preview_token": "`+key+`" }`)
		return req
	}

	event, _, done := p.runCall(t, t.Context(), call("call", one))
	if _, err := p.b.Execute(t.Context(), call("call", other), &toolsCaptureSink{}); !errors.Is(err, agent.ErrConfirmationConflict) {
		t.Errorf("other key under the same ID: %v", err)
	}
	p.confirm(t, "call", event)
	if got := <-done; got.Outcome != agent.OutcomeSucceeded || *p.writes != 1 || taken[0] != p.user {
		t.Fatalf("result %+v, taken %q", got, taken)
	}
	if got, err := p.b.Execute(t.Context(), call("call", one), &toolsCaptureSink{}); err != nil || got.Outcome != agent.OutcomeSucceeded || got.Source != agent.SourcePriorAction {
		t.Errorf("repeat: %+v %v", got, err)
	}
	if _, err := p.b.Execute(t.Context(), call("call", other), &toolsCaptureSink{}); !errors.Is(err, agent.ErrConfirmationConflict) {
		t.Errorf("other key after the change: %v", err)
	}
	var stored string
	if err := p.setup.QueryRow(t.Context(), `SELECT args::text FROM agent_audit_log WHERE session_id=$1`, p.session).Scan(&stored); err != nil || strings.Contains(stored, one) {
		t.Errorf("stored request %s, %v", stored, err)
	}

	during = func() { p.allow(t) }
	event, _, done = p.runCall(t, t.Context(), call("refused", one))
	p.confirm(t, "refused", event)
	if got := <-done; got.Outcome != agent.OutcomeBlocked || *p.writes != 1 {
		t.Errorf("without the right: %+v, %d writes", got, *p.writes)
	}
	if status, _ := p.entry(t, "refused"); status != "error" {
		t.Errorf("stored %s", status)
	}
}

// The last look at the rights, right before the change is saved, is at those
// of the access that asked for it, also when the assistant still has them.
func TestBoundWriteLastCheckOfItsAccess(t *testing.T) {
	for name, revoke := range map[string]bool{"kept": false, "taken back": true} {
		t.Run(name, func(t *testing.T) {
			p := newBoundProcesses(t)
			program := agent.ExternalAccess(uuid.NewString())
			allowed := defaultSettings(boundSample)
			settings := map[agent.AccessRef]agent.AccessSettings{program: allowed, agent.Assistant(): allowed}
			p.a.Deps.Access = accessesWith(settings)
			tool, _ := p.a.Registry.Get(boundSample)
			tool.Bound.Take = func(context.Context, *database.DB, pgx.Tx, string, json.RawMessage) ([]byte, error) {
				if revoke {
					settings[program] = defaultSettings()
				}
				return nil, nil
			}
			req := p.call("call")
			action, err := p.a.prepareAction(p.ctx(t.Context()), ConfirmableActionRequest{UserID: req.UserID, SessionID: req.SessionID, ToolCallID: "call", ToolName: req.ToolName, Args: req.Args, Caller: CallerContext{Access: program}}, true)
			if err != nil {
				t.Fatal(err)
			}
			p.answer(t, action, true)
			_, err = p.a.executeOwnedWrite(p.ctx(t.Context()), action.ActionID, p.user, action.registration)
			if denied := errors.As(err, new(*agent.AccessDeniedError)); denied != revoke || (*p.writes == 0) != revoke {
				t.Errorf("%v after %d writes", err, *p.writes)
			}
		})
	}
}
