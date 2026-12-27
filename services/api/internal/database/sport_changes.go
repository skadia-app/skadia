package database

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

const (
	JobTypeSportChanges       = "activity_sport_changes"
	SportChoiceRefreshTimeout = 2 * time.Minute
)

// Every query resolves the account through the activity. Removing the activity
// (including an account purge) also removes its pending work.
// Keep the fusion delay in effect while the merging process may still be
// attaching a file. The sweep and claim must agree on which work is due.
const dueSportChanges = ` FROM activity_sport_changes c
	JOIN activities a ON a.id = c.activity_id
	JOIN users u ON u.id = a.user_id AND u.deleted_at IS NULL
	WHERE c.retry_at <= now() AND a.import_pending_hash IS NULL
		AND NOT (` + totalsUnavailableSQL + `) AND NOT EXISTS (
		SELECT FROM activity_derived_recompute_queue q
		WHERE q.activity_id = c.activity_id AND q.user_id = a.user_id AND ` + fusionDelaySQL + ` > now())`

func boundSportLockWaitTx(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, "SET LOCAL lock_timeout='500ms'")
	return err
}

// LockSportChoiceTx precedes the fusion, group and activity locks. Bound
// waits through commit, including deferred triggers of the group.
func LockSportChoiceTx(ctx context.Context, tx pgx.Tx, userID string) error {
	if err := boundSportLockWaitTx(ctx, tx); err != nil {
		return err
	}
	if err := LockUserTagAutomationLifecycleTx(ctx, tx, userID); err != nil {
		return err
	}
	return CheckGroupRestoreTx(ctx, tx, userID)
}

// queueSportChangeTx records a change while the activity is still locked.
// A later choice can add work but cannot cancel a pending time correction.
// For a new fusion result the combined points already supplied the time.
func queueSportChangeTx(ctx context.Context, tx pgx.Tx, before, after *model.Activity, fusionResult bool) (bool, error) {
	if before.SameSport(after) {
		return false, nil
	}
	moving := !fusionResult && before.MovingThreshold() != after.MovingThreshold()
	err := queueSportChangesTx(ctx, tx, after.UserID, []string{after.ID}, moving)
	return err == nil, err
}

// The caller holds the activity locks. Take the request locks in the same
// order for both individual choices and sets of changed activities.
func queueSportChangesTx(ctx context.Context, tx pgx.Tx, userID string, ids []string, moving bool) error {
	tag, err := tx.Exec(ctx, `INSERT INTO activity_sport_changes AS q (activity_id, moving_time)
		SELECT id, $3 FROM activities WHERE user_id = $1 AND id = ANY($2::uuid[]) ORDER BY id
		ON CONFLICT (activity_id) DO UPDATE SET
			version = EXCLUDED.version, moving_time = q.moving_time OR EXCLUDED.moving_time,
			claim_id = NULL, crashes = 0, attempts = 0, retry_at = EXCLUDED.retry_at`, userID, ids, moving)
	if err != nil {
		return fmt.Errorf("queue sport change: %w", err)
	}
	if tag.RowsAffected() != int64(len(ids)) {
		return ErrActivityNotFound
	}
	return nil
}

// retireMovingTimeRequestTx follows a writer that has just stored a time for
// the current sport, even if the sport itself was already correct. It revokes
// any older claim without losing the remaining work or segments. The caller
// holds the activity lock.
func retireMovingTimeRequestTx(ctx context.Context, tx pgx.Tx, userID, activityID string, file *FileTotals) error {
	if file == nil || file.MovingTimeS == nil || (len(file.Only) > 0 && !slices.Contains(file.Only, valuecheck.MetricMovingTime)) {
		return nil
	}
	_, err := tx.Exec(ctx, `UPDATE activity_sport_changes q
		SET moving_time = false, version = DEFAULT, claim_id = NULL,
		    crashes = 0, attempts = 0, retry_at = DEFAULT
		FROM activities a WHERE a.id = q.activity_id AND a.user_id = $1
		  AND q.activity_id = $2 AND q.moving_time`, userID, activityID)
	if err != nil {
		return fmt.Errorf("retire moving time request: %w", err)
	}
	return nil
}

// SportChange identifies one attempt at the current version of a recording.
type SportChange struct {
	ActivityID, Version string
	MovingTime          bool
	claimID             string
	attempts            int
}

