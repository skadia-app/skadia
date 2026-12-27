package tools

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

type assignmentFixture struct {
	*AgentToolRuntime
	user, tag, a, b string
}

func newAssignment(t *testing.T) *assignmentFixture {
	t.Helper()
	pool := testdb.Open(t)
	u := insertActivityToolUser(t, pool)
	env := activityWriteEnvelope(t, pool, u, "tag_activity", "bulk_tag_activities")
	return &assignmentFixture{NewAgentToolRuntime(NewGateway(env.Registry, env.Deps)), u,
		insertActivityToolTag(t, pool, u, "Sample"), insertActivityToolActivity(t, pool, u, "private-title-marker"), insertActivityToolActivity(t, pool, u, "Second")}
}

func (f *assignmentFixture) request(mode string, ids ...string) ConfirmableActionRequest {
	req := ConfirmableActionRequest{UserID: f.user, SessionID: uuid.NewString(), ToolCallID: "assign", ToolName: "tag_activity"}
	if len(ids) == 1 {
		req.Args = fmt.Appendf(nil, `{"activity_id":%q,"tag_name":"Sample","mode":%q}`, ids[0], mode)
	} else {
		raw, _ := json.Marshal(ids)
		req.ToolName = "bulk_tag_activities"
		req.Args = fmt.Appendf(nil, `{"selection":{"activity_ids":%s},"tag_name":"Sample","mode":%q}`, raw, mode)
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
	if p.Impact.Objects != 2 || p.SummaryParams["affected"] != 1 || p.SummaryParams["unchanged"] != 1 {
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
