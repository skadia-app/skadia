package database

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestListActiveBackgroundJobs_RunningFirstAndGuardedInsert(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	ctx := context.Background()

	userID := uuid.NewString()
	if _, err := pool.Exec(ctx,
		`INSERT INTO users (id, username, email, email_verified, registration_source)
		 VALUES ($1, $2, $3, true, 'test')`,
		userID, "jobs_"+userID[:8], "jobs_"+userID[:8]+"@example.com",
	); err != nil {
		t.Fatalf("insert test user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE user_id = $1`, userID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
	})

	now := time.Now().UTC()
	oldRunningID := uuid.NewString()
	newRunningID := uuid.NewString()
	recentCompletedID := uuid.NewString()
	recentFailedID := uuid.NewString()

	tMinus10m := now.Add(-10 * time.Minute)
	tMinus2m := now.Add(-2 * time.Minute)
	tMinus1m := now.Add(-1 * time.Minute)
	tMinus10s := now.Add(-10 * time.Second)

	seedJob := func(id, jobType, status string, startedAt time.Time, finishedAt *time.Time) {
		t.Helper()
		if _, err := pool.Exec(ctx,
			`INSERT INTO background_jobs (id, user_id, job_type, status, started_at, finished_at)
			 VALUES ($1, $2, $3, $4, $5, $6)`,
			id, userID, jobType, status, startedAt, finishedAt,
		); err != nil {
			t.Fatalf("seed job %s: %v", jobType, err)
		}
	}

	seedJob(oldRunningID, "osm_import", "running", tMinus10m, nil)
	seedJob(newRunningID, "garmin_import", "running", tMinus2m, nil)
	seedJob(recentCompletedID, "activity_recompute", "completed", tMinus1m, &tMinus10s)
	seedJob(recentFailedID, "strava_import", "failed", tMinus2m, &tMinus1m)

	// Guarded insert while osm_import is running must cleanly return created=false, err=nil.
	if dupID, created, err := db.InsertBackgroundJobGuarded(ctx, userID, "osm_import", nil, nil, 0); err != nil || created || dupID != "" {
		t.Fatalf("InsertBackgroundJobGuarded duplicate = (%q, %v, %v), want ('', false, nil)", dupID, created, err)
	}

	active, err := db.ListActiveBackgroundJobs(ctx, userID)
	if err != nil {
		t.Fatalf("ListActiveBackgroundJobs: %v", err)
	}
	want := []string{newRunningID, oldRunningID, recentCompletedID, recentFailedID}
	if len(active) != len(want) {
		t.Fatalf("active jobs len = %d, want %d; got=%+v", len(active), len(want), active)
	}
	for i, id := range want {
		if active[i].ID != id {
			t.Errorf("active[%d].ID = %s (%s/%s), want %s", i, active[i].ID, active[i].JobType, active[i].Status, id)
		}
	}
}
