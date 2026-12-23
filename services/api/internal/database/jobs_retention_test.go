package database

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// These tests run the real cleanup, which deletes expired finished jobs of
// every user in the shared test database, not only the rows inserted here.
// They therefore assert on their own job ids, never on global counts, and
// only age their rows by at least 40 days, which other tests do not do.

var testJobRetention = BackgroundJobRetention{Days: 30, ReportDays: 365}

type retentionTestJob struct {
	jobType, status string
	startedAgo      time.Duration
	finishedAgo     *time.Duration // nil: finished_at NULL
	updatedAgo      *time.Duration // nil: same as finished_at
	metadata        string
}

func insertRetentionTestJob(t *testing.T, ctx context.Context, db *DB, userID string, job retentionTestJob) string {
	t.Helper()
	id := uuid.NewString()
	now := time.Now()
	var finishedAt, updatedAt *time.Time
	if job.finishedAgo != nil {
		ts := now.Add(-*job.finishedAgo)
		finishedAt = &ts
		updatedAt = &ts
	}
	if job.updatedAgo != nil {
		ts := now.Add(-*job.updatedAgo)
		updatedAt = &ts
	}
	var meta *string
	if job.metadata != "" {
		meta = &job.metadata
	}
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO background_jobs (id, user_id, job_type, status, started_at, finished_at, updated_at, metadata)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8::jsonb)`,
		id, userID, job.jobType, job.status, now.Add(-job.startedAgo), finishedAt, updatedAt, meta); err != nil {
		t.Fatalf("insert %s job (%s): %v", job.jobType, job.status, err)
	}
	return id
}

func backgroundJobExists(t *testing.T, ctx context.Context, db *DB, id string) bool {
	t.Helper()
	var exists bool
	if err := db.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM background_jobs WHERE id = $1)`, id).Scan(&exists); err != nil {
		t.Fatalf("check job %s: %v", id, err)
	}
	return exists
}

