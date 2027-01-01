package database

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

// derivedRecomputeMaxAttempts is the number of failed runs after which a
// queue row is dropped (and the last error logged). A row that asks for a
// rebuild of the track stays and is tried again after trackRebuildRetryDelay,
// because nothing else would repeat it. If it brought the process down, other
// users were affected too; it then waits for trackRebuildCrashDelay.
const (
	derivedRecomputeMaxAttempts = 3
	trackRebuildRetryDelay      = 6 * time.Hour
	trackRebuildCrashDelay      = 7 * 24 * time.Hour
)

// fusionRecomputeDelay holds the job back from the result of a merge: first
// while the merging process attaches the file (QueueFusionResultTx), then, from
// the start of its recompute, while it computes and applies the rules
// (StartFusionRecompute). Normally both are done long before.
const fusionRecomputeDelay = 10 * time.Minute

// A recording writer defers its recheck until the same recovery deadline
// as an interrupted import. Anchor it to the request so a merge can keep
// its own delay and a newer request can drop the recording delay.
const recordingRecoverySQL = `q.requested_at + interval '1 hour'`

// A merge sets its own deadline from the wall clock. Other waits after
// a failure come with attempts.
const fusionDelaySQL = `CASE WHEN q.attempts = 0 AND q.retry_at <> ` + recordingRecoverySQL + ` THEN q.retry_at END`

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
	// RebuildTrackAt: first rebuild the track and the results derived from it
	// and from the recorded points; nil when not asked for
	// (FinishTrackRebuild).
	RebuildTrackAt *time.Time
}

// derivedRecomputeReadySQL selects the queue rows q that can run. A recompute
// waits while its activity is being imported: every attempt would fail, and the
// import may take longer than all of them. After an hour the import has most
// likely stopped; the attempts then end the wait and log the reason. The import
// of another part of a multisport activity does not matter, and a re-check of
// the totals does not wait. A row that asks for a rebuild of the track waits
// without a limit, also with a re-check: nothing else would repeat it. After its
// last attempt it waits until retry_at.
//
// The rows of a deleted account wait until it is restored, because the account
// cannot be used and may be purged. The sweep then continues with them.
const derivedRecomputeReadySQL = `EXISTS (SELECT 1 FROM users u WHERE u.id = q.user_id AND u.deleted_at IS NULL)
	AND (q.retry_at IS NULL OR q.retry_at <= now())
	AND (q.rebuild_track_at IS NULL AND (q.recheck_totals OR q.requested_at < now() - interval '1 hour') OR NOT EXISTS (
	SELECT 1 FROM activities a WHERE a.id = q.activity_id AND a.import_pending_hash IS NOT NULL))`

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

// QueueStreamChangeTx is enqueueDerivedRecomputeTx for a change of the stored
// points outside this package.
func QueueStreamChangeTx(ctx context.Context, tx pgx.Tx, activityID, userID string) error {
	return enqueueDerivedRecomputeTx(ctx, tx, activityID, userID, false)
}

// queueTrackRebuildTx is enqueueDerivedRecomputeTx for a change of the recording
// or of the part of it the activity shows: the job also rebuilds the track, the
// heatmap, the places, the surfaces and the lifts.
func queueTrackRebuildTx(ctx context.Context, tx pgx.Tx, activityID, userID string) error {
	if err := enqueueDerivedRecomputeTx(ctx, tx, activityID, userID, false); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE activity_derived_recompute_queue SET rebuild_track_at = requested_at
		WHERE activity_id = $1`, activityID); err != nil {
		return fmt.Errorf("queue track rebuild: %w", err)
	}
	return nil
}

// QueueFusionResultTx queues the result of a merge for everything that follows
// from its recording: with GPS like a change of the shown part
// (queueTrackRebuildTx), otherwise for the recompute. Until that is done, rules
// must not read the values as if they were known.
//
// The merging process computes the row itself after the commit
// (StartFusionRecompute). The job only takes over if that has not ended after
// fusionRecomputeDelay. A change of the activity lifts the delay, so this is the
// last write of the merge to the queue; a re-check because of another member of
// its recording group (recheckGroupPeers) does not.
func QueueFusionResultTx(ctx context.Context, tx pgx.Tx, userID, activityID string) error {
	var hasGPS bool
	if err := tx.QueryRow(ctx, `
		UPDATE activities SET rule_unavailable_sources = ARRAY(
			SELECT DISTINCT k FROM unnest(rule_unavailable_sources || $3::text[] || CASE WHEN has_gps THEN ARRAY['geo'] END) k ORDER BY k)
		WHERE id = $1 AND user_id = $2
		RETURNING has_gps`, activityID, userID, recordingRuleSources).Scan(&hasGPS); err != nil {
		return fmt.Errorf("queue merged activity: %w", err)
	}
	var err error
	if hasGPS {
		err = queueTrackRebuildTx(ctx, tx, activityID, userID)
	} else {
		err = enqueueDerivedRecomputeTx(ctx, tx, activityID, userID, false)
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE activity_derived_recompute_queue SET retry_at = clock_timestamp() + $2::interval
		WHERE activity_id = $1`, activityID, fusionRecomputeDelay); err != nil {
		return fmt.Errorf("queue merged activity: %w", err)
	}
	return nil
}