// ClaimSportChange reserves the next due activity, or a specific one after a
// choice. Reserve it beyond the inline budget. A background job renews
// its user lease for the entire run, including long recordings.
//
// Pre-charge an interruption before work starts. A normal return clears
// it, even on failure. If the process disappears, this recording retains
// its own crash history across jobs, without holding up other recordings.
func (db *DB) ClaimSportChange(ctx context.Context, userID, activityID string) (*SportChange, error) {
	var c SportChange
	err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		// Lock only the request. A writer may already hold the activity.
		var crashes int
		err := tx.QueryRow(ctx, `SELECT c.activity_id::text, c.version::text, c.moving_time, c.attempts, c.crashes`+dueSportChanges+`
			AND a.user_id = $1 AND ($2::uuid IS NULL OR c.activity_id = $2)
			ORDER BY c.retry_at, c.activity_id LIMIT 1 FOR UPDATE OF c SKIP LOCKED`,
			userID, nilIfEmpty(activityID)).Scan(&c.ActivityID, &c.Version, &c.MovingTime, &c.attempts, &crashes)
		if err != nil {
			return err
		}
		wait := SportChoiceRefreshTimeout + time.Minute
		if crashes+1 >= LeaseJobMaxCrashes {
			wait = trackRebuildCrashDelay
		}
		return tx.QueryRow(ctx, `UPDATE activity_sport_changes
			SET retry_at = clock_timestamp() + $2::interval, crashes = crashes + 1, claim_id = gen_random_uuid()
			WHERE activity_id = $1 RETURNING claim_id::text`, c.ActivityID, wait).Scan(&c.claimID)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// DelaySportChange ends a claim cleanly. Contention and orderly shutdown
// only release the item. Persistent failures eventually wait a full day.
func (db *DB) DelaySportChange(ctx context.Context, userID string, c *SportChange, failed bool) error {
	attempts, wait := c.attempts, time.Minute
	if failed {
		attempts++
		wait = leaseJobBackoff(attempts)
		if attempts >= 10 {
			wait = 24 * time.Hour
		}
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_, err := db.Pool.Exec(ctx, `UPDATE activity_sport_changes q
		SET retry_at=clock_timestamp()+$5::interval, attempts=$6, crashes=0, claim_id=NULL FROM activities a
		WHERE a.id=q.activity_id AND a.user_id=$1 AND q.activity_id=$2 AND q.version=$3 AND q.claim_id=$4`,
		userID, c.ActivityID, c.Version, c.claimID, wait, attempts)
	return err
}

// Keep former segments until acknowledgement. A failed rematch can already
// have removed the efforts whose ranks still need refreshing.
func (c *SportChange) rememberSegmentsTx(ctx context.Context, tx pgx.Tx, userID string) ([]string, error) {
	ids, err := affectedSegmentIDs(ctx, tx, c.ActivityID, false)
	if err != nil {
		return nil, err
	}
	var all []string
	err = tx.QueryRow(ctx, `UPDATE activity_sport_changes q
		SET segment_ids = ARRAY(SELECT DISTINCT unnest(q.segment_ids || $5::uuid[]))
		FROM activities a WHERE a.id = q.activity_id AND a.user_id = $1
		 AND q.activity_id = $2 AND q.version = $3 AND q.claim_id = $4
		RETURNING q.segment_ids::text[]`, userID, c.ActivityID, c.Version, c.claimID, ids).Scan(&all)
	return all, err
}

// FinishSportChange rechecks the owner and sport under the activity lock.
// Another writer may have changed either while storage was being updated.
func (db *DB) FinishSportChange(ctx context.Context, c *SportChange, act *model.Activity) error {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := CheckGroupRestoreTx(ctx, tx, act.UserID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `SELECT FROM activities WHERE id=$1 AND user_id=$2 FOR SHARE NOWAIT`, c.ActivityID, act.UserID); err != nil {
		return err
	}
	current, err := getActivity(ctx, tx, c.ActivityID)
	if err != nil || current == nil || current.UserID != act.UserID {
		return err
	}
	if !current.SameSport(act) {
		return ErrFusionOperationInProgress
	}
	if _, err := tx.Exec(ctx, `DELETE FROM activity_sport_changes WHERE activity_id=$1 AND version=$2 AND claim_id=$3`, c.ActivityID, c.Version, c.claimID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (db *DB) CountSportChanges(ctx context.Context, userID string) (int64, error) {
	var n int64
	err := db.Pool.QueryRow(ctx, `SELECT count(*)`+dueSportChanges+` AND a.user_id = $1`, userID).Scan(&n)
	return n, err
}

func (db *DB) InsertSportChangeJob(ctx context.Context, userID string) (bool, error) {
	_, started, err := db.insertUserLeaseJob(ctx, userID, JobTypeSportChanges)
	return started, err
}

func (db *DB) startSportChangeJob(ctx context.Context, userID string) {
	ctx = context.WithoutCancel(ctx)
	var due, started bool
	err := db.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1`+dueSportChanges+` AND a.user_id=$1)`, userID).Scan(&due)
	if err == nil && due {
		started, err = db.InsertSportChangeJob(ctx, userID)
	}
	if err != nil {
		slog.Warn("sport changes: the sweep will retry starting the job", "user_id", userID, "error", err)
	} else if started {
		db.wakeLeaseJobRunner(userID)
	}
}

func (db *DB) EnsureSportChangeJobs(ctx context.Context) (int, error) {
	users, err := db.usersWithoutRunningJob(ctx, "(SELECT a.user_id"+dueSportChanges+")", "TRUE", JobTypeSportChanges)
	if err != nil {
		return 0, err
	}
	return startUserJobs(users, func(id string) (bool, error) { return db.InsertSportChangeJob(ctx, id) })
}
