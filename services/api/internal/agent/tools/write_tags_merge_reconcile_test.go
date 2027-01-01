package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/activitysync"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// TestAgentMergeTagsReconcilesMoreThanFiftyActivitiesIncludingArrayOnly verifies
// that merging a custom tag with 55 activities (including array-only legacy
// associations) into the is_virtual system modifier tag via the merge_tags
// write tool reconciles every affected activity after commit.
func TestAgentMergeTagsReconcilesMoreThanFiftyActivitiesIncludingArrayOnly(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	userID := insertActivityToolUser(t, pool)

	virtualID, _, err := database.EnsureSystemTagTx(ctx, pool, userID, "is_virtual", "virtuell", "#8B5CF6", "#FFFFFF", "system", "")
	if err != nil {
		t.Fatalf("EnsureSystemTagTx is_virtual: %v", err)
	}
	srcTag, err := db.CreateTag(ctx, userID, "AgentVirtualSrc", "#7C3AED", "#FFFFFF", false, nil, nil, "", nil, nil, nil)
	if err != nil {
		t.Fatalf("CreateTag src: %v", err)
	}

	const totalActivities = 55
	const arrayOnlyCount = 5
	actIDs := make([]string, totalActivities)
	for i := range totalActivities {
		actID := insertActivityToolActivity(t, pool, userID, fmt.Sprintf("Ride %d", i))
		actIDs[i] = actID
		if _, err := pool.Exec(ctx, `
			INSERT INTO heatmap_lines (user_id, activity_id, sport_type, geom, geom_3857, activity_date)
			VALUES ($1, $2, 'running',
			        ST_GeomFromText('LINESTRING(10 50, 10.01 50.01)', 4326),
			        ST_Transform(ST_GeomFromText('LINESTRING(10 50, 10.01 50.01)', 4326), 3857),
			        CURRENT_DATE)`,
			userID, actID,
		); err != nil {
			t.Fatalf("insert heatmap_lines %d: %v", i, err)
		}
		if i < arrayOnlyCount {
			if _, err := pool.Exec(ctx, `UPDATE activities SET tags = ARRAY[$2::text] WHERE id = $1`, actID, srcTag.Name); err != nil {
				t.Fatalf("seed array-only %d: %v", i, err)
			}
		} else {
			if _, err := db.AssignActivitiesToTag(ctx, srcTag.ID, userID, []string{actID}); err != nil {
				t.Fatalf("assign src %d: %v", i, err)
			}
		}
	}

	reg := NewRegistry()
	RegisterMiscWriteTools(reg)
	deps := &Deps{
		DB:           db,
		Readonly:     pool,
		ActivitySync: &activitysync.Reconciler{DB: db},
		Audit:        agent.NewAuditWriter(db),
		Confirm:      agent.NewConfirmationManager(5 * time.Minute),
		Access:       grantedAccess("merge_tags"),
	}
	envelope := NewExecutionEnvelope(reg, deps)
	sessionID := uuid.NewString()
	args := json.RawMessage(fmt.Sprintf(`{"source_tag_id":"%s","target_tag_id":"%s"}`, srcTag.ID, virtualID))

	if _, err := envelope.PrepareConfirmation(ctx, ToolExecutionRequest{
		Access: agent.Assistant(),
		UserID: userID, SessionID: sessionID, ToolCallID: "call-merge-55", ToolName: "merge_tags", Args: args,
	}); err != nil {
		t.Fatalf("PrepareConfirmation: %v", err)
	}
	confirmEnvelopeTool(t, envelope, sessionID, "call-merge-55")

	if _, err := envelope.ExecuteConfirmed(ctx, ToolExecutionRequest{
		Access: agent.Assistant(),
		UserID: userID, SessionID: sessionID, ToolCallID: "call-merge-55", ToolName: "merge_tags", Args: args,
	}); err != nil {
		t.Fatalf("ExecuteConfirmed: %v", err)
	}

	var virtualCount, remainingHeatmap int
	deadline := time.Now().Add(15 * time.Second)
	for {
		if err := pool.QueryRow(ctx, `
			SELECT COUNT(*) FILTER (WHERE is_virtual = true AND exclude_from_heatmap = true),
			       (SELECT COUNT(*) FROM heatmap_lines WHERE user_id = $1 AND activity_id = ANY($2::uuid[]))
			FROM activities
			WHERE id = ANY($2::uuid[])`,
			userID, actIDs,
		).Scan(&virtualCount, &remainingHeatmap); err != nil {
			t.Fatalf("verify 55 agent-merged activities: %v", err)
		}
		if virtualCount == totalActivities && remainingHeatmap == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for agent merge reconciliation: virtualCount=%d/%d remainingHeatmap=%d",
				virtualCount, totalActivities, remainingHeatmap)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func TestAgentMergeTagsConfirmationIncludesRuleAndDiscardedImpactParams(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	userID := insertActivityToolUser(t, pool)

	ebikeID, _, err := database.EnsureSystemTagTx(ctx, pool, userID, "is_electric", "E-Bike", "#F59E0B", "#FFFFFF", "system", "")
	if err != nil {
		t.Fatalf("EnsureSystemTagTx is_electric: %v", err)
	}
	srcTag, err := db.CreateTag(ctx, userID, "MergeImpactSrc", "#7C3AED", "#FFFFFF", false, nil, nil, "", nil, nil, nil)
	if err != nil {
		t.Fatalf("CreateTag src: %v", err)
	}
	runID := insertActivityToolActivity(t, pool, userID, "Ineligible Run")
	ride := insertActivityToolActivity(t, pool, userID, "New")
	existing := insertActivityToolActivity(t, pool, userID, "Existing")
	if _, err := pool.Exec(ctx, `UPDATE activities SET sport_type='cycling' WHERE id IN ($1,$2)`, ride, existing); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AssignActivitiesToTag(ctx, ebikeID, userID, []string{existing}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AssignActivitiesToTag(ctx, srcTag.ID, userID, []string{runID, ride, existing}); err != nil {
		t.Fatal(err)
	}

	if _, err := db.CreateRule(ctx, userID, &model.AutomationRuleCreate{
		Name:            "Merge Impact Rule",
		TriggerEvent:    "on_import",
		Conditions:      json.RawMessage(`[{"field":"has_gps","op":"eq","value":true}]`),
		ConditionsLogic: "and",
		Actions:         json.RawMessage(`[{"action":"add_tag","params":{"tag_id":"` + srcTag.ID + `"}}]`),
	}); err != nil {
		t.Fatalf("CreateRule: %v", err)
	}

	reg := NewRegistry()
	RegisterMiscWriteTools(reg)
	envelope := NewExecutionEnvelope(reg, &Deps{
		DB:           db,
		Readonly:     pool,
		ActivitySync: &activitysync.Reconciler{DB: db},
		Audit:        agent.NewAuditWriter(db),
		Confirm:      agent.NewConfirmationManager(5 * time.Minute),
		Access:       grantedAccess("merge_tags"),
	})
	sessionID := uuid.NewString()
	args := json.RawMessage(fmt.Sprintf(`{"source_tag_id":"%s","target_tag_id":"%s"}`, srcTag.ID, ebikeID))

	prepared, err := envelope.PrepareConfirmation(ctx, ToolExecutionRequest{
		Access: agent.Assistant(),
		UserID: userID, SessionID: sessionID, ToolCallID: "call-merge-impact", ToolName: "merge_tags", Args: args,
	})
	if err != nil {
		t.Fatalf("PrepareConfirmation: %v", err)
	}
	for key, want := range map[string]any{"assignments": 3, "transferable_assignments": 1, "already_present_assignments": 1, "discarded_assignments": 1, "rules": 1, "routes": 0, "zone_effect": "none"} {
		if prepared.SummaryParams[key] != want {
			t.Errorf("%s = %v, want %v", key, prepared.SummaryParams[key], want)
		}
	}
	for _, part := range []string{"delete the source", "Newly tagged (1)", "Already tagged (1)", "Ineligible for their sport (1)", "Affected rules (1)"} {
		if !strings.Contains(prepared.Summary, part) {
			t.Errorf("missing %q in %q", part, prepared.Summary)
		}
	}
}

func TestAgentMergeTagsSucceedsDespiteSimulatedPostCommitReconcileError(t *testing.T) {
	r, user, source, _ := tagActions(t)
	db := r.Deps.DB
	pool := db.Pool
	ctx := t.Context()
	testdb.CleanupUserJobs(t, pool, user)
	indoor, _, err := database.EnsureSystemTagTx(ctx, pool, user, "is_indoor", "Indoor", "#111111", "#FFFFFF", "system", "")
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{insertActivityToolActivity(t, pool, user, "First"), insertActivityToolActivity(t, pool, user, "Second")}
	slices.Sort(ids)
	if _, err := db.AssignActivitiesToTag(ctx, source, user, ids); err != nil {
		t.Fatal(err)
	}
	req := ConfirmableActionRequest{Caller: CallerContext{Access: agent.Assistant()}, UserID: user, SessionID: uuid.NewString(), ToolCallID: "merge-indoor", ToolName: "merge_tags", Args: tagMergeArgs(source, indoor)}
	a, err := r.PrepareAction(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	confirmEnvelopeTool(t, r.ExecutionEnvelope, req.SessionID, req.ToolCallID)

	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(old)
	chat, cancel := context.WithCancel(ctx)
	defer cancel()
	var visits []string
	r.Deps.ActivitySync = &activitysync.Reconciler{DB: db, RefreshFilePath: func(post context.Context, owner, id string) error {
		visits = append(visits, id)
		if post.Err() != nil || user != owner {
			return errors.New("wrong context or account")
		}
		if id == ids[0] {
			cancel()
			return errors.New("simulated file path failure")
		}
		return nil
	}}
	// Wait for both independent hooks, including their logging, before inspecting
	// results or tearing down the account.
	tool, _ := r.Registry.Get(req.ToolName)
	write := tool.ExecuteWrite
	done := make(chan struct{}, 2)
	hooks := 0
	tool.ExecuteWrite = func(ctx context.Context, d *WriteExecutionDeps, u string, args json.RawMessage) (any, error) {
		result, err := write(ctx, d, u, args)
		hooks = len(*d.AfterCommit)
		for i, hook := range *d.AfterCommit {
			(*d.AfterCommit)[i] = func(post context.Context) { hook(post); done <- struct{}{} }
		}
		return result, err
	}
	result, err := r.executeWrite(chat, a.ActionID, user)
	if err != nil || result.Outcome != agent.OutcomeSucceeded || result.ReasonCode != "" {
		t.Fatalf("saved merge: %+v, %v", result, err)
	}
	if hooks != 2 {
		t.Fatalf("got %d hooks, want queue start and reconcile", hooks)
	}
	for range hooks {
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("post-commit work did not finish")
		}
	}
	if chat.Err() == nil || !slices.Equal(visits, ids) || !strings.Contains(logs.String(), "refresh file path failed") || strings.Contains(logs.String(), "wrong context or account") {
		t.Fatalf("cancel=%v visits=%v logs=%s", chat.Err(), visits, logs.String())
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM activities a WHERE a.id=ANY($1::uuid[]) AND a.is_indoor
  AND EXISTS(SELECT FROM background_jobs WHERE user_id=$2 AND job_type=$3 AND status='running')`, ids, user, database.JobTypeStreamRecompute).Scan(&n); err != nil || n != len(ids) {
		t.Fatalf("indoor activities with job=%d err=%v", n, err)
	}
	status, err := r.GetActionStatus(ctx, a.ActionID, user)
	if err != nil || status.Status != ActionStatusExecuted {
		t.Fatalf("audit=%+v err=%v", status, err)
	}
	prior, err := r.executeWrite(ctx, a.ActionID, user)
	if err != nil || prior.Outcome != agent.OutcomeSucceeded || prior.Source != agent.SourcePriorAction || prior.ReasonCode != "" || !slices.Equal(visits, ids) {
		t.Fatalf("prior result=%+v err=%v visits=%v", prior, err, visits)
	}
	if strings.Contains(fmt.Sprint(result, prior, string(status.Detail)), "failure") {
		t.Fatal("post-commit error in successful response or audit")
	}
}

// A read-only connection makes the job insert fail after a real queue write.
// The periodic sweep uses the normal writer and must restore the missing job.
func TestAgentMergeTagsSweepAfterReadOnlyJobStart(t *testing.T) {
	r, user, source, _ := tagActions(t)
	db := r.Deps.DB
	pool := db.Pool
	ctx := t.Context()
	testdb.CleanupUserJobs(t, pool, user)
	indoor, _, err := database.EnsureSystemTagTx(ctx, pool, user, "is_indoor", "Indoor", "#111111", "#FFFFFF", "system", "")
	if err != nil {
		t.Fatal(err)
	}
	id := insertActivityToolActivity(t, pool, user, "Indoor")
	if _, err := db.AssignActivitiesToTag(ctx, source, user, []string{id}); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	res, err := db.MergeTagTxWithResult(ctx, tx, indoor, source, user)
	if err != nil || !slices.Equal(res.RecheckUsers, []string{user}) {
		t.Fatalf("merge=%+v err=%v", res, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	var hooks []func(context.Context)
	deps := &WriteExecutionDeps{Deps: &Deps{DB: &database.DB{Pool: testdb.OpenReadonly(t)}}, AfterCommit: &hooks}
	if err := startTagRechecksAfterCommit(deps, res.RecheckUsers); err != nil || len(hooks) != 1 {
		t.Fatalf("hooks=%d err=%v", len(hooks), err)
	}
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(old)
	hooks[0](ctx)
	if !strings.Contains(logs.String(), "queued recompute: job insert failed") {
		t.Fatalf("expected job failure, got %s", logs.String())
	}
	assertJobs := func(want int) {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM background_jobs WHERE user_id=$1 AND job_type=$2 AND status='running'`, user, database.JobTypeStreamRecompute).Scan(&n); err != nil || n != want {
			t.Fatalf("jobs=%d want %d err=%v", n, want, err)
		}
	}
	assertJobs(0)
	if _, err := db.EnsureDerivedRecomputeJobs(ctx); err != nil {
		t.Fatal(err)
	}
	assertJobs(1)
}
