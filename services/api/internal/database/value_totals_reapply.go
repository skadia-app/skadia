package database

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"

	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// SetValueTotalsChangedHook installs the function called after the commit of
// every background re-check (the value_check job, a queued re-check of the
// stream_recompute job) that changed the governed totals of an activity
// (nil removes it). It lets the caller refresh what lives outside the
// database, such as the .meta companion file. Dry runs never call it.
func (db *DB) SetValueTotalsChangedHook(fn func(ctx context.Context, userID, activityID string)) {
	if fn == nil {
		db.valueTotalsChanged.Store(nil)
		return
	}
	db.valueTotalsChanged.Store(&fn)
}

// notifyValueTotalsChanged calls the hook when the change altered governed
// totals.
func (db *DB) notifyValueTotalsChanged(ctx context.Context, ch TotalsChange) {
	if !ch.EffectiveChanged {
		return
	}
	if fn := db.valueTotalsChanged.Load(); fn != nil {
		(*fn)(ctx, ch.UserID, ch.ActivityID)
	}
}

// Re-checks after a check input changed.
//
// A change of a check input of the governed totals (recording group
// membership, sport or indoor flags, lifts, a device merge, a removed
// device rule or device, a deleted group source) queues a re-check of the
// affected activities in the same transaction as the change: a row of
// activity_derived_recompute_queue with recheck_totals set. The rows of a
// user are drained by the user's stream_recompute lease job, which runs
// RecheckQueuedTotals before the derived recompute. A crash or restart
// between the commit and the re-check loses nothing: the row stays, and the
// lease runner's sweep (EnsureDerivedRecomputeJobs) starts the job in any
// API process. Most callers use StartQueuedRecompute after commit to
// shorten the wait. Recording writers apply totals themselves and wake
// the job only if that transaction fails.

// enqueueValueRecheckTx queues a re-check of the governed totals of the
// activities whose ids the query sel returns (sel takes args), in tx. A
// queued row of an activity keeps its derived recompute request, gets its
// re-check set, a fresh requested_at (clock_timestamp, as in
// enqueueDerivedRecomputeTx; a running worker then keeps the row)
// and fresh attempts; bulk is AND-merged (a request from a single change
// wins over a batch). The activity rows are key-share locked in id order
// before the queue rows are written, so the enqueue waits for a running
// totals write of an activity instead of deadlocking with it, and two
// enqueues of overlapping sets lock in the same order. It returns the
// distinct owners of the queued activities (for StartQueuedRecompute).
func enqueueValueRecheckTx(ctx context.Context, tx pgx.Tx, bulk bool, sel string, args ...any) ([]string, error) {
	return queueValueRechecksTx(ctx, tx, bulk, "NULL", sel, args...)
}

// queueValueRechecksTx is enqueueValueRecheckTx with the wait that a row
// queued already has afterwards (an SQL expression over the row q).
func queueValueRechecksTx(ctx context.Context, tx pgx.Tx, bulk bool, retryAt, sel string, args ...any) ([]string, error) {
	rows, err := tx.Query(ctx, `
		WITH queued AS (
			INSERT INTO activity_derived_recompute_queue AS q
			       (activity_id, user_id, bulk, recheck_totals, recompute_derived, requested_at)
			SELECT a.id, a.user_id, `+strconv.FormatBool(bulk)+`, true, false, clock_timestamp()
			  FROM activities a
			 WHERE a.id IN (`+sel+`)
			 ORDER BY a.id
			   FOR KEY SHARE OF a
			ON CONFLICT (activity_id) DO UPDATE
			SET requested_at = clock_timestamp(),
			    bulk = q.bulk AND EXCLUDED.bulk,
			    attempts = 0,
			    last_error = NULL,
			    retry_at = `+retryAt+`,
			    recheck_totals = true
			RETURNING q.user_id
		)
		SELECT DISTINCT user_id::text FROM queued ORDER BY 1`, args...)
	if err != nil {
		return nil, fmt.Errorf("enqueue value re-check: %w", err)
	}
	users, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("enqueue value re-check: %w", err)
	}
	return users, nil
}