func cleanupRetentionTestUser(t *testing.T, db *DB, userID string) {
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE user_id = $1`, userID)
	})
}

func TestDeleteExpiredBackgroundJobsDeletesOnlyExpiredTerminalJobs(t *testing.T) {
	ctx := context.Background()
	db := &DB{Pool: testdb.Open(t)}
	userID := uuid.NewString()
	cleanupRetentionTestUser(t, db, userID)

	day := 24 * time.Hour
	old, recent, ancient := 40*day, 2*day, 400*day
	expired := map[string]retentionTestJob{
		"completed":             {"retention_completed", "completed", old, new(old), nil, ""},
		"failed":                {"retention_failed", "failed", old, new(old), nil, ""},
		"completed_with_errors": {"retention_partial", "completed_with_errors", old, new(old), nil, ""},
		"cancelled":             {"retention_cancelled", "cancelled", old, new(old), nil, ""},
		"failed without finish": {"retention_unfinished", "failed", old, nil, new(old), ""},
		"no finish, no update":  {"retention_unfinished_noupdate", "failed", old, nil, nil, ""},
		"released artifact":     {"gdpr_export", "completed", old, new(old), nil, `{"artifact_expired_at":"2026-01-01T00:00:00Z"}`},
		"artifact null":         {"gdpr_export", "failed", old, new(old), nil, `{"artifact":null}`},
		"file_path empty":       {"data_import", "failed", old, new(old), nil, `{"file_path":""}`},
		"file_path null":        {"data_import", "failed", old, new(old), nil, `{"file_path":null}`},
		"ancient dedup report":  {"admin_stream_dedup", "completed", ancient, new(ancient), nil, ""},
		"ancient purge record":  {"gdpr_purge", "completed", ancient, new(ancient), nil, ""},
	}
	kept := map[string]retentionTestJob{
		"recent completed":           {"retention_recent", "completed", recent, new(recent), nil, ""},
		"unfinished, recent update":  {"retention_unfinished_recent", "failed", old, nil, new(recent), ""},
		"old running":                {"retention_running", "running", old, nil, nil, ""},
		"old queued":                 {"retention_queued", "queued", old, nil, nil, ""},
		"old pending":                {"retention_pending", "pending", old, nil, nil, ""},
		"old unknown status":         {"retention_unknown", "some_future_status", old, new(old), nil, ""},
		"artifact metadata":          {"gdpr_export", "completed", old, new(old), nil, `{"artifact":{"objects":[]}}`},
		"file_path":                  {"data_import", "failed", old, new(old), nil, `{"file_path":"/data/imports/synthetic.zip"}`},
		"old dedup report":           {"admin_stream_dedup", "completed", old, new(old), nil, ""},
		"old best-efforts report":    {"recalc_best_efforts_all", "completed", old, new(old), nil, ""},
		"old purge record":           {"gdpr_purge", "completed", old, new(old), nil, ""},
		"ancient running dedup":      {"admin_stream_dedup", "running", ancient, nil, nil, ""},
		"ancient report, recent upd": {"recalc_best_efforts_all", "failed", ancient, nil, new(recent), ""},
	}
	expiredIDs := map[string]string{}
	for name, job := range expired {
		expiredIDs[name] = insertRetentionTestJob(t, ctx, db, userID, job)
	}
	keptIDs := map[string]string{}
	for name, job := range kept {
		keptIDs[name] = insertRetentionTestJob(t, ctx, db, userID, job)
	}

	deleted, err := db.deleteExpiredBackgroundJobs(ctx, testJobRetention, 1000, 0)
	if err != nil {
		t.Fatalf("deleteExpiredBackgroundJobs: %v", err)
	}
	if deleted < int64(len(expiredIDs)) {
		t.Fatalf("deleted = %d, want at least %d", deleted, len(expiredIDs))
	}
	for name, id := range expiredIDs {
		if backgroundJobExists(t, ctx, db, id) {
			t.Errorf("%s job survived retention", name)
		}
	}
	for name, id := range keptIDs {
		if !backgroundJobExists(t, ctx, db, id) {
			t.Errorf("%s job was deleted", name)
		}
	}
}

func TestDeleteExpiredBackgroundJobsZeroDaysDisablesClass(t *testing.T) {
	ctx := context.Background()
	db := &DB{Pool: testdb.Open(t)}
	userID := uuid.NewString()
	cleanupRetentionTestUser(t, db, userID)

	ancient := 400 * 24 * time.Hour
	ordinary := insertRetentionTestJob(t, ctx, db, userID, retentionTestJob{"retention_disabled", "completed", ancient, new(ancient), nil, ""})
	report := insertRetentionTestJob(t, ctx, db, userID, retentionTestJob{"admin_stream_dedup", "completed", ancient, new(ancient), nil, ""})

	if _, err := db.deleteExpiredBackgroundJobs(ctx, BackgroundJobRetention{Days: 0, ReportDays: 365}, 1000, 0); err != nil {
		t.Fatalf("delete with ordinary retention disabled: %v", err)
	}
	if !backgroundJobExists(t, ctx, db, ordinary) {
		t.Fatal("ordinary job deleted although its retention is disabled")
	}
	if backgroundJobExists(t, ctx, db, report) {
		t.Fatal("expired report job survived")
	}

	report = insertRetentionTestJob(t, ctx, db, userID, retentionTestJob{"admin_stream_dedup", "completed", ancient, new(ancient), nil, ""})
	if _, err := db.deleteExpiredBackgroundJobs(ctx, BackgroundJobRetention{Days: 30, ReportDays: 0}, 1000, 0); err != nil {
		t.Fatalf("delete with report retention disabled: %v", err)
	}
	if !backgroundJobExists(t, ctx, db, report) {
		t.Fatal("report job deleted although report retention is disabled")
	}
	if backgroundJobExists(t, ctx, db, ordinary) {
		t.Fatal("expired ordinary job survived")
	}

	if deleted, ran, err := db.RunBackgroundJobRetention(ctx, BackgroundJobRetention{}); err != nil || !ran || deleted != 0 {
		t.Fatalf("fully disabled run = %d, %v, %v; want 0, true, nil", deleted, ran, err)
	}
	if !backgroundJobExists(t, ctx, db, report) {
		t.Fatal("fully disabled run deleted a job")
	}
}

func TestDeleteExpiredBackgroundJobsKeepsJobsWithActiveReservation(t *testing.T) {
	ctx := context.Background()
	db := &DB{Pool: testdb.Open(t)}
	userID := uuid.NewString()
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO users (id, username, email, email_verified, registration_source)
		VALUES ($1, $2, $3, true, 'test')`,
		userID, "jobret_"+userID[:8], "jobret_"+userID[:8]+"@example.com"); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	cleanupRetentionTestUser(t, db, userID)
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
	})

	old := 40 * 24 * time.Hour
	activeID := insertRetentionTestJob(t, ctx, db, userID, retentionTestJob{"gdpr_export", "failed", old, new(old), nil, ""})
	releasedID := insertRetentionTestJob(t, ctx, db, userID, retentionTestJob{"data_import", "failed", old, new(old), nil, ""})
	for _, r := range []struct {
		jobID, kind string
		released    bool
	}{{activeID, "export", false}, {releasedID, "import", true}} {
		if _, err := db.Pool.Exec(ctx, `
			INSERT INTO gdpr_artifact_reservations (job_id, user_id, backend, kind, reserved_bytes, expires_at, released_at)
			VALUES ($1, $2, 'local', $3, 1, NOW(), CASE WHEN $4 THEN NOW() END)`,
			r.jobID, userID, r.kind, r.released); err != nil {
			t.Fatalf("insert reservation: %v", err)
		}
	}

	if _, err := db.deleteExpiredBackgroundJobs(ctx, testJobRetention, 1000, 0); err != nil {
		t.Fatalf("deleteExpiredBackgroundJobs: %v", err)
	}
	if !backgroundJobExists(t, ctx, db, activeID) {
		t.Fatal("job with an unreleased artifact reservation was deleted")
	}
	if backgroundJobExists(t, ctx, db, releasedID) {
		t.Fatal("job with a released artifact reservation survived retention")
	}
}

