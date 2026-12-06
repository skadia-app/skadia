package database

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// ErrEmptyStreamReplacement is returned when a stream replacement would
// delete a stored stream without writing a new one.
var ErrEmptyStreamReplacement = errors.New("refusing to replace a stored stream with an empty stream")

// destroyPooledConn closes the underlying PostgreSQL session before returning
// the slot to pgxpool so a connection that might still hold a session-scoped
// advisory lock is never reused by another caller.
func destroyPooledConn(conn *pgxpool.Conn) {
	closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = conn.Conn().Close(closeCtx)
	conn.Release()
}

// setUnlimitedDecompressionTx raises TimescaleDB's per-DML-transaction
// decompression tuple limit to unlimited (0) for the current transaction so
// DELETE/UPDATE statements touching large compressed activity_streams chunks
// (including ON DELETE CASCADE from activities) do not hit the 100k default cap.
func setUnlimitedDecompressionTx(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `SET LOCAL timescaledb.max_tuples_decompressed_per_dml_transaction = 0`); err != nil {
		return fmt.Errorf("set timescaledb dml decompression limit: %w", err)
	}
	return nil
}

// AcquireActivityPostProcessLock takes a session-scoped PostgreSQL advisory
// lock that serializes the entire importer.PostProcess pipeline (clear,
// stage-1 enrichment, streams, track, heatmap, laps, sensors, events) for one
// activity.
//
// Global lock ordering invariant:
//
//	activity_postprocess:<id> (outer, session-scoped)
//	  -> activity_streams:<id> (inner, transaction-scoped)
//
// Callers MUST NOT acquire activity_postprocess:<id> while already holding
// activity_streams:<id>. The returned unlock function is idempotent and always
// releases the pinned pool connection.
func (db *DB) AcquireActivityPostProcessLock(ctx context.Context, activityID string) (func(), error) {
	conn, err := db.Pool.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("acquire connection for postprocess lock activity=%s: %w", activityID, err)
	}
	if _, err := conn.Exec(ctx,
		`SELECT pg_advisory_lock(hashtextextended('activity_postprocess:' || $1, 0))`,
		activityID); err != nil {
		if ctx.Err() != nil {
			// Context cancellation/timeout can race with Postgres granting the
			// session lock; destroy the backend session rather than returning a
			// potentially locked connection to pgxpool.
			destroyPooledConn(conn)
		} else {
			conn.Release()
		}
		return nil, fmt.Errorf("lock activity postprocess: %w", err)
	}
	var once sync.Once
	unlock := func() {
		once.Do(func() {
			unlockCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			var unlocked bool
			err := conn.QueryRow(unlockCtx,
				`SELECT pg_advisory_unlock(hashtextextended('activity_postprocess:' || $1, 0))`,
				activityID).Scan(&unlocked)
			if err != nil || !unlocked {
				slog.Warn("activity postprocess advisory unlock failed; closing backend session",
					"activity_id", activityID, "unlocked", unlocked, "error", err)
				destroyPooledConn(conn)
				return
			}
			conn.Release()
		})
	}
	return unlock, nil
}

// TryAcquireAdminStreamDedupLock attempts to take the non-blocking session-level
// advisory lock for admin stream deduplication. When acquired is true, the caller
// must invoke unlock() to release (or destroy on unlock failure) the pinned session.
func (db *DB) TryAcquireAdminStreamDedupLock(ctx context.Context) (func(), bool, error) {
	conn, err := db.Pool.Acquire(ctx)
	if err != nil {
		return nil, false, fmt.Errorf("acquire connection for admin stream dedup lock: %w", err)
	}
	var acquired bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, LockAdminStreamDedup).Scan(&acquired); err != nil {
		if ctx.Err() != nil {
			destroyPooledConn(conn)
		} else {
			conn.Release()
		}
		return nil, false, fmt.Errorf("pg_try_advisory_lock admin_stream_dedup: %w", err)
	}
	if !acquired {
		conn.Release()
		return nil, false, nil
	}
	var once sync.Once
	unlock := func() {
		once.Do(func() {
			unlockCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			var unlocked bool
			err := conn.QueryRow(unlockCtx, `SELECT pg_advisory_unlock($1)`, LockAdminStreamDedup).Scan(&unlocked)
			if err != nil || !unlocked {
				slog.Warn("admin stream dedup advisory unlock failed; closing backend session",
					"unlocked", unlocked, "error", err)
				destroyPooledConn(conn)
				return
			}
			conn.Release()
		})
	}
	return unlock, true, nil
}

