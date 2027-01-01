package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/activitysync"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

type assignmentFixture struct {
	*AgentToolRuntime
	t               *testing.T
	user, tag, a, b string
}

func newAssignment(t *testing.T) *assignmentFixture {
	t.Helper()
	pool := testdb.Open(t)
	u := insertActivityToolUser(t, pool)
	env := activityWriteEnvelope(t, pool, u, "tag_activity", "bulk_tag_activities")
	return &assignmentFixture{NewAgentToolRuntime(NewGateway(env.Registry, env.Deps)), t, u,
		insertActivityToolTag(t, pool, u, "Sample"), insertActivityToolActivity(t, pool, u, "private-title-marker"), insertActivityToolActivity(t, pool, u, "Second")}
}

func (f *assignmentFixture) request(mode string, ids ...string) ConfirmableActionRequest {
	session, err := f.Deps.DB.CreateSession(context.Background(), f.user)
	if err != nil {
		panic(err)
	}
	req := ConfirmableActionRequest{Caller: CallerContext{Access: agent.Assistant()}, UserID: f.user, SessionID: session.ID, ToolCallID: "assign", ToolName: "tag_activity"}
	if len(ids) == 1 {
		req.Args = fmt.Appendf(nil, `{"activity_id":%q,"tag_name":"Sample","mode":%q}`, ids[0], mode)
	} else {
		req.ToolName = "bulk_tag_activities"
		ref := previewRef(f.t, f.Deps, f.user, req.SessionID, fmt.Sprintf(`{"activity_ids":%s}`, idList(ids...)))
		req.Args = fmt.Appendf(nil, `{"selection_ref":%q,"tag_name":"Sample","mode":%q}`, ref, mode)
	}
	return req
}

