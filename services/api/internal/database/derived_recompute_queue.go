package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
)

// derivedRecomputeMaxAttempts is the number of failed runs after which a
// queue row is dropped (and the last error logged).
const derivedRecomputeMaxAttempts = 3

// DerivedRecomputeItem is a claimed queue row. RequestedAt identifies the
// request: FinishDerivedRecompute and RecheckQueuedTotals act only on a row
// that was not re-enqueued since the claim.
type DerivedRecomputeItem struct {
	ActivityID  string
	RequestedAt time.Time
	Bulk        bool
	Attempts    int
	// RecheckTotals: re-evaluate the governed totals first
	// (RecheckQueuedTotals); a check input of the activity changed.
	RecheckTotals bool
	// RecomputeDerived: recompute the results derived from the effective
	// stream.
	RecomputeDerived bool
}

// enqueueDerivedRecomputeTx marks the activity for the stream-only
// recompute in tx. A re-enqueue bumps requested_at (a running worker then
// keeps the row), resets the attempts, keeps a pending re-check and
// AND-merges bulk: a request from a single change wins over a batch run.
// requested_at is the statement's clock time (clock_timestamp), not the
// transaction start: a re-enqueue in a transaction that began before the
// previous request committed still gets a later, distinct value, so it
// supersedes a claimed row and sorts after it.
func enqueueDerivedRecomputeTx(ctx context.Context, tx pgx.Tx, activityID, userID string, bulk bool) error {
	n, err := enqueueDerivedRecomputeOfTx(ctx, tx, bulk,
		`SELECT id FROM activities WHERE id = $1 AND user_id = $2`, activityID, userID)
	if err == nil && n == 0 {
		return fmt.Errorf("enqueue derived recompute: %w", ErrNotFound)
	}
	return err
}

// QueueDerivedRecompute marks the activities ids of the user for the
// stream-only recompute as part of a batch run.
func (db *DB) QueueDerivedRecompute(ctx context.Context, userID string, ids []string) error {
	return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		_, err := enqueueDerivedRecomputeOfTx(ctx, tx, true,
			`SELECT id FROM activities WHERE id = ANY($1::uuid[]) AND user_id = $2`, ids, userID)
		return err
	})
}

// enqueueDerivedRecomputeOfTx is enqueueDerivedRecomputeTx for the activities
// whose ids the query sel returns (sel takes args), and returns their number.
// It locks the activity rows like enqueueValueRecheckTx.
func enqueueDerivedRecomputeOfTx(ctx context.Context, tx pgx.Tx, bulk bool, sel string, args ...any) (int64, error) {
	tag, err := tx.Exec(ctx, `
		INSERT INTO activity_derived_recompute_queue AS q
		       (activity_id, user_id, bulk, recompute_derived, requested_at)
		SELECT a.id, a.user_id, `+strconv.FormatBool(bulk)+`, true, clock_timestamp()
		  FROM activities a
		 WHERE a.id IN (`+sel+`)
		 ORDER BY a.id
		   FOR KEY SHARE OF a
		ON CONFLICT (activity_id) DO UPDATE
		SET requested_at = clock_timestamp(),
		    bulk = q.bulk AND EXCLUDED.bulk,
		    attempts = 0,
		    last_error = NULL,
		    recompute_derived = true
	`, args...)
	if err != nil {
		return 0, fmt.Errorf("enqueue derived recompute: %w", err)
	}
	return tag.RowsAffected(), nil
}

// ClaimDerivedRecompute returns up to limit queued activities of the user,
// non-bulk requests first, then the oldest, leaving out the activities in
// skip (a run passes the rows that already failed in it, so a failing row
// is retried by the next run instead of at once). Rows locked by a
// concurrent claim are skipped. The claim holds no lease of its own: the
// rows of a user are drained only by that user's single running
// stream_recompute lease job, which owns them while it holds its lease.
func (db *DB) ClaimDerivedRecompute(ctx context.Context, userID string, limit int, skip []string) ([]DerivedRecomputeItem, error) {
	return claimDerivedRecompute(ctx, db.Pool, userID, limit, skip)
}

