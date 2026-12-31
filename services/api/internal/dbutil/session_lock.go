package dbutil

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrSessionLockNoConnection marks an error of TrySessionLock or
// AcquireSessionLock whose attempt got no connection from the pool, so no
// lock statement ran. A caller that reports this case apart from a failed
// lock statement tests for it with errors.Is. WaitSessionLock passes the
// marker on only while its limit has not passed.
var ErrSessionLockNoConnection = errors.New("no connection for the session lock")

// ErrSessionLockTimeout marks the error of a WaitSessionLock whose limit
// passed before it held the lock. A caller that goes on without the lock in
// this case tests for it with errors.Is. The wait also ends this way when
// every attempt hung, for example while the pool had no free connection.
var ErrSessionLockTimeout = errors.New("session lock wait timed out")

// sessionLockTimeoutError keeps the text of the timeout apart from the
// marker, so the message names the lock and the limit only.
type sessionLockTimeoutError struct {
	name  string
	limit time.Duration
}

func (e *sessionLockTimeoutError) Error() string {
	return fmt.Sprintf("%s lock not acquired within %s", e.name, e.limit)
}

func (e *sessionLockTimeoutError) Is(target error) bool {
	return target == ErrSessionLockTimeout
}

// SessionLock is a session-level advisory lock together with the pooled
// connection whose backend session holds it.
type SessionLock struct {
	conn   *pgxpool.Conn
	key    int64
	name   string
	once   sync.Once
	shared bool
	file   *int64
	// released is written inside once and read after it.
	released bool
}

// Conn returns the connection that holds the lock. The lock lives exactly as
// long as the session of this connection, so work that must not go on without
// the lock runs on it: when the session is lost, that work fails.
func (l *SessionLock) Conn() *pgxpool.Conn {
	return l.conn
}

// Held asks the server whether the session of the lock still holds it. Work
// that runs on other connections calls it before a step that must not happen
// without the lock: the lock ends with its session, and a lost session shows
// only when the connection is used. An error means the check itself failed,
// which includes a session that is gone.
//
// Held runs a statement on the connection of the lock, so it must not run
// at the same time as other work on Conn, and not after Unlock.
func (l *SessionLock) Held(ctx context.Context) (bool, error) {
	var held bool
	if err := l.conn.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM (`+heldSessionLocksSQL+`) h WHERE h.pid = pg_backend_pid() AND h.key = $1)`,
		l.key).Scan(&held); err != nil {
		return false, fmt.Errorf("check %s lock: %w", l.name, err)
	}
	return held, nil
}

// heldSessionLocksSQL lists the advisory locks with one 64-bit key that
// sessions hold in the current database, with the key and the process of
// each. The server keeps advisory locks apart per database, so a lock on the
// same key in another database of the server is not listed. pg_locks does
// not tell a session-level lock from one that ends with its transaction, and
// a shared lock is listed like an exclusive one.
const heldSessionLocksSQL = `
	SELECT (classid::bigint << 32) | objid::bigint AS key, pid
	FROM pg_locks
	WHERE locktype = 'advisory' AND granted AND objsubid = 1
	  AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`

// HeldSessionLockKeysSQL lists the keys of the advisory locks with one
// 64-bit key that sessions hold in the current database. A lock that ends
// with its transaction and a shared lock are listed as well, a lock in
// another database of the server is not. It serves a statement that tests a
// key it computes in SQL, for many rows at once:
// "<key> IN (" + HeldSessionLockKeysSQL + ")". Code that knows its keys calls
// AnySessionLockHeld.
const HeldSessionLockKeysSQL = `SELECT held.key FROM (` + heldSessionLocksSQL + `) held`

// sessionLockQuerier is the part of a connection or a pool that reads one
// row.
type sessionLockQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// AnySessionLockHeld reports whether any session holds an advisory lock on
// one of keys in the current database. It serves a process that reacts to
// the session lock of another, for example work that leaves the tables to a
// running import. A lock on the same key that ends with its transaction and
// a shared lock count as well.
func AnySessionLockHeld(ctx context.Context, db sessionLockQuerier, keys []int64) (bool, error) {
	var held bool
	if err := db.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM (`+heldSessionLocksSQL+`) h WHERE h.key = ANY($1))`,
		keys).Scan(&held); err != nil {
		return false, err
	}
	return held, nil
}