func (f *assignmentFixture) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := f.Deps.DB.Pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func (f *assignmentFixture) prepare(t *testing.T, req ConfirmableActionRequest) *PreparedAction {
	t.Helper()
	p, err := f.PrepareAction(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(fmt.Sprint(p.Preview), "private-title-marker") {
		t.Error("exposed stored title")
	}
	return p
}

func (f *assignmentFixture) confirm(t *testing.T, req ConfirmableActionRequest, p *PreparedAction) (any, error) {
	t.Helper()
	confirmEnvelopeTool(t, f.ExecutionEnvelope, req.SessionID, req.ToolCallID)
	return f.ExecuteConfirmedAction(t.Context(), p.ActionID, f.user)
}

func TestAssignmentBoundTarget(t *testing.T) {
	for _, single := range []bool{true, false} {
		t.Run(fmt.Sprint(single), func(t *testing.T) {
			f := newAssignment(t)
			req := f.request("add", f.a, f.b)
			if single {
				req = f.request("add", strings.ToUpper(f.a))
			}
			p := f.prepare(t, req)
			if single && (p.SummaryParams["activity"] != "private-title-marker" || !strings.Contains(p.Summary, "private-title-marker")) {
				t.Errorf("card does not name the recording: %s %v", p.Summary, p.SummaryParams)
			}
			if err := f.Deps.DB.DeleteTag(t.Context(), f.tag, f.user); err != nil {
				t.Fatal(err)
			}
			replacement := insertActivityToolTag(t, f.Deps.DB.Pool, f.user, "Sample")
			if _, err := f.confirm(t, req, p); err == nil {
				t.Error("accepted replacement tag")
			}
			assertActivityTagLinked(t, f.Deps.DB.Pool, f.a, replacement, false)
		})
	}
}

func TestAssignmentRefusals(t *testing.T) {
	f := newAssignment(t)
	ctx := t.Context()
	_, _, err := database.EnsureSystemTagTx(ctx, f.Deps.DB.Pool, f.user, "is_electric", "E-Bike", "#F59E0B", "#FFFFFF", "system", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, ids := range [][]string{{f.a}, {f.a, f.b}} {
		for _, name := range []string{"Missing", "E-Bike"} {
			req := f.request("remove", ids...)
			req.Args = json.RawMessage(strings.Replace(string(req.Args), "Sample", name, 1))
			_, err := f.PrepareAction(ctx, req)
			if _, ok := errors.AsType[agent.ToolInputError](err); !ok || strings.Contains(err.Error(), "TAG_NOT_FOUND") {
				t.Errorf("%s %s: %v", req.ToolName, name, err)
			}
		}
	}
	req := f.request("add", f.a, f.b)
	p := f.prepare(t, req)
	f.exec(t, "DELETE FROM activities WHERE id=$1", f.b)
	if _, err := f.confirm(t, req, p); err == nil {
		t.Error("accepted partial selection")
	}
	assertActivityTagLinked(t, f.Deps.DB.Pool, f.a, f.tag, false)
}

func (f *assignmentFixture) swapLinks(t *testing.T) {
	f.exec(t, "DELETE FROM activity_tags WHERE activity_id=$1 AND tag_id=$2", f.b, f.tag)
	f.exec(t, "INSERT INTO activity_tags(activity_id,tag_id,assigned_by) VALUES($1,$2,'rule')", f.a, f.tag)
	f.exec(t, "INSERT INTO activity_tag_removals(activity_id,tag_id) VALUES($1,$2)", f.a, f.tag)
}

func TestAssignmentMixedAndAppRepair(t *testing.T) {
	f := newAssignment(t)
	db := f.Deps.DB
	f.exec(t, "INSERT INTO activity_tags(activity_id,tag_id) VALUES($1,$2)", f.b, f.tag)
	req := f.request("add", f.a, f.b)
	p := f.prepare(t, req)
	if p.Impact.Objects != 2 || p.Preview.(map[string]any)["activity_count"] != 1 || p.SummaryParams["affected"] != 1 || p.SummaryParams["unchanged"] != 1 {
		t.Errorf("impact %v params %v", p.Impact, p.SummaryParams)
	}
	f.swapLinks(t)
	got, err := f.confirm(t, req, p)
	if err != nil {
		t.Fatal(err)
	}
	result := got.(map[string]any)
	if result["affected"] != 1 || result["unchanged"] != 1 || !slices.Equal(result["affected_ids"].([]string), []string{f.b}) {
		t.Error(result)
	}
	check := func(repaired bool) {
		var cached, removed bool
		var source, other string
		if err := db.Pool.QueryRow(t.Context(), `SELECT 'Sample'=ANY(COALESCE(tags,'{}')),
 EXISTS(SELECT FROM activity_tag_removals WHERE activity_id=$1 AND tag_id=$2),
 (SELECT assigned_by FROM activity_tags WHERE activity_id=$1 AND tag_id=$2),
 (SELECT assigned_by FROM activity_tags WHERE activity_id=$3 AND tag_id=$2)
 FROM activities WHERE id=$1`, f.a, f.tag, f.b).Scan(&cached, &removed, &source, &other); err != nil {
			t.Fatal(err)
		}
		if cached != repaired || removed == repaired || source != "rule" || other != "agent_tool" {
			t.Errorf("repair %v: cache %v removal %v sources %s %s", repaired, cached, removed, source, other)
		}
	}
	check(false)
	accepted, _, err := db.ChangeTagAssignmentsWithSnapshots(t.Context(), f.tag, f.user, []string{f.a}, true)
	if err != nil || !slices.Equal(accepted, []string{f.a}) {
		t.Fatalf("repair %v %v", accepted, err)
	}
	check(true)
}

func TestAssignmentAlreadySet(t *testing.T) {
	f := newAssignment(t)
	ctx := t.Context()
	f.exec(t, `WITH grp AS (INSERT INTO recording_groups (user_id,primary_activity_id,primary_choice) VALUES ($1,$2,'user') RETURNING id),
 roles AS (UPDATE activities SET is_group_secondary=true WHERE id=$3)
 INSERT INTO recording_group_members(group_id,activity_id) SELECT grp.id,m.id FROM grp,unnest(ARRAY[$2,$3]::uuid[]) m(id)`, f.user, f.a, f.b)
	f.exec(t, "INSERT INTO activity_tags(activity_id,tag_id) VALUES($1,$2)", f.b, f.tag)
	for _, req := range []ConfirmableActionRequest{f.request("remove", f.a), f.request("add", f.b)} {
		p := f.prepare(t, req)
		if p.Status != ActionStatusExecuted || p.Response != nil {
			t.Fatalf("expected immediate success: %v", p.Status)
		}
		status, source := auditRowSource(t, f.Deps.DB, f.user, req.SessionID, req.ToolCallID)
		if status != "executed" || source != nil {
			t.Fatalf("%s source=%v", status, source)
		}
		saved, err := f.GetActionStatus(ctx, p.ActionID, f.user)
		if err != nil {
			t.Fatal(err)
		}
		var detail actionDetail
		if err := json.Unmarshal(saved.Detail, &detail); err != nil {
			t.Fatal(err)
		}
		result := detail.Result.(map[string]any)
		if result["affected"] != float64(0) || result["unchanged"] != float64(1) || result["affected_id"] != nil || len(result["affected_ids"].([]any)) != 0 || !strings.Contains(fmt.Sprint(result["message"]), "this recording") {
			t.Error(result)
		}
		repeat := f.prepare(t, req)
		if repeat.ActionID != p.ActionID || repeat.Status != ActionStatusExecuted {
			t.Error("wrong repeat")
		}
		req.Args = f.request("remove", f.b).Args
		if _, err := f.PrepareAction(ctx, req); err == nil || !strings.Contains(err.Error(), "different arguments") {
			t.Fatalf("different args: %v", err)
		}
	}
	assertActivityTagLinked(t, f.Deps.DB.Pool, f.a, f.tag, false)
	assertActivityTagLinked(t, f.Deps.DB.Pool, f.b, f.tag, true)
}

// The assignment changes the number of unchanged recordings itself, so the
// same call finds another number afterwards.
func TestAssignmentRepeatAfterChange(t *testing.T) {
	for _, mode := range []string{"add", "remove"} {
		for _, single := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s single=%v", mode, single), func(t *testing.T) {
				f := newAssignment(t)
				if mode == "remove" {
					f.exec(t, "INSERT INTO activity_tags(activity_id,tag_id) VALUES($1,$3),($2,$3)", f.a, f.b, f.tag)
				}
				ids := []string{f.a, f.b}
				if single {
					ids = ids[:1]
				}
				req := f.request(mode, ids...)
				p := f.prepare(t, req)
				if _, err := f.confirm(t, req, p); err != nil {
					t.Fatal(err)
				}
				repeated := func() {
					t.Helper()
					call := agent.ToolRuntimeRequest{UserID: f.user, SessionID: req.SessionID, ToolName: req.ToolName, ToolCallID: req.ToolCallID, Args: req.Args}
					got, err := f.Execute(t.Context(), call, &toolsCaptureSink{})
					if err != nil || got.Outcome != agent.OutcomeSucceeded || got.Source != agent.SourcePriorAction || !strings.Contains(got.Summary, fmt.Sprintf(`"affected":%d`, len(ids))) {
						t.Errorf("repeat: %+v %v", got, err)
					}
				}
				repeated()
				if single {
					f.exec(t, "UPDATE agent_audit_log SET args = args - 'prepared_tag_id' WHERE user_id=$1 AND tool_call_id=$2", f.user, req.ToolCallID)
					repeated()
				}
				other := req
				other.Args = f.request(mode, append(slices.Clone(ids[1:]), f.b)...).Args
				if !single {
					other.Args = f.request(mode, f.b, f.b).Args
				}
				if _, err := f.PrepareAction(t.Context(), other); err == nil || !strings.Contains(err.Error(), "different arguments") {
					t.Errorf("accepted another recording: %v", err)
				}
				if err := f.Deps.DB.DeleteTag(t.Context(), f.tag, f.user); err != nil {
					t.Fatal(err)
				}
				insertActivityToolTag(t, f.Deps.DB.Pool, f.user, "Sample")
				if !single {
					// The stored outcome counts, also when its tag is gone.
					repeated()
				}
			})
		}
	}
}

