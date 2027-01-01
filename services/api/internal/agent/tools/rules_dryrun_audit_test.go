package tools

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/automation"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// rulePreviewFixture has a stored rule on a segment and an activity whose tag
// was removed by hand, so the app and the chat need both pools for it. Each
// pool has a single connection.
type rulePreviewFixture struct {
	t              *testing.T
	seed           *pgxpool.Pool
	db             *database.DB
	gateway        *Gateway
	owner          string
	activity, rule string
}

func newRulePreviewFixture(t *testing.T) rulePreviewFixture {
	seed := testdb.Open(t)
	f := rulePreviewFixture{t: t, seed: seed, db: singleToolDB(t), owner: insertActivityToolUser(t, seed)}
	f.activity = insertActivityToolActivity(t, seed, f.owner, "Test run")
	tag := insertActivityToolTag(t, seed, f.owner, "Preview")
	segment := insertRiddenSegment(t, seed, insertActivityToolUser(t, seed), f.owner, f.activity)
	if _, err := seed.Exec(t.Context(), `INSERT INTO activity_tag_removals(activity_id,tag_id) VALUES($1,$2)`, f.activity, tag); err != nil {
		t.Fatal(err)
	}
	rule, err := f.db.CreateRule(f.account(t.Context()), f.owner, &model.AutomationRuleCreate{
		Name: "Segment rule", TriggerEvent: "on_enrichment_complete",
		Conditions: json.RawMessage(`[{"field":"has_segment_effort","op":"eq","value":"` + segment + `"}]`),
		Actions:    json.RawMessage(`[{"action":"add_tag","params":{"tag_id":"` + tag + `"}}]`),
	})
	if err != nil {
		t.Fatal(err)
	}
	f.rule = rule.ID
	reg := NewRegistry()
	RegisterRulePreviewTools(reg)
	deps := actionDeps(t, f.db, f.owner)
	deps.Readonly = f.db.ReadonlyPool
	f.gateway = NewGateway(reg, deps)
	return f
}

func (f rulePreviewFixture) account(ctx context.Context) context.Context {
	return dbaccount.As(ctx, f.owner)
}

func (f rulePreviewFixture) request(session, call string) ToolExecutionRequest {
	return ToolExecutionRequest{Access: agent.Assistant(), UserID: f.owner, SessionID: session, ToolCallID: call, ToolName: "dry_run_rule", Args: json.RawMessage(`{"rule_id":"` + f.rule + `"}`)}
}

func (f rulePreviewFixture) view(req ToolExecutionRequest, view string) ToolExecutionRequest {
	req.Args = json.RawMessage(`{"rule_id":"` + f.rule + `","view":"` + view + `"}`)
	return req
}

func (f rulePreviewFixture) entry(req ToolExecutionRequest) (status, row string) {
	f.t.Helper()
	_ = f.seed.QueryRow(context.Background(), `SELECT result_status, to_jsonb(a)::text FROM agent_audit_log a
		WHERE user_id=$1 AND session_id=$2 AND tool_call_id=$3`, req.UserID, req.SessionID, req.ToolCallID).Scan(&status, &row)
	return status, row
}

func (f rulePreviewFixture) waitFor(what string, done func() bool) {
	f.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !done(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			f.t.Fatal("timed out waiting for " + what)
		}
	}
}

func (f rulePreviewFixture) hold(pool *pgxpool.Pool) *pgxpool.Conn {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(f.account(f.t.Context()), 5*time.Second)
	defer cancel()
	conn, err := pool.Acquire(ctx)
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(conn.Release) // before the pool closes, also after a failure
	return conn
}

type previewOutcome struct {
	value any
	err   error
}

func (f rulePreviewFixture) start(ctx context.Context, req ToolExecutionRequest) <-chan previewOutcome {
	done := make(chan previewOutcome, 1)
	go func() {
		value, err := readPreview(ctx, f.gateway, req)
		done <- previewOutcome{value, err}
	}()
	return done
}

