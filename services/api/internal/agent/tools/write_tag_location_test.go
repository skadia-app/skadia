package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

type locationSink struct {
	toolsCaptureSink
	onEvent func(agent.SSEEvent) error
}

func (s *locationSink) Send(e agent.SSEEvent) error {
	if err := s.onEvent(e); err != nil {
		return err
	}
	return s.toolsCaptureSink.Send(e)
}

func locationRequest(t *testing.T, user, tag, fields string) agent.ToolRuntimeRequest {
	t.Helper()
	session := uuid.NewString()
	store := agent.NewMemoryTrustStore()
	store.SetMaxAutoConfirmSetting("auto_all")
	store.AddSession(user, session)
	identity, err := agent.ModelIdentityFor(trustTestModel)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetModelLevel(t.Context(), user, identity, agent.TrustAutoAll); err != nil {
		t.Fatal(err)
	}
	return agent.ToolRuntimeRequest{UserID: user, SessionID: session, ToolCallID: "location", ToolName: "update_tag",
		Args:       json.RawMessage(`{"tag_id":"` + tag + `","fields":{` + fields + `}}`),
		WriteTrust: agent.NewWriteTrustTurn(store, user, session, trustTestModel)}
}

func TestUpdateTagLocationFirstLinkBeforeWrite(t *testing.T) {
	for _, mode := range []string{"auto", "click"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			pool := testdb.Open(t)
			user := insertActivityToolUser(t, pool)
			tag := insertActivityToolTag(t, pool, user, "Original")
			act := insertActivityToolActivity(t, pool, user, "First")
			env := tagWriteEnvelope(t, pool, user, "update_tag")
			req := locationRequest(t, user, tag, `"name":"New","lat":11,"lng":12`)
			if mode == "click" {
				req.WriteTrust = nil
			}
			writes := 0
			tool, _ := env.Registry.Get("update_tag")
			execute := tool.ExecuteWrite
			tool.ExecuteWrite = func(ctx context.Context, d *WriteExecutionDeps, u string, args json.RawMessage) (any, error) {
				writes++
				result, err := execute(ctx, d, u, args)
				if len(*d.AfterCommit) != 0 {
					t.Fatal("registered a refresh for a rejected change")
				}
				return result, err
			}
			sink := &locationSink{onEvent: func(e agent.SSEEvent) error {
				switch e.Type {
				case agent.EventToolConfirmRequest:
					if mode != "click" {
						return errors.New("expected auto confirmation")
					}
					if !env.Deps.Confirm.ResolveChat(ctx, user, req.SessionID, agent.ChatAnswer{ToolCallID: req.ToolCallID, ConfirmationID: e.ConfirmationID, Confirmed: true}) {
						return errors.New("resolution failed")
					}
				case agent.EventToolAutoConfirmed, agent.EventToolConfirmed:
					if (e.Type == agent.EventToolAutoConfirmed) != (mode == "auto") {
						return errors.New("wrong confirmation source")
					}
					if _, err := env.Deps.DB.AssignActivitiesToTag(ctx, tag, user, []string{act}); err != nil {
						return err
					}
				}
				return nil
			}}
			_, err := NewAgentToolRuntime(NewGateway(env.Registry, env.Deps)).Execute(ctx, req, sink)
			if input, ok := errors.AsType[agent.ToolInputError](err); !ok || input != "Tag now has linked activities. Ask for a new request." || writes != 1 {
				t.Fatalf("write attempts=%d, error=%v", writes, err)
			}
			row, err := env.Deps.DB.GetTagByID(ctx, tag, user)
			if err != nil || row.Name != "Original" || row.Lat != nil {
				t.Fatalf("change was not rolled back: %v", err)
			}
			status, _ := auditRowSource(t, env.Deps.DB, user, req.SessionID, req.ToolCallID)
			if status != "error" {
				t.Fatalf("audit status %s", status)
			}
			var id int64
			if err := pool.QueryRow(ctx, "SELECT id FROM agent_audit_log WHERE user_id=$1 AND session_id=$2", user, req.SessionID).Scan(&id); err != nil {
				t.Fatal(err)
			}
			if r, _, lookupErr := env.Deps.Confirm.PeekConfirmedAction(t.Context(), formatActionID(id)); lookupErr != nil || r.Confirmed {
				t.Fatal("confirmation is still available")
			}
		})
	}
}