// TrySharedSessionLock guards work that may run concurrently until an
// exclusive session needs the same key. An optional file claim is exclusive
// and uses the same pooled connection.
func TrySharedSessionLock(ctx context.Context, pool *pgxpool.Pool, key int64, name string, file *int64) (*SessionLock, error) {
	lock, err := trySessionLock(ctx, pool, key, name, true)
	if lock == nil || file == nil {
		return lock, err
	}
	var acquired bool
	if err := lock.conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, *file).Scan(&acquired); err != nil {
		DestroyPooledConn(lock.conn)
		return nil, fmt.Errorf("file claim for %s: %w", name, err)
	}
	if !acquired {
		lock.Unlock()
		return nil, nil
	}
	lock.file = file
	return lock, nil
}

// Unlock releases the lock and returns the connection to the pool. When the
// release fails it closes the backend session, so the lock cannot leak into a
// reused connection. Only the first call has an effect.
//
// It reports whether the server confirmed the release. After false the lock
// ends with its session, which the server may notice a moment later; a caller
// that takes the same lock right away must be ready to wait for that. Every
// call returns the result of the first.
func (l *SessionLock) Unlock() bool {
	l.once.Do(func() {
		if l.conn.Conn().IsClosed() {
			// The lock ends with its session, which is closed or closing.
			l.conn.Release()
			return
		}
		unlockCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var unlocked bool
		if l.file != nil {
			if err := l.conn.QueryRow(unlockCtx, `SELECT pg_advisory_unlock($1)`, *l.file).Scan(&unlocked); err != nil || !unlocked {
				slog.Warn("file claim release failed, closing backend session", "lock", l.name)
				DestroyPooledConn(l.conn)
				return
			}
		}
		query := `SELECT pg_advisory_unlock($1)`
		if l.shared {
			query = `SELECT pg_advisory_unlock_shared($1)`
		}
		if err := l.conn.QueryRow(unlockCtx, query, l.key).Scan(&unlocked); err != nil || !unlocked {
			slog.Warn("advisory unlock failed; closing backend session", "lock", l.name, "unlocked", unlocked, "error", err)
			DestroyPooledConn(l.conn)
			return
		}
		l.conn.Release()
		l.released = true
	})
	return l.released
}

// TrySessionLock pins a pooled connection and tries the session-level
// advisory lock key on it. It returns nil without an error when another
// session holds the key. The caller must call Unlock on a returned lock.
func TrySessionLock(ctx context.Context, pool *pgxpool.Pool, key int64, name string) (*SessionLock, error) {
	return trySessionLock(ctx, pool, key, name, false)
}

func trySessionLock(ctx context.Context, pool *pgxpool.Pool, key int64, name string, shared bool) (*SessionLock, error) {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("%s lock: %w: %w", name, ErrSessionLockNoConnection, err)
	}
	var acquired bool
	query := `SELECT pg_try_advisory_lock($1)`
	if shared {
		query = `SELECT pg_try_advisory_lock_shared($1)`
	}
	if err := conn.QueryRow(ctx, query, key).Scan(&acquired); err != nil {
		// The server may have granted the lock although the answer is lost.
		DestroyPooledConn(conn)
		return nil, fmt.Errorf("pg_try_advisory_lock %s: %w", name, err)
	}
	if !acquired {
		conn.Release()
		return nil, nil
	}
	return &SessionLock{conn: conn, key: key, name: name, shared: shared}, nil
}