// valueCheckInputColumns are the activity columns that are check inputs
// of the governed totals (sport context and the indoor and virtual flags,
// see ValueCheckKeyTx). Every write path that can change them (a manual
// activity update, a rule action, a system modifier tag, a sport conflict
// resolution) detects the change through watchValueCheckInputsTx or
// watchValueCheckInputsOfTx, which compare this projection, so the paths
// cannot drift apart.
var valueCheckInputColumns = []string{"sport_type", "sub_type", "is_indoor", "is_virtual"}

// ValueCheckInputColumns returns valueCheckInputColumns, for callers that
// mirror the set outside the database package.
func ValueCheckInputColumns() []string {
	return append([]string(nil), valueCheckInputColumns...)
}

// The same locked reads also reveal changes made by modifier triggers.
// Only the totals projection determines whether to enqueue a value check.
type activityWriteInputs struct {
	totals, heatmap   string
	electric, running bool
	excluded          countingFlags
	onFoot            bool
	movingThreshold   float64
}

type activityWriteObserver func(before, after activityWriteInputs)

var valueCheckInputsSQL = `SELECT id::text, ROW(` + strings.Join(valueCheckInputColumns, ", ") + `)::text,
    ROW(sport_type, sub_type, is_virtual, exclude_from_heatmap)::text,
    COALESCE(is_electric, false), ` + countingFlagsSQL("activities") + `, COALESCE(sport_type = 'running', false),
    COALESCE(sport_type, ''), COALESCE(sub_type, '')
	FROM activities WHERE id = ANY($1::uuid[]) AND user_id = $2
	ORDER BY id FOR NO KEY UPDATE`

// watchValueCheckInputsTx runs write in tx and, when the user's activity
// had another value of a check input afterwards (written directly or by a
// trigger the write fired, such as a system tag that sets is_indoor),
// queues a re-check of the activity in tx. It returns the users to pass to
// StartQueuedRecompute after the commit. When the user has no such
// activity, write still runs (its own user scope makes it a no-op or an
// error) and nothing is queued.
func watchValueCheckInputsTx(ctx context.Context, tx pgx.Tx, id, userID string, write func() error, observers ...activityWriteObserver) ([]string, error) {
	return watchValueCheckInputsOfTx(ctx, tx, userID, []string{id}, false, write, observers...)
}

// watchValueCheckInputsOfTx is watchValueCheckInputsTx for a set of the
// user's activities: ids must hold every activity write can change (ids of
// other users are ignored). The activities whose check inputs changed are
// queued with bulk (true for a batch change).
func watchValueCheckInputsOfTx(ctx context.Context, tx pgx.Tx, userID string, ids []string, bulk bool, write func() error, observers ...activityWriteObserver) ([]string, error) {
	before, err := valueCheckInputsTx(ctx, tx, userID, ids)
	if err != nil {
		return nil, err
	}
	if err := write(); err != nil {
		return nil, err
	}
	if len(before) == 0 {
		return nil, nil
	}
	after, err := valueCheckInputsTx(ctx, tx, userID, ids)
	if err != nil {
		return nil, err
	}
	var changed, powerChanged, movingChanged []string
	for id, b := range before {
		a, ok := after[id]
		if !ok {
			continue
		}
		for _, observe := range observers {
			observe(b, a)
		}
		if a.totals != b.totals {
			changed = append(changed, id)
		}
		if a.movingThreshold != b.movingThreshold {
			movingChanged = append(movingChanged, id)
		}
		if a.onFoot != b.onFoot {
			powerChanged = append(powerChanged, id)
		}
	}
	sort.Strings(changed)
	var users []string
	waits, err := dbaccount.FollowUp(ctx, tx, func(ctx context.Context) (err error) {
		users, err = queueInputFollowUpTx(ctx, tx, userID, changed, movingChanged, powerChanged, bulk)
		return err
	})
	if err != nil {
		return nil, err
	}
	if waits && len(changed) > 0 {
		// The rows are queued later, for the user's own activities compared
		// above: the queue would name exactly this user.
		users = []string{userID}
	}
	return users, nil
}