// HasStreamPoints reports whether activity_streams currently stores at least
// one row for activityID.
func (db *DB) HasStreamPoints(ctx context.Context, activityID string) (bool, error) {
	var stored bool
	if err := db.Pool.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM activity_streams WHERE activity_id = $1)`,
		activityID).Scan(&stored); err != nil {
		return false, fmt.Errorf("check stored streams: %w", err)
	}
	return stored, nil
}

// LockActivityStreamsTx takes the transaction-scoped advisory lock that
// serializes in-place writers of one activity's stream (rewrites, speed
// smoothing, editor and merge updates). activity_streams has no unique key on
// (activity_id, time), so two concurrent rewrites would otherwise both insert
// their rows.
//
// Non-reentrancy invariant: callers holding this lock MUST NOT invoke any
// helper that opens a separate pool transaction and re-acquires the same lock
// (such as ReplaceStreams, RewriteStreams, UpdateStreamSpeeds, or
// DeleteStreamsLocked) for the same activityID, as doing so will self-deadlock.
func LockActivityStreamsTx(ctx context.Context, tx pgx.Tx, activityID string) error {
	if _, err := tx.Exec(ctx,
		`SELECT pg_advisory_xact_lock(hashtextextended('activity_streams:' || $1, 0))`,
		activityID); err != nil {
		return fmt.Errorf("lock activity streams: %w", err)
	}
	return nil
}

// WithActivityStreamsLock runs fn in a transaction that holds the activity's
// stream lock and commits when fn succeeds. Writers that change an existing
// activity's stream in place must use it (or LockActivityStreamsTx).
//
// Non-reentrancy invariant: fn MUST NOT call pool-transaction helpers that
// re-acquire activity_streams:<id> (e.g. ReplaceStreams, RewriteStreams,
// UpdateStreamSpeeds, DeleteStreamsLocked) on the same activityID.
func (db *DB) WithActivityStreamsLock(ctx context.Context, activityID string, fn func(tx pgx.Tx) error) error {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin stream transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := LockActivityStreamsTx(ctx, tx, activityID); err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit stream transaction: %w", err)
	}
	return nil
}

// DeleteStreamsLocked deletes all stored stream points for activityID inside a
// transaction holding the activity's stream lock, overriding the per-DML
// TimescaleDB decompression limit so large compressed activities can be removed
// cleanly.
func (db *DB) DeleteStreamsLocked(ctx context.Context, activityID string) error {
	return db.WithActivityStreamsLock(ctx, activityID, func(tx pgx.Tx) error {
		if err := setUnlimitedDecompressionTx(ctx, tx); err != nil {
			return err
		}
		return db.DeleteStreamsTx(ctx, tx, activityID)
	})
}

// ReplaceStreamsTx deletes the stored stream points of an activity and inserts
// streams within tx. The caller must hold the activity's stream lock. An empty
// streams slice is refused with ErrEmptyStreamReplacement when stream points
// are stored, so a parser that unexpectedly returns nothing cannot wipe them.
func (db *DB) ReplaceStreamsTx(ctx context.Context, tx pgx.Tx, activityID string, streams []model.StreamPoint) error {
	if len(streams) == 0 {
		var stored bool
		if err := tx.QueryRow(ctx,
			`SELECT EXISTS (SELECT 1 FROM activity_streams WHERE activity_id = $1)`,
			activityID).Scan(&stored); err != nil {
			return fmt.Errorf("check stored streams: %w", err)
		}
		if stored {
			return ErrEmptyStreamReplacement
		}
		return nil
	}
	if err := setUnlimitedDecompressionTx(ctx, tx); err != nil {
		return err
	}
	if err := db.DeleteStreamsTx(ctx, tx, activityID); err != nil {
		return err
	}
	if err := db.InsertStreamsTx(ctx, tx, activityID, streams); err != nil {
		return fmt.Errorf("insert streams: %w", err)
	}
	return nil
}

// ReplaceStreams replaces the stored stream points of an activity in one
// transaction under the activity's stream lock: concurrent rewrites of the
// same activity run one after the other, and a failure rolls back to the
// stored stream. DELETE and INSERT also work on compressed TimescaleDB
// chunks. See ReplaceStreamsTx for the empty-input rule.
func (db *DB) ReplaceStreams(ctx context.Context, activityID string, streams []model.StreamPoint) error {
	err := db.WithActivityStreamsLock(ctx, activityID, func(tx pgx.Tx) error {
		return db.ReplaceStreamsTx(ctx, tx, activityID, streams)
	})
	if err != nil {
		return fmt.Errorf("replace streams: %w", err)
	}
	return nil
}

// RewriteStreams reads an activity's stream points, lets mutate change them in
// place and writes them back, all in one transaction under the activity's
// stream lock, so no other locked writer can change the stream between the
// read and the write. mutate reports whether anything changed; nothing is
// written otherwise. mutate may run further queries on tx.
func (db *DB) RewriteStreams(ctx context.Context, activityID string,
	mutate func(tx pgx.Tx, streams []model.StreamPoint) (changed bool, err error)) error {
	return db.WithActivityStreamsLock(ctx, activityID, func(tx pgx.Tx) error {
		streams, err := db.GetStreamPointsTx(ctx, tx, activityID)
		if err != nil {
			return err
		}
		if len(streams) == 0 {
			return nil
		}
		changed, err := mutate(tx, streams)
		if err != nil || !changed {
			return err
		}
		return db.ReplaceStreamsTx(ctx, tx, activityID, streams)
	})
}