func TestUpdateTagLocationPreparation(t *testing.T) {
	ctx := t.Context()
	pool := testdb.Open(t)
	user := insertActivityToolUser(t, pool)
	tag := insertActivityToolTag(t, pool, user, "Studio")
	env := tagWriteEnvelope(t, pool, user, "update_tag")
	a, b, c := insertActivityToolActivity(t, pool, user, "One"), insertActivityToolActivity(t, pool, user, "Two"), insertActivityToolActivity(t, pool, user, "Unlinked")
	if _, err := pool.Exec(ctx, `WITH grp AS (INSERT INTO recording_groups (user_id,primary_activity_id,primary_choice) VALUES ($1,$2,'user') RETURNING id),
 roles AS (UPDATE activities SET is_group_secondary=true WHERE id IN ($3,$4))
 INSERT INTO recording_group_members(group_id,activity_id) SELECT grp.id,m.id FROM grp,unnest(ARRAY[$2,$3,$4]::uuid[]) m(id)`, user, a, b, c); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "UPDATE activities SET tags=ARRAY['Studio'] WHERE id=$1", c); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "INSERT INTO activity_tags(activity_id,tag_id) VALUES ($1,$3),($2,$3)", a, b, tag); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "UPDATE tags SET lat=42.876543,lng=41.765432 WHERE id=$1", tag); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(before)
	req := ConfirmableActionRequest{Caller: CallerContext{Access: agent.Assistant()}, UserID: user, SessionID: uuid.NewString(), ToolCallID: "count", ToolName: "update_tag",
		Args: json.RawMessage(`{"tag_id":"` + strings.ToUpper(tag) + `","prepared_assignments":0,"fields":{"lat":null,"lng":null,"description":"Changed"}}`)}
	p, err := env.PrepareAction(ctx, req)
	if err != nil || !p.Impact.RequireManualConfirm {
		t.Fatalf("manual confirmation missing: %v", err)
	}
	pending, lookupErr := env.Deps.Confirm.PendingAction(t.Context(), p.ActionID)
	if lookupErr != nil {
		t.Fatal(lookupErr)
	}
	expected := json.RawMessage(`{"tag_id":"` + tag + `","prepared_assignments":2,"fields":{"lat":null,"lng":null,"description":"Changed"}}`)
	if pending == nil || !jsonEqualRaw(pending.Args, expected) || !jsonEqualRaw(mustLocationJSON(t, p.Preview), mustLocationJSON(t, actionPreview("update_tag", expected))) {
		t.Fatal("wrong count or proposal")
	}
	if _, err := pool.Exec(ctx, "DELETE FROM activity_tags WHERE activity_id=$1 AND tag_id=$2", a, tag); err != nil {
		t.Fatal(err)
	}
	if _, err := env.PrepareAction(ctx, req); err == nil || !strings.Contains(err.Error(), "different arguments") {
		t.Fatalf("changed count reused: %v", err)
	}
	confirmEnvelopeTool(t, env, req.SessionID, req.ToolCallID)
	result, err := env.ExecuteConfirmedAction(ctx, p.ActionID, user)
	if err != nil {
		t.Fatal(err)
	}
	var cleared bool
	if err := pool.QueryRow(ctx, "SELECT lat IS NULL AND lng IS NULL AND description='Changed' FROM tags WHERE id=$1", tag).Scan(&cleared); err != nil || !cleared {
		t.Fatal("location not cleared")
	}
	id, err := parseActionID(p.ActionID)
	if err != nil {
		t.Fatal(err)
	}
	audit, err := env.loadActionAuditRow(ctx, id, user)
	if err != nil {
		t.Fatal(err)
	}
	raw := string(mustLocationJSON(t, []any{p.Preview, p.Summary, p.SummaryParams, pending.Args, result, audit.Args, audit.ResultDetail})) + logs.String()
	if strings.Contains(raw, "42.876543") || strings.Contains(raw, "41.765432") {
		t.Fatal("stored coordinates exposed")
	}
}

func mustLocationJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func isSystemTagRefusal(err error) bool {
	input, ok := errors.AsType[agent.ToolInputError](err)
	return ok && string(input) == database.ErrSystemTagFieldImmutable.Error()
}

// An assignment that holds the lifecycle lock while the write starts must be
// part of the count.
func TestUpdateTagLocationCountsAfterLock(t *testing.T) {
	ctx := t.Context()
	pool := testdb.Open(t)
	user := insertActivityToolUser(t, pool)
	tag := insertActivityToolTag(t, pool, user, "Studio")
	act := insertActivityToolActivity(t, pool, user, "First")
	env := tagWriteEnvelope(t, pool, user, "update_tag")
	assign, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer assign.Rollback(context.WithoutCancel(ctx))
	if err := database.LockUserTagAutomationLifecycleTx(ctx, assign, user); err != nil {
		t.Fatal(err)
	}
	if _, err := assign.Exec(ctx, "INSERT INTO activity_tags(activity_id,tag_id) VALUES ($1,$2)", act, tag); err != nil {
		t.Fatal(err)
	}
	write, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer write.Rollback(context.WithoutCancel(ctx))
	pid := write.Conn().PgConn().PID()
	done := make(chan error, 1)
	go func() {
		_, err := executeUpdateTag(ctx, &WriteExecutionDeps{Deps: env.Deps, Tx: write}, user,
			json.RawMessage(`{"tag_id":"`+tag+`","prepared_assignments":0,"fields":{"lat":1,"lng":2}}`))
		done <- err
	}()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		var waiting bool
		if err := pool.QueryRow(ctx, "SELECT EXISTS(SELECT FROM pg_locks WHERE pid=$1 AND locktype='advisory' AND NOT granted)", pid).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the write did not wait for the lifecycle lock")
		}
	}
	if err := assign.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.As(err, new(agent.ToolInputError)) {
		t.Fatalf("new link was not counted: %v", err)
	}
}

func TestUpdateTagLocationRejectsInvalidRequests(t *testing.T) {
	ctx := t.Context()
	pool := testdb.Open(t)
	user := insertActivityToolUser(t, pool)
	tag, _, err := database.EnsureSystemTagTx(ctx, pool, user, "weather_rain", "Rain", "#3B82F6", "#FFFFFF", "weather", "")
	if err != nil {
		t.Fatal(err)
	}
	env := tagWriteEnvelope(t, pool, user, "update_tag")
	for _, fields := range []string{`"lat":null,"lng":null`, `"lat":1,"lng":2`} {
		req := locationRequest(t, user, tag, fields)
		if _, err := env.PrepareAction(ctx, ConfirmableActionRequest{Caller: CallerContext{Access: agent.Assistant()}, UserID: user, SessionID: req.SessionID, ToolName: req.ToolName, ToolCallID: req.ToolCallID, Args: req.Args}); !isSystemTagRefusal(err) {
			t.Errorf("system location %s: %v", fields, err)
		}
		if _, err := executeUpdateTag(ctx, nil, user, req.Args); !errors.As(err, new(agent.ToolInputError)) {
			t.Errorf("missing count: %v", err)
		}
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		pinned := json.RawMessage(`{"tag_id":"` + tag + `","prepared_assignments":0,"fields":{` + fields + `}}`)
		_, err = executeUpdateTag(ctx, &WriteExecutionDeps{Deps: env.Deps, Tx: tx}, user, pinned)
		_ = tx.Rollback(ctx)
		if !isSystemTagRefusal(err) {
			t.Errorf("system location at execution: %v", err)
		}
	}
	for _, fields := range []string{`"lat":1`, `"lat":null,"lng":2`, `"lng":null`, `"lat":1,"lng":null`, `"lat":1e400,"lng":2`} {
		if _, err := prepareUpdateTag(ctx, nil, user, locationRequest(t, user, tag, fields).Args); !errors.As(err, new(agent.ToolInputError)) || strings.Contains(err.Error(), "1e400") {
			t.Errorf("invalid pair %s: %v", fields, err)
		}
	}
	for _, id := range []string{"bad", "{" + tag + "}", strings.ReplaceAll(tag, "-", "")} {
		if _, err := decodeUpdateTagArgs(locationRequest(t, user, id, `"lat":1,"lng":2`).Args); !errors.As(err, new(agent.ToolInputError)) {
			t.Errorf("invalid ID: %v", err)
		}
	}
}

