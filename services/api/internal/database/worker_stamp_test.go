package database

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestNewForWorker_StampsJobRows(t *testing.T) {
	dsn := testdb.RequireSafeDSN(t)
	ctx := context.Background()

	workerID := "test-worker-" + uuid.NewString()[:8]
	stamped, err := NewForWorker(ctx, dsn, workerID)
	if err != nil {
		t.Fatalf("NewForWorker: %v", err)
	}
	t.Cleanup(stamped.Close)
	if stamped.WorkerID() != workerID {
		t.Fatalf("WorkerID() = %q, want %q", stamped.WorkerID(), workerID)
	}
	plain := &DB{Pool: testdb.Open(t)}

	var appName, setting string
	if err := stamped.Pool.QueryRow(ctx,
		`SELECT current_setting('application_name'), current_setting('skadia.worker_id', true)`,
	).Scan(&appName, &setting); err != nil {
		t.Fatalf("read session settings: %v", err)
	}
	if appName != WorkerApplicationName(workerID) || setting != workerID {
		t.Fatalf("session = (%q, %q), want (%q, %q)", appName, setting, WorkerApplicationName(workerID), workerID)
	}

	owner := "stamp-" + uuid.NewString()[:8]
	t.Cleanup(func() {
		_, _ = plain.Pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE user_id = $1`, owner)
	})
	workerOf := func(id string) *string {
		t.Helper()
		var w *string
		if err := plain.Pool.QueryRow(ctx, `SELECT worker_id FROM background_jobs WHERE id = $1`, id).Scan(&w); err != nil {
			t.Fatalf("read worker_id: %v", err)
		}
		return w
	}
	wantWorker := func(name, id string, want *string) {
		t.Helper()
		got := workerOf(id)
		switch {
		case want == nil && got != nil:
			t.Fatalf("%s: worker_id = %q, want NULL", name, *got)
		case want != nil && (got == nil || *got != *want):
			t.Fatalf("%s: worker_id = %v, want %q", name, got, *want)
		}
	}

	stampedID, err := stamped.InsertBackgroundJob(ctx, owner, "stamp_a", nil, nil, 0)
	if err != nil {
		t.Fatalf("stamped insert: %v", err)
	}
	wantWorker("stamped running insert", stampedID, &workerID)

	plainID, err := plain.InsertBackgroundJob(ctx, owner, "stamp_b", nil, nil, 0)
	if err != nil {
		t.Fatalf("plain insert: %v", err)
	}
	wantWorker("unstamped running insert", plainID, nil)

	queuedID := uuid.NewString()
	if _, err := plain.Pool.Exec(ctx,
		`INSERT INTO background_jobs (id, user_id, job_type, status) VALUES ($1, $2, 'stamp_c', 'queued')`,
		queuedID, owner); err != nil {
		t.Fatalf("insert queued: %v", err)
	}
	wantWorker("queued insert", queuedID, nil)
	if _, err := stamped.Pool.Exec(ctx, `UPDATE background_jobs SET status = 'running' WHERE id = $1`, queuedID); err != nil {
		t.Fatalf("queued -> running: %v", err)
	}
	wantWorker("queued -> running through stamped pool", queuedID, &workerID)

	// Other updates, also from an unstamped session, keep the owner.
	if err := plain.UpdateBackgroundJobProgress(ctx, stampedID, 3); err != nil {
		t.Fatalf("progress: %v", err)
	}
	if _, err := plain.Pool.Exec(ctx, `UPDATE background_jobs SET status = 'running' WHERE id = $1`, stampedID); err != nil {
		t.Fatalf("running -> running: %v", err)
	}
	wantWorker("updates while running", stampedID, &workerID)
	if err := plain.CompleteBackgroundJob(ctx, stampedID, false, ""); err != nil {
		t.Fatalf("complete: %v", err)
	}
	wantWorker("completed", stampedID, &workerID)

	// Import job tables are stamped the same way.
	userID := uuid.NewString()
	if _, err := plain.Pool.Exec(ctx,
		`INSERT INTO users (id, username, email, email_verified, registration_source)
		 VALUES ($1, $2, $3, true, 'test')`,
		userID, "stamp_"+userID[:8], "stamp_"+userID[:8]+"@example.com"); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = plain.Pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
	})
	for _, table := range []string{"garmin_import_jobs", "strava_import_jobs"} {
		var id string
		var err error
		if strings.HasPrefix(table, "garmin") {
			id, err = stamped.CreateGarminImportJob(ctx, userID, "/tmp/stamp")
		} else {
			id, err = stamped.CreateStravaImportJob(ctx, userID, "/tmp/stamp")
		}
		if err != nil {
			t.Fatalf("create %s: %v", table, err)
		}
		var w *string
		if err := plain.Pool.QueryRow(ctx, `SELECT worker_id FROM `+table+` WHERE id = $1`, id).Scan(&w); err != nil {
			t.Fatalf("read %s worker_id: %v", table, err)
		}
		if w == nil || *w != workerID {
			t.Fatalf("%s worker_id = %v, want %q", table, w, workerID)
		}
	}
}

func TestNewForWorker_RejectsInvalidWorkerID(t *testing.T) {
	ctx := context.Background()
	if _, err := NewForWorker(ctx, "postgres://unused", " "); err == nil {
		t.Fatal("empty worker id accepted")
	}
	if _, err := NewForWorker(ctx, "postgres://unused", strings.Repeat("w", maxWorkerIDLen+1)); err == nil {
		t.Fatal("over-long worker id accepted")
	}
}
