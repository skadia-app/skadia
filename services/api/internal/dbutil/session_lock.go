package dbutil

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrSessionLockNoConnection marks an error of TrySessionLock or
// AcquireSessionLock whose attempt got no connection from the pool, so no
// lock statement ran. A caller that reports this case apart from a failed
// lock statement tests for it with errors.Is. WaitSessionLock passes the
// marker on only while its limit has not passed.
var ErrSessionLockNoConnection = errors.New("no connection for the session lock")

// SessionLock is a session-level advisory lock together with the pooled
// connection whose backend session holds it.
type SessionLock struct {
	conn *pgxpool.Conn
	key  int64
	name string
	once sync.Once
	// released is written inside once and read after it.
	released bool
}

// Conn returns the connection that holds the lock. The lock lives exactly as
// long as the session of this connection, so work that must not go on without
// the lock runs on it: when the session is lost, that work fails.
func (l *SessionLock) Conn() *pgxpool.Conn {
	return l.conn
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
		if err := l.conn.QueryRow(unlockCtx, `SELECT pg_advisory_unlock($1)`, l.key).Scan(&unlocked); err != nil || !unlocked {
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
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("%s lock: %w: %w", name, ErrSessionLockNoConnection, err)
	}
	var acquired bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, key).Scan(&acquired); err != nil {
		// The server may have granted the lock although the answer is lost.
		DestroyPooledConn(conn)
		return nil, fmt.Errorf("pg_try_advisory_lock %s: %w", name, err)
	}
	if !acquired {
		conn.Release()
		return nil, nil
	}
	return &SessionLock{conn: conn, key: key, name: name}, nil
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
//
// Between two attempts it holds no connection and runs no statement. A
// statement that blocks in pg_advisory_lock would keep its snapshot for the
// whole wait, and other sessions, such as an index build that waits for older
// snapshots to end, would have to wait for the waiting process in turn.
func WaitSessionLock(ctx context.Context, pool *pgxpool.Pool, key int64, name string, wait SessionLockWait) (*SessionLock, error) {
	limited, cancel := context.WithTimeout(ctx, wait.Limit)
	defer cancel()
	gaveUp := func() error {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("wait for %s lock: %w", name, err)
		}
		return fmt.Errorf("%s lock not acquired within %s", name, wait.Limit)
	}
	start := time.Now()
	var lastLog time.Time
	for {
		lock, err := TrySessionLock(limited, pool, key, name)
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

// DestroyPooledConn closes the backend session of conn and gives its slot
// back to the pool, so that session state such as an advisory lock cannot
// reach the next user of the connection.
func DestroyPooledConn(conn *pgxpool.Conn) {
	closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = conn.Conn().Close(closeCtx)
	conn.Release()
}
