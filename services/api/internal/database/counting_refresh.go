package database

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"
)

// CountingBatch holds the changes to acknowledge after refreshing stored
// results and file companions. Separate markers let a worker from before
// companion refresh finish its own work without losing a pending file write.
type CountingBatch struct {
	changeIDs    []int64
	companionIDs []int64
	// CompanionActivities are automatic primaries that took over exclusions.
	CompanionActivities []string
	// ActivityIDs are the changed activities that still exist, the sources
	// of changed fusion results, the results of changed sources, and the
	// multisport legs of all of them. Include group peers and their legs so
	// a primary heatmap exclusion also clears existing tracks of secondaries.
	ActivityIDs []string
	// SegmentIDs have efforts of these activities or of other recordings in
	// their groups, lost those of a deleted one, or were ridden by an account
	// that was deleted, restored or removed.
	SegmentIDs []string
	// Summaries contain texts or objects of an account that was deleted or
	// restored.
	Summaries []CountingSummary
	// CurveDue is false if no activity changed, only an account.
	CurveDue bool
	// gearIDs were used on deleted activities.
	gearIDs []string
}

// collectionMembersSummary is the kind of a CountingSummary for the outline and
// the member counts of a collection.
const collectionMembersSummary = "collection_members"

// CountingSummary names stored numbers to rebuild: those of the reports,
// observations, comments and ratings of an object, or of a collection's
// members.
type CountingSummary struct {
	Kind      string
	ID        string
	VersionID *string
}

func (s CountingSummary) String() string {
	name := s.Kind + " " + s.ID
	if s.VersionID != nil {
		name += " " + *s.VersionID
	}
	return name
}

// Changes is the number of changes in the batch.
func (b CountingBatch) Changes() int { return len(b.changeIDs) + len(b.companionIDs) }

// LoadCountingBatch reads the oldest limit changes of the user. It first
// replaces the marks of a deleted or restored account (expandAccountChanges).
func (db *DB) LoadCountingBatch(ctx context.Context, userID string, limit int) (CountingBatch, error) {
	var b CountingBatch
	if err := db.expandAccountChanges(ctx, userID); err != nil {
		return b, err
	}
	// Whether a fusion result is a group secondary also decides whether its
	// sources count. When sources stop counting, their result takes their
	// place. Whether the primary of a group counts decides for the whole group.
	err := db.Pool.QueryRow(ctx, `
		WITH companions AS (
			SELECT id, activity_id FROM counting_companion_changes
			WHERE user_id = $1 ORDER BY id LIMIT $2
		), changes AS (
			SELECT id, activity_id, segment_ids, gear_ids FROM counting_changes
			WHERE user_id = $1 ORDER BY id LIMIT ($2 - (SELECT count(*) FROM companions))
		), roots AS (
			SELECT activity_id AS id FROM changes
			UNION
			SELECT source_id FROM activity_fusion_memberships
			WHERE user_id = $1 AND merged_id IN (SELECT activity_id FROM changes)
			UNION
			SELECT merged_id FROM activity_fusion_memberships
			WHERE user_id = $1 AND source_id IN (SELECT activity_id FROM changes)
		), affected AS (
			SELECT id FROM activities
			WHERE user_id = $1 AND (id IN (SELECT id FROM roots) OR parent_id IN (SELECT id FROM roots))
		), grouped AS (
			SELECT other.activity_id AS id FROM recording_group_members changed
			JOIN recording_group_members other ON other.group_id = changed.group_id
			WHERE changed.activity_id IN (SELECT id FROM affected)
		), recordings AS (
			SELECT id FROM affected
			UNION
			SELECT id FROM activities
			WHERE user_id = $1 AND (id IN (SELECT id FROM grouped) OR parent_id IN (SELECT id FROM grouped))
		), segments AS (
			SELECT unnest(segment_ids) AS id FROM changes
			UNION
			SELECT segment_id FROM segment_efforts
			WHERE superseded_at IS NULL AND activity_id IN (SELECT id FROM recordings)
		)
		SELECT COALESCE((SELECT array_agg(id) FROM companions), '{}'),
		       COALESCE((SELECT array_agg(DISTINCT activity_id::text ORDER BY activity_id::text) FROM companions), '{}'),
		       EXISTS (SELECT FROM changes WHERE activity_id IS NOT NULL),
		       COALESCE((SELECT array_agg(id ORDER BY id) FROM changes), '{}'),
		       COALESCE((SELECT array_agg(id::text ORDER BY id) FROM recordings), '{}'),
		       COALESCE((SELECT array_agg(id::text ORDER BY id) FROM segments), '{}'),
		       COALESCE((SELECT array_agg(id::text ORDER BY id) FROM gear
		                 WHERE user_id = $1 AND id IN (SELECT unnest(gear_ids) FROM changes)), '{}')`,
		userID, limit).Scan(&b.companionIDs, &b.CompanionActivities, &b.CurveDue, &b.changeIDs, &b.ActivityIDs, &b.SegmentIDs, &b.gearIDs)
	if err != nil {
		return CountingBatch{}, fmt.Errorf("load counting changes: %w", err)
	}
	rows, err := db.Pool.Query(ctx, `
		SELECT summary_kind, summary_id::text, summary_version_id::text FROM counting_changes
		WHERE id = ANY($1) AND summary_kind IS NOT NULL
		GROUP BY summary_kind, summary_id, summary_version_id
		ORDER BY summary_kind, summary_id, summary_version_id`, b.changeIDs)
	if err != nil {
		return CountingBatch{}, fmt.Errorf("load summaries to refresh: %w", err)
	}
	if b.Summaries, err = pgx.CollectRows(rows, pgx.RowToStructByPos[CountingSummary]); err != nil {
		return CountingBatch{}, fmt.Errorf("load summaries to refresh: %w", err)
	}
	return b, nil
}

