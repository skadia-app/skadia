package database

import (
	"context"
	"strings"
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

	active, err := db.ListActiveBackgroundJobs(ctx, userID, false, nil)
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

func TestListActiveBackgroundJobs_SystemRowsAndHiddenTasks(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	ctx := context.Background()

	userID := uuid.NewString()
	// System rows are shared by the whole installation; use task keys and
	// job types unique to this test so other rows do not interfere.
	suffix := uuid.NewString()[:8]
	visibleKey := "test.visible_" + suffix
	hiddenKey := "test.hidden_" + suffix
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(),
			`DELETE FROM background_jobs WHERE user_id = $1 OR job_type LIKE '%' || $2`, userID, suffix)
	})

	now := time.Now().UTC()
	finished := now.Add(-30 * time.Second)
	seed := func(owner, jobType, status string, taskKey *string, cancellable bool) string {
		t.Helper()
		id := uuid.NewString()
		var fin *time.Time
		if status != "running" {
			fin = &finished
		}
		if _, err := pool.Exec(ctx, `
			INSERT INTO background_jobs (id, user_id, job_type, status, started_at, finished_at, task_key, cancellable)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
			id, owner, jobType, status, now.Add(-time.Minute), fin, taskKey, cancellable); err != nil {
			t.Fatalf("seed %s/%s: %v", jobType, status, err)
		}
		return id
	}

	ownID := seed(userID, "own_"+suffix, "running", nil, false)
	sysLegacyID := seed(SystemJobUserID, "osm_update_"+suffix, "running", nil, true)
	sysVisibleID := seed(SystemJobUserID, visibleKey+"_"+suffix, "running", &visibleKey, true)
	seed(SystemJobUserID, hiddenKey+"_run_"+suffix, "running", &hiddenKey, false)
	seed(SystemJobUserID, hiddenKey+"_ok_"+suffix, "completed", &hiddenKey, false)
	sysHiddenFailedID := seed(SystemJobUserID, hiddenKey+"_fail_"+suffix, "failed", &hiddenKey, false)

	ids := func(jobs []BackgroundJob) map[string]BackgroundJob {
		out := map[string]BackgroundJob{}
		for _, j := range jobs {
			if j.UserID == userID || strings.HasSuffix(j.JobType, suffix) {
				out[j.ID] = j
			}
		}
		return out
	}

	// Without includeSystem only the user's own rows.
	jobs, err := db.ListActiveBackgroundJobs(ctx, userID, false, []string{hiddenKey})
	if err != nil {
		t.Fatalf("ListActiveBackgroundJobs: %v", err)
	}
	got := ids(jobs)
	if len(got) != 1 || got[ownID].ID == "" {
		t.Fatalf("non-admin jobs = %v, want only own job", got)
	}

	// Admins see system rows; hidden task runs only when failed.
	jobs, err = db.ListActiveBackgroundJobs(ctx, userID, true, []string{hiddenKey})
	if err != nil {
		t.Fatalf("ListActiveBackgroundJobs: %v", err)
	}
	got = ids(jobs)
	want := []string{ownID, sysLegacyID, sysVisibleID, sysHiddenFailedID}
	if len(got) != len(want) {
		t.Fatalf("admin jobs = %d (%v), want %d", len(got), got, len(want))
	}
	for _, id := range want {
		if got[id].ID == "" {
			t.Fatalf("admin jobs missing %s; got %v", id, got)
		}
	}
	if j := got[sysVisibleID]; !j.Cancellable || j.TaskKey == nil || *j.TaskKey != visibleKey {
		t.Fatalf("visible run = %+v, want cancellable with task key %q", j, visibleKey)
	}
	if got[ownID].Cancellable || got[ownID].TaskKey != nil {
		t.Fatalf("own legacy job = %+v, want not cancellable without task key", got[ownID])
	}

	// A nil hidden list hides nothing.
	jobs, err = db.ListActiveBackgroundJobs(ctx, userID, true, nil)
	if err != nil {
		t.Fatalf("ListActiveBackgroundJobs: %v", err)
	}
	if n := len(ids(jobs)); n != 6 {
		t.Fatalf("admin jobs without hidden list = %d, want 6", n)
	}
}

// Completed derived recomputes and value transitions are internal and
// frequent: the list keeps only the latest completion per type within 30
// seconds, like the fusion queue refreshes; running and failed rows of
// those types stay listed.
func TestListActiveBackgroundJobs_CollapsesInternalLeaseCompletions(t *testing.T) {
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
	seed := func(jobType, status string, finishedAgo time.Duration) string {
		t.Helper()
		id := uuid.NewString()
		var finished *time.Time
		if status != "running" {
			f := now.Add(-finishedAgo)
			finished = &f
		}
		if _, err := pool.Exec(ctx,
			`INSERT INTO background_jobs (id, user_id, job_type, status, started_at, finished_at, run_params)
			 VALUES ($1, $2, $3, $4, $5, $6, '{}'::jsonb)`,
			id, userID, jobType, status, now.Add(-finishedAgo-time.Second), finished,
		); err != nil {
			t.Fatalf("seed %s %s: %v", jobType, status, err)
		}
		return id
	}

	var latestSR string
	for i, ago := range []time.Duration{20 * time.Second, 12 * time.Second, 4 * time.Second, 15 * time.Second} {
		id := seed(JobTypeStreamRecompute, "completed", ago)
		if i == 2 {
			latestSR = id
		}
	}
	seed(JobTypeStreamRecompute, "completed", 2*time.Minute) // past the 30 s window
	latestVT := seed(JobTypeValueTransition, "completed", 3*time.Second)
	seed(JobTypeValueTransition, "completed", 8*time.Second)
	failedVT := seed(JobTypeValueTransition, "failed", time.Minute)
	runningSR := seed(JobTypeStreamRecompute, "running", 0)
	checkDone := []string{
		seed(JobTypeValueCheck, "completed", 2*time.Minute),
		seed(JobTypeValueCheck, "completed", 3*time.Minute),
	}

	active, err := db.ListActiveBackgroundJobs(ctx, userID, false, nil)
	if err != nil {
		t.Fatalf("ListActiveBackgroundJobs: %v", err)
	}
	got := map[string]bool{}
	for _, j := range active {
		got[j.ID] = true
	}
	want := append([]string{latestSR, latestVT, failedVT, runningSR}, checkDone...)
	if len(active) != len(want) {
		t.Fatalf("listed %d jobs, want %d: %+v", len(active), len(want), active)
	}
	for _, id := range want {
		if !got[id] {
			t.Fatalf("job %s not listed: %+v", id, active)
		}
	}
}
