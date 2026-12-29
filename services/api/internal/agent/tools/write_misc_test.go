package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// The assistant tool runs under its own job type, so a running bulk recompute
// (activity_recompute_all, one running row per user) must not drop its work.
func TestExecuteStartRecomputeActivitiesRunsDuringBulkRecompute(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	userID := insertActivityToolUser(t, pool)
	activityID := insertActivityToolActivity(t, pool, userID, "Lauf")

	bulkID := uuid.NewString()
	if err := db.InsertBackgroundJobWithID(ctx, bulkID, userID, "activity_recompute_all", nil, nil, 10); err != nil {
		t.Fatalf("insert bulk job: %v", err)
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	var after []func(context.Context)
	raw, _ := json.Marshal(map[string]any{"activity_ids": []string{activityID}, "scope": []string{"gear_usage"}})
	result, err := executeStartRecomputeActivities(ctx, &WriteExecutionDeps{Deps: &Deps{DB: db}, Tx: tx, AfterCommit: &after}, userID, raw)
	if err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("execute: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	for _, fn := range after {
		fn(ctx)
	}

	jobID := result.(map[string]any)["job_id"].(string)
	var jobType, status string
	if err := pool.QueryRow(ctx, `SELECT job_type, status FROM background_jobs WHERE id = $1`, jobID).Scan(&jobType, &status); err != nil {
		t.Fatalf("tool job row missing (insert dropped?): %v", err)
	}
	if jobType != "activity_derived_refresh" || status != "completed" {
		t.Fatalf("job = %s/%s, want activity_derived_refresh/completed", jobType, status)
	}
	var bulkStatus string
	if err := pool.QueryRow(ctx, `SELECT status FROM background_jobs WHERE id = $1`, bulkID).Scan(&bulkStatus); err != nil || bulkStatus != "running" {
		t.Fatalf("bulk job status = %q (%v), want running", bulkStatus, err)
	}
}

func startRefreshRaw(t *testing.T, activityID string) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"activity_ids": []string{activityID}, "scope": []string{"gear_usage"}})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestExecuteStartRecomputeActivitiesRejectsWhileRefreshRunning(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	userID := insertActivityToolUser(t, pool)
	activityID := insertActivityToolActivity(t, pool, userID, "Lauf")
	if err := db.InsertBackgroundJobWithID(ctx, uuid.NewString(), userID, "activity_derived_refresh", nil, nil, 1); err != nil {
		t.Fatalf("insert running refresh: %v", err)
	}

	var after []func(context.Context)
	_, err := executeStartRecomputeActivities(ctx, &WriteExecutionDeps{Deps: &Deps{DB: db}, AfterCommit: &after}, userID, startRefreshRaw(t, activityID))
	if err == nil || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("err = %v, want 'already running'", err)
	}
	if len(after) != 0 {
		t.Fatalf("after-commit hooks registered despite rejection: %d", len(after))
	}
}

func TestExecuteStartRecomputeActivitiesRaceRunsWithoutJobRow(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	userID := insertActivityToolUser(t, pool)
	activityID := insertActivityToolActivity(t, pool, userID, "Lauf")

	var after []func(context.Context)
	if _, err := executeStartRecomputeActivities(ctx, &WriteExecutionDeps{Deps: &Deps{DB: db}, AfterCommit: &after}, userID, startRefreshRaw(t, activityID)); err != nil {
		t.Fatalf("execute: %v", err)
	}
	// A concurrent refresh takes the slot between pre-check and the post-commit insert.
	otherID := uuid.NewString()
	if err := db.InsertBackgroundJobWithID(ctx, otherID, userID, "activity_derived_refresh", nil, nil, 1); err != nil {
		t.Fatalf("insert concurrent refresh: %v", err)
	}

	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	for _, fn := range after {
		fn(ctx)
	}

	if !strings.Contains(buf.String(), "running without job row") || strings.Contains(buf.String(), "insert job failed") {
		t.Fatalf("log = %q", buf.String())
	}
	var n int
	var status string
	if err := pool.QueryRow(ctx, `SELECT count(*), min(status) FROM background_jobs WHERE user_id = $1 AND job_type = 'activity_derived_refresh'`, userID).Scan(&n, &status); err != nil {
		t.Fatal(err)
	}
	if n != 1 || status != "running" {
		t.Fatalf("rows = %d status = %s, want the untouched concurrent row only", n, status)
	}
}

