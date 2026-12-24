package database

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"
)

// CountingBatch is a set of counting_changes read together and what they
// affect. The triggers of the table record every change of what counts; the
// counting_refresh job refreshes the stored results and then deletes exactly
// these rows (FinishCountingBatch).
type CountingBatch struct {
	changeIDs []int64
	// ActivityIDs are the changed activities that still exist, the sources
	// of changed fusion results, and the multisport legs of either.
	ActivityIDs []string
	// SegmentIDs have efforts of these activities, lost those of a deleted
	// one, or were ridden by an account that was deleted, restored or removed.
	SegmentIDs []string
	// CurveDue is false if no activity changed, only an account.
	CurveDue bool
	// gearIDs were used on deleted activities.
	gearIDs []string
}

// Changes is the number of changes in the batch.
func (b CountingBatch) Changes() int { return len(b.changeIDs) }

// LoadCountingBatch reads the oldest limit changes of the user. It first
// replaces the marks of a deleted or restored account (expandAccountChanges).
func (db *DB) LoadCountingBatch(ctx context.Context, userID string, limit int) (CountingBatch, error) {
	var b CountingBatch
	if err := db.expandAccountChanges(ctx, userID); err != nil {
		return b, err
	}
	// Whether a fusion result is a group secondary also decides whether its
	// sources count.
	err := db.Pool.QueryRow(ctx, `
		WITH changes AS (
			SELECT id, activity_id, segment_ids, gear_ids FROM counting_changes
			WHERE user_id = $1 ORDER BY id LIMIT $2
		), roots AS (
			SELECT activity_id AS id FROM changes
			UNION
			SELECT source_id FROM activity_fusion_memberships
			WHERE user_id = $1 AND merged_id IN (SELECT activity_id FROM changes)
		), affected AS (
			SELECT id FROM activities
			WHERE user_id = $1 AND (id IN (SELECT id FROM roots) OR parent_id IN (SELECT id FROM roots))
		), segments AS (
			SELECT unnest(segment_ids) AS id FROM changes
			UNION
			SELECT segment_id FROM segment_efforts
			WHERE activity_id IN (SELECT id FROM affected) AND superseded_at IS NULL
		)
		SELECT EXISTS (SELECT FROM changes WHERE activity_id IS NOT NULL),
		       COALESCE((SELECT array_agg(id ORDER BY id) FROM changes), '{}'),
		       COALESCE((SELECT array_agg(id::text ORDER BY id) FROM affected), '{}'),
		       COALESCE((SELECT array_agg(id::text ORDER BY id) FROM segments), '{}'),
		       COALESCE((SELECT array_agg(id::text ORDER BY id) FROM gear
		                 WHERE user_id = $1 AND id IN (SELECT unnest(gear_ids) FROM changes)), '{}')`,
		userID, limit).Scan(&b.CurveDue, &b.changeIDs, &b.ActivityIDs, &b.SegmentIDs, &b.gearIDs)
	if err != nil {
		return CountingBatch{}, fmt.Errorf("load counting changes: %w", err)
	}
	return b, nil
}

// expandAccountChanges replaces the marks that the account was deleted or
// restored by one change per segment it rode, so that a large account is
// worked through in batches. A mark is visible once the change of the account
// is committed, so efforts stored until then are covered.
func (db *DB) expandAccountChanges(ctx context.Context, userID string) error {
	err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		marks, err := tx.Exec(ctx, `
			DELETE FROM counting_changes
			WHERE user_id = $1 AND activity_id IS NULL AND segment_ids = '{}'`, userID)
		if err != nil || marks.RowsAffected() == 0 {
			return err
		}
		// Its own statement: with a condition on the deleted marks, the server
		// can fail to plan the DISTINCT over the chunks of the efforts.
		_, err = tx.Exec(ctx, `
			INSERT INTO counting_changes (user_id, segment_ids)
			SELECT $1, ARRAY[ridden.segment_id]
			FROM (SELECT DISTINCT segment_id FROM segment_efforts
			      WHERE user_id = $1 AND superseded_at IS NULL) ridden`, userID)
		return err
	})
	if err != nil {
		return fmt.Errorf("expand changes of the account: %w", err)
	}
	return nil
}

// FinishCountingBatch deletes the batch's changes. Changes committed since the
// batch was read stay for the next one.
func (db *DB) FinishCountingBatch(ctx context.Context, b CountingBatch) error {
	if _, err := db.Pool.Exec(ctx, `DELETE FROM counting_changes WHERE id = ANY($1)`, b.changeIDs); err != nil {
		return fmt.Errorf("finish counting changes: %w", err)
	}
	return nil
}