func (f rulePreviewFixture) finish(done <-chan previewOutcome) previewOutcome {
	f.t.Helper()
	select {
	case out := <-done:
		return out
	case <-time.After(20 * time.Second):
		f.t.Fatal("the rule preview did not finish")
		return previewOutcome{}
	}
}

// While a rule preview waits for its reader, its audit entry is committed and
// the application connection is free for whoever holds the reader.
func TestRulePreviewReleasesAuditConnection(t *testing.T) {
	f := newRulePreviewFixture(t)
	reader := f.hold(f.db.ReadonlyPool)
	req := f.request(uuid.NewString(), "waiting")
	done := f.start(t.Context(), req)
	f.waitFor("the committed audit entry", func() bool { status, _ := f.entry(req); return status == "pending" })
	f.hold(f.db.Pool).Release()
	reader.Release()
	out := f.finish(done)
	if out.err != nil || out.value.(map[string]any)["total_matched"] != float64(1) {
		t.Fatalf("preview %v, error %v", out.value, out.err)
	}
	if status, _ := f.entry(req); status != "executed" {
		t.Fatalf("audit status %q", status)
	}
}

func TestRulePreviewAlongsideApp(t *testing.T) {
	f := newRulePreviewFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for range 4 {
		for _, view := range []string{agent.RuleViewConditions, agent.RuleViewEffects} {
			wg.Go(func() {
				for range 5 {
					if out, err := readPreview(ctx, f.gateway, f.view(f.request(uuid.NewString(), "chat"), view)); err != nil || out.(map[string]any)["total_matched"] != float64(1) {
						t.Errorf("chat %s: %v, %v", view, out, err)
					}
				}
			})
		}
		wg.Go(func() {
			for range 5 {
				if out, err := automation.SimulateSavedRules(f.account(ctx), f.db, f.owner, f.rule, false, 0, 10); err != nil || out["suppressed_tag_removals_total"] != 1 {
					t.Errorf("app: %v, %v", out, err)
				}
			}
		})
	}
	wg.Wait()
}

// Whoever keeps an application connection and then asks for the reader waits for
// the rule preview, which holds the reader and needs an application connection.
// The rule preview gives up, and both pools work again.
func TestRulePreviewYieldsToOtherReader(t *testing.T) {
	for view, before := range acquiredBeforeReader {
		t.Run(view, func(t *testing.T) { yieldToOtherReader(t, view, before) })
	}
}

// Both views reserve the entry first. The effects view also reads the template
// settings and gear proposals before it needs the reader.
var acquiredBeforeReader = map[string]int64{agent.RuleViewConditions: 1, agent.RuleViewEffects: 3}

func yieldToOtherReader(t *testing.T, view string, before int64) {
	f := newRulePreviewFixture(t)
	reader := f.hold(f.db.ReadonlyPool)
	req := f.view(f.request(uuid.NewString(), "rule"), view)
	used := f.db.Pool.Stat().AcquireCount()
	rule := f.start(t.Context(), req)
	f.waitFor("the rule preview to need the reader", func() bool {
		stat := f.db.Pool.Stat()
		return stat.AcquireCount() >= used+before && stat.AcquiredConns() == 0
	})
	if status, _ := f.entry(req); status != "pending" {
		t.Fatalf("audit status %q", status)
	}
	kept := f.hold(f.db.Pool)
	acquired := f.db.ReadonlyPool.Stat().AcquireCount()
	reader.Release()
	f.waitFor("the rule preview to hold the reader", func() bool { return f.db.ReadonlyPool.Stat().AcquireCount() > acquired })
	begun := time.Now()
	ctx, cancel := context.WithTimeout(f.account(t.Context()), 20*time.Second)
	defer cancel()
	other, err := f.db.ReadonlyPool.Acquire(ctx)
	if err != nil {
		t.Fatalf("other reader: %v", err)
	}
	waited := time.Since(begun)
	other.Release()
	kept.Release()
	out := f.finish(rule)
	if !errors.Is(out.err, database.ErrPreviewBusy) || out.value != nil {
		t.Fatalf("rule preview %v, error %v; want no result and no free connection", out.value, out.err)
	}
	if waited > previewConnWait+3*time.Second {
		t.Errorf("gave up after %v", waited)
	}
	if status, _ := f.entry(req); status != "error" {
		t.Errorf("audit status %q, want an error", status)
	}
	if out := f.finish(f.start(t.Context(), f.view(f.request(uuid.NewString(), "again"), view))); out.err != nil {
		t.Errorf("new preview: %v", out.err)
	}
}

