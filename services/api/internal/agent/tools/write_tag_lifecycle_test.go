package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func tagMergeArgs(source, target string) json.RawMessage {
	return fmt.Appendf(nil, `{"source_tag_id":%q,"target_tag_id":%q}`, source, target)
}

func tagDeleteArgs(id string) json.RawMessage {
	return fmt.Appendf(nil, `{"tag_id":%q}`, id)
}

func tagActions(t *testing.T) (*AgentToolRuntime, string, string, string) {
	t.Helper()
	pool := testdb.Open(t)
	user := insertActivityToolUser(t, pool)
	source := insertActivityToolTag(t, pool, user, "Source")
	target, _, err := database.EnsureSystemTagTx(t.Context(), pool, user, "is_electric", "E-Bike", "#F59E0B", "#FFFFFF", "system", "")
	if err != nil {
		t.Fatal(err)
	}
	env := tagWriteEnvelope(t, pool, user, "delete_tag", "merge_tags")
	env.Registry.Register(MergeTagsTool())
	return NewAgentToolRuntime(NewGateway(env.Registry, env.Deps)), user, source, target
}

const tagRuleMarker = "synthetic-rule-do-not-show-9081"

func addTagRule(t *testing.T, db *database.DB, user, source, otherAction string) *model.AutomationRule {
	t.Helper()
	rule, err := db.CreateRule(t.Context(), user, &model.AutomationRuleCreate{
		Name: tagRuleMarker, TriggerEvent: "on_import", Conditions: json.RawMessage(`[{"field":"sport_type","op":"eq","value":"cycling"}]`), ConditionsLogic: "and",
		Actions: fmt.Appendf(nil, `[%s,{"action":"add_tag","params":{"tag_id":%q}}]`, otherAction, source),
	})
	if err != nil {
		t.Fatal(err)
	}
	return rule
}

const disableElectric = `{"action":"set_electric","params":{"electric":false}}`

func TestTagRefusalsBeforeConfirmationAndAtWrite(t *testing.T) {
	r, user, source, target := tagActions(t)
	db := r.Deps.DB
	addTagRule(t, db, user, source, disableElectric)
	session := uuid.NewString()
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(old)
	for _, tc := range []struct {
		name   string
		args   json.RawMessage
		reason agent.ToolInputError
	}{
		{"delete_tag", tagDeleteArgs(target), "System tags cannot be deleted"},
		{"merge_tags", tagMergeArgs(target, source), "A system tag cannot be the source"},
		{"merge_tags", tagMergeArgs(source, target), "An automation rule prevents this merge"},
		{"merge_tags", tagMergeArgs(source, strings.ToUpper(source)), "Source and target tags must differ"},
		{"delete_tag", tagDeleteArgs(strings.ReplaceAll(source, "-", "")), "tag_id must be a UUID"},
		{"merge_tags", tagMergeArgs("{"+source+"}", target), "source_tag_id must be a UUID"},
		{"merge_tags", tagMergeArgs(source, "bad"), "target_tag_id must be a UUID"},
	} {
		t.Run(string(tc.reason), func(t *testing.T) {
			ctx := t.Context()
			req := ConfirmableActionRequest{Caller: CallerContext{Access: agent.Assistant()}, UserID: user, SessionID: session, ToolCallID: uuid.NewString(), ToolName: tc.name, Args: tc.args}
			if p, err := r.PrepareAction(ctx, req); p != nil || err != tc.reason {
				t.Errorf("prepare = %+v, %v, want %v", p, err, tc.reason)
			}
			tool, _ := r.Registry.Get(tc.name)
			tx, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if _, err := tool.ExecuteWrite(ctx, &WriteExecutionDeps{Deps: r.Deps, Tx: tx}, user, tc.args); err != tc.reason {
				t.Errorf("write = %v, want %v", err, tc.reason)
			}
		})
	}
	var n int
	if err := db.Pool.QueryRow(t.Context(), `SELECT count(*) FROM agent_audit_log WHERE user_id=$1 AND session_id=$2`, user, session).Scan(&n); err != nil || n != 0 || strings.Contains(logs.String(), tagRuleMarker) {
		t.Fatalf("audit rows=%d err=%v logs=%s", n, err, logs.String())
	}
}