// RefreshCountingGear updates the totals of the gear that the batch's
// activities use or that deleted ones used.
func (db *DB) RefreshCountingGear(ctx context.Context, userID string, b CountingBatch) error {
	gear, err := loadGearIDsForUsageActivities(ctx, db.Pool, b.ActivityIDs, userID, false)
	if err != nil {
		return fmt.Errorf("gear of changed activities: %w", err)
	}
	if gear = append(gear, b.gearIDs...); len(gear) == 0 {
		return nil
	}
	return db.refreshUsage(ctx, userID, "", gear, false)
}

// StaleHeatmapActivities returns those of the user's activities ids whose
// heatmap rows do not match their settings: rows of an activity that is
// excluded or virtual, or missing rows of one that is shown. Recordings that
// became secondaries of a group keep their rows: all recordings of a group may
// be drawn, and counting each group once is tracked in #181.
func (db *DB) StaleHeatmapActivities(ctx context.Context, userID string, ids []string) ([]string, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT a.id::text
		FROM activities a
		CROSS JOIN LATERAL (
			SELECT EXISTS (SELECT FROM heatmap_lines h WHERE h.activity_id = a.id) AS lines,
			       EXISTS (SELECT FROM heatmap_points h WHERE h.activity_id = a.id) AS points
		) stored
		WHERE a.user_id = $1 AND a.id = ANY($2::uuid[])
		  AND CASE WHEN a.has_gps AND NOT a.is_virtual AND NOT a.exclude_from_heatmap
		           THEN NOT a.is_group_secondary AND NOT (stored.lines AND stored.points)
		                AND EXISTS (SELECT FROM activity_tracks t WHERE t.activity_id = a.id AND t.track_full IS NOT NULL)
		           ELSE stored.lines OR stored.points END
		ORDER BY a.id`, userID, ids)
	if err != nil {
		return nil, fmt.Errorf("find stale heatmap rows: %w", err)
	}
	stale, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("find stale heatmap rows: %w", err)
	}
	return stale, nil
}

// CountCountingChanges returns the number of the user's pending changes.
func (db *DB) CountCountingChanges(ctx context.Context, userID string) (int64, error) {
	var n int64
	if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM counting_changes WHERE user_id = $1`, userID).Scan(&n); err != nil {
		return 0, fmt.Errorf("count counting changes: %w", err)
	}
	return n, nil
}

// InsertCountingRefreshJob inserts the user's counting_refresh lease job.
// started = false: one is already running for the user and reads the pending
// changes (it checks for new ones when it completes).
func (db *DB) InsertCountingRefreshJob(ctx context.Context, userID string) (bool, error) {
	_, started, err := db.insertUserLeaseJob(ctx, userID, JobTypeCountingRefresh)
	return started, err
}

// StartCountingRefresh starts the user's counting_refresh job when changes are
// pending and wakes this process's lease runner. Call it after the commit of a
// change that can affect what counts. A failure is logged only: the runner's
// sweep starts the job within a tick, as it does for writers that do not call
// this.
func (db *DB) StartCountingRefresh(ctx context.Context, userID string) {
	ctx = context.WithoutCancel(ctx)
	var pending, started bool
	err := db.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT FROM counting_changes WHERE user_id = $1)`, userID).Scan(&pending)
	if err == nil && pending {
		started, err = db.InsertCountingRefreshJob(ctx, userID)
	}
	if err != nil {
		slog.Warn("counting refresh: job not started; the sweep starts it", "user_id", userID, "error", err)
		return
	}
	if started {
		db.wakeLeaseJobRunner(userID)
	}
}

// EnsureCountingRefreshJobs removes the changes of deleted accounts and starts
// a job for every user with pending changes and no running job. It returns how
// many it started (startUserJobs).
func (db *DB) EnsureCountingRefreshJobs(ctx context.Context) (int, error) {
	_, orphanErr := db.Pool.Exec(ctx, `DELETE FROM counting_changes c
		WHERE NOT EXISTS (SELECT FROM users u WHERE u.id = c.user_id)`)
	users, err := db.usersWithoutRunningJob(ctx, "counting_changes", "EXISTS (SELECT FROM users u WHERE u.id = q.user_id)", JobTypeCountingRefresh)
	if err != nil {
		return 0, errors.Join(orphanErr, fmt.Errorf("users with counting changes: %w", err))
	}
	n, err := startUserJobs(users, func(u string) (bool, error) { return db.InsertCountingRefreshJob(ctx, u) })
	return n, errors.Join(orphanErr, err)
}