func TestDeleteExpiredBackgroundJobsConcurrentRunsAreSafe(t *testing.T) {
	ctx := context.Background()
	db := &DB{Pool: testdb.Open(t)}
	userID := uuid.NewString()
	cleanupRetentionTestUser(t, db, userID)

	const jobs = 57
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO background_jobs (id, user_id, job_type, status, started_at, finished_at, updated_at)
		SELECT gen_random_uuid(), $1, 'retention_concurrent', 'completed',
		       NOW() - make_interval(days => 45), NOW() - make_interval(days => 45), NOW() - make_interval(days => 45)
		FROM generate_series(1, $2)`,
		userID, jobs); err != nil {
		t.Fatalf("insert jobs: %v", err)
	}
	old := 45 * 24 * time.Hour
	runningID := insertRetentionTestJob(t, ctx, db, userID, retentionTestJob{"retention_concurrent_running", "running", old, nil, nil, ""})

	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		total   int64
		runErrs []error
	)
	for range 2 {
		wg.Go(func() {
			// Without the advisory lock and with a small batch size both
			// runners loop over the same rows and contend for them.
			n, err := db.deleteExpiredBackgroundJobs(ctx, testJobRetention, 5, 0)
			mu.Lock()
			defer mu.Unlock()
			total += n
			if err != nil {
				runErrs = append(runErrs, err)
			}
		})
	}
	wg.Wait()
	if err := errors.Join(runErrs...); err != nil {
		t.Fatalf("concurrent retention runs failed: %v", err)
	}
	if total < jobs {
		t.Fatalf("deleted = %d across both runs, want at least %d", total, jobs)
	}
	var left int
	if err := db.Pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM background_jobs WHERE user_id = $1 AND job_type = 'retention_concurrent'`,
		userID).Scan(&left); err != nil {
		t.Fatalf("count remaining jobs: %v", err)
	}
	if left != 0 {
		t.Fatalf("%d expired jobs left after concurrent runs", left)
	}
	if !backgroundJobExists(t, ctx, db, runningID) {
		t.Fatal("running job was deleted")
	}
}