// AcquireSessionLock is TrySessionLock for a caller that waits in the
// database: its statement blocks until the lock is held or ctx ends. For a
// waiter that gives up, pgx cancels the statement and closes the session,
// which drops a lock the server granted in the meantime.
//
// The blocked statement keeps its snapshot for the whole wait, so this is
// for locks that are seldom held by another session. A caller that expects
// to wait uses WaitSessionLock.
func AcquireSessionLock(ctx context.Context, pool *pgxpool.Pool, key int64, name string) (*SessionLock, error) {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("%s lock: %w: %w", name, ErrSessionLockNoConnection, err)
	}
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, key); err != nil {
		// The session may still be waiting for the lock or hold it.
		DestroyPooledConn(conn)
		return nil, fmt.Errorf("pg_advisory_lock %s: %w", name, err)
	}
	return &SessionLock{conn: conn, key: key, name: name}, nil
}

// SessionLockWait paces WaitSessionLock.
type SessionLockWait struct {
	// Poll is the pause between two attempts.
	Poll time.Duration
	// LogEvery is the pause between two log lines about the wait.
	LogEvery time.Duration
	// Limit ends the wait with an error. It also bounds an attempt that
	// hangs, for example while the pool has no free connection.
	Limit time.Duration
}

// WaitSessionLock is TrySessionLock for work that must not be skipped: it
// tries again until the lock is free, ctx ends or wait.Limit has passed.
// After the limit its error carries ErrSessionLockTimeout.
//
// Between two attempts it holds no connection and runs no statement. A
// statement that blocks in pg_advisory_lock would keep its snapshot for the
// whole wait, and other sessions, such as an index build that waits for older
// snapshots to end, would have to wait for the waiting process in turn.
func WaitSessionLock(ctx context.Context, pool *pgxpool.Pool, key int64, name string, wait SessionLockWait) (*SessionLock, error) {
	return waitSessionLock(ctx, pool, key, name, wait, false)
}

// WaitSharedSessionLock is WaitSessionLock for work that may run next to
// other holders of the shared lock, but not next to an exclusive one.
func WaitSharedSessionLock(ctx context.Context, pool *pgxpool.Pool, key int64, name string, wait SessionLockWait) (*SessionLock, error) {
	return waitSessionLock(ctx, pool, key, name, wait, true)
}

func waitSessionLock(ctx context.Context, pool *pgxpool.Pool, key int64, name string, wait SessionLockWait, shared bool) (*SessionLock, error) {
	limited, cancel := context.WithTimeout(ctx, wait.Limit)
	defer cancel()
	gaveUp := func() error {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("wait for %s lock: %w", name, err)
		}
		return &sessionLockTimeoutError{name: name, limit: wait.Limit}
	}
	start := time.Now()
	var lastLog time.Time
	for {
		lock, err := trySessionLock(limited, pool, key, name, shared)
		if lock != nil {
			return lock, nil
		}
		if limited.Err() != nil {
			return nil, gaveUp()
		}
		if err != nil {
			return nil, err
		}
		if time.Since(lastLog) >= wait.LogEvery {
			slog.Info("waiting for an advisory lock that another session holds", "lock", name, "waited", time.Since(start).Round(time.Second))
			lastLog = time.Now()
		}
		select {
		case <-limited.Done():
			return nil, gaveUp()
		case <-time.After(wait.Poll):
		}
	}
}

// TrySessionLockWithin is TrySessionLock for a caller that gives the holder
// of the lock some time: it tries again for up to wait.Limit and returns nil
// without an error when another session still holds the key after that.
//
// The wait ends at its limit also when no attempt came through, for example
// while the pool had no free connection. One more attempt therefore follows
// it, bounded by ctx only: the caller does without the lock only after the
// server said that another session holds it. That session can be one the
// wait gave up at its limit while its attempt was still running.
func TrySessionLockWithin(ctx context.Context, pool *pgxpool.Pool, key int64, name string, wait SessionLockWait) (*SessionLock, error) {
	lock, err := WaitSessionLock(ctx, pool, key, name, wait)
	if errors.Is(err, ErrSessionLockTimeout) {
		return TrySessionLock(ctx, pool, key, name)
	}
	return lock, err
}

// DestroyPooledConn closes the backend session of conn and gives its slot
// back to the pool, so that session state such as an advisory lock cannot
// reach the next user of the connection.
func DestroyPooledConn(conn *pgxpool.Conn) {
	closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = conn.Conn().Close(closeCtx)
	conn.Release()
}
