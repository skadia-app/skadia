package database

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

type postProcessKeyEntry struct {
	ch   chan struct{}
	refs int
}

type postProcessKeyedLocker struct {
	mu      sync.Mutex
	entries map[string]*postProcessKeyEntry
}

func newPostProcessKeyedLocker() *postProcessKeyedLocker {
	return &postProcessKeyedLocker{entries: make(map[string]*postProcessKeyEntry)}
}

func (l *postProcessKeyedLocker) lock(ctx context.Context, key string) (func(), error) {
	l.mu.Lock()
	entry, ok := l.entries[key]
	if !ok {
		entry = &postProcessKeyEntry{ch: make(chan struct{}, 1)}
		l.entries[key] = entry
	}
	entry.refs++
	l.mu.Unlock()

	select {
	case entry.ch <- struct{}{}:
		var once sync.Once
		return func() {
			once.Do(func() {
				<-entry.ch
				l.mu.Lock()
				entry.refs--
				if entry.refs == 0 {
					delete(l.entries, key)
				}
				l.mu.Unlock()
			})
		}, nil
	case <-ctx.Done():
		l.mu.Lock()
		entry.refs--
		if entry.refs == 0 {
			delete(l.entries, key)
		}
		l.mu.Unlock()
		return nil, ctx.Err()
	}
}

var postProcessLocalLocker = newPostProcessKeyedLocker()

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

// forceCustomPlanTx makes every statement of tx plan with its actual parameter
// values, including the internal statements PostgreSQL runs for ON DELETE
// CASCADE foreign keys. Every transaction that deletes activities or users
// (both cascade into activity_streams, users also into
// health_monitoring_samples) or runs DML on those tables must call it, or
// ConfigureStreamUpdateTx / configureAccountPurgeTx which include it;
// TestCompressedTableDMLGuard enforces this.
//
// PostgreSQL may move a prepared statement to a generic plan after five
// executions on one connection. Application statements are prepared per
// pooled connection, and the cascade from activities to activity_streams is
// a cached internal statement per chunk. With a generic plan the segmentby
// value (activity_id, user_id) is unknown at planning time, so TimescaleDB
// cannot restrict DML on compressed chunks to that segment: it decompresses
// the compressed chunks the statement reaches, nearly all of them, instead
// of deleting the target's compressed batches directly. With custom plans a
// delete removes the compressed batches without decompressing anything (this
// relies on timescaledb.enable_compressed_direct_batch_delete, on by default)
// and an update decompresses only the batches of the activity it changes.
func forceCustomPlanTx(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `SET LOCAL plan_cache_mode = force_custom_plan`); err != nil {
		return fmt.Errorf("set plan cache mode: %w", err)
	}
	return nil
}

// liftDecompressionLimitTx lifts TimescaleDB's per-transaction limit on
// decompressed rows (default 100000) for tx. Only combine it with
// forceCustomPlanTx, which keeps the decompression bounded to the target.
func liftDecompressionLimitTx(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `SET LOCAL timescaledb.max_tuples_decompressed_per_dml_transaction = 0`); err != nil {
		return fmt.Errorf("set timescaledb dml decompression limit: %w", err)
	}
	return nil
}

// ConfigureStreamUpdateTx configures tx for UPDATE statements that change one
// activity's rows in activity_streams. It forces custom plans (see
// forceCustomPlanTx) and lifts TimescaleDB's per-transaction decompression
// limit: an UPDATE has to decompress the activity's compressed batches, and a
// long recording can exceed the default limit of 100000 rows. With custom
// plans the decompression stays bounded to the updated activity.
//
// Deletes of single activities and stream replacements do not lift the
// limit: with custom plans they remove whole compressed batches without
// decompressing them, so they keep the default limit as a guard against
// runaway decompression.
func ConfigureStreamUpdateTx(ctx context.Context, tx pgx.Tx) error {
	if err := forceCustomPlanTx(ctx, tx); err != nil {
		return err
	}
	return liftDecompressionLimitTx(ctx, tx)
}

// configureAccountPurgeTx configures a transaction of the account purge. It
// forces custom plans and, unlike activity deletes, also lifts the
// decompression limit: erasure must complete even if direct compressed-batch
// deletes are unavailable, and custom plans keep any decompression bounded
// to the purged user's batches.
func configureAccountPurgeTx(ctx context.Context, tx pgx.Tx) error {
	if err := forceCustomPlanTx(ctx, tx); err != nil {
		return err
	}
	return liftDecompressionLimitTx(ctx, tx)
}