// The preview of a selection keeps no application connection while it waits for
// the reader or reads, so it and a rule preview do not wait for each other.
func TestSelectionPreviewAlongsideRulePreview(t *testing.T) {
	f := newRulePreviewFixture(t)
	f.gateway.Registry.Register(PreviewActivitySelectionTool())
	selection := ToolExecutionRequest{Access: agent.Assistant(), UserID: f.owner, SessionID: uuid.NewString(), ToolCallID: "selection", ToolName: previewSelectionTool, Args: json.RawMessage(`{"days":30}`)}
	reader := f.hold(f.db.ReadonlyPool)
	waiting := f.start(t.Context(), selection)
	f.waitFor("the committed entry of the selection", func() bool { status, _ := f.entry(selection); return status == "pending" })
	f.hold(f.db.Pool).Release()
	rule := f.start(t.Context(), f.request(uuid.NewString(), "rule"))
	reader.Release()
	for name, done := range map[string]<-chan previewOutcome{"selection": waiting, "rule": rule} {
		if out := f.finish(done); out.err != nil {
			t.Errorf("%s: %v", name, out.err)
		}
	}
	if status, _ := f.entry(selection); status != "executed" {
		t.Errorf("audit status %q", status)
	}
}

func (f rulePreviewFixture) healthEnvelope() *ExecutionEnvelope {
	reg := NewRegistry()
	reg.Register(RecordHealthMetricTool())
	deps := actionDeps(f.t, f.db, f.owner)
	deps.Readonly, deps.Access = f.db.ReadonlyPool, grantedAccess("record_health_metric")
	return NewExecutionEnvelope(reg, deps)
}

func (f rulePreviewFixture) prepare(e *ExecutionEnvelope, call string) <-chan previewOutcome {
	req := healthRequest(f.owner, `{"metric_kind":"weight_kg","kg":68,"date_iso":"2026-03-04"}`)
	req.ToolCallID = call
	done := make(chan previewOutcome, 1)
	go func() {
		prepared, err := e.PrepareAction(f.t.Context(), req)
		done <- previewOutcome{prepared, err}
	}()
	return done
}

// A health value waits for its reader without an application connection, which
// a rule preview that holds the reader may need.
func TestHealthCheckAlongsideRulePreview(t *testing.T) {
	f := newRulePreviewFixture(t)
	envelope := f.healthEnvelope()
	reader := f.hold(f.db.ReadonlyPool)
	waiting := f.prepare(envelope, "waiting")
	time.Sleep(100 * time.Millisecond) // reaches the wait for the reader
	app := f.hold(f.db.Pool)
	rule := f.start(t.Context(), f.request(uuid.NewString(), "rule"))
	app.Release()
	reader.Release()
	if out := f.finish(rule); out.err != nil {
		t.Errorf("rule preview: %v", out.err)
	}
	if out := f.finish(waiting); out.err != nil {
		t.Errorf("health value: %v", out.err)
	}
}

