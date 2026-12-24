package database

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// purgeAttempts counts the purge events of the account in the audit log.
func purgeAttempts(t *testing.T, pool *pgxpool.Pool, userID, event string) (n int) {
	t.Helper()
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM auth_audit_log
		WHERE event_type = $2 AND details->>'user_id' = $1`, userID, event).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// assertPurgeStopped checks what a canceled purge leaves behind: the claimed
// account, a job row in a final state and one failure in the audit log.
func assertPurgeStopped(t *testing.T, pool *pgxpool.Pool, userID string) {
	t.Helper()
	var claimed bool
	if err := pool.QueryRow(t.Context(), `SELECT purge_started_at IS NOT NULL FROM users WHERE id = $1`, userID).Scan(&claimed); err != nil || !claimed {
		t.Errorf("account of the canceled purge: claimed = %v, error %v", claimed, err)
	}
	var status, errText string
	var finished bool
	if err := pool.QueryRow(t.Context(), `SELECT status, COALESCE(error, ''), finished_at IS NOT NULL FROM background_jobs
		WHERE user_id = $1 AND job_type = 'gdpr_purge'`, userID).Scan(&status, &errText, &finished); err != nil {
		t.Fatal(err)
	}
	if status != "failed" || errText == "" || !finished {
		t.Errorf("job of the canceled purge: status %q, error %q, finished = %v; want a failed job with both", status, errText, finished)
	}
	if n := purgeAttempts(t, pool, userID, "gdpr_purge_failed"); n != 1 {
		t.Errorf("%d failures in the audit log, want 1", n)
	}
	if n := purgeAttempts(t, pool, userID, "gdpr_purge_completed"); n != 0 {
		t.Errorf("%d completed purges in the audit log, want 0", n)
	}
}

func userExists(t *testing.T, pool *pgxpool.Pool, userID string) (exists bool) {
	t.Helper()
	if err := pool.QueryRow(t.Context(), `SELECT EXISTS (SELECT FROM users WHERE id = $1)`, userID).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	return exists
}

// Canceling the run ends it with an error. It does not start the purge of the
// remaining accounts only to have each of them fail.
func TestPurgeDeletedUsersStopsWhenCanceled(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	accounts := map[string]bool{gdprResumeFixture(t, pool, true): true, gdprResumeFixture(t, pool, true): true}
	for id := range accounts {
		if _, err := pool.Exec(t.Context(), `UPDATE users SET deleted_at = now() - interval '31 days' WHERE id = $1`, id); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var first string
	err := db.PurgeDeletedUsers(ctx, func(_ context.Context, userID string) error {
		if accounts[userID] && first == "" {
			first = userID
			cancel()
		}
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled run = %v, want context.Canceled", err)
	}
	if first == "" {
		t.Fatal("the run purged none of the accounts")
	}
	assertPurgeStopped(t, pool, first)
	for id := range accounts {
		if id != first && purgeAttempts(t, pool, id, "gdpr_purge_started") != 0 {
			t.Error("the canceled run started the purge of another account")
		}
	}

	if err := db.PurgeDeletedUsers(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	for id := range accounts {
		if userExists(t, pool, id) {
			t.Error("the next run left an account")
		}
	}
}

// waitUntilBlocked returns once a statement that starts with query, or any
// statement if that is empty, waits for the session with the process ID holder.
func waitUntilBlocked(t *testing.T, pool *pgxpool.Pool, holder int32, query string) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		var waiting bool
		if err := pool.QueryRow(t.Context(), `SELECT EXISTS (SELECT FROM pg_stat_activity
			WHERE datname = current_database() AND $1 = ANY(pg_blocking_pids(pid)) AND starts_with(query, $2))`, holder, query).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			return
		}
	}
	t.Fatalf("no statement %q waits for the open transaction", query)
}

// cancelAfterCommit cancels once the transaction that ran a statement with the
// text sql has committed.
type cancelAfterCommit struct {
	sql    string
	cancel context.CancelFunc
	seen   bool
}

type tracedSQL struct{}

func (c *cancelAfterCommit) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, tracedSQL{}, data.SQL)
}

func (c *cancelAfterCommit) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	sql, _ := ctx.Value(tracedSQL{}).(string)
	c.seen = c.seen || strings.Contains(sql, c.sql)
	if c.seen && sql == "commit" {
		c.cancel()
	}
}

// Every delete of phase 1 succeeded when the purge is canceled. It must not
// reach the files of the account.
func TestDeleteUserDataCanceledBeforeFilesKeepsThem(t *testing.T) {
	pool := testdb.Open(t)
	id := gdprResumeFixture(t, pool, true)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	config := pool.Config()
	config.ConnConfig.Tracer = &cancelAfterCommit{
		sql: pgx.Identifier{HealthRegularTables[len(HealthRegularTables)-1]}.Sanitize(), cancel: cancel,
	}
	traced, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	defer traced.Close()
	if err := (&DB{Pool: traced}).DeleteUserData(ctx, id, func(context.Context, string) error {
		t.Error("the canceled purge reached the files")
		return nil
	}); err == nil {
		t.Error("the canceled purge reported success")
	}
	if ctx.Err() == nil {
		t.Fatal("phase 1 did not run its last delete")
	}
	assertPurgeStopped(t, pool, id)
}

// The purge is canceled while its last statement removes the account. Nothing
// of the transaction remains, and a later purge finishes the account.
func TestDeleteUserDataCanceledInFinalDelete(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	id := gdprResumeFixture(t, pool, true)
	activity := uuid.NewString()
	if _, err := pool.Exec(t.Context(), `INSERT INTO activities (id, user_id, started_at, sport_type)
		VALUES ($1, $2, '2026-05-01 08:00Z', 'cycling')`, activity, id); err != nil {
		t.Fatal(err)
	}

	// A lock on the activity holds up the cascade of the last statement.
	holder, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.WithoutCancel(t.Context())) //nolint:errcheck
	var holderPID int32
	if err := holder.QueryRow(t.Context(), `SELECT pg_backend_pid() FROM activities WHERE id = $1 FOR UPDATE`, activity).Scan(&holderPID); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- db.DeleteUserData(ctx, id, nil) }()
	waitUntilBlocked(t, pool, holderPID, "DELETE FROM users")
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled purge = %v, want context.Canceled", err)
	}
	assertPurgeStopped(t, pool, id)
	var activities int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM activities WHERE user_id = $1`, id).Scan(&activities); err != nil || activities != 1 {
		t.Fatalf("%d activities after the rollback, error %v; want 1", activities, err)
	}

	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := db.PurgeDeletedUsers(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	if userExists(t, pool, id) {
		t.Fatal("the next run did not finish the account")
	}
	if n := purgeAttempts(t, pool, id, "gdpr_purge_completed"); n != 1 {
		t.Errorf("%d completed purges in the audit log, want 1", n)
	}
}