// queueInputFollowUpTx queues the work that follows changed check inputs
// and returns the users to wake after commit.
func queueInputFollowUpTx(ctx context.Context, tx pgx.Tx, userID string, changed, movingChanged, powerChanged []string, bulk bool) ([]string, error) {
	users, err := enqueueValueRecheckIDsTx(ctx, tx, changed, bulk)
	// A threshold change also changes the totals projection, so the same
	// users will be woken after commit.
	if err == nil && len(movingChanged) > 0 {
		err = queueSportChangesTx(ctx, tx, userID, movingChanged, true)
	}
	if err != nil || len(powerChanged) == 0 {
		return users, err
	}
	// The sport decides which of two power channels applies
	// (activityutil.FillPower): the derived results follow it even when the
	// totals do not change.
	if _, err := tx.Exec(ctx, `
		UPDATE activity_derived_recompute_queue SET recompute_derived = true
		WHERE activity_id = ANY($1::uuid[])`, powerChanged); err != nil {
		return nil, fmt.Errorf("enqueue recompute after sport change: %w", err)
	}
	return users, nil
}

// valueCheckInputsTx reads valueCheckInputsSQL for the user's activities
// among ids, keyed by id.
func valueCheckInputsTx(ctx context.Context, tx pgx.Tx, userID string, ids []string) (map[string]activityWriteInputs, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, valueCheckInputsSQL, ids, userID)
	if err != nil {
		return nil, fmt.Errorf("read value check inputs: %w", err)
	}
	defer rows.Close()
	inputs := make(map[string]activityWriteInputs, len(ids))
	for rows.Next() {
		var id string
		var sportType, subType string
		var v activityWriteInputs
		if err := rows.Scan(&id, &v.totals, &v.heatmap, &v.electric, &v.excluded, &v.running, &sportType, &subType); err != nil {
			return nil, fmt.Errorf("read value check inputs: %w", err)
		}
		v.onFoot = sport.OnFoot(sportType)
		v.movingThreshold = sport.MovingThresholdForTuple(sportType, subType)
		inputs[id] = v
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read value check inputs: %w", err)
	}
	return inputs, nil
}

// enqueueValueRecheckIDsTx queues a re-check of the activities ids (see
// enqueueValueRecheckTx); ids that do not exist are skipped.
func enqueueValueRecheckIDsTx(ctx context.Context, tx pgx.Tx, ids []string, bulk bool) ([]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	return enqueueValueRecheckTx(ctx, tx, bulk, `SELECT unnest($1::uuid[])`, ids)
}

// enqueueGroupValueRecheckTx queues a re-check of the members of the
// recording group as tx sees them.
func enqueueGroupValueRecheckTx(ctx context.Context, tx pgx.Tx, groupID string) ([]string, error) {
	return enqueueValueRecheckTx(ctx, tx, false,
		`SELECT activity_id FROM recording_group_members WHERE group_id = $1`, groupID)
}

// EnqueueGroupPeersValueRecheckTx queues a re-check of the members of every
// recording group that holds one of activityIDs, as tx sees them, and
// returns their owners (for StartQueuedRecompute). Call it before a change
// in tx takes activityIDs out of their groups: the members that stay lose
// those siblings as group candidates, and the ones that leave lose theirs.
func EnqueueGroupPeersValueRecheckTx(ctx context.Context, tx pgx.Tx, activityIDs []string) ([]string, error) {
	if len(activityIDs) == 0 {
		return nil, nil
	}
	return enqueueValueRecheckTx(ctx, tx, false, `
		SELECT m.activity_id
		  FROM recording_group_members m
		 WHERE m.group_id IN (SELECT g.group_id FROM recording_group_members g
		                       WHERE g.activity_id = ANY($1::uuid[]))`, activityIDs)
}