// The reader opens before the entry is reserved, but the check has to see what
// was saved while the call waited for its entry.
func TestHealthCheckSeesLatestValue(t *testing.T) {
	f := newRulePreviewFixture(t)
	app := f.hold(f.db.Pool)
	used := f.db.ReadonlyPool.Stat().AcquireCount()
	waiting := f.prepare(f.healthEnvelope(), "latest")
	f.waitFor("the open reader", func() bool { return f.db.ReadonlyPool.Stat().AcquireCount() > used })
	time.Sleep(200 * time.Millisecond) // reaches the wait for the entry, with its reading transaction open
	if _, err := f.seed.Exec(t.Context(), `INSERT INTO health_weight_entries(user_id,measured_at_utc,weight_g,source_type)
		VALUES($1,'2026-03-04T12:00:00Z',70000,'garmin_fit')`, f.owner); err != nil {
		t.Fatal(err)
	}
	app.Release()
	out := f.finish(waiting)
	if _, refused := errors.AsType[agent.ToolInputError](out.err); !refused {
		t.Fatalf("prepared %v, error %v; want the newer measurement to refuse it", out.value, out.err)
	}
	var entries int
	if err := f.seed.QueryRow(t.Context(), `SELECT count(*) FROM agent_audit_log WHERE user_id=$1`, f.owner).Scan(&entries); err != nil || entries != 0 {
		t.Fatalf("%d entries, %v", entries, err)
	}
}

func TestRulePreviewCancellationCompletesEntry(t *testing.T) {
	f := newRulePreviewFixture(t)
	reader := f.hold(f.db.ReadonlyPool)
	ctx, cancel := context.WithCancel(t.Context())
	req := f.request(uuid.NewString(), "cancelled")
	done := f.start(ctx, req)
	f.waitFor("the committed audit entry", func() bool { status, _ := f.entry(req); return status == "pending" })
	cancel()
	if out := f.finish(done); out.err == nil && out.value.(map[string]any)["status"] != "cancelled" {
		t.Fatalf("got %v, want the cancellation", out.value)
	}
	f.waitFor("the completed audit entry", func() bool { status, _ := f.entry(req); return status == "error" })
	reader.Release()
	if out := f.finish(f.start(t.Context(), f.request(uuid.NewString(), "next"))); out.err != nil {
		t.Fatal(out.err)
	}
}

// Cancelled while it holds the reader and waits for an application connection,
// the preview releases the reader and still completes its entry.
func TestRulePreviewCancellationReleasesReader(t *testing.T) {
	for _, view := range []string{agent.RuleViewConditions, agent.RuleViewEffects} {
		t.Run(view, func(t *testing.T) {
			f := newRulePreviewFixture(t)
			reader := f.hold(f.db.ReadonlyPool)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			req := f.view(f.request(uuid.NewString(), "cancelled"), view)
			used := f.db.Pool.Stat().AcquireCount()
			done := f.start(ctx, req)
			f.waitFor("the rule preview to need the reader", func() bool {
				stat := f.db.Pool.Stat()
				return stat.AcquireCount() >= used+acquiredBeforeReader[view] && stat.AcquiredConns() == 0
			})
			app := f.hold(f.db.Pool)
			reader.Release()
			f.waitFor("the rule preview to hold the reader", func() bool { return f.db.ReadonlyPool.Stat().AcquiredConns() == 1 })
			time.Sleep(100 * time.Millisecond) // reaches the wait for the held connection
			if f.db.ReadonlyPool.Stat().AcquiredConns() != 1 {
				t.Fatal("the rule preview does not wait")
			}
			cancel()
			f.waitFor("the reader", func() bool { return f.db.ReadonlyPool.Stat().AcquiredConns() == 0 })
			app.Release()
			if out := f.finish(done); out.err == nil && out.value.(map[string]any)["status"] != "cancelled" {
				t.Fatalf("got %v, want the cancellation", out.value)
			}
			f.waitFor("the completed audit entry", func() bool { status, _ := f.entry(req); return status == "error" })
		})
	}
}