func TestAssignmentPendingBecomesUnchanged(t *testing.T) {
	f := newAssignment(t)
	req := f.request("add", f.a)
	p := f.prepare(t, req)
	f.exec(t, "INSERT INTO activity_tags(activity_id,tag_id) VALUES($1,$2)", f.a, f.tag)
	if _, err := f.PrepareAction(t.Context(), req); err == nil || !strings.Contains(err.Error(), "different arguments") {
		t.Fatalf("unexpected repeat: %v", err)
	}
	status, source := auditRowSource(t, f.Deps.DB, f.user, req.SessionID, req.ToolCallID)
	if status != "pending" || source != nil {
		t.Fatalf("lost pending action: %s %v", status, source)
	}
	got, err := f.confirm(t, req, p)
	if err != nil {
		t.Fatal(err)
	}
	result := got.(map[string]any)
	if result["affected"] != 0 || result["affected_id"] != nil || result["unchanged"] != 1 || result["status"] != "recording_already_set" {
		t.Error(result)
	}
	status, source = auditRowSource(t, f.Deps.DB, f.user, req.SessionID, req.ToolCallID)
	if status != "executed" || source == nil || *source != "user" {
		t.Fatalf("lost confirmation: %s %v", status, source)
	}
}

func TestAssignmentConcurrentNoChange(t *testing.T) {
	f := newAssignment(t)
	req := f.request("remove", f.a, f.b)
	f.Deps.Confirm = nil
	call := agent.ToolRuntimeRequest{UserID: f.user, SessionID: req.SessionID, ToolName: req.ToolName, ToolCallID: req.ToolCallID, Args: req.Args}
	start := make(chan struct{})
	type response struct {
		result agent.ToolRuntimeResult
		err    error
		events int
	}
	done := make(chan response, 2)
	for range 2 {
		go func() {
			sink := &toolsCaptureSink{}
			<-start
			got, err := f.Execute(t.Context(), call, sink)
			done <- response{got, err, len(sink.events)}
		}()
	}
	close(start)
	prior := 0
	for range 2 {
		got := <-done
		if got.err != nil || got.events != 0 || got.result.Outcome != agent.OutcomeSucceeded {
			t.Errorf("unexpected result %+v", got)
			continue
		}
		if got.result.Source == agent.SourcePriorAction {
			prior++
		}
		if !strings.Contains(got.result.Summary, `"unchanged":2`) || !strings.Contains(got.result.Summary, `"affected_ids":[]`) {
			t.Error(got.result.Summary)
		}
	}
	if prior != 1 {
		t.Errorf("prior results %d, want one", prior)
	}
}