func TestDeleteExpiredBackgroundJobsSkipsRowsLockedByAnotherRunner(t *testing.T) {
	ctx := context.Background()
	db := &DB{Pool: testdb.Open(t)}
	userID := uuid.NewString()
	cleanupRetentionTestUser(t, db, userID)
	old := 40 * 24 * time.Hour
	lockedID := insertRetentionTestJob(t, ctx, db, userID, retentionTestJob{"retention_locked", "completed", old, new(old), nil, ""})
	freeID := insertRetentionTestJob(t, ctx, db, userID, retentionTestJob{"retention_free", "completed", old, new(old), nil, ""})

	tx, err := db.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if _, err := tx.Exec(ctx, `SELECT 1 FROM background_jobs WHERE id = $1 FOR UPDATE`, lockedID); err != nil {
		t.Fatalf("lock row: %v", err)
	}

	runCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if _, err := db.deleteExpiredBackgroundJobs(runCtx, testJobRetention, 1000, 0); err != nil {
		t.Fatalf("deleteExpiredBackgroundJobs while a row is locked: %v", err)
	}
	if backgroundJobExists(t, ctx, db, freeID) {
		t.Fatal("unlocked expired job survived retention")
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("rollback: %v", err)
	}
	if !backgroundJobExists(t, ctx, db, lockedID) {
		t.Fatal("locked job was deleted instead of skipped")
	}
}

func TestRunBackgroundJobRetentionSkipsWhileAnotherInstanceHoldsTheLock(t *testing.T) {
	ctx := context.Background()
	db := &DB{Pool: testdb.Open(t)}
	userID := uuid.NewString()
	cleanupRetentionTestUser(t, db, userID)
	old := 40 * 24 * time.Hour
	jobID := insertRetentionTestJob(t, ctx, db, userID, retentionTestJob{"retention_advisory", "completed", old, new(old), nil, ""})

	unlock, acquired, err := db.TryAcquireSessionAdvisoryLock(ctx, LockBackgroundJobRetention, "test")
	if err != nil || !acquired {
		t.Fatalf("hold retention lock: acquired=%v err=%v", acquired, err)
	}
	deleted, ran, err := db.RunBackgroundJobRetention(ctx, testJobRetention)
	unlock()
	if err != nil || ran || deleted != 0 {
		t.Fatalf("run while locked = %d, %v, %v; want 0, false, nil", deleted, ran, err)
	}
	if !backgroundJobExists(t, ctx, db, jobID) {
		t.Fatal("job deleted while another instance held the lock")
	}

	if _, ran, err := db.RunBackgroundJobRetention(ctx, testJobRetention); err != nil || !ran {
		t.Fatalf("run after unlock: ran=%v err=%v", ran, err)
	}
	if backgroundJobExists(t, ctx, db, jobID) {
		t.Fatal("expired job survived the run after unlock")
	}
	// The lock is released again after the run.
	unlock, acquired, err = db.TryAcquireSessionAdvisoryLock(ctx, LockBackgroundJobRetention, "test")
	if err != nil || !acquired {
		t.Fatalf("retention lock still held after the run: acquired=%v err=%v", acquired, err)
	}
	unlock()
}

