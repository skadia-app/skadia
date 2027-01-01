package database

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

// DeleteActivity deletes one owned activity, or returns ErrActivityNotFound.
func (db *DB) DeleteActivity(ctx context.Context, userID, id string) error {
	deleted, err := db.DeleteActivities(ctx, userID, []string{id})
	if err == nil && deleted == 0 {
		return ErrActivityNotFound
	}
	return err
}

// LockRevertedFusionTx locks what reverting the fusion id changes: the stream
// of the result first, then the result and its sources in ID order. It returns
// ErrActivityNotFound when the result no longer exists.
func LockRevertedFusionTx(ctx context.Context, tx pgx.Tx, userID, id string, sourceIDs []string) error {
	if err := LockActivityStreamsTx(ctx, tx, id); err != nil {
		return err
	}
	locked, err := lockOwnedActivityDeleteTargets(ctx, tx, userID, append([]string{id}, sourceIDs...))
	if err != nil {
		return fmt.Errorf("lock reverted fusion: %w", err)
	}
	if !slices.Contains(locked, id) {
		return ErrActivityNotFound
	}
	return nil
}

// DeleteRevertedFusionTx deletes a result in the transaction that restored its
// source links. The result's own gear counts too: it may have been reassigned
// since the merge.
func DeleteRevertedFusionTx(ctx context.Context, tx pgx.Tx, userID, id string, sourceIDs []string) (ActivityDeletion, error) {
	// Only the reverted result is exempt from reopening the comparison.
	result, err := uuid.Parse(id)
	if err != nil {
		return ActivityDeletion{}, err
	}
	if err := dbaccount.SetLocal(ctx, tx, "skadia.reverted_fusion", result.String()); err != nil {
		return ActivityDeletion{}, err
	}
	deletion, err := deleteActivitiesTx(ctx, tx, userID, []string{id}, sourceIDs)
	if err == nil && len(deletion.deletedIDs) == 0 {
		err = ErrActivityNotFound
	}
	return deletion, err
}

// DeleteActivities deletes multiple activities by ID that belong to the given user.
// Returns the number of rows deleted. Activities not owned by userID are silently ignored.
func (db *DB) DeleteActivities(ctx context.Context, userID string, ids []string) (int64, error) {
	return db.deleteActivities(ctx, userID, ids, nil)
}

// A plan, if given, must still hold once its activities are locked.
func (db *DB) deleteActivities(ctx context.Context, userID string, ids []string, plan *ActivityDeletionPlan) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	// Activities cannot be deleted under a stricter level, which the database
	// may have as its default.
	opts := pgx.TxOptions{IsoLevel: pgx.ReadCommitted}
	var deletion ActivityDeletion
	err := db.beginWithDeadlockRetry(ctx, opts, SegmentEffortAttempts, func(tx pgx.Tx) error {
		// Membership and gear may have changed while the aborted attempt waited.
		if plan != nil {
			if err := lockPlannedActivitiesTx(ctx, tx, userID, *plan); err != nil {
				return err
			}
		}
		var err error
		deletion, err = deleteActivitiesTx(ctx, tx, userID, ids, nil)
		return err
	})
	if err != nil {
		return 0, err
	}
	db.FinishActivityDeletion(ctx, deletion)
	return int64(len(deletion.deletedIDs)), nil
}

// ActivityDeletion holds what FinishActivityDeletion needs once the
// transaction of deleteActivitiesTx has committed.
type ActivityDeletion struct {
	userID       string
	deletedIDs   []string
	usage        activityDeleteGearSnapshot
	recheckUsers []string
}

