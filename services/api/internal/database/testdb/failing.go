package testdb

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// FailQueries is a pgx tracer that lets every Query, QueryRow and Exec whose
// statement contains its text end with context.Canceled, while the context of
// the caller stays alive. Batches and copies are not affected.
type FailQueries string

func (text FailQueries) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !strings.Contains(data.SQL, string(text)) {
		return ctx
	}
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	return stopped
}

func (FailQueries) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// OpenFailing is Open with a pool on which the statements containing text fail
// (FailQueries). All others work.
func OpenFailing(t testing.TB, text string) *pgxpool.Pool {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(RequireSafeDSN(t))
	if err != nil {
		t.Fatalf("testdb.OpenFailing: %v", err)
	}
	cfg.ConnConfig.Tracer = FailQueries(text)
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatalf("testdb.OpenFailing: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// WaitAdvisoryLockFree fails the test unless the session-level advisory lock
// key is free within a few seconds. The server ends a closed session, and
// with it the locks of that session, a moment after the client closed it.
func WaitAdvisoryLockFree(t testing.TB, pool *pgxpool.Pool, key int64) {
	t.Helper()
	ctx := context.Background()
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("testdb.WaitAdvisoryLockFree: %v", err)
	}
	defer conn.Release()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var free bool
		if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, key).Scan(&free); err != nil {
			t.Fatalf("testdb.WaitAdvisoryLockFree: %v", err)
		}
		if free {
			var released bool
			if err := conn.QueryRow(ctx, `SELECT pg_advisory_unlock($1)`, key).Scan(&released); err != nil || !released {
				t.Fatalf("testdb.WaitAdvisoryLockFree: release = %t, %v", released, err)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("advisory lock %d is still held by another session", key)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// WaitAdvisoryLockWaiter fails the test unless a session waits for the
// advisory lock key within a few seconds, with a statement that blocks in
// the lock request. It tells a caller that waits for the lock from one that
// has not reached it yet.
func WaitAdvisoryLockWaiter(t testing.TB, pool *pgxpool.Pool, key int64) {
	t.Helper()
	ctx := context.Background()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		var waiting int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_locks
			WHERE locktype = 'advisory' AND NOT granted AND objsubid = 1
			  AND database = (SELECT oid FROM pg_database WHERE datname = current_database())
			  AND (classid::bigint << 32) | objid::bigint = $1`, key).Scan(&waiting); err != nil {
			t.Fatalf("testdb.WaitAdvisoryLockWaiter: %v", err)
		}
		if waiting > 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("no session waits for advisory lock %d", key)
		}
	}
}
