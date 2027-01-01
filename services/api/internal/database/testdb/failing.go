package testdb

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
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

// FailStatement is a pgx tracer that lets one statement fail on the server,
// where FailQueries ends statements before they are sent. Before the first
// Query, QueryRow or Exec that Match accepts, it runs a failing statement on
// the same connection. In a transaction PostgreSQL then refuses the matched
// statement and every later one until a rollback, of the transaction or to a
// savepoint. Schemas, privileges and stored rows stay as they are. Batches
// and copies are not affected.
type FailStatement struct {
	Match func(sql string, args []any) bool

	mu        sync.Mutex
	reached   bool
	serverErr error
	txStatus  byte
}

func (f *FailStatement) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.reached || !f.Match(data.SQL, data.Args) {
		return ctx
	}
	f.reached = true
	// The low-level connection does not pass through the tracer again. Reading
	// the result to its end lets TxStatus show the state after the error.
	pg := conn.PgConn()
	_, f.serverErr = pg.Exec(ctx, "SELECT 1 / 0").ReadAll()
	f.txStatus = pg.TxStatus()
	return ctx
}

func (*FailStatement) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// Require fails the test unless a statement was matched and the server
// refused the injected statement in an open transaction.
func (f *FailStatement) Require(t testing.TB) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	var pgErr *pgconn.PgError
	if !f.reached || !errors.As(f.serverErr, &pgErr) || pgErr.Code != "22012" || f.txStatus != 'E' {
		t.Fatalf("testdb.FailStatement: reached=%v, transaction status %q, error %v; want a division by zero in an open transaction",
			f.reached, f.txStatus, f.serverErr)
	}
}

// LostCommit is a pgx tracer that lets the first commit after a statement
// containing After report an error, as if the connection broke at that moment.
// The server has saved the transaction by then, or undone it with Undo.
// Batches are not affected.
type LostCommit struct {
	After string
	Undo  bool

	mu   sync.Mutex
	conn *pgx.Conn
	lost bool
}

func (l *LostCommit) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.lost {
		return ctx
	}
	if strings.Contains(data.SQL, l.After) {
		l.conn = conn
	}
	if conn != l.conn || data.SQL != "commit" {
		return ctx
	}
	end := "commit"
	if l.Undo {
		end = "rollback"
	}
	// The low-level connection does not pass through the tracer again.
	_, err := conn.PgConn().Exec(ctx, end).ReadAll()
	l.lost = err == nil
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	return stopped
}

func (*LostCommit) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// Require fails the test unless a commit was lost.
func (l *LostCommit) Require(t testing.TB) {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.lost {
		t.Fatal("testdb.LostCommit: no commit was lost")
	}
}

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