func TestTagMergeLateRuleConflict(t *testing.T) {
	r, user, source, target := tagActions(t)
	db := r.Deps.DB
	ctx := t.Context()
	id := insertActivityToolActivity(t, db.Pool, user, "Unchanged")
	if _, err := db.AssignActivitiesToTag(ctx, source, user, []string{id}); err != nil {
		t.Fatal(err)
	}
	req := ConfirmableActionRequest{Caller: CallerContext{Access: agent.Assistant()}, UserID: user, SessionID: uuid.NewString(), ToolCallID: "late", ToolName: "merge_tags", Args: tagMergeArgs(source, target)}
	a, err := r.PrepareAction(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	rule := addTagRule(t, db, user, source, disableElectric)
	confirmEnvelopeTool(t, r.ExecutionEnvelope, req.SessionID, req.ToolCallID)
	if _, err := r.executeWrite(ctx, a.ActionID, user); err != agent.ToolInputError("An automation rule prevents this merge") {
		t.Fatalf("write: %v", err)
	}
	assertActivityTagLinked(t, db.Pool, id, source, true)
	assertActivityTagLinked(t, db.Pool, id, target, false)
	got, err := db.GetRule(ctx, rule.ID, user)
	if err != nil || got.Version != rule.Version || !jsonEqualRaw(got.Actions, rule.Actions) {
		t.Fatalf("rule changed: %v, %v", got, err)
	}
	status, err := r.GetActionStatus(ctx, a.ActionID, user)
	if err != nil || status.Status != ActionStatusError || strings.Contains(string(status.Detail), tagRuleMarker) {
		t.Fatalf("audit=%+v err=%v", status, err)
	}
}

func TestTagMergeBindsOnlyIDsAndRewritesConvergingRule(t *testing.T) {
	r, user, source, _ := tagActions(t)
	db := r.Deps.DB
	ctx := t.Context()
	target := insertActivityToolTag(t, db.Pool, user, "Target")
	req := ConfirmableActionRequest{Caller: CallerContext{Access: agent.Assistant()}, UserID: user, SessionID: uuid.NewString(), ToolCallID: "retry", ToolName: "merge_tags", Args: tagMergeArgs(strings.ToUpper(source), target)}
	a, err := r.PrepareAction(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	rule := addTagRule(t, db, user, source, fmt.Sprintf(`{"action":"add_tag","params":{"tag_id":%q}}`, target))
	req.Args = tagMergeArgs(source, target)
	b, err := r.PrepareAction(ctx, req)
	if err != nil || b.ActionID != a.ActionID || b.SummaryParams["rules"] != 1 {
		t.Fatalf("retry=%+v err=%v", b, err)
	}
	pending, lookupErr := r.Deps.Confirm.PendingAction(t.Context(), a.ActionID)
	if lookupErr != nil {
		t.Fatal(lookupErr)
	}
	if pending == nil || !jsonEqualRaw(pending.Args, req.Args) || strings.Contains(fmt.Sprint(b.Summary, b.SummaryParams, b.Preview), tagRuleMarker) {
		t.Fatalf("pending=%+v summary=%+v", pending, b)
	}
	confirmEnvelopeTool(t, r.ExecutionEnvelope, req.SessionID, req.ToolCallID)
	if _, err := r.executeWrite(ctx, a.ActionID, user); err != nil {
		t.Fatal(err)
	}
	got, err := db.GetRule(ctx, rule.ID, user)
	if err != nil || !jsonEqualRaw(got.Actions, fmt.Appendf(nil, `[{"action":"add_tag","params":{"tag_id":%q}}]`, target)) {
		t.Fatalf("rule=%+v err=%v", got, err)
	}
	if _, err := r.PrepareAction(ctx, req); err == nil {
		t.Fatal("deleted source could be prepared again")
	}
}

func TestTagActionsForeignAndMissing(t *testing.T) {
	r, user, source, _ := tagActions(t)
	pool := r.Deps.DB.Pool
	foreign := insertActivityToolTag(t, pool, insertActivityToolUser(t, pool), "Private")
	for _, tc := range []struct {
		name string
		args func(string) json.RawMessage
	}{
		{"delete_tag", tagDeleteArgs},
		{"merge_tags", func(id string) json.RawMessage { return tagMergeArgs(source, id) }},
		{"merge_tags", func(id string) json.RawMessage { return tagMergeArgs(id, source) }},
	} {
		var previous string
		for _, id := range []string{foreign, uuid.NewString()} {
			a, err := r.PrepareAction(t.Context(), ConfirmableActionRequest{Caller: CallerContext{Access: agent.Assistant()}, UserID: user, SessionID: uuid.NewString(), ToolCallID: "other", ToolName: tc.name, Args: tc.args(id)})
			if a != nil || err == nil || previous != "" && previous != err.Error() {
				t.Fatalf("%s: action=%+v err=%v previous=%s", tc.name, a, err, previous)
			}
			previous = err.Error()
		}
	}
}

func TestTagActionsCancelledOrRevoked(t *testing.T) {
	for _, name := range []string{"delete_tag", "merge_tags"} {
		for _, decline := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/decline=%t", name, decline), func(t *testing.T) {
				r, user, source, target := tagActions(t)
				args := tagDeleteArgs(source)
				if name == "merge_tags" {
					args = tagMergeArgs(source, target)
				}
				ctx := t.Context()
				req := ConfirmableActionRequest{Caller: CallerContext{Access: agent.Assistant()}, UserID: user, SessionID: uuid.NewString(), ToolCallID: "cancel", ToolName: name, Args: args}
				a, err := r.PrepareAction(ctx, req)
				if err != nil {
					t.Fatal(err)
				}
				tool, _ := r.Registry.Get(name)
				called := false
				write := tool.ExecuteWrite
				tool.ExecuteWrite = func(ctx context.Context, d *WriteExecutionDeps, u string, args json.RawMessage) (any, error) {
					called = true
					return write(ctx, d, u, args)
				}
				if decline {
					if err := r.RecordDeclinedAction(ctx, a.ActionID, user, "declined"); err != nil {
						t.Fatal(err)
					}
					result, err := r.executeWrite(ctx, a.ActionID, user)
					if err != nil || result.Outcome != agent.OutcomeDeclined {
						t.Fatalf("result=%+v err=%v", result, err)
					}
				} else {
					confirmEnvelopeTool(t, r.ExecutionEnvelope, req.SessionID, req.ToolCallID)
					r.Deps.Access = grantedAccess()
					_, err = r.executeWrite(ctx, a.ActionID, user)
					if _, ok := errors.AsType[*agent.AccessDeniedError](err); !ok {
						t.Fatalf("revoked: %v", err)
					}
				}
				if tag, err := r.Deps.DB.GetTagByID(ctx, source, user); called || tag == nil || err != nil {
					t.Fatalf("write=%v source=%v err=%v", called, tag, err)
				}
			})
		}
	}
}