func TestAssignmentConfirmationResult(t *testing.T) {
	f := newAssignment(t)
	req := f.request("remove", f.a)
	call := ToolExecutionRequest{Access: agent.Assistant(), UserID: f.user, SessionID: req.SessionID, ToolName: req.ToolName, ToolCallID: req.ToolCallID, Args: req.Args}
	first, err := f.PrepareConfirmation(t.Context(), call)
	if err != nil || first.Response != nil || first.Cached != nil || first.ImmediateResult["affected"] != 0 {
		t.Fatalf("first: %+v %v", first, err)
	}
	again, err := f.PrepareConfirmation(t.Context(), call)
	if err != nil || again.Response != nil || again.Cached == nil || again.ImmediateResult != nil || !strings.Contains(string(*again.Cached), "recording_already_set") {
		t.Fatalf("repeat: %+v %v", again, err)
	}
}

func TestAssignmentLateNoChangeKeepsAutoConfirmation(t *testing.T) {
	f := newAssignment(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req := f.request("add", f.a)
	store := agent.NewMemoryTrustStore()
	store.AddSession(f.user, req.SessionID)
	env := writeTrustRuntimeEnv{userID: f.user, sessionID: req.SessionID, store: store}
	env.setLevel(t, agent.TrustAutoSingle)
	call := env.request(req.ToolCallID, false)
	call.ToolName, call.Args = req.ToolName, req.Args
	sink := &locationSink{onEvent: func(event agent.SSEEvent) error {
		if event.Type != agent.EventToolAutoConfirmed {
			return fmt.Errorf("event %s", event.Type)
		}
		_, err := f.Deps.DB.Pool.Exec(ctx, "INSERT INTO activity_tags(activity_id,tag_id) VALUES($1,$2)", f.a, f.tag)
		return err
	}}
	tool, _ := f.Registry.Get(req.ToolName)
	write := tool.ExecuteWrite
	tool.ExecuteWrite = func(ctx context.Context, d *WriteExecutionDeps, user string, args json.RawMessage) (any, error) {
		got, err := write(ctx, d, user, args)
		if len(*d.AfterCommit) != 0 {
			t.Error("scheduled work for unchanged link")
		}
		return got, err
	}
	got, err := f.Execute(ctx, call, sink)
	if err != nil || got.Outcome != agent.OutcomeSucceeded || !strings.Contains(got.Summary, `"affected_ids":[]`) {
		t.Fatalf("result: %v %v", got, err)
	}
	status, source := auditRowSource(t, f.Deps.DB, f.user, req.SessionID, req.ToolCallID)
	if status != "executed" || source == nil || *source != agent.ConfirmSourceAutoSingle {
		t.Fatalf("lost automatic confirmation %s %v", status, source)
	}
}

func TestAssignmentPostCommit(t *testing.T) {
	for _, mode := range []string{"add", "remove"} {
		t.Run(mode, func(t *testing.T) {
			f := newAssignment(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			req := f.request(mode, f.a, f.b)
			f.exec(t, "INSERT INTO activity_tags(activity_id,tag_id) VALUES($1,$2)", f.b, f.tag)
			p := f.prepare(t, req)
			if mode == "add" {
				f.swapLinks(t)
			}
			var logs bytes.Buffer
			old := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			defer slog.SetDefault(old)
			var files, locations []string
			var committed bool
			f.Deps.ActivitySync = &activitysync.Reconciler{
				RefreshFilePath: func(post context.Context, user, id string) error {
					files = append(files, id)
					cancel()
					status, err := f.GetActionStatus(post, p.ActionID, user)
					committed = err == nil && status.Status == ActionStatusExecuted && post.Err() == nil
					if mode == "add" {
						return &fs.PathError{Op: "rename", Path: "private-title-marker", Err: syscall.ENOSPC}
					}
					return nil
				},
				BackfillAssignedTag: func(work context.Context, user, tag string, ids []string) {
					if owner, ok := dbaccount.Viewer(work); ok && owner == user && user == f.user && tag == f.tag {
						locations = ids
					}
				},
			}
			tool, _ := f.Registry.Get(req.ToolName)
			write := tool.ExecuteWrite
			done := make(chan struct{}, 4)
			hooks := 0
			tool.ExecuteWrite = func(ctx context.Context, d *WriteExecutionDeps, user string, args json.RawMessage) (any, error) {
				got, err := write(ctx, d, user, args)
				// Mutating the returned list must not redirect either saved callback.
				if err == nil {
					got.(map[string]any)["affected_ids"].([]string)[0] = f.a
				}
				hooks = len(*d.AfterCommit)
				for i, hook := range *d.AfterCommit {
					(*d.AfterCommit)[i] = func(post context.Context) { hook(post); done <- struct{}{} }
				}
				return got, err
			}
			confirmEnvelopeTool(t, f.ExecutionEnvelope, req.SessionID, req.ToolCallID)
			got, err := f.executeWrite(ctx, p.ActionID, f.user)
			if err != nil || got.Outcome != agent.OutcomeSucceeded || got.ReasonCode != "" {
				t.Fatalf("saved assignment: %+v %v", got, err)
			}
			for range hooks {
				select {
				case <-done:
				case <-time.After(5 * time.Second):
					t.Fatal("hook did not finish")
				}
			}
			if !committed || !slices.Equal(files, []string{f.b}) {
				t.Errorf("committed %v files %v", committed, files)
			}
			if mode == "add" {
				if hooks != 2 || !slices.Equal(locations, []string{f.b}) || !strings.Contains(logs.String(), "refresh file path failed") || !strings.Contains(logs.String(), "reason=\"file access failed\"") {
					t.Errorf("hooks %d locations %v logs %s", hooks, locations, logs.String())
				}
			} else if hooks != 1 || len(locations) > 0 {
				t.Errorf("hooks %d locations %v", hooks, locations)
			}
			saved, err := f.GetActionStatus(t.Context(), p.ActionID, f.user)
			if err != nil || saved.Status != ActionStatusExecuted || strings.Contains(logs.String()+got.Summary+string(saved.Detail), "private-title-marker") {
				t.Fatalf("saved result or log contains private value, err=%v", err)
			}
		})
	}
}

func TestAssignmentDeclinedOrRevoked(t *testing.T) {
	for _, decline := range []bool{false, true} {
		f := newAssignment(t)
		req := f.request("add", f.a)
		p := f.prepare(t, req)
		tool, _ := f.Registry.Get(req.ToolName)
		tool.ExecuteWrite = func(context.Context, *WriteExecutionDeps, string, json.RawMessage) (any, error) {
			t.Fatal("write or post-commit scheduling reached")
			return nil, nil
		}
		if decline {
			if err := f.RecordDeclinedAction(t.Context(), p.ActionID, f.user, "declined"); err != nil {
				t.Fatal(err)
			}
			result, err := f.executeWrite(t.Context(), p.ActionID, f.user)
			if err != nil || result.Outcome != agent.OutcomeDeclined {
				t.Fatalf("%v %v", result, err)
			}
		} else {
			confirmEnvelopeTool(t, f.ExecutionEnvelope, req.SessionID, req.ToolCallID)
			f.Deps.Access = grantedAccess()
			_, err := f.executeWrite(t.Context(), p.ActionID, f.user)
			if _, ok := errors.AsType[*agent.AccessDeniedError](err); !ok {
				t.Fatalf("revoked: %v", err)
			}
		}
		assertActivityTagLinked(t, f.Deps.DB.Pool, f.a, f.tag, false)
	}
}