// recheckGroupPeers queues a re-check of the other members of every
// recording group in which the activity is a sibling (not fused), in a
// transaction of its own, and starts it (StartQueuedRecompute). Their check
// reads the activity's elevation file values and altitude source as a
// sibling (group elevation evidence and candidate), so a change of those
// re-evaluates their stored decisions and findings. AfterTotalsChange calls
// it after the commit of the change: queued in the changing transaction,
// the key-share locks of queueValueRechecksTx on the peers would wait
// while that transaction holds its own activity row locked, and two
// members changing at once would deadlock. A crash between the two commits
// leaves the peers' stored findings as they were until their next re-check.
//
// Nobody changed the peers themselves. One that was just merged therefore
// keeps its delay (QueueFusionResultTx): the job would otherwise start its
// recompute beside the merging process.
func (db *DB) recheckGroupPeers(ctx context.Context, activityID string, bulk bool) error {
	var users []string
	err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		var err error
		users, err = queueValueRechecksTx(ctx, tx, bulk, fusionDelaySQL, `
			SELECT m.activity_id
			  FROM recording_group_members s
			  JOIN recording_group_members m ON m.group_id = s.group_id AND m.activity_id <> s.activity_id
			 WHERE s.activity_id = $1 AND NOT s.is_fused`, activityID)
		return err
	})
	if err != nil {
		return fmt.Errorf("re-check recording group peers: %w", err)
	}
	db.StartQueuedRecompute(ctx, users...)
	return nil
}

// enqueueValueDecisionDependentsTx queues a re-check of the user's
// activities outside ids whose value decisions use one of ids as their
// group source. Call it in the transaction that deletes ids, before the
// delete clears source_activity_id.
func enqueueValueDecisionDependentsTx(ctx context.Context, tx pgx.Tx, userID string, ids []string) ([]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	return enqueueValueRecheckTx(ctx, tx, false, `
		SELECT d.activity_id
		  FROM activity_value_decisions d
		 WHERE d.user_id = $1
		   AND d.source_activity_id = ANY($2::uuid[])
		   AND d.activity_id <> ALL($2::uuid[])`, userID, ids)
}

// StartQueuedRecompute inserts the stream_recompute job of each user and
// wakes this process's lease runner (or leaves the rows to the running
// job). Call it after the commit of a transaction that queued rows for
// the users. A failure is logged only: the runner's sweep starts the job
// within a tick. The same transaction may have changed what counts, so it
// also starts counting refreshes, group comparisons and sport changes.
func (db *DB) StartQueuedRecompute(ctx context.Context, userIDs ...string) {
	db.startRecomputeJobs(ctx, userIDs...)
	for _, u := range userIDs {
		if u != "" {
			db.startSportChangeJob(ctx, u)
		}
	}
}

// startRecomputeJobs leaves out the sport changes. The caller refreshes
// those itself, and the sweep picks up what it could not finish.
func (db *DB) startRecomputeJobs(ctx context.Context, userIDs ...string) {
	for _, u := range userIDs {
		if u == "" {
			continue
		}
		db.StartCountingRefresh(ctx, u)
		db.startRecordingSportJob(ctx, u)
		if skipStreamRecomputeJobInsert != nil && skipStreamRecomputeJobInsert() {
			continue
		}
		started, err := db.InsertStreamRecomputeJob(context.WithoutCancel(ctx), u)
		if err != nil {
			slog.Warn("queued recompute: job insert failed; the sweep starts it", "user_id", u, "error", err)
			continue
		}
		if started {
			db.wakeLeaseJobRunner(u)
		}
	}
}