// deleteActivitiesTx deletes single recordings, selections and reverted fusion
// results. Files are not touched: the caller lists them before and removes them
// after the commit, when it also calls FinishActivityDeletion.
// restoredSourceIDs become visible with the deletion, but no longer have a link
// to the deleted activities.
func deleteActivitiesTx(ctx context.Context, tx pgx.Tx, userID string, ids, restoredSourceIDs []string) (ActivityDeletion, error) {
	deletion := ActivityDeletion{userID: userID}
	// Lock before reading memberships: a fusion may commit new links while the
	// lock waits. Targets the caller has locked already are locked again.
	lockedIDs, err := lockOwnedActivityDeleteTargets(ctx, tx, userID, ids)
	if err != nil {
		return deletion, fmt.Errorf("delete activities: lock targets: %w", err)
	}
	marks, err := recordingMarksTx(ctx, tx, userID, lockedIDs)
	if err != nil {
		return deletion, fmt.Errorf("delete activities: %w", err)
	}
	// Resolving the conflict queue belongs to the same transaction as the
	// deletion. A failed delete must leave the pending work intact.
	if _, err := tx.Exec(ctx, `UPDATE import_queue SET status = 'resolved', resolved_at = NOW()
		WHERE user_id = $1 AND `+openSportQuestionSQL+` AND metadata->>'activity_id' = ANY($2::text[])`, userID, ids); err != nil {
		return deletion, fmt.Errorf("delete activities: resolve conflict queue: %w", err)
	}
	deletion.usage, err = snapshotActivityGearForDeleteTx(ctx, tx, userID, lockedIDs, restoredSourceIDs)
	if err != nil {
		return deletion, fmt.Errorf("delete activities: snapshot gear: %w", err)
	}
	// Activities whose value decisions use a deleted one as group source
	// are re-checked; queued before the delete clears the reference.
	deletion.recheckUsers, err = enqueueValueDecisionDependentsTx(ctx, tx, userID, ids)
	if err != nil {
		return deletion, fmt.Errorf("delete activities: %w", err)
	}

	photoTies, err := returnActivityPhotosTx(ctx, tx, userID, ids, restoredSourceIDs)
	if err != nil {
		return deletion, fmt.Errorf("delete activities: %w", err)
	}
	// The other photo rows cascade with their activity. Snapshot only this
	// selection's owned photos so bookmark cleanup never becomes an orphan sweep.
	rows, err := tx.Query(ctx, `SELECT p.id::text FROM activity_photos p
		JOIN activities a ON a.id = p.activity_id
		WHERE p.user_id = $1 AND a.user_id = $1 AND a.id = ANY($2::uuid[])`, userID, ids)
	if err != nil {
		return deletion, fmt.Errorf("delete activities: collect photo attachments: %w", err)
	}
	photoIDs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return deletion, fmt.Errorf("delete activities: collect photo attachments: %w", err)
	}

	// Lifts that counted only by the switch of a multisport activity are left
	// out of the results of its legs from now on.
	rows, err = tx.Query(ctx, `
		SELECT leg.id::text FROM activities leg JOIN activities whole ON whole.id = leg.parent_id AND whole.user_id = leg.user_id
		WHERE leg.user_id = $1 AND whole.id = ANY($2::uuid[]) AND leg.id <> ALL($2::uuid[])
		  AND whole.exclude_lift_subtraction AND leg.lift_count > 0`, userID, ids)
	if err != nil {
		return deletion, fmt.Errorf("delete activities: collect legs with lifts: %w", err)
	}
	withLifts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return deletion, fmt.Errorf("delete activities: collect legs with lifts: %w", err)
	}
	if _, err := detachMultisportLegs(ctx, tx, userID, ids); err != nil {
		return deletion, fmt.Errorf("delete activities: %w", err)
	}
	// Only now: other writers also lock an activity before its queue row.
	if len(withLifts) > 0 {
		if _, err := enqueueDerivedRecomputeOfTx(ctx, tx, false, `SELECT unnest($1::uuid[])`, withLifts); err != nil {
			return deletion, fmt.Errorf("delete activities: %w", err)
		}
		deletion.recheckUsers = append(deletion.recheckUsers, userID)
	}
	rows, err = tx.Query(ctx, `DELETE FROM activities WHERE user_id = $1 AND id = ANY($2::uuid[]) RETURNING id::text`, userID, ids)
	if err != nil {
		return deletion, fmt.Errorf("delete activities: %w", err)
	}
	deletion.deletedIDs, err = pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return deletion, fmt.Errorf("delete activities: %w", err)
	}
	if err := retargetActivityPhotoTiesTx(ctx, tx, userID, photoTies); err != nil {
		return deletion, fmt.Errorf("delete activities: %w", err)
	}
	// Attachments are polymorphic bookmarks without entity FKs. Remove only
	// links to deleted entities, before storage checks for surviving links.
	// A photo moved out of the selection remains live and keeps its bookmarks.
	if _, err := tx.Exec(ctx, `DELETE FROM file_attachments a WHERE a.user_id = $1 AND (
		(a.entity_type = 'activities' AND a.entity_id = ANY($2::uuid[])) OR
		(a.entity_type = 'activity_photos' AND a.entity_id = ANY($3::uuid[]) AND
			NOT EXISTS (SELECT 1 FROM activity_photos p WHERE p.id = a.entity_id)))`, userID, deletion.deletedIDs, photoIDs); err != nil {
		return deletion, fmt.Errorf("delete activities: remove attachments: %w", err)
	}
	if err := updateParentsAfterDeleteTx(ctx, tx, deletion.usage.retainedParentIDs); err != nil {
		return deletion, fmt.Errorf("delete activities: %w", err)
	}
	if err := rememberDeletedActivitiesTx(ctx, tx, userID, deletion.deletedIDs, marks, len(restoredSourceIDs) > 0); err != nil {
		return deletion, fmt.Errorf("delete activities: %w", err)
	}
	return deletion, nil
}

