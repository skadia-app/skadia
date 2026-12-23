package database

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/model"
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
		table          string
		create         func(context.Context, string, string) (string, error)
		complete       func(context.Context, string, ImportJobOutcome) error
		fail           func(context.Context, string, []string) error
		item           func(context.Context, string, string) error
		completeModule func(context.Context, string, int, int) error
	}
	for _, f := range []importFns{
		{"garmin_import_jobs", db.CreateGarminImportJob, db.CompleteGarminImportJob, db.FailGarminImportJob, db.UpdateGarminImportCurrentModule, db.UpdateGarminImportModuleProgress},
		{"strava_import_jobs", db.CreateStravaImportJob, db.CompleteStravaImportJob, db.FailStravaImportJob, db.UpdateStravaImportCurrentModule, db.UpdateStravaImportModuleProgress},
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
		assertModule := func(want string) {
			t.Helper()
			var module string
			if err := pool.QueryRow(ctx, "SELECT COALESCE(current_module,'') FROM "+f.table+" WHERE user_id = $1 AND id = $2", userID, id).Scan(&module); err != nil || module != want {
				t.Fatalf("%s current module = %q, %v, want %q", f.table, module, err, want)
			}
		}
		if err := f.item(ctx, id, "activities: 3/5"); err != nil {
			t.Fatal(err)
		}
		assertModule("activities: 3/5")
		if err := f.completeModule(ctx, id, 1, 2); err != nil {
			t.Fatal(err)
		}
		assertModule("")
		if err := f.item(ctx, id, "health: private.fit"); err != nil {
			t.Fatal(err)
		}
		assertModule("")
		if err := f.item(ctx, id, "health"); err != nil {
			t.Fatal(err)
		}
		if err := f.fail(ctx, id, []string{"activities/activity 1 (fit): file too large", "interrupted"}); err != nil {
			t.Fatalf("fail %s: %v", f.table, err)
		}
		assertModule("")
		if err := f.complete(ctx, id, ImportJobOutcome{}); err != nil {
			t.Fatalf("complete %s: %v", f.table, err)
		}
		if st, errs := readStatus(id); st != "failed" || errs != `["activities/activity 1 (fit): file too large", "interrupted"]` {
			t.Fatalf("%s after late complete = (%q, %s), want original failure diagnostics", f.table, st, errs)
		}

		// A completed job keeps its result when a late failure arrives.
		id2, err := f.create(ctx, userID, "/tmp/guard")
		if err != nil {
			t.Fatalf("create %s: %v", f.table, err)
		}
		if err := f.complete(ctx, id2, ImportJobOutcome{Errors: []string{"warn"}}); err != nil {
			t.Fatalf("complete %s: %v", f.table, err)
		}
		if err := f.fail(ctx, id2, []string{"late"}); err != nil {
			t.Fatalf("fail %s: %v", f.table, err)
		}
		if st, errs := readStatus(id2); st != "completed" || errs != `["processing failed"]` {
			t.Fatalf("%s after late fail = (%q, %s), want sanitized completion diagnostics", f.table, st, errs)
		}
	}
}

func TestImportTrackerPersistsOnlyKnownReasons(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	ctx := t.Context()
	uid := uuid.NewString()
	if _, err := pool.Exec(ctx, `INSERT INTO users (id, username, email, email_verified, registration_source) VALUES ($1,$2,$3,true,'test')`, uid, "diag_"+uid[:8], "diag_"+uid[:8]+"@example.com"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), "DELETE FROM users WHERE id=$1", uid); err != nil {
			t.Error(err)
		}
	})
	for _, test := range []struct {
		err  error
		want string
	}{
		{errors.New("failure writing /private/Example.fit"), "processing failed"},
		{fmt.Errorf("private metadata: %w", importdiag.ErrQuotaExceeded), "storage quota exceeded"},
		{errors.New("some records failed"), "some records failed"},
	} {
		tracker := db.NewImportTracker(ctx, uid, "upload", "Example.fit", nil, nil, model.ImportTypeActivity)
		tracker.Error(ctx, test.err)
		var got string
		if err := pool.QueryRow(ctx, "SELECT error_msg FROM import_log WHERE user_id=$1 AND id=$2 AND status='error'", uid, tracker.LogID()).Scan(&got); err != nil || got != test.want {
			t.Fatalf("stored reason = %q, %v, want %q", got, err, test.want)
		}
	}
}

func TestImportHistoryProjectsLegacyRows(t *testing.T) {
	db, user := importTypeTestDB(t)
	ctx := t.Context()
	tracker := db.NewImportTracker(ctx, user, "upload", "personal.fit", nil, nil, model.ImportTypeActivity)
	var name string
	if err := db.Pool.QueryRow(ctx, "SELECT filename FROM import_log WHERE id=$1", tracker.LogID()).Scan(&name); err != nil || name != "" {
		t.Fatalf("stored source name %q: %v", name, err)
	}
	if _, err := db.Pool.Exec(ctx, `UPDATE import_log SET filename='private', error_msg='private',metadata='{"target_id":"private","steps":[{"key":"upload","status":"pending","label":"private"}]}' WHERE id=$1`, tracker.LogID()); err != nil {
		t.Fatal(err)
	}
	rows, _, err := db.ListImportLog(ctx, user, nil, "", "", 10, 0)
	if err != nil || len(rows) != 1 {
		t.Fatalf("history %v %v", rows, err)
	}
	e := rows[0]
	if e.Filename != "" || e.UserID != "" || e.ErrorMsg == nil || *e.ErrorMsg != "processing failed" || string(e.Metadata) != `{"steps":[{"key":"upload","status":"pending"}]}` {
		t.Fatal("unsafe history projection")
	}
}