// The answer to the final COMMIT can get lost. The purge has completed then, and
// neither its job row nor the audit log may say that it failed.
func TestRecordUserPurgeFailureKeepsCompletedPurge(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	for _, tt := range []struct {
		before, after string
		failures      int
	}{
		{"running", "failed", 1},
		{"completed", "completed", 0},
	} {
		userID, jobID := uuid.NewString(), uuid.NewString()
		t.Cleanup(func() {
			_, _ = pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE id = $1`, jobID)
		})
		if _, err := pool.Exec(t.Context(), `INSERT INTO background_jobs (id, job_type, user_id, status)
			VALUES ($1, 'gdpr_purge', $2, $3)`, jobID, userID, tt.before); err != nil {
			t.Fatal(err)
		}
		db.recordUserPurgeFailure(t.Context(), userID, jobID, "phase2_commit", "synthetic failure")
		if status, _ := gdprPurgeJobStatus(t, t.Context(), db, userID); status != tt.after {
			t.Errorf("a %s purge became %s, want %s", tt.before, status, tt.after)
		}
		if n := purgeAttempts(t, pool, userID, "gdpr_purge_failed"); n != tt.failures {
			t.Errorf("a %s purge has %d failures in the audit log, want %d", tt.before, n, tt.failures)
		}
	}
}

// The COMMIT of the purge can still be running when its cancellation is
// recorded. The record waits for it and then finds a completed purge.
func TestRecordUserPurgeFailureWaitsForRunningCommit(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	userID, jobID := uuid.NewString(), uuid.NewString()
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE id = $1`, jobID)
	})
	if _, err := pool.Exec(t.Context(), `INSERT INTO background_jobs (id, job_type, user_id, status)
		VALUES ($1, 'gdpr_purge', $2, 'running')`, jobID, userID); err != nil {
		t.Fatal(err)
	}
	purge, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer purge.Rollback(context.WithoutCancel(t.Context())) //nolint:errcheck
	var purgePID int32
	if err := purge.QueryRow(t.Context(), `UPDATE background_jobs SET status = 'completed', finished_at = NOW()
		WHERE id = $1 RETURNING pg_backend_pid()`, jobID).Scan(&purgePID); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		db.recordUserPurgeFailure(t.Context(), userID, jobID, "phase2_commit", "synthetic failure")
	}()
	waitUntilBlocked(t, pool, purgePID, "")
	if err := purge.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	<-done
	if status, _ := gdprPurgeJobStatus(t, t.Context(), db, userID); status != "completed" {
		t.Errorf("the completed purge became %s", status)
	}
	if n := purgeAttempts(t, pool, userID, "gdpr_purge_failed"); n != 0 {
		t.Errorf("%d failures in the audit log, want 0", n)
	}
}