// Nothing runs again and nothing old is returned under a call ID that is in
// use, no matter how the first call ended.
func TestRulePreviewNeverRepeats(t *testing.T) {
	f := newRulePreviewFixture(t)
	req := f.request(uuid.NewString(), "repeated")
	if out := f.finish(f.start(t.Context(), req)); out.err != nil {
		t.Fatal(out.err)
	}
	_, before := f.entry(req)
	if _, err := f.seed.Exec(t.Context(), `UPDATE automation_rules SET name='Changed' WHERE id=$1`, f.rule); err != nil {
		t.Fatal(err)
	}
	out := f.finish(f.start(t.Context(), req))
	if _, after := f.entry(req); !errors.Is(out.err, agent.ErrReadAuditConflict) || out.value != nil || after != before {
		t.Fatalf("repeated call: %v, %v", out.value, out.err)
	}
}

// A process that ended between the reservation and its completion leaves an
// open entry. It is not a write request: nothing may answer for it, end it or
// take it over.
func TestAbandonedRulePreviewIsNoAction(t *testing.T) {
	f := newRulePreviewFixture(t)
	executed := false
	f.gateway.Registry.Register(testWriteTool("update_activity_title", func(context.Context, *WriteExecutionDeps, string, json.RawMessage) (any, error) {
		executed = true
		return nil, nil
	}))
	ctx := t.Context()
	req := f.request(uuid.NewString(), "abandoned")
	claimed, row, err := f.gateway.Deps.Audit.ClaimPending(f.account(ctx), previewAuditRow(DryRunRuleTool(), req, req.Args))
	if err != nil || !claimed {
		t.Fatalf("claimed %v: %v", claimed, err)
	}
	// Long enough ago for an open write request to expire.
	if _, err := f.seed.Exec(ctx, `UPDATE agent_audit_log SET requested_at=now()-interval '1 hour', result_detail='{"caller":{"transport":"mcp"}}' WHERE id=$1`, row.ID); err != nil {
		t.Fatal(err)
	}
	_, before := f.entry(req)
	write := req
	write.ToolName, write.Args = "update_activity_title", json.RawMessage(`{"id":"a"}`)
	action, g := formatActionID(row.ID), f.gateway
	for name, call := range map[string]func() (any, error){
		"preview": func() (any, error) { return readPreview(ctx, g, req) },
		"status": func() (any, error) {
			status, err := g.GetActionStatus(ctx, action, f.owner)
			if status == nil {
				return nil, err
			}
			return status, err
		},
		"execute action":  func() (any, error) { return g.ExecuteConfirmedAction(ctx, action, f.owner) },
		"decline action":  func() (any, error) { return nil, g.RecordDeclinedAction(ctx, action, f.owner, "timeout") },
		"execute call":    func() (any, error) { return g.ExecuteConfirmed(ctx, req) },
		"decline call":    func() (any, error) { return nil, g.RecordDeclined(ctx, req, "declined") },
		"decline write":   func() (any, error) { return nil, g.RecordDeclined(ctx, write, "timeout") },
		"execute write":   func() (any, error) { return g.ExecuteConfirmed(ctx, write) },
		"colliding write": func() (any, error) { _, err := g.PrepareConfirmation(ctx, write); return nil, err },
	} {
		if value, err := call(); err == nil || value != nil {
			t.Errorf("%s: %v, error %v; want a refusal", name, value, err)
		}
		if _, after := f.entry(req); after != before {
			t.Fatalf("%s changed the entry: %s", name, after)
		}
	}
	if executed {
		t.Error("the write ran")
	}
	req.ToolCallID = "fresh"
	if out := f.finish(f.start(ctx, req)); out.err != nil {
		t.Error(out.err)
	}
}

func TestRulePreviewReadsOnlyItsAccount(t *testing.T) {
	f := newRulePreviewFixture(t)
	reads := bindRulePreviewReads(f.gateway.Deps, f.owner)
	for _, draft := range []bool{false, true} {
		if ok, err := reads.segments(nil, draft)(f.account(t.Context()), uuid.NewString(), uuid.NewString()); ok || !errors.Is(err, dbaccount.ErrCrossed) {
			t.Errorf("draft=%v: %v, %v", draft, ok, err)
		}
	}
}
