package tools

import (
	"context"
	"encoding/json"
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