// expandAccountChanges replaces the marks that the account was deleted or
// restored by one change per segment it rode and per summary it is part of, so
// that a large account is worked through in batches. A mark is visible once the
// change of the account is committed, so what was stored until then is covered.
func (db *DB) expandAccountChanges(ctx context.Context, userID string) error {
	err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		marks, err := tx.Exec(ctx, `
			DELETE FROM counting_changes
			WHERE user_id = $1 AND activity_id IS NULL AND segment_ids = '{}' AND summary_kind IS NULL`, userID)
		if err != nil || marks.RowsAffected() == 0 {
			return err
		}
		// Its own statement: with a condition on the deleted marks, the server
		// can fail to plan the DISTINCT over the chunks of the efforts.
		if _, err = tx.Exec(ctx, `
			INSERT INTO counting_changes (user_id, segment_ids)
			SELECT $1, ARRAY[ridden.segment_id]
			FROM (SELECT DISTINCT segment_id FROM segment_efforts
			      WHERE user_id = $1 AND superseded_at IS NULL) ridden`, userID); err != nil {
			return err
		}
		// Observations with an activity are not part of the summary.
		if _, err = tx.Exec(ctx, `
			INSERT INTO counting_changes (user_id, summary_kind, summary_id, summary_version_id)
			SELECT $1, kind, id, version_id FROM (
				SELECT overlay_subject_kind, subject_id, target_version_id FROM target_reports WHERE author_user_id = $1
				UNION
				SELECT overlay_subject_kind, subject_id, target_version_id FROM target_user_content WHERE user_id = $1
				UNION
				SELECT overlay_subject_kind, subject_id, target_version_id FROM target_activity_observations
				WHERE user_id = $1 AND activity_id IS NULL
			) written (kind, id, version_id)`, userID); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `
			INSERT INTO counting_changes (user_id, summary_kind, summary_id)
			SELECT $1, $2, collection_id FROM (
				SELECT m.collection_id
				FROM (
					SELECT 'course' AS kind, id FROM segments WHERE created_by = $1
					UNION ALL
					SELECT 'route_publication', rcp.id
					FROM route_course_publications rcp JOIN segments s ON s.id = rcp.course_segment_id
					WHERE s.created_by = $1
					UNION ALL
					SELECT 'place', id FROM target_places WHERE owner_user_id = $1
					UNION ALL
					SELECT 'region', id FROM target_regions WHERE owner_user_id = $1
					UNION ALL
					SELECT 'collection', id FROM target_collections WHERE owner_user_id = $1
				) own
				JOIN target_collection_members m ON m.member_kind = own.kind AND m.member_id = own.id AND m.removed_at IS NULL
				UNION
				SELECT id FROM target_collections WHERE owner_user_id = $1
			) counted`, userID, collectionMembersSummary)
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
	if _, err := db.Pool.Exec(ctx, `
		WITH finished AS (DELETE FROM counting_companion_changes WHERE id = ANY($2))
		DELETE FROM counting_changes WHERE id = ANY($1)`, b.changeIDs, b.companionIDs); err != nil {
		return fmt.Errorf("finish counting changes: %w", err)
	}
	return nil
}

// RefreshCountingSummary rebuilds the stored numbers. An object that has none
// is gone or was never written about.
func (db *DB) RefreshCountingSummary(ctx context.Context, s CountingSummary) error {
	return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		if s.Kind == collectionMembersSummary {
			return rebuildTargetCollectionSummaryTx(ctx, tx, s.ID)
		}
		var stored bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (SELECT FROM target_overlay_summary_projection
			               WHERE overlay_subject_kind = $1 AND subject_id = $2 AND target_version_id IS NOT DISTINCT FROM $3)`,
			s.Kind, s.ID, s.VersionID).Scan(&stored); err != nil || !stored {
			return err
		}
		return rebuildTargetOverlaySummaryTx(ctx, tx, s.Kind, s.ID, s.VersionID)
	})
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

// countingQueues includes both kinds of work even when a previous worker
// already handled all the changes to stored results.
const countingQueues = `(SELECT user_id FROM counting_changes UNION ALL SELECT user_id FROM counting_companion_changes)`

// CountCountingChanges returns the number of the user's pending changes.
func (db *DB) CountCountingChanges(ctx context.Context, userID string) (int64, error) {
	var n int64
	if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM `+countingQueues+` q WHERE user_id = $1`, userID).Scan(&n); err != nil {
		return 0, fmt.Errorf("count counting changes: %w", err)
	}
	return n, nil
}

// InsertCountingRefreshJob inserts the user's counting_refresh lease job.
// See insertUserLeaseJob for when the job is skipped.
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
	err := db.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT FROM `+countingQueues+` q WHERE user_id = $1)`, userID).Scan(&pending)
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
	_, orphanErr := db.Pool.Exec(ctx, `
		WITH removed AS (DELETE FROM counting_companion_changes c
		                 WHERE NOT EXISTS (SELECT FROM users u WHERE u.id = c.user_id))
		DELETE FROM counting_changes c
		WHERE NOT EXISTS (SELECT FROM users u WHERE u.id = c.user_id)`)
	users, err := db.usersWithoutRunningJob(ctx, countingQueues, "EXISTS (SELECT FROM users u WHERE u.id = q.user_id)", JobTypeCountingRefresh)
	if err != nil {
		return 0, errors.Join(orphanErr, fmt.Errorf("users with counting changes: %w", err))
	}
	n, err := startUserJobs(users, func(u string) (bool, error) { return db.InsertCountingRefreshJob(ctx, u) })
	return n, errors.Join(orphanErr, err)
}