// FinishTrackRebuild records that the rebuild a claimed item asked for is
// done. A request made since the claim stays. The second part of a split never
// goes through an import, so its enrichment is complete at this point too.
func (db *DB) FinishTrackRebuild(ctx context.Context, item DerivedRecomputeItem) error {
	// A statement of its own: a split locks the activity before its queue row.
	if _, err := db.Pool.Exec(ctx, `
		UPDATE activities a SET enrichment_status = 'complete'
		WHERE a.id = $1 AND a.enrichment_status = 'pending' AND EXISTS (
			SELECT 1 FROM activity_edits e
			WHERE e.activity_id = a.id AND e.edit_type = 'split' AND e.edit_data->>'part' = '2')`, item.ActivityID); err != nil {
		return fmt.Errorf("complete enrichment of split part: %w", err)
	}
	if _, err := db.Pool.Exec(ctx, `
		UPDATE activity_derived_recompute_queue SET rebuild_track_at = NULL
		WHERE activity_id = $1 AND rebuild_track_at = $2`, item.ActivityID, item.RebuildTrackAt); err != nil {
		return fmt.Errorf("finish track rebuild: %w", err)
	}
	return nil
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

// QueueAllDerivedRecompute is QueueDerivedRecompute for all activities of the
// user.
func (db *DB) QueueAllDerivedRecompute(ctx context.Context, userID string) error {
	return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		return queueAllDerivedRecomputeTx(ctx, tx, userID)
	})
}

