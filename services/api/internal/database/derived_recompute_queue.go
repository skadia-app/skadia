package database

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
)

// derivedRecomputeMaxAttempts is the number of failed runs after which a
// queue row is dropped (and the last error logged).
const derivedRecomputeMaxAttempts = 3

// DerivedRecomputeItem is a claimed queue row. RequestedAt identifies the
// request: FinishDerivedRecompute acts only on a row that was not
// re-enqueued since the claim.
type DerivedRecomputeItem struct {
	ActivityID  string
	RequestedAt time.Time
	Bulk        bool
	Attempts    int
}

// enqueueDerivedRecomputeTx marks the activity for the stream-only
// recompute in tx. A re-enqueue bumps requested_at (a running worker then
// keeps the row), resets the attempts and AND-merges bulk: a request from a
// single change wins over a batch run.
func enqueueDerivedRecomputeTx(ctx context.Context, tx pgx.Tx, activityID, userID string, bulk bool) error {
	if _, err := tx.Exec(ctx, `
		INSERT INTO activity_derived_recompute_queue (activity_id, user_id, bulk)
		VALUES ($1, $2, $3)
		ON CONFLICT (activity_id) DO UPDATE
		SET requested_at = now(),
		    bulk = activity_derived_recompute_queue.bulk AND EXCLUDED.bulk,
		    attempts = 0,
		    last_error = NULL
	`, activityID, userID, bulk); err != nil {
		return fmt.Errorf("enqueue derived recompute: %w", err)
	}
	return nil
}

// derivedRecomputeQuerier is implemented by *pgxpool.Pool and pgx.Tx.
type derivedRecomputeQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// ClaimDerivedRecompute returns up to limit queued activities of the user,
// non-bulk requests first, then the oldest. Rows locked by a concurrent
// claim are skipped. The claim holds no lease of its own: the rows of a
// user are drained only by that user's single running stream_recompute
// lease job, which owns them while it holds its lease.
func (db *DB) ClaimDerivedRecompute(ctx context.Context, userID string, limit int) ([]DerivedRecomputeItem, error) {
	return claimDerivedRecompute(ctx, db.Pool, userID, limit)
}

func claimDerivedRecompute(ctx context.Context, q derivedRecomputeQuerier, userID string, limit int) ([]DerivedRecomputeItem, error) {
	if limit <= 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `
		SELECT activity_id::text, requested_at, bulk, attempts
		FROM activity_derived_recompute_queue
		WHERE user_id = $1
		ORDER BY bulk, requested_at, activity_id
		LIMIT $2
		FOR UPDATE SKIP LOCKED
	`, userID, limit)
	if err != nil {
		return nil, fmt.Errorf("claim derived recompute: %w", err)
	}
	items, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (DerivedRecomputeItem, error) {
		var it DerivedRecomputeItem
		err := r.Scan(&it.ActivityID, &it.RequestedAt, &it.Bulk, &it.Attempts)
		return it, err
	})
	if err != nil {
		return nil, fmt.Errorf("claim derived recompute: %w", err)
	}
	return items, nil
}

// FinishDerivedRecompute records the outcome of one claimed item. errText
// "" (success) deletes the row; otherwise the attempts are counted and
// errText stored, and the row is deleted after
// derivedRecomputeMaxAttempts failures. Both act only while requested_at
// still equals the claimed value: a re-enqueue during the run keeps the
// row (with fresh attempts) for the next run.
func (db *DB) FinishDerivedRecompute(ctx context.Context, item DerivedRecomputeItem, errText string) error {
	if errText == "" {
		if _, err := db.Pool.Exec(ctx, `
			DELETE FROM activity_derived_recompute_queue
			WHERE activity_id = $1 AND requested_at = $2
		`, item.ActivityID, item.RequestedAt); err != nil {
			return fmt.Errorf("finish derived recompute: %w", err)
		}
		return nil
	}
	var attempts int
	err := db.Pool.QueryRow(ctx, `
		UPDATE activity_derived_recompute_queue
		SET attempts = attempts + 1, last_error = $3
		WHERE activity_id = $1 AND requested_at = $2
		RETURNING attempts
	`, item.ActivityID, item.RequestedAt, errText).Scan(&attempts)
	if errors.Is(err, pgx.ErrNoRows) {
		// Re-enqueued (or the activity deleted) meanwhile.
		return nil
	}
	if err != nil {
		return fmt.Errorf("finish derived recompute: record failure: %w", err)
	}
	if attempts < derivedRecomputeMaxAttempts {
		return nil
	}
	// The same guard: a re-enqueue between the two statements resets the
	// attempts and keeps the row.
	tag, err := db.Pool.Exec(ctx, `
		DELETE FROM activity_derived_recompute_queue
		WHERE activity_id = $1 AND requested_at = $2 AND attempts >= $3
	`, item.ActivityID, item.RequestedAt, derivedRecomputeMaxAttempts)
	if err != nil {
		return fmt.Errorf("finish derived recompute: drop failed row: %w", err)
	}
	if tag.RowsAffected() > 0 {
		slog.Error("derived recompute failed permanently; dropped from the queue",
			"activity_id", item.ActivityID, "attempts", attempts, "error", errText)
	}
	return nil
}

// CountDerivedRecompute returns the number of queued activities of the
// user.
func (db *DB) CountDerivedRecompute(ctx context.Context, userID string) (int64, error) {
	var n int64
	if err := db.Pool.QueryRow(ctx,
		`SELECT count(*) FROM activity_derived_recompute_queue WHERE user_id = $1`, userID).Scan(&n); err != nil {
		return 0, fmt.Errorf("count derived recompute: %w", err)
	}
	return n, nil
}

// UsersWithPendingDerivedRecompute returns the users with queued
// activities and no running job of jobType (the sweep that restores a job
// lost by a crash or a complete-vs-enqueue race).
func (db *DB) UsersWithPendingDerivedRecompute(ctx context.Context, jobType string) ([]string, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT DISTINCT q.user_id::text
		FROM activity_derived_recompute_queue q
		WHERE NOT EXISTS (
			SELECT 1 FROM background_jobs j
			WHERE j.user_id = q.user_id::text
			  AND j.job_type = $1
			  AND j.status = 'running'
		)
		ORDER BY 1
	`, jobType)
	if err != nil {
		return nil, fmt.Errorf("users with pending derived recompute: %w", err)
	}
	users, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("users with pending derived recompute: %w", err)
	}
	return users, nil
}
