package database

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestJobStatusGuards_TerminalRowsStayUnchanged(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	ctx := context.Background()

	userID := uuid.NewString()
	if _, err := pool.Exec(ctx,
		`INSERT INTO users (id, username, email, email_verified, registration_source)
		 VALUES ($1, $2, $3, true, 'test')`,
		userID, "guard_"+userID[:8], "guard_"+userID[:8]+"@example.com"); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE user_id = $1`, userID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
	})

	// background_jobs: FailBackgroundJob does not overwrite a completed row.
	jobID, err := db.InsertBackgroundJob(ctx, userID, "guard_job", nil, nil, 0)
	if err != nil {
		t.Fatalf("insert job: %v", err)
	}
	if err := db.CompleteBackgroundJobWithOptions(ctx, jobID, false, "", CompleteJobOptions{SuppressSuccessNotification: true}); err != nil {
		t.Fatalf("complete: %v", err)
	}
	if err := db.FailBackgroundJob(ctx, jobID); err != nil {
		t.Fatalf("fail: %v", err)
	}
	var status string
	if err := pool.QueryRow(ctx, `SELECT status FROM background_jobs WHERE id = $1`, jobID).Scan(&status); err != nil {
		t.Fatalf("read job: %v", err)
	}
	if status != "completed" {
		t.Fatalf("job status = %q after FailBackgroundJob on completed row, want completed", status)
	}
	runningID, err := db.InsertBackgroundJob(ctx, userID, "guard_job_2", nil, nil, 0)
	if err != nil {
		t.Fatalf("insert job: %v", err)
	}
	if err := db.FailBackgroundJob(ctx, runningID); err != nil {
		t.Fatalf("fail running: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT status FROM background_jobs WHERE id = $1`, runningID).Scan(&status); err != nil {
		t.Fatalf("read job: %v", err)
	}
	if status != "failed" {
		t.Fatalf("running job status = %q after FailBackgroundJob, want failed", status)
	}

	type importFns struct {
		table    string
		create   func(context.Context, string, string) (string, error)
		complete func(context.Context, string, []string) error
		fail     func(context.Context, string, string) error
	}
	for _, f := range []importFns{
		{"garmin_import_jobs", db.CreateGarminImportJob, db.CompleteGarminImportJob, db.FailGarminImportJob},
		{"strava_import_jobs", db.CreateStravaImportJob, db.CompleteStravaImportJob, db.FailStravaImportJob},
	} {
		readStatus := func(id string) (string, string) {
			t.Helper()
			var st, errs string
			if err := pool.QueryRow(ctx, `SELECT status, COALESCE(errors::text, '') FROM `+f.table+` WHERE id = $1`, id).Scan(&st, &errs); err != nil {
				t.Fatalf("read %s: %v", f.table, err)
			}
			return st, errs
		}

		// A reaped (failed) job is not turned into completed by a late completion.
		id, err := f.create(ctx, userID, "/tmp/guard")
		if err != nil {
			t.Fatalf("create %s: %v", f.table, err)
		}
		if err := f.fail(ctx, id, "interrupted"); err != nil {
			t.Fatalf("fail %s: %v", f.table, err)
		}
		if err := f.complete(ctx, id, nil); err != nil {
			t.Fatalf("complete %s: %v", f.table, err)
		}
		if st, errs := readStatus(id); st != "failed" || errs != `["interrupted"]` {
			t.Fatalf("%s after late complete = (%q, %s), want (failed, [\"interrupted\"])", f.table, st, errs)
		}

		// A completed job keeps its result when a late failure arrives.
		id2, err := f.create(ctx, userID, "/tmp/guard")
		if err != nil {
			t.Fatalf("create %s: %v", f.table, err)
		}
		if err := f.complete(ctx, id2, []string{"warn"}); err != nil {
			t.Fatalf("complete %s: %v", f.table, err)
		}
		if err := f.fail(ctx, id2, "late"); err != nil {
			t.Fatalf("fail %s: %v", f.table, err)
		}
		if st, errs := readStatus(id2); st != "completed" || errs != `["warn"]` {
			t.Fatalf("%s after late fail = (%q, %s), want (completed, [\"warn\"])", f.table, st, errs)
		}
	}
}