// AcquireActivityPostProcessLock takes a session-scoped PostgreSQL advisory
// lock that serializes destructive or multi-table per-activity pipelines
// (importer PostProcess, recompute, fusion post-commit cleanup, RevertFusion,
// DeleteActivity, and UngroupActivities) for one activity.
//
// Waiting callers serialize in-process first (consuming zero DB connections)
// and poll pg_try_advisory_lock with short jittered backoff for cross-replica
// contention, releasing the pooled connection between attempts so blocked
// waiters can never starve db.Pool. Only the active lock holder pins one
// connection.
//
// Global lock ordering invariant:
//
//	activity_postprocess:<id> (outer, session-scoped; if acquiring multiple,
//	    acquire strictly in ascending activityID order)
//	  -> fusion:<userID> (inner, non-blocking pg_try_advisory_xact_lock)
//	  -> activity_streams:<id> (inner, transaction-scoped)
//	  -> best_effort:<userID> (inner, non-blocking pg_try_advisory_lock)
//	  -> liftAdvisoryLockKey(<id>) (inner, bounded pg_try_advisory_lock)
//
// Callers MUST NOT acquire activity_postprocess:<id> while already holding
// activity_streams:<id> or fusion:<userID>. The returned unlock function is
// idempotent and always releases both the PostgreSQL session lock and the
// in-process lock.
func (db *DB) AcquireActivityPostProcessLock(ctx context.Context, activityID string) (func(), error) {
	unlockLocal, err := postProcessLocalLocker.lock(ctx, activityID)
	if err != nil {
		return nil, fmt.Errorf("lock activity postprocess (local) activity=%s: %w", activityID, err)
	}

	backoff := 10 * time.Millisecond
	const maxBackoff = 100 * time.Millisecond

	for {
		if err := ctx.Err(); err != nil {
			unlockLocal()
			return nil, fmt.Errorf("lock activity postprocess activity=%s: %w", activityID, err)
		}

		conn, err := db.Pool.Acquire(ctx)
		if err != nil {
			unlockLocal()
			return nil, fmt.Errorf("acquire connection for postprocess lock activity=%s: %w", activityID, err)
		}

		var acquired bool
		err = conn.QueryRow(ctx,
			`SELECT pg_try_advisory_lock(hashtextextended('activity_postprocess:' || $1, 0))`,
			activityID,
		).Scan(&acquired)
		if err != nil {
			if ctx.Err() != nil {
				// Context cancellation/timeout can race with Postgres granting the
				// session lock; destroy the backend session rather than returning a
				// potentially locked connection to pgxpool.
				destroyPooledConn(conn)
			} else {
				conn.Release()
			}
			unlockLocal()
			return nil, fmt.Errorf("lock activity postprocess: %w", err)
		}
		if acquired {
			var once sync.Once
			unlock := func() {
				once.Do(func() {
					defer unlockLocal()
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

		// Release the connection before backing off so waiting for another
		// replica's lock never pins a pgxpool slot.
		conn.Release()

		jitter := time.Duration(rand.Int64N(int64(backoff/2) + 1))
		timer := time.NewTimer(backoff + jitter)
		select {
		case <-ctx.Done():
			timer.Stop()
			unlockLocal()
			return nil, fmt.Errorf("lock activity postprocess activity=%s: %w", activityID, ctx.Err())
		case <-timer.C:
		}
		backoff *= 2
		if backoff > maxBackoff {
			backoff = maxBackoff
		}
	}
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
	return hasStreamPoints(ctx, db.Pool, activityID)
}

// hasStreamPoints is HasStreamPoints on q, bounded by the stored stream time
// range when that is valid (loadActivityStreamRows; a valid empty range
// answers false without a statement).
func hasStreamPoints(ctx context.Context, q Querier, activityID string) (bool, error) {
	var stored bool
	if err := loadActivityStreamRows(ctx, q, activityID,
		`SELECT EXISTS (SELECT 1 FROM activity_streams WHERE activity_id = $1`, `)`,
		nil, nil, func() { stored = false },
		func(rows pgx.Rows) error { return rows.Scan(&stored) }); err != nil {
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
// transaction holding the activity's stream lock. Custom plans let the delete
// remove the activity's compressed batches directly (see forceCustomPlanTx).
func (db *DB) DeleteStreamsLocked(ctx context.Context, activityID string) error {
	return db.WithActivityStreamsLock(ctx, activityID, func(tx pgx.Tx) error {
		if err := forceCustomPlanTx(ctx, tx); err != nil {
			return err
		}
		return db.DeleteStreamsTx(ctx, tx, activityID)
	})
}

// ReplaceStreamsTx deletes the stored stream points of an activity and inserts
// streams within tx. The caller must hold the activity's stream lock. An empty
// streams slice is refused with ErrEmptyStreamReplacement when stream points
// are stored, so a parser that unexpectedly returns nothing cannot wipe them.
// The delete and the insert each bump streams_rev, so a replacement counts as
// two revisions; only change detection matters, not the exact count.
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
	if err := forceCustomPlanTx(ctx, tx); err != nil {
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

// bumpStreamsRevTx increments activities.streams_rev, the per-activity counter
// that invalidates results derived from the stored stream. Every writer that
// changes activity_streams rows calls it in the same transaction as the write
// (bump where rows change, not when the stream lock is taken: taking the lock
// alone, e.g. a track rebuild, leaves the stream untouched). A missing
// activity is a no-op.
func bumpStreamsRevTx(ctx context.Context, q Querier, activityID string) error {
	if _, err := q.Exec(ctx,
		`UPDATE activities SET streams_rev = streams_rev + 1 WHERE id = $1`,
		activityID); err != nil {
		return fmt.Errorf("bump streams_rev: %w", err)
	}
	return nil
}

// BumpStreamsRevTx is bumpStreamsRevTx for writers outside this package that
// change activity_streams rows directly.
func BumpStreamsRevTx(ctx context.Context, q Querier, activityID string) error {
	return bumpStreamsRevTx(ctx, q, activityID)
}