func queueAllDerivedRecomputeTx(ctx context.Context, tx pgx.Tx, userID string) error {
	_, err := enqueueDerivedRecomputeOfTx(ctx, tx, true, `SELECT id FROM activities WHERE user_id = $1`, userID)
	return err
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
		    retry_at = NULL,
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
// is retried by the next run instead of at once) and those that wait
// for an import or belong to a deleted account (derivedRecomputeReadySQL).
// Rows locked by a concurrent claim are skipped. The claim holds no lease of its own: the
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
		SELECT `+derivedRecomputeItemColumns+`
		FROM activity_derived_recompute_queue q
		WHERE user_id = $1
		  AND `+derivedRecomputeReadySQL+`
		  AND NOT (activity_id = ANY($3::uuid[]))
		ORDER BY bulk, requested_at, activity_id
		LIMIT $2
		FOR UPDATE SKIP LOCKED
	`, userID, limit, skip)
	if err != nil {
		return nil, fmt.Errorf("claim derived recompute: %w", err)
	}
	items, err := pgx.CollectRows(rows, scanDerivedRecomputeItem)
	if err != nil {
		return nil, fmt.Errorf("claim derived recompute: %w", err)
	}
	return items, nil
}

const derivedRecomputeItemColumns = `activity_id::text, requested_at, bulk, attempts, recheck_totals, recompute_derived, rebuild_track_at`

func scanDerivedRecomputeItem(r pgx.CollectableRow) (DerivedRecomputeItem, error) {
	var it DerivedRecomputeItem
	err := r.Scan(&it.ActivityID, &it.RequestedAt, &it.Bulk, &it.Attempts, &it.RecheckTotals, &it.RecomputeDerived, &it.RebuildTrackAt)
	return it, err
}

// StartFusionRecompute returns the queue row of a merged activity of the user for
// the merging process, and nil if the job was faster. A delay that still runs
// starts anew. The caller computes the row like a claimed one: the activity's
// post-process lock keeps it apart from a job that does the same, and
// FinishDerivedRecompute ends only the request read here. Afterwards it calls
// EndFusionDelay.
func (db *DB) StartFusionRecompute(ctx context.Context, userID, activityID string) (*DerivedRecomputeItem, error) {
	rows, err := db.Pool.Query(ctx, `
		UPDATE activity_derived_recompute_queue q
		SET retry_at = CASE WHEN `+fusionDelaySQL+` > now() THEN now() + $3::interval ELSE q.retry_at END
		WHERE activity_id = $1 AND user_id = $2
		RETURNING `+derivedRecomputeItemColumns, activityID, userID, fusionRecomputeDelay)
	if err != nil {
		return nil, fmt.Errorf("load derived recompute: %w", err)
	}
	it, err := pgx.CollectExactlyOneRow(rows, scanDerivedRecomputeItem)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load derived recompute: %w", err)
	}
	return &it, nil
}

// EndFusionDelay lets the job take what is left in the queue for a merged
// activity once the merging process is done with it: a request that came
// meanwhile, or its own that could not be finished.
func (db *DB) EndFusionDelay(ctx context.Context, userID, activityID string) error {
	if _, err := db.Pool.Exec(ctx, `
		UPDATE activity_derived_recompute_queue q SET retry_at = NULL
		WHERE activity_id = $1 AND user_id = $2 AND `+fusionDelaySQL+` IS NOT NULL`, activityID, userID); err != nil {
		return fmt.Errorf("end the delay of a merged activity: %w", err)
	}
	return nil
}

// FinishDerivedRecompute records the outcome of one claimed item. errText
// "" (success) deletes the row; otherwise the attempts are counted and
// errText stored, and the row is deleted after
// derivedRecomputeMaxAttempts failures (dropped = true). A row that asks for a
// rebuild of the track waits instead (trackRebuildRetryDelay). Both act only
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
	var delayed bool
	err = db.Pool.QueryRow(ctx, `
		UPDATE activity_derived_recompute_queue
		SET attempts = attempts + 1, last_error = $3,
		    retry_at = CASE WHEN rebuild_track_at IS NOT NULL AND attempts + 1 >= $4 THEN now() + $5::interval END
		WHERE activity_id = $1 AND requested_at = $2
		RETURNING attempts, retry_at IS NOT NULL
	`, item.ActivityID, item.RequestedAt, errText, derivedRecomputeMaxAttempts, trackRebuildRetryDelay).Scan(&attempts, &delayed)
	if errors.Is(err, pgx.ErrNoRows) {
		// Re-enqueued (or the activity deleted) meanwhile.
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("finish derived recompute: record failure: %w", err)
	}
	if delayed {
		slog.Error("rebuild of the track results of an activity failed; it is tried again later",
			"activity_id", item.ActivityID, "attempts", attempts, "retry_in", trackRebuildRetryDelay, "error", errText)
		return false, nil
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
// there is no such row; bulk is the row's bulk flag. A row that asks for a
// rebuild of the track stays for a later attempt (trackRebuildCrashDelay);
// dropped is false then.
func (db *DB) DropDerivedRecompute(ctx context.Context, userID, activityID, errText string) (found, dropped, bulk bool, err error) {
	err = db.Pool.QueryRow(ctx, `
		UPDATE activity_derived_recompute_queue
		SET attempts = GREATEST(attempts, $3), last_error = $4, retry_at = now() + $5::interval
		WHERE activity_id = $1::uuid AND user_id = $2 AND rebuild_track_at IS NOT NULL
		RETURNING bulk
	`, activityID, userID, derivedRecomputeMaxAttempts, errText, trackRebuildCrashDelay).Scan(&bulk)
	if err == nil {
		slog.Error("rebuild of the track results of an activity failed; it is tried again later",
			"activity_id", activityID, "retry_in", trackRebuildCrashDelay, "error", errText)
		return true, false, bulk, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return false, false, false, fmt.Errorf("delay derived recompute: %w", err)
	}
	err = db.Pool.QueryRow(ctx, `
		DELETE FROM activity_derived_recompute_queue
		WHERE activity_id = $1::uuid AND user_id = $2 AND rebuild_track_at IS NULL
		RETURNING bulk
	`, activityID, userID).Scan(&bulk)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false, false, nil
	}
	if err != nil {
		return false, false, false, fmt.Errorf("drop derived recompute: %w", err)
	}
	slog.Error("derived recompute failed permanently; dropped from the queue",
		"activity_id", activityID, "error", errText)
	return true, true, bulk, nil
}

// CountDerivedRecompute returns the number of queued activities of the
// user that can run (derivedRecomputeReadySQL), and of those whose lift meters
// are due (ClaimLiftMeters).
func (db *DB) CountDerivedRecompute(ctx context.Context, userID string) (int64, error) {
	var n int64
	if err := db.Pool.QueryRow(ctx,
		`SELECT (SELECT count(*) FROM activity_derived_recompute_queue q WHERE user_id = $1 AND `+derivedRecomputeReadySQL+`)
		      + (SELECT count(*) FROM activities a WHERE a.user_id = $1 AND `+dueLiftMetersSQL+`)`, userID).Scan(&n); err != nil {
		return 0, fmt.Errorf("count derived recompute: %w", err)
	}
	return n, nil
}

// UsersWithPendingDerivedRecompute returns the users with queued activities or
// lift meters that can run and no running job of jobType (the sweep that
// restores a job lost by a crash or a complete-vs-enqueue race).
func (db *DB) UsersWithPendingDerivedRecompute(ctx context.Context, jobType string) ([]string, error) {
	var pending []string
	err := db.visitMissingJobs(ctx, derivedCandidates, jobType, func(users []string) error {
		pending = append(pending, users...)
		return nil
	})
	return pending, err
}

const derivedCandidates = "SELECT q.user_id FROM activity_derived_recompute_queue q WHERE " + derivedRecomputeReadySQL +
	" UNION ALL " + dueLiftMetersUsersSQL

func (db *DB) visitMissingJobs(ctx context.Context, selection, jobType string, visit func([]string) error) error {
	return db.userPages(ctx, dbaccount.Upkeep, selection, func(users []string) error {
		rows, err := db.Pool.Query(dbaccount.System(ctx, dbaccount.Jobs), `
			SELECT u FROM unnest($1::text[]) WITH ORDINALITY AS candidates(u,pos)
			WHERE NOT EXISTS (SELECT FROM background_jobs j
			                  WHERE j.user_id=u AND j.job_type=$2 AND j.status='running')
			ORDER BY pos`, users, jobType)
		if err != nil {
			return err
		}
		missing, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		return visit(missing)
	})
}

// Recheck the same eligibility condition under the account. The insert
// locks the account against removal and the unique index arbitrates races.
func (db *DB) startUserJobs(ctx context.Context, selection, jobType string) (int, error) {
	total := 0
	err := db.visitMissingJobs(ctx, selection, jobType, func(users []string) error {
		n, err := db.RunUserWork(ctx, users, func(account context.Context, id string) (bool, error) {
			var due bool
			if err := db.Pool.QueryRow(account, "SELECT EXISTS (SELECT FROM ("+selection+") candidates WHERE user_id=$1)", id).Scan(&due); err != nil || !due {
				return false, err
			}
			_, started, err := db.insertUserLeaseJob(account, id, jobType)
			return started, err
		})
		total += n
		return err
	})
	return total, err
}

// SetLeaseJobWake installs the function that wakes this process's
// lease job runner after a job was enqueued (nil removes it). The wake-up
// only shortens the wait: the runner's periodic sweep finds every pending
// row without it.
func (db *DB) SetLeaseJobWake(fn func(userID string)) {
	if fn == nil {
		db.leaseJobWake.Store(nil)
		return
	}
	db.leaseJobWake.Store(&fn)
}

func (db *DB) wakeLeaseJobRunner(userID string) {
	if fn := db.leaseJobWake.Load(); fn != nil {
		(*fn)(userID)
	}
}

// InsertStreamRecomputeJob inserts the user's stream_recompute lease job.
// See insertUserLeaseJob for when the job is skipped.
func (db *DB) InsertStreamRecomputeJob(ctx context.Context, userID string) (bool, error) {
	_, started, err := db.insertUserLeaseJob(ctx, userID, JobTypeStreamRecompute)
	return started, err
}

// skipStreamRecomputeJobInsert makes AfterTotalsChange skip the job insert
// in tests (a lost insert the sweep must repair); nil in production.
var skipStreamRecomputeJobInsert func() bool

// EnsureDerivedRecomputeJobs inserts a stream_recompute job for every user with
// queued activities or lift meters that can run and no running job, and returns
// how many it inserted (startUserJobs).
func (db *DB) EnsureDerivedRecomputeJobs(ctx context.Context) (int, error) {
	return db.startUserJobs(ctx, derivedCandidates, JobTypeStreamRecompute)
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