// RecheckQueuedTotals runs the re-check of a claimed queue item with
// RecheckTotals: it re-evaluates the activity's governed totals without new
// file values, under the activity's stream lock, and records the outcome
// in the same transaction. A change of the totals sets the row's
// recompute_derived (so a crash before the derived recompute keeps it); the
// re-check request is cleared unless the row was re-enqueued since the
// claim (then the next run re-checks again), and a row that asks for
// nothing else is deleted. After the commit it refreshes what depends on
// the totals (AfterTotalsChange) and calls the totals-changed hook.
//
// It reports whether the caller must recompute the derived results now:
// the item asked for it or the totals changed. An activity that no longer
// exists needs nothing.
func (db *DB) RecheckQueuedTotals(ctx context.Context, item DerivedRecomputeItem) (derive bool, err error) {
	var ch TotalsChange
	err = db.WithActivityStreamsLock(ctx, item.ActivityID, func(tx pgx.Tx) error {
		var err error
		// DerivedFollows: the caller recomputes the derived results
		// itself when the totals changed, so no second queue write.
		ch, err = db.ApplyActivityTotalsTx(ctx, tx, item.ActivityID, TotalsOptions{Bulk: item.Bulk, DerivedFollows: true})
		if err != nil {
			return err
		}
		if ch.EffectiveChanged {
			if _, err := tx.Exec(ctx, `
				UPDATE activity_derived_recompute_queue SET recompute_derived = true
				WHERE activity_id = $1`, item.ActivityID); err != nil {
				return fmt.Errorf("record re-check: %w", err)
			}
		}
		return finishValueRecheckTx(ctx, tx, item.ActivityID, item.RequestedAt)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		// Deleted meanwhile; the delete cascaded to the queue row.
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("re-check activity totals: %w", err)
	}
	db.notifyValueTotalsChanged(ctx, ch)
	if err := db.AfterTotalsChange(ctx, ch); err != nil {
		// The totals committed; a stale follow-up refresh repairs itself
		// on the next change and must not repeat the re-check.
		slog.Warn("re-check activity totals: refresh after change failed",
			"activity_id", item.ActivityID, "error", err)
	}
	return item.RecomputeDerived || ch.EffectiveChanged, nil
}

// recordingGroupMemberIDs lists the member activity IDs of a group.
func (db *DB) recordingGroupMemberIDs(ctx context.Context, q Querier, groupID string) ([]string, error) {
	rows, err := q.Query(ctx,
		`SELECT activity_id::text FROM recording_group_members WHERE group_id = $1`, groupID)
	if err != nil {
		return nil, fmt.Errorf("load recording group members: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("load recording group members: %w", err)
	}
	return ids, nil
}

// Clear only the request observed by this writer. A later request, or a
// separate request for derived results, must survive the totals pass.
func finishValueRecheckTx(ctx context.Context, tx pgx.Tx, id string, at time.Time) error {
	if _, err := tx.Exec(ctx, `
			DELETE FROM activity_derived_recompute_queue
			WHERE activity_id = $1 AND requested_at = $2 AND NOT recompute_derived`,
		id, at); err != nil {
		return fmt.Errorf("record re-check: %w", err)
	}
	if _, err := tx.Exec(ctx, `
			UPDATE activity_derived_recompute_queue q SET recheck_totals = false,
			    retry_at = NULLIF(q.retry_at, `+recordingRecoverySQL+`)
			WHERE activity_id = $1 AND requested_at = $2`,
		id, at); err != nil {
		return fmt.Errorf("record re-check: %w", err)
	}
	return nil
}

func (db *DB) resumeRecordingRecheck(ctx context.Context, id string, at time.Time) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	var user string
	err := db.Pool.QueryRow(ctx, `UPDATE activity_derived_recompute_queue SET retry_at=NULL
 WHERE activity_id=$1 AND requested_at=$2 RETURNING user_id`, id, at).Scan(&user)
	if err == nil {
		db.StartQueuedRecompute(ctx, user)
	} else if !errors.Is(err, pgx.ErrNoRows) {
		slog.Warn("could not resume recording check; the sweep will retry")
	}
}

// queueGroupRechecksTx queues every original member of locked groups, even those that have left.
func queueGroupRechecksTx(ctx context.Context, tx pgx.Tx, userID string, ids []string) error {
	// The upsert below otherwise waits for a worker holding a pending recheck.
	if _, err := tx.Exec(ctx, `SELECT activity_id FROM activity_derived_recompute_queue
		WHERE user_id = $1 AND activity_id = ANY($2::uuid[]) ORDER BY activity_id FOR UPDATE NOWAIT`,
		userID, ids); err != nil {
		return fmt.Errorf("lock pending recording checks: %w", err)
	}
	if _, err := enqueueValueRecheckIDsTx(ctx, tx, ids, false); err != nil {
		return err
	}
	// Changing secondary flags queues workshop_flush_revisions. Claim its
	// revision row last, before flushing deferred triggers, so a busy
	// workshop cannot make a change wait with all recordings locked.
	if _, err := tx.Exec(ctx, `SELECT FROM workshop_accounts WHERE user_id = $1 FOR NO KEY UPDATE NOWAIT`, userID); err != nil {
		return fmt.Errorf("lock workshop revision for changed recordings: %w", err)
	}
	return nil
}