func TestTagDeleteRetryAndAutoAll(t *testing.T) {
	r, user, source, _ := tagActions(t)
	db := r.Deps.DB
	session := uuid.NewString()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req := ConfirmableActionRequest{Caller: CallerContext{Access: agent.Assistant()}, UserID: user, SessionID: session, ToolCallID: "delete", ToolName: "delete_tag", Args: tagDeleteArgs(strings.ToUpper(source))}
	a, err := r.PrepareAction(ctx, req)
	if err != nil || a.SummaryParams["direct_assignments"] != 0 {
		t.Fatalf("first=%+v err=%v", a, err)
	}
	id := insertActivityToolActivity(t, db.Pool, user, "New link")
	if _, err := db.AssignActivitiesToTag(ctx, source, user, []string{id}); err != nil {
		t.Fatal(err)
	}
	req.Args = tagDeleteArgs(source)
	b, err := r.PrepareAction(ctx, req)
	if err != nil || b.ActionID != a.ActionID || b.SummaryParams["direct_assignments"] != 1 {
		t.Fatalf("retry=%+v err=%v", b, err)
	}
	pending, lookupErr := r.Deps.Confirm.PendingAction(t.Context(), a.ActionID)
	if lookupErr != nil {
		t.Fatal(lookupErr)
	}
	if pending == nil || !jsonEqualRaw(pending.Args, req.Args) {
		t.Fatalf("pending=%+v", pending)
	}
	store := agent.NewMemoryTrustStore()
	store.AddSession(user, session)
	store.SetMaxAutoConfirmSetting("auto_all")
	env := writeTrustRuntimeEnv{userID: user, sessionID: session, store: store}
	env.setLevel(t, agent.TrustAutoAll)
	call := env.request(req.ToolCallID, false)
	call.ToolName, call.Args = req.ToolName, req.Args
	sink := &toolsCaptureSink{}
	if _, err := r.Execute(ctx, call, sink); !errors.Is(err, agent.ErrConfirmationConflict) || len(sink.events) != 0 {
		t.Fatalf("chat reused a non-interactive action: %v events=%v", err, sink.events)
	}
	if p, lookupErr := r.Deps.Confirm.PendingAction(t.Context(), a.ActionID); lookupErr != nil || p == nil || p.ConfirmationID != pending.ConfirmationID || !jsonEqualRaw(p.Args, req.Args) {
		t.Fatalf("pending action changed: %+v", p)
	}
	assertActivityTagLinked(t, db.Pool, id, source, true)
	if err := r.RecordDeclinedAction(ctx, a.ActionID, user, "declined"); err != nil {
		t.Fatal(err)
	}
	call.ToolCallID = "delete-chat"
	result, err := r.Execute(ctx, call, sink)
	if err != nil || result.Outcome != agent.OutcomeSucceeded || len(sink.events) != 1 || sink.events[0].Type != agent.EventToolAutoConfirmed || sink.events[0].ConfirmationSource != agent.ConfirmSourceAutoAll || sink.events[0].ConfirmationID == "" {
		t.Fatalf("result=%+v err=%v events=%v", result, err, sink.events)
	}
	assertActivityTagLinked(t, db.Pool, id, source, false)
}

func TestTagMergeZoneEffects(t *testing.T) {
	for _, tc := range []struct {
		source, target bool
		want           string
	}{
		{false, false, "none"}, {true, false, "transfer"}, {false, true, "keep"}, {true, true, "discard"},
	} {
		effect, _ := mergeZoneEffect(&database.TagMergePreview{SourceHasZone: tc.source, TargetHasZone: tc.target})
		if effect != tc.want {
			t.Errorf("%+v got %s", tc, effect)
		}
	}
}