func TestRetroactiveRuleReservesBeforeCommit(t *testing.T) {
	ctx := t.Context()
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	owner := insertActivityToolUser(t, pool)
	rule := insertAutomationRuleToolRule(t, db, owner, "Rule")
	insertActivityToolActivity(t, pool, owner, "Run")
	other := insertActivityToolActivity(t, pool, owner, "Ride")
	if _, err := pool.Exec(ctx, `UPDATE activities SET sport_type='cycling' WHERE user_id=$1 AND id=$2`, owner, other); err != nil {
		t.Fatal(err)
	}
	prepared, err := prepareApplyAutomationRuleRetroactively(ctx, readerDeps(t, db), owner, json.RawMessage(`{"rule_id":"`+rule.ID+`","sport_type":"running"}`))
	if err != nil {
		t.Fatal(err)
	}
	var callbacks []func(context.Context)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	deps := &WriteExecutionDeps{Deps: readerDeps(t, db), Tx: tx, AfterCommit: &callbacks}
	if _, err := executeApplyAutomationRuleRetroactively(ctx, deps, owner, json.RawMessage(`{"rule_id":"`+rule.ID+`"}`)); !errors.Is(err, database.ErrRuleVersionMismatch) {
		t.Fatalf("missing revision: %v", err)
	}
	args := prepared.Args
	result, err := executeApplyAutomationRuleRetroactively(ctx, deps, owner, args)
	if err != nil {
		t.Fatal(err)
	}
	if result.(map[string]any)["activity_count"] != 1 || *prepared.Preview.(*ruleConfirmationPreview).ActivityCount != 1 {
		t.Fatalf("unexpected filtered job: %v", result)
	}
	id, err := database.GetRunningRuleApplyJobID(ctx, tx, owner)
	if err != nil || id == "" || len(callbacks) != 1 {
		t.Fatalf("reservation %q callbacks=%d: %v", id, len(callbacks), err)
	}
	if visible, err := database.GetRunningRuleApplyJobID(ctx, pool, owner); err != nil || visible != "" {
		t.Fatalf("job visible before commit: %q %v", visible, err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	existing, created, err := db.InsertRuleApplyJobGuarded(ctx, owner, "apply_rules", nil, nil, 0)
	if err != nil || !created {
		t.Fatalf("after rollback: %v", err)
	}
	tx, err = pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	deps.Tx = tx
	callbacks = nil
	if _, err := executeApplyAutomationRuleRetroactively(ctx, deps, owner, args); err == nil || !strings.Contains(err.Error(), existing) || len(callbacks) != 0 {
		t.Fatalf("conflict: %v callbacks=%d", err, len(callbacks))
	}
}

func TestRefreshReservationFailureStopsWork(t *testing.T) {
	pool := testdb.Open(t)
	owner := insertActivityToolUser(t, pool)
	id := insertActivityToolActivity(t, pool, owner, "Run")
	db := &database.DB{Pool: testdb.OpenFailing(t, "INSERT INTO background_jobs")}
	var after []func(context.Context)
	_, err := executeStartRecomputeActivities(t.Context(), &WriteExecutionDeps{Deps: &Deps{DB: db}, AfterCommit: &after}, owner, startRefreshRaw(t, id))
	if err != nil || len(after) != 1 {
		t.Fatalf("prepare: %v, hooks=%d", err, len(after))
	}
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(prev)
	after[0](t.Context())
	if !strings.Contains(buf.String(), "insert job failed") || strings.Contains(buf.String(), "running without job row") {
		t.Fatalf("reservation: %s", buf.String())
	}
}

func TestRefreshScopesStayClosed(t *testing.T) {
	for _, tc := range []struct {
		input      []string
		gear, lift bool
	}{
		{nil, true, true}, {[]string{"other"}, false, false}, {[]string{"gear_usage", "other"}, true, false}, {[]string{"lift_stats"}, false, true},
	} {
		got := recomputeScopeSet(tc.input)
		if got["gear_usage"] != tc.gear || got["lift_stats"] != tc.lift || got["other"] {
			t.Errorf("%v: %v", tc.input, got)
		}
	}
}