// The waiting variant holds the lock until unlock, hands it to a waiter
// then, and a waiter that gives up with its context leaves nothing behind.
func TestAcquireSessionAdvisoryLockWaitsAndReleases(t *testing.T) {
	ctx := context.Background()
	db := &DB{Pool: testdb.Open(t)}
	key := int64(uuid.New().ID())<<8 | 0x5a

	unlock, err := db.AcquireSessionAdvisoryLock(ctx, key, "test")
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	// A failed check must not leave the lock held: closing the pool would
	// wait for its connection.
	t.Cleanup(unlock)
	if _, acquired, err := db.TryAcquireSessionAdvisoryLock(ctx, key, "test"); err != nil || acquired {
		t.Fatalf("lock taken a second time: acquired=%v err=%v", acquired, err)
	}
	// A waiter gets the lock once it is released.
	waited := make(chan error, 1)
	go func() {
		release, err := db.AcquireSessionAdvisoryLock(ctx, key, "test")
		if err == nil {
			release()
		}
		waited <- err
	}()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		var waiting int
		if err := db.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM pg_locks
			WHERE locktype = 'advisory' AND NOT granted
			  AND (classid::bigint << 32 | objid::bigint) = $1`, key).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the second caller does not wait for the lock")
		}
	}
	unlock()
	unlock() // a second call does nothing
	if err := <-waited; err != nil {
		t.Fatalf("waiter after the release: %v", err)
	}

	// A waiter that gives up leaves nothing behind.
	unlock, err = db.AcquireSessionAdvisoryLock(ctx, key, "test")
	if err != nil {
		t.Fatalf("acquire again: %v", err)
	}
	t.Cleanup(unlock)
	waitCtx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	_, err = db.AcquireSessionAdvisoryLock(waitCtx, key, "test")
	cancel()
	if err == nil {
		t.Fatal("a second holder got the lock while it was held")
	}
	unlock()

	// The session of that waiter may hold the lock for a moment, until its
	// cancellation has reached the server.
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		again, acquired, err := db.TryAcquireSessionAdvisoryLock(ctx, key, "test")
		if err != nil {
			t.Fatal(err)
		}
		if acquired {
			again()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("lock still held after unlock")
		}
	}
	// The pool has the connection of that waiter back as well.
	for deadline := time.Now().Add(5 * time.Second); db.Pool.Stat().AcquiredConns() != 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("connections still acquired = %d", db.Pool.Stat().AcquiredConns())
		}
	}
}

func TestBackgroundJobRetentionRejectsOutOfRangeDays(t *testing.T) {
	db := &DB{}
	for _, p := range []BackgroundJobRetention{
		{Days: -1, ReportDays: 365},
		{Days: 30, ReportDays: -1},
		{Days: 36501, ReportDays: 365},
		{Days: 30, ReportDays: 1 << 40},
	} {
		if _, _, err := db.RunBackgroundJobRetention(context.Background(), p); err == nil {
			t.Fatalf("policy %+v accepted", p)
		}
		if _, err := db.deleteExpiredBackgroundJobs(context.Background(), p, 10, 0); err == nil {
			t.Fatalf("policy %+v accepted by deleteExpiredBackgroundJobs", p)
		}
	}
}

func TestDeleteExpiredBackgroundJobsAcceptsMaximumRetention(t *testing.T) {
	ctx := context.Background()
	db := &DB{Pool: testdb.Open(t)}
	userID := uuid.NewString()
	cleanupRetentionTestUser(t, db, userID)
	old := 400 * 24 * time.Hour
	jobID := insertRetentionTestJob(t, ctx, db, userID, retentionTestJob{"retention_max", "completed", old, new(old), nil, ""})
	max := BackgroundJobRetention{Days: backgroundJobRetentionMaxDays, ReportDays: backgroundJobRetentionMaxDays}
	if _, err := db.deleteExpiredBackgroundJobs(ctx, max, 1000, 0); err != nil {
		t.Fatalf("maximum retention: %v", err)
	}
	if !backgroundJobExists(t, ctx, db, jobID) {
		t.Fatal("job younger than the maximum retention was deleted")
	}
}