func claimDerivedRecompute(ctx context.Context, q Querier, userID string, limit int, skip []string) ([]DerivedRecomputeItem, error) {
	if limit <= 0 {
		return nil, nil
	}
	if skip == nil {
		skip = []string{}
	}
	rows, err := q.Query(ctx, `
		SELECT activity_id::text, requested_at, bulk, attempts, recheck_totals, recompute_derived
		FROM activity_derived_recompute_queue
		WHERE user_id = $1
		  AND NOT (activity_id = ANY($3::uuid[]))
		ORDER BY bulk, requested_at, activity_id
		LIMIT $2
		FOR UPDATE SKIP LOCKED
	`, userID, limit, skip)
	if err != nil {
		return nil, fmt.Errorf("claim derived recompute: %w", err)
	}
	items, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (DerivedRecomputeItem, error) {
		var it DerivedRecomputeItem
		err := r.Scan(&it.ActivityID, &it.RequestedAt, &it.Bulk, &it.Attempts, &it.RecheckTotals, &it.RecomputeDerived)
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
// derivedRecomputeMaxAttempts failures (dropped = true). Both act only
// while requested_at still equals the claimed value: a re-enqueue during
// the run keeps the row (with fresh attempts) for the next run.
func (db *DB) FinishDerivedRecompute(ctx context.Context, item DerivedRecomputeItem, errText string) (dropped bool, err error) {
	if errText == "" {
		if _, err := db.Pool.Exec(ctx, `
			DELETE FROM activity_derived_recompute_queue
			WHERE activity_id = $1 AND requested_at = $2
		`, item.ActivityID, item.RequestedAt); err != nil {
			return false, fmt.Errorf("finish derived recompute: %w", err)
		}
		return false, nil
	}
	var attempts int
	err = db.Pool.QueryRow(ctx, `
		UPDATE activity_derived_recompute_queue
		SET attempts = attempts + 1, last_error = $3
		WHERE activity_id = $1 AND requested_at = $2
		RETURNING attempts
	`, item.ActivityID, item.RequestedAt, errText).Scan(&attempts)
	if errors.Is(err, pgx.ErrNoRows) {
		// Re-enqueued (or the activity deleted) meanwhile.
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("finish derived recompute: record failure: %w", err)
	}
	if attempts < derivedRecomputeMaxAttempts {
		return false, nil
	}
	// The same guard: a re-enqueue between the two statements resets the
	// attempts and keeps the row.
	tag, err := db.Pool.Exec(ctx, `
		DELETE FROM activity_derived_recompute_queue
		WHERE activity_id = $1 AND requested_at = $2 AND attempts >= $3
	`, item.ActivityID, item.RequestedAt, derivedRecomputeMaxAttempts)
	if err != nil {
		return false, fmt.Errorf("finish derived recompute: drop failed row: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return false, nil
	}
	slog.Error("derived recompute failed permanently; dropped from the queue",
		"activity_id", item.ActivityID, "attempts", attempts, "error", errText)
	return true, nil
}

// DropDerivedRecompute deletes the user's queue row of the activity after
// the workers processing it died repeatedly (LeaseJob.Crashed), whatever
// its attempts and request time, and logs errText. found is false when
// there is no such row; bulk is the row's bulk flag.
func (db *DB) DropDerivedRecompute(ctx context.Context, userID, activityID, errText string) (found, bulk bool, err error) {
	err = db.Pool.QueryRow(ctx, `
		DELETE FROM activity_derived_recompute_queue
		WHERE activity_id = $1::uuid AND user_id = $2
		RETURNING bulk
	`, activityID, userID).Scan(&bulk)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, fmt.Errorf("drop derived recompute: %w", err)
	}
	slog.Error("derived recompute failed permanently; dropped from the queue",
		"activity_id", activityID, "error", errText)
	return true, bulk, nil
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
	users, err := db.usersWithoutRunningJob(ctx, "activity_derived_recompute_queue", "true", jobType)
	if err != nil {
		return nil, fmt.Errorf("users with pending derived recompute: %w", err)
	}
	return users, nil
}

// usersWithoutRunningJob returns, in order, the distinct users with a row
// of the queue table that matches pending (a condition on the row q) and no
// running job of jobType.
func (db *DB) usersWithoutRunningJob(ctx context.Context, table, pending, jobType string) ([]string, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT DISTINCT q.user_id::text
		FROM `+table+` q
		WHERE (`+pending+`)
		  AND NOT EXISTS (
			SELECT 1 FROM background_jobs j
			WHERE j.user_id = q.user_id::text
			  AND j.job_type = $1
			  AND j.status = 'running'
		)
		ORDER BY 1
	`, jobType)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// startUserJobs calls insert for every user, in order, and returns how many
// jobs it started (the sweep that restores a job lost by a crash or a
// complete-vs-enqueue race). Concurrent sweeps of several processes are
// safe: the unique running-job index lets one insert win.
func startUserJobs(users []string, insert func(userID string) (bool, error)) (int, error) {
	n := 0
	for _, u := range users {
		started, err := insert(u)
		if err != nil {
			return n, err
		}
		if started {
			n++
		}
	}
	return n, nil
}

// StreamRecomputeJobParams are the run_params of a stream_recompute lease
// job.
type StreamRecomputeJobParams struct {
	// UserID must equal the job's user.
	UserID string `json:"user_id"`
}

// SetDerivedRecomputeWake installs the function that wakes this process's
// lease job runner after a stream_recompute job was enqueued (nil removes
// it). The wake-up only shortens the wait: the runner's periodic sweep
// (EnsureDerivedRecomputeJobs) finds every pending row without it.
func (db *DB) SetDerivedRecomputeWake(fn func(userID string)) {
	if fn == nil {
		db.derivedRecomputeWake.Store(nil)
		return
	}
	db.derivedRecomputeWake.Store(&fn)
}

func (db *DB) wakeDerivedRecompute(userID string) {
	if fn := db.derivedRecomputeWake.Load(); fn != nil {
		(*fn)(userID)
	}
}

// InsertStreamRecomputeJob inserts the user's stream_recompute lease job.
// started = false: a stream_recompute job is already running for the user
// and drains the queue (it re-checks the queue when it completes).
func (db *DB) InsertStreamRecomputeJob(ctx context.Context, userID string) (bool, error) {
	params, err := json.Marshal(StreamRecomputeJobParams{UserID: userID})
	if err != nil {
		return false, err
	}
	_, started, err := db.InsertLeaseJob(ctx, userID, JobTypeStreamRecompute, params)
	if err != nil {
		return false, fmt.Errorf("insert stream recompute job: %w", err)
	}
	return started, nil
}

// skipStreamRecomputeJobInsert makes AfterTotalsChange skip the job insert
// in tests (a lost insert the sweep must repair); nil in production.
var skipStreamRecomputeJobInsert func() bool

// EnsureDerivedRecomputeJobs inserts a stream_recompute job for every user
// with queued activities and no running job, and returns how many it
// inserted (startUserJobs).
func (db *DB) EnsureDerivedRecomputeJobs(ctx context.Context) (int, error) {
	users, err := db.UsersWithPendingDerivedRecompute(ctx, JobTypeStreamRecompute)
	if err != nil {
		return 0, err
	}
	return startUserJobs(users, func(u string) (bool, error) { return db.InsertStreamRecomputeJob(ctx, u) })
}

// IsMultisportParent reports whether the activity is a multisport parent
// (it has child activities; sources hidden under a merged activity are not
// children).
func (db *DB) IsMultisportParent(ctx context.Context, activityID string) (bool, error) {
	var parent bool
	if err := db.Pool.QueryRow(ctx,
		`SELECT `+multisportParentSQL+` FROM activities a WHERE a.id = $1`, activityID).Scan(&parent); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return false, fmt.Errorf("multisport parent check: %w", err)
	}
	return parent, nil
}