func TestUpdateTagLocationHooks(t *testing.T) {
	for _, tc := range []struct {
		name, fields string
		manual, run  bool
	}{
		{"same", `"lat":11,"lng":12`, true, true},
		{"rename and move", `"name":"New","lat":21,"lng":22`, true, true},
		{"clear", `"lat":null,"lng":null`, true, false},
		{"rename", `"name":"New"`, false, false},
		{"first link after commit", `"lat":21,"lng":22`, false, false},
		{"last link removed", `"lat":21,"lng":22`, true, false},
		{"decline", `"lat":21,"lng":22`, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			pool := testdb.Open(t)
			user := insertActivityToolUser(t, pool)
			tag := insertActivityToolTag(t, pool, user, "Studio")
			act := insertActivityToolActivity(t, pool, user, "Ride")
			env := tagWriteEnvelope(t, pool, user, "update_tag")
			if _, err := pool.Exec(ctx, "UPDATE tags SET lat=11,lng=12 WHERE id=$1", tag); err != nil {
				t.Fatal(err)
			}
			link := func() {
				if _, err := env.Deps.DB.AssignActivitiesToTag(ctx, tag, user, []string{act}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.name != "first link after commit" {
				link()
			}
			req := locationRequest(t, user, tag, tc.fields)
			started := make(chan bool, 1)
			env.Deps.StartTagLocationBackfill = func(work context.Context, u, id string) {
				owner, ok := dbaccount.Viewer(work)
				row, err := env.Deps.DB.GetTagByID(work, id, u)
				started <- ok && owner == u && err == nil && u == user && id == tag && row != nil && row.Lat != nil && (tc.name == "same" || *row.Lat == 21)
			}
			hooks := 0
			tool, _ := env.Registry.Get("update_tag")
			execute := tool.ExecuteWrite
			tool.ExecuteWrite = func(ctx context.Context, d *WriteExecutionDeps, u string, args json.RawMessage) (any, error) {
				result, err := execute(ctx, d, u, args)
				hooks += len(*d.AfterCommit)
				return result, err
			}
			sink := &locationSink{onEvent: func(e agent.SSEEvent) error {
				if e.Type != agent.EventToolConfirmRequest {
					return nil
				}
				if tc.name == "last link removed" {
					if _, err := pool.Exec(ctx, "DELETE FROM activity_tags WHERE tag_id=$1", tag); err != nil {
						return err
					}
				}
				if !env.Deps.Confirm.ResolveChat(ctx, user, req.SessionID, agent.ChatAnswer{ToolCallID: req.ToolCallID, ConfirmationID: e.ConfirmationID, Confirmed: tc.name != "decline"}) {
					return errors.New("resolution failed")
				}
				return nil
			}}
			result, err := NewAgentToolRuntime(NewGateway(env.Registry, env.Deps)).Execute(ctx, req, sink)
			if err != nil {
				t.Fatal(err)
			}
			if tc.name == "first link after commit" {
				link()
			}
			first := sink.events[0]
			if tc.manual && (first.Type != agent.EventToolConfirmRequest || first.AutoConfirmReason != agent.AutoConfirmSensitiveAction) || !tc.manual && first.Type != agent.EventToolAutoConfirmed {
				t.Fatal("wrong confirmation decision")
			}
			if tc.name == "decline" {
				row, err := env.Deps.DB.GetTagByID(ctx, tag, user)
				if err != nil || row.Lat == nil || *row.Lat != 11 || result.Outcome != agent.OutcomeDeclined {
					t.Fatal("decline not respected")
				}
			} else if result.Outcome != agent.OutcomeSucceeded {
				t.Fatal(result)
			}
			if tc.run {
				select {
				case ok := <-started:
					if !ok {
						t.Fatal("refresh did not observe committed change")
					}
				case <-time.After(5 * time.Second):
					t.Fatal("missing refresh")
				}
			}
			if tc.run && hooks != 1 || !tc.run && hooks != 0 {
				t.Fatalf("registered %d hooks", hooks)
			}
		})
	}
}