// rememberDeletedActivitiesTx stores the marks of deleted activities, with the
// Garmin entries that belonged to them. reverted means that their recordings
// are still there as the sources of a fusion.
func rememberDeletedActivitiesTx(ctx context.Context, tx pgx.Tx, userID string, ids []string, marks recordingMarks, reverted bool) error {
	// Held before the entries like everywhere, so that no decision about them
	// comes between forgetting and remembering.
	if _, err := tx.Exec(ctx, `SELECT 1 FROM garmin_connections WHERE user_id = $1 FOR UPDATE`, userID); err != nil {
		return fmt.Errorf("lock Garmin connection: %w", err)
	}
	garminIDs, err := forgetGarminEntriesTx(ctx, tx, userID, ids, marks.garminIDs)
	if err != nil {
		return err
	}
	if reverted {
		marks.entries = nil
	} else {
		marks.garminIDs = garminIDs
	}
	return rememberDeletedRecordingsTx(ctx, tx, userID, marks)
}

// FinishActivityDeletion refreshes what the committed deletion affects.
func (db *DB) FinishActivityDeletion(ctx context.Context, d ActivityDeletion) {
	db.refreshGearAfterActivityDelete(ctx, d.userID, d.usage)
	db.StartCountingRefresh(ctx, d.userID)
	db.StartQueuedRecompute(ctx, d.recheckUsers...)
}

// Lock the owned activities selected for deletion and the multisport parents
// that remain, whose totals change with it, in one pass in ID order. A replay
// locks a leg and its parent in the same order. Membership discovery runs in
// the next statement. Returns the locked targets without the parents.
func lockOwnedActivityDeleteTargets(ctx context.Context, tx pgx.Tx, userID string, deletedIDs []string) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT id::text, id = ANY($2::uuid[]) FROM activities
		WHERE user_id = $1 AND (id = ANY($2::uuid[]) OR id::text IN (
			SELECT `+multisportParentIDSQL+` FROM activities a WHERE a.user_id = $1 AND a.id = ANY($2::uuid[])))
		ORDER BY id FOR UPDATE`, userID, deletedIDs)
	if err != nil {
		return nil, err
	}
	var targets []string
	var id string
	var target bool
	_, err = pgx.ForEachRow(rows, []any{&id, &target}, func() error {
		if target {
			targets = append(targets, id)
		}
		return nil
	})
	return targets, err
}

// Collect source roots before memberships cascade, plus hidden deleted
// parents whose retained legs will become visible. The delete targets must
// already be locked: a fusion may have committed while those locks waited.
func loadActivityDeleteVisibilityRoots(ctx context.Context, tx pgx.Tx, userID string, lockedDeleteIDs []string) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT a.id::text FROM activities a
		WHERE a.user_id = $1 AND (
            (a.id = ANY($2::uuid[]) AND NOT (`+visibleActivityFilter+`))
            OR EXISTS (
                SELECT 1 FROM activity_fusion_memberships fm
                JOIN activities merged ON merged.id = fm.merged_id AND merged.user_id = fm.user_id
                WHERE fm.user_id = $1 AND fm.merged_id = ANY($2::uuid[])
                  AND a.id = fm.source_id))
		ORDER BY a.id`, userID, lockedDeleteIDs)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// activitiesWithDirectLegs returns the owned activities among ids and their
