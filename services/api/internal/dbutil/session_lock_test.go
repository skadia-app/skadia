package dbutil_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/dbutil"
)

// A key no other code uses.
const testLockKey int64 = 0x64627574696c5f74

var quickWait = dbutil.SessionLockWait{Poll: 10 * time.Millisecond, LogEvery: time.Hour, Limit: time.Minute}

func tryLock(t *testing.T, pool *pgxpool.Pool) *dbutil.SessionLock {
	t.Helper()
	lock, err := dbutil.TrySessionLock(t.Context(), pool, testLockKey, "test")
	if err != nil {
		t.Fatal(err)
	}
	return lock
}

func TestTrySessionLock(t *testing.T) {
	pool := testdb.OpenOwn(t)
	lock := tryLock(t, pool)
	if lock == nil {
		t.Fatal("free lock not acquired")
	}
	var held int
	if err := lock.Conn().QueryRow(t.Context(),
		`SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND granted AND pid = pg_backend_pid()`).Scan(&held); err != nil || held != 1 {
		t.Fatalf("advisory locks of the locked connection = %d, %v; want 1", held, err)
	}
	if second := tryLock(t, pool); second != nil {
		second.Unlock()
		t.Fatal("lock acquired twice")
	}

	// Every call returns the result of the first.
	if first, second := lock.Unlock(), lock.Unlock(); !first || !second {
		t.Fatalf("Unlock of a held lock = %t, then %t; want true both times", first, second)
	}
	if got := pool.Stat().AcquiredConns(); got != 0 {
		t.Fatalf("connections still acquired after Unlock = %d", got)
	}
	again := tryLock(t, pool)
	if again == nil {
		t.Fatal("lock not free after Unlock")
	}
	again.Unlock()
}