// direct legs, whose gear is counted instead of that of a multisport activity.
func activitiesWithDirectLegs(ctx context.Context, q Querier, userID string, ids []string) ([]string, error) {
	rows, err := q.Query(ctx, `SELECT a.id::text FROM activities a
		WHERE a.user_id = $1 AND (a.id = ANY($2::uuid[]) OR a.parent_id IN (
			SELECT id FROM activities WHERE user_id = $1 AND id = ANY($2::uuid[])))
		ORDER BY a.id`, userID, ids)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

type activityDeleteGearSnapshot struct {
	deletedGearIDs      []string
	retainedActivityIDs []string
	retainedRoots       []string
	// retainedParentIDs are the surviving multisport parents of deleted legs,
	// sorted. Their totals change with the delete (updateParentsAfterDeleteTx).
	retainedParentIDs []string
}

// Snapshot direct assignments on every locked delete target independently of
// the fusion links, which may have already been cleared by a partial revert.
// Only visibility-changing roots expand into retained legs. Read retained
// assignments after commit, without creating a second activity lock order.
func snapshotActivityGearForDeleteTx(ctx context.Context, tx pgx.Tx, userID string, lockedDeleteIDs, restoredSourceIDs []string) (activityDeleteGearSnapshot, error) {
	var snapshot activityDeleteGearSnapshot
	if len(lockedDeleteIDs) == 0 {
		return snapshot, nil
	}
	roots, err := loadActivityDeleteVisibilityRoots(ctx, tx, userID, lockedDeleteIDs)
	if err != nil {
		return snapshot, fmt.Errorf("collect visibility roots: %w", err)
	}
	roots = append(roots, restoredSourceIDs...)
	if len(roots) > 0 {
		affectedIDs, err := activitiesWithDirectLegs(ctx, tx, userID, roots)
		if err != nil {
			return snapshot, fmt.Errorf("collect affected legs: %w", err)
		}
		deleting := make(map[string]bool, len(lockedDeleteIDs))
		for _, id := range lockedDeleteIDs {
			deleting[id] = true
		}
		isDeleting := func(id string) bool { return deleting[id] }
		snapshot.retainedActivityIDs = slices.DeleteFunc(affectedIDs, isDeleting)
		snapshot.retainedRoots = slices.DeleteFunc(roots, isDeleting)
	}

	parentRows, err := tx.Query(ctx, `SELECT DISTINCT a.parent_id::text FROM activities a
		WHERE a.user_id = $1 AND a.id = ANY($2::uuid[])
		  AND `+multisportParentIDSQL+` IS NOT NULL AND a.parent_id <> ALL($2::uuid[])
		ORDER BY 1`, userID, lockedDeleteIDs)
	if err != nil {
		return snapshot, fmt.Errorf("collect parents of deleted legs: %w", err)
	}
	if snapshot.retainedParentIDs, err = pgx.CollectRows(parentRows, pgx.RowTo[string]); err != nil {
		return snapshot, fmt.Errorf("collect parents of deleted legs: %w", err)
	}
	// The parent's own gear counts its totals.
	snapshot.retainedActivityIDs = append(snapshot.retainedActivityIDs, snapshot.retainedParentIDs...)

	rows, err := tx.Query(ctx, `SELECT aga.gear_id::text FROM activity_gear_assignments aga
		JOIN gear g ON g.id = aga.gear_id AND g.user_id = aga.user_id
		WHERE aga.user_id = $1 AND aga.activity_id = ANY($2::uuid[])
		ORDER BY aga.id FOR UPDATE OF aga`, userID, lockedDeleteIDs)
	if err != nil {
		return snapshot, err
	}
	gearIDs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return snapshot, err
	}
	slices.Sort(gearIDs)
	snapshot.deletedGearIDs = slices.Compact(gearIDs)
	return snapshot, nil
}

// updateParentsAfterDeleteTx takes deleted legs out of the totals of their
// multisport parents, in the transaction that deleted them. A parent that
// lost its last leg keeps its row and has no totals.
func updateParentsAfterDeleteTx(ctx context.Context, tx pgx.Tx, parentIDs []string) error {
	for _, id := range parentIDs {
		aggregated, err := aggregateParentMetrics(ctx, tx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err == nil && !aggregated {
			_, err = tx.Exec(ctx, `UPDATE activities SET ended_at = NULL, elapsed_time_s = NULL, timer_time_s = NULL,
				moving_time_s = NULL, distance_m = NULL, elevation_gain_m = NULL, elevation_loss_m = NULL,
				total_calories = NULL, has_gps = false WHERE id = $1`, id)
		}
		if err != nil {
			return fmt.Errorf("update multisport parent: %w", err)
		}
	}
	return nil
}

// The deletion has committed. Refresh its affected gear once per ID without
// turning a refresh failure into a misleading failed-delete response.
func (db *DB) refreshGearAfterActivityDelete(ctx context.Context, userID string, snapshot activityDeleteGearSnapshot) {
	if len(snapshot.deletedGearIDs) == 0 && len(snapshot.retainedActivityIDs) == 0 && len(snapshot.retainedRoots) == 0 {
		return
	}
	refreshCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if len(snapshot.retainedRoots) > 0 {
		// Include legs now attached to surviving sources, without losing the
		// pre-delete IDs whose link was already detached by the cascade.
		currentIDs, err := activitiesWithDirectLegs(refreshCtx, db.Pool, userID, snapshot.retainedRoots)
		if err != nil {
			slog.Warn("delete activity: load current fusion gear activities failed", "error", err)
		} else {
			snapshot.retainedActivityIDs = append(snapshot.retainedActivityIDs, currentIDs...)
		}
	}
	retainedGearIDs, err := loadGearIDsForUsageActivities(refreshCtx, db.Pool, snapshot.retainedActivityIDs, userID, false)
	if err != nil {
		slog.Warn("delete activity: load retained activity gear failed", "error", err)
	}
	if err := db.refreshUsage(refreshCtx, userID, "", append(snapshot.deletedGearIDs, retainedGearIDs...), false); err != nil {
		slog.Warn("delete activity: refresh gear usage failed", "error", err)
	}
}