// After a lock query that failed, nobody knows whether the session holds the
// lock. Its connection must not serve the next caller.
func TestTrySessionLockClosesTheSessionAfterAFailedQuery(t *testing.T) {
	cfg, err := pgxpool.ParseConfig(testdb.RequireSafeDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 1
	cfg.ConnConfig.Tracer = testdb.FailQueries("pg_try_advisory_lock")
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	backend := func() (pid int) {
		t.Helper()
		if err := pool.QueryRow(t.Context(), `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
			t.Fatal(err)
		}
		return pid
	}
	before := backend()
	lock, err := dbutil.TrySessionLock(t.Context(), pool, testLockKey, "test")
	if err == nil {
		if lock != nil {
			lock.Unlock()
		}
		t.Fatal("the failed lock query went unnoticed")
	}
	if errors.Is(err, dbutil.ErrSessionLockNoConnection) {
		t.Fatalf("a failed lock query is reported as a missing connection: %v", err)
	}
	if after := backend(); after == before {
		t.Fatal("the session of the failed lock query serves the next caller")
	}
}

// A caller that tells a missing connection from a failed lock statement
// relies on the marker error. The cause must stay visible next to it.
func TestSessionLockReportsAMissingConnection(t *testing.T) {
	pool := testdb.OpenOwn(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for name, take := range map[string]func(context.Context, *pgxpool.Pool, int64, string) (*dbutil.SessionLock, error){
		"TrySessionLock":     dbutil.TrySessionLock,
		"AcquireSessionLock": dbutil.AcquireSessionLock,
	} {
		_, err := take(ctx, pool, testLockKey, "test")
		if !errors.Is(err, dbutil.ErrSessionLockNoConnection) || !errors.Is(err, context.Canceled) {
			t.Fatalf("%s without a connection = %v, want the marker and context.Canceled", name, err)
		}
	}
	if got := pool.Stat().AcquiredConns(); got != 0 {
		t.Fatalf("connections still acquired = %d", got)
	}
}

// A release that the server does not confirm is reported, and the session
// that may still hold the lock does not go back to the pool.
func TestUnlockReportsAnUnconfirmedRelease(t *testing.T) {
	pool := testdb.OpenOwn(t)
	lock := tryLock(t, pool)
	if lock == nil {
		t.Fatal("free lock not acquired")
	}
	var pid int
	if err := lock.Conn().QueryRow(t.Context(),
		`SELECT pg_backend_pid() FROM pg_advisory_unlock($1)`, testLockKey).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	if first, second := lock.Unlock(), lock.Unlock(); first || second {
		t.Fatalf("Unlock = %t, then %t, although the session no longer held the lock", first, second)
	}
	// The server ends the closed session in the background.
	deadline := time.Now().Add(5 * time.Second)
	for {
		var alive bool
		if err := pool.QueryRow(t.Context(),
			`SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE pid = $1)`, pid).Scan(&alive); err != nil {
			t.Fatal(err)
		}
		// The pool gives the slot of a closed connection back in the background.
		if !alive && pool.Stat().AcquiredConns() == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("session of the unconfirmed release still open = %t, connections acquired = %d",
				alive, pool.Stat().AcquiredConns())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// failedUnlockTrace is a pgx tracer that lets the release statement of a
// lock fail and keeps what the context of that statement looked like.
type failedUnlockTrace struct {
	testdb.FailQueries
	seen, alive bool
	left        time.Duration
}

func (tr *failedUnlockTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, string(tr.FailQueries)) {
		tr.seen, tr.alive = true, ctx.Err() == nil
		if deadline, ok := ctx.Deadline(); ok {
			tr.left = time.Until(deadline)
		}
	}
	return tr.FailQueries.TraceQueryStart(ctx, conn, data)
}

// The release does not depend on the context of the caller, which may have
// ended, and it is bounded by a time limit of its own. When its statement
// fails, the session does not go back to the pool.
func TestUnlockAfterTheCallerGaveUp(t *testing.T) {
	cfg, err := pgxpool.ParseConfig(testdb.RequireSafeDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	tr := &failedUnlockTrace{FailQueries: "pg_advisory_unlock"}
	cfg.MaxConns = 1
	cfg.ConnConfig.Tracer = tr
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	lock, err := dbutil.TrySessionLock(ctx, pool, testLockKey, "test")
	if err != nil || lock == nil {
		t.Fatalf("free lock: acquired = %t, error = %v", lock != nil, err)
	}
	defer lock.Unlock()
	var before, after int
	if err := lock.Conn().QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	cancel()
	if lock.Unlock() {
		t.Fatal("Unlock reports a release whose statement failed")
	}
	if !tr.seen || !tr.alive || tr.left <= 0 || tr.left > 5*time.Second {
		t.Fatalf("release statement: ran = %t, context alive = %t, time left = %s, want a live context with at most 5s",
			tr.seen, tr.alive, tr.left)
	}
	if err := pool.QueryRow(t.Context(), `SELECT pg_backend_pid()`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after == before {
		t.Fatal("the session of the failed release serves the next caller")
	}
	testdb.WaitAdvisoryLockFree(t, testdb.OpenOwn(t), testLockKey)
}

// Held follows what the server lists for the session of the lock, not what
// the caller once got.
func TestSessionLockHeld(t *testing.T) {
	pool := testdb.OpenOwn(t)
	lock := tryLock(t, pool)
	if lock == nil {
		t.Fatal("free lock not acquired")
	}
	defer lock.Unlock()
	if held, err := lock.Held(t.Context()); err != nil || !held {
		t.Fatalf("held after the lock was taken = %v, %v; want true", held, err)
	}

	// A second lock of another session, on a key that hashing can yield as
	// well: a negative one.
	other, err := dbutil.TrySessionLock(t.Context(), pool, -testLockKey, "other")
	if err != nil || other == nil {
		t.Fatalf("second key: %v, %v", other, err)
	}
	defer other.Unlock()
	if held, err := other.Held(t.Context()); err != nil || !held {
		t.Fatalf("held for a negative key = %v, %v; want true", held, err)
	}

	// The session loses its lock and another session takes it over: the
	// key is held, but no longer by the session of the lock.
	if _, err := lock.Conn().Exec(t.Context(), `SELECT pg_advisory_unlock($1)`, testLockKey); err != nil {
		t.Fatal(err)
	}
	if held, err := lock.Held(t.Context()); err != nil || held {
		t.Fatalf("held after the session gave the lock up = %v, %v; want false", held, err)
	}
	successor := tryLock(t, pool)
	if successor == nil {
		t.Fatal("lock not free after the session gave it up")
	}
	defer successor.Unlock()
	if held, err := lock.Held(t.Context()); err != nil || held {
		t.Fatalf("held while another session holds the key = %v, %v; want false", held, err)
	}
	if held, err := successor.Held(t.Context()); err != nil || !held {
		t.Fatalf("held for the session that took the key over = %v, %v; want true", held, err)
	}

	var pid int
	if err := other.Conn().QueryRow(t.Context(), `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `SELECT pg_terminate_backend($1)`, pid); err != nil {
		t.Fatal(err)
	}
	if held, err := other.Held(t.Context()); err == nil || held {
		t.Fatalf("held after the session ended = %v, %v; want an error", held, err)
	}
	// The server reports the end of a session before it has released the
	// locks of that session, and the next test expects the key to be free.
	testdb.WaitAdvisoryLockFree(t, pool, -testLockKey)
}

// Advisory locks are kept apart per database: a lock on the same key in
// another database of the server is not a lock of this one.
func TestAnySessionLockHeld(t *testing.T) {
	pool := testdb.OpenOwn(t)
	keys := []int64{testLockKey, -testLockKey}
	anyHeld := func() bool {
		t.Helper()
		held, err := dbutil.AnySessionLockHeld(t.Context(), pool, keys)
		if err != nil {
			t.Fatal(err)
		}
		return held
	}
	if anyHeld() {
		t.Fatal("a key counts as held before any lock was taken")
	}

	// The maintenance database of a default server. All test databases of
	// the server share it, so another test run may hold the key there for a
	// moment.
	cfg, err := pgxpool.ParseConfig(testdb.RequireSafeDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.Database = "postgres"
	cfg.MaxConns = 1
	elsewhere, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(elsewhere.Close)
	foreign, err := dbutil.WaitSessionLock(t.Context(), elsewhere, testLockKey, "other database", quickWait)
	if err != nil {
		t.Fatalf("lock in the other database: %v", err)
	}
	defer foreign.Unlock()
	if anyHeld() {
		t.Fatal("a lock in another database counts as held")
	}

	own, err := dbutil.TrySessionLock(t.Context(), pool, -testLockKey, "own database")
	if err != nil || own == nil {
		t.Fatalf("lock in the own database: %v, %v", own, err)
	}
	defer own.Unlock()
	if !anyHeld() {
		t.Fatal("a lock of another session in the own database does not count as held")
	}
	if !own.Unlock() {
		t.Fatal("release not confirmed")
	}
	if anyHeld() {
		t.Fatal("a key counts as held after its release")
	}
}

// The list of held keys contains the key of another session's lock for as
// long as it is held.
func TestHeldSessionLockKeysSQL(t *testing.T) {
	pool := testdb.OpenOwn(t)
	listed := func(key int64) bool {
		t.Helper()
		var found bool
		if err := pool.QueryRow(t.Context(),
			`SELECT $1::bigint IN (`+dbutil.HeldSessionLockKeysSQL+`)`, key).Scan(&found); err != nil {
			t.Fatal(err)
		}
		return found
	}
	if listed(testLockKey) {
		t.Fatal("a key is listed before any lock was taken")
	}
	lock := tryLock(t, pool)
	if lock == nil {
		t.Fatal("free lock not acquired")
	}
	defer lock.Unlock()
	if !listed(testLockKey) {
		t.Fatal("the key of a held lock is not listed")
	}
	if listed(-testLockKey) {
		t.Fatal("a key that no session holds is listed")
	}
	if !lock.Unlock() {
		t.Fatal("release not confirmed")
	}
	if listed(testLockKey) {
		t.Fatal("a key is listed after its release")
	}
}

// The work that a lock protects runs on its connection, so it must fail as
// soon as the session is gone and the lock is free for others.
func TestSessionLockEndsWithItsSession(t *testing.T) {
	pool := testdb.OpenOwn(t)
	lock := tryLock(t, pool)
	if lock == nil {
		t.Fatal("free lock not acquired")
	}
	var pid int
	if err := lock.Conn().QueryRow(t.Context(), `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `SELECT pg_terminate_backend($1)`, pid); err != nil {
		t.Fatal(err)
	}

	next, err := dbutil.WaitSessionLock(t.Context(), pool, testLockKey, "test", quickWait)
	if err != nil {
		t.Fatalf("lock after its session ended: %v", err)
	}
	defer next.Unlock()
	if _, err := lock.Conn().Exec(t.Context(), `SELECT 1`); err == nil {
		t.Fatal("statement on the lost session succeeded")
	}
	if lock.Unlock() {
		t.Fatal("Unlock reported a release that the lost session could not confirm")
	}
	// The pool gives the slot of a closed connection back in the background.
	deadline := time.Now().Add(5 * time.Second)
	for pool.Stat().AcquiredConns() != 1 {
		if time.Now().After(deadline) {
			t.Fatalf("connections acquired = %d, want only the one of the next holder", pool.Stat().AcquiredConns())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestWaitSessionLock(t *testing.T) {
	pool := testdb.OpenOwn(t)
	holder := tryLock(t, pool)
	if holder == nil {
		t.Fatal("free lock not acquired")
	}
	defer holder.Unlock()

	limited := quickWait
	limited.Limit = 50 * time.Millisecond
	_, err := dbutil.WaitSessionLock(t.Context(), pool, testLockKey, "test", limited)
	if !errors.Is(err, dbutil.ErrSessionLockTimeout) || err.Error() != "test lock not acquired within 50ms" {
		t.Fatalf("wait at its limit: %v", err)
	}
	cancelled, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	_, err = dbutil.WaitSessionLock(cancelled, pool, testLockKey, "test", quickWait)
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, dbutil.ErrSessionLockTimeout) {
		t.Fatalf("wait with an ending context: %v", err)
	}

	type result struct {
		lock *dbutil.SessionLock
		err  error
	}
	started := make(chan struct{})
	done := make(chan result, 1)
	go func() {
		close(started)
		lock, err := dbutil.WaitSessionLock(context.WithoutCancel(t.Context()), pool, testLockKey, "test", quickWait)
		done <- result{lock, err}
	}()
	<-started
	// A waiting process must not sit in a statement: the server would list
	// it with a lock request that is not granted.
	for range 30 {
		var blocked int
		if err := pool.QueryRow(t.Context(),
			`SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND NOT granted AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`).Scan(&blocked); err != nil || blocked != 0 {
			t.Fatalf("sessions blocked on an advisory lock = %d, %v; want 0", blocked, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	select {
	case r := <-done:
		t.Fatalf("wait ended while the lock was held: %v", r.err)
	default:
	}
	holder.Unlock()
	select {
	case r := <-done:
		if r.err != nil {
			t.Fatalf("wait after the release: %v", r.err)
		}
		r.lock.Unlock()
	case <-time.After(30 * time.Second):
		t.Fatal("wait did not end after the release")
	}
}

// The limit must also end an attempt that cannot even get a connection.
func TestWaitSessionLockLimitBoundsAHangingAttempt(t *testing.T) {
	cfg, err := pgxpool.ParseConfig(testdb.RequireSafeDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	only, err := pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer only.Release()

	limited := quickWait
	limited.Limit = 100 * time.Millisecond
	if _, err := dbutil.WaitSessionLock(t.Context(), pool, testLockKey, "test", limited); !errors.Is(err, dbutil.ErrSessionLockTimeout) {
		t.Fatalf("wait without a free connection: %v, want it to end at the limit", err)
	}
}

// The lock is taken when it is free or gets free during the wait, also when
// the wait itself got no connection from the pool. The caller does without
// it only while another session keeps it.
func TestTrySessionLockWithin(t *testing.T) {
	ctx := t.Context()
	within := func(limit time.Duration) dbutil.SessionLockWait {
		return dbutil.SessionLockWait{Poll: 10 * time.Millisecond, LogEvery: time.Hour, Limit: limit}
	}
	// held requires that the caller got the lock and releases it when the
	// test ends, also a failed one: a pool does not close while a
	// connection is out.
	held := func(t *testing.T, lock *dbutil.SessionLock) {
		t.Helper()
		if lock == nil {
			t.Fatal("the caller goes on without the lock")
		}
		t.Cleanup(func() { lock.Unlock() })
		if ok, err := lock.Held(ctx); err != nil || !ok {
			t.Fatalf("lock held by its session = %v, %v; want true", ok, err)
		}
	}

	t.Run("free", func(t *testing.T) {
		pool := testdb.OpenOwn(t)
		lock, err := dbutil.TrySessionLockWithin(ctx, pool, testLockKey, "test", within(0))
		if err != nil {
			t.Fatal(err)
		}
		held(t, lock)
	})

	t.Run("released during the wait", func(t *testing.T) {
		pool := testdb.OpenOwn(t)
		holder := tryLock(t, pool)
		if holder == nil {
			t.Fatal("holder got no lock")
		}
		time.AfterFunc(200*time.Millisecond, func() { holder.Unlock() })
		lock, err := dbutil.TrySessionLockWithin(ctx, pool, testLockKey, "test", within(30*time.Second))
		if err != nil {
			t.Fatal(err)
		}
		held(t, lock)
	})

	t.Run("pool without a free connection during the wait", func(t *testing.T) {
		cfg, err := pgxpool.ParseConfig(testdb.RequireSafeDSN(t))
		if err != nil {
			t.Fatal(err)
		}
		cfg.MaxConns = 1
		pool, err := pgxpool.NewWithConfig(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		only, err := pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		// The connection comes back only after the wait has ended.
		time.AfterFunc(400*time.Millisecond, only.Release)
		lock, err := dbutil.TrySessionLockWithin(ctx, pool, testLockKey, "test", within(100*time.Millisecond))
		if err != nil {
			t.Fatal(err)
		}
		held(t, lock)
	})

	t.Run("kept by another session", func(t *testing.T) {
		pool := testdb.OpenOwn(t)
		holder := tryLock(t, pool)
		if holder == nil {
			t.Fatal("holder got no lock")
		}
		defer holder.Unlock()
		lock, err := dbutil.TrySessionLockWithin(ctx, pool, testLockKey, "test", within(100*time.Millisecond))
		if lock != nil {
			defer lock.Unlock()
		}
		if err != nil || lock != nil {
			t.Fatalf("lock while another session keeps it = %v, %v; want nil without an error", lock, err)
		}
	})
}
