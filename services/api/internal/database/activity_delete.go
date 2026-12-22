package database

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

func (db *DB) DeleteActivity(ctx context.Context, userID, id string) error {
	return db.deleteActivity(ctx, userID, id, nil)
}

// DeleteRevertedFusionResult deletes a result after its source links were
// restored. Snapshot its current gear too: it may have been reassigned since
// fusion, and deleting its assignment must reset that gear's usage.
func (db *DB) DeleteRevertedFusionResult(ctx context.Context, userID, id string, sourceIDs []string) error {
	return db.deleteActivity(ctx, userID, id, sourceIDs)
}

func (db *DB) deleteActivity(ctx context.Context, userID, id string, restoredSourceIDs []string) error {
	// Clean up any pending sport conflict queue entries for this activity
	_ = db.ResolveImportQueueByActivity(ctx, userID, id)

	// Snapshot group flags and delete in one transaction so the refresh sees
	// exactly the group state the delete started from.
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("delete activity: begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	// Custom plans keep the cascade to activity_streams a direct delete of the
	// activity's compressed batches (see forceCustomPlanTx).
	if err := forceCustomPlanTx(ctx, tx); err != nil {
		return fmt.Errorf("delete activity: %w", err)
	}
	lockedDeleteIDs, err := lockOwnedActivityDeleteTargets(ctx, tx, userID, []string{id})
	if err != nil {
		return fmt.Errorf("delete activity: lock gear deletion target: %w", err)
	}
	usage, err := snapshotActivityGearForDeleteTx(ctx, tx, userID, lockedDeleteIDs, restoredSourceIDs)
	if err != nil {
		return fmt.Errorf("delete activity: snapshot gear: %w", err)
	}

	groupFlags := snapshotRecordingGroupFlagsBestEffort(ctx, tx, userID, []string{id})
	// Activities whose value decisions use the deleted one as group source
	// are re-checked; queued before the delete clears the reference.
	recheckUsers, err := enqueueValueDecisionDependentsTx(ctx, tx, userID, []string{id})
	if err != nil {
		return fmt.Errorf("delete activity: %w", err)
	}
	result, err := tx.Exec(ctx, `DELETE FROM activities WHERE id = $1 AND user_id = $2`, id, userID)
	if err != nil {
		return fmt.Errorf("delete activity: %w", err)
	}
	if result.RowsAffected() == 0 {
		return ErrActivityNotFound
	}
	if err := updateParentsAfterDeleteTx(ctx, tx, usage.retainedParentIDs); err != nil {
		return fmt.Errorf("delete activity: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("delete activity: commit: %w", err)
	}
	db.refreshGearAfterActivityDelete(ctx, userID, usage)
	db.refreshGroupsAfterActivityDelete(userID, []string{id}, groupFlags)
	db.StartQueuedRecompute(ctx, recheckUsers...)
	return nil
}

// DeleteMultisportParent deletes the multisport group parent parentID of
// userID. The caller releases the group's children first. A parent that no
// longer exists is not an error.
func (db *DB) DeleteMultisportParent(ctx context.Context, userID, parentID string) error {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("delete multisport parent: begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	// The parent has no stream rows, but the cascade still runs per chunk of
	// activity_streams; custom plans keep it from decompressing them.
	if err := forceCustomPlanTx(ctx, tx); err != nil {
		return fmt.Errorf("delete multisport parent: %w", err)
	}
	var lockedID string
	err = tx.QueryRow(ctx, `SELECT id::text FROM activities
		WHERE id = $1 AND user_id = $2 AND sport_type = 'multisport' FOR UPDATE`, parentID, userID).Scan(&lockedID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("delete multisport parent: lock parent: %w", err)
	}
	deletedIDs := []string{lockedID}
	usage, err := snapshotActivityGearForDeleteTx(ctx, tx, userID, deletedIDs, nil)
	if err != nil {
		return fmt.Errorf("delete multisport parent: snapshot gear: %w", err)
	}
	groupFlags := snapshotRecordingGroupFlagsBestEffort(ctx, tx, userID, deletedIDs)
	if _, err := tx.Exec(ctx,
		`DELETE FROM activities WHERE id = $1 AND user_id = $2 AND sport_type = 'multisport'`,
		lockedID, userID); err != nil {
		return fmt.Errorf("delete multisport parent: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("delete multisport parent: commit: %w", err)
	}
	db.refreshGearAfterActivityDelete(ctx, userID, usage)
	db.refreshGroupsAfterActivityDelete(userID, deletedIDs, groupFlags)
	return nil
}

// refreshGroupsAfterActivityDelete schedules the refresh of gear totals and
// heatmap rows for remaining recording group members whose is_group_secondary
// flag changed because a deleted activity left its group (the membership
// trigger dissolves groups below two members or picks a new primary). The
// deletion itself has already succeeded, so the refresh runs detached and
// failures are logged.
func (db *DB) refreshGroupsAfterActivityDelete(userID string, deletedIDs []string, before RecordingGroupFlagSnapshot) {
	db.ScheduleRecordingGroupFlagRefresh(before, "source", "delete activity", "deleted_activity_ids", deletedIDs)
}

// DeleteActivities deletes multiple activities by ID that belong to the given user.
// Returns the number of rows deleted. Activities not owned by userID are silently ignored.
func (db *DB) DeleteActivities(ctx context.Context, userID string, ids []string) (int64, error) {
	return db.deleteActivities(ctx, userID, ids, nil, nil)
}

func (db *DB) deleteActivities(ctx context.Context, userID string, ids, selectedIDs, expectedIDs []string) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	// userID is $1; activity IDs start at $2
	args := make([]any, 0, len(ids)+1)
	args = append(args, userID)
	placeholders := make([]string, len(ids))
	for i, id := range ids {
		args = append(args, id)
		placeholders[i] = fmt.Sprintf("$%d", i+2)
	}
	// Clean up sport conflict queue entries for the deleted activities
	cleanArgs := make([]any, 0, len(ids)+1)
	cleanArgs = append(cleanArgs, userID)
	cleanPlaceholders := make([]string, len(ids))
	for i, id := range ids {
		cleanArgs = append(cleanArgs, id)
		cleanPlaceholders[i] = fmt.Sprintf("metadata->>'activity_id' = $%d", i+2)
	}
	cleanQuery := fmt.Sprintf(
		`UPDATE import_queue SET status = 'resolved', resolved_at = NOW()
		 WHERE user_id = $1 AND queue_type = 'sport_conflict' AND status = 'pending'
		 AND (%s)`,
		strings.Join(cleanPlaceholders, " OR "))
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("delete activities: begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if selectedIDs != nil {
		if err := lockActivityDeleteSelection(ctx, tx, userID, selectedIDs, expectedIDs); err != nil {
			return 0, err
		}
	}
	// Resolving the conflict queue belongs to the same transaction as the
	// deletion. A failed delete must leave the pending work intact.
	if _, err := tx.Exec(ctx, cleanQuery, cleanArgs...); err != nil {
		return 0, fmt.Errorf("delete activities: resolve conflict queue: %w", err)
	}

	if err := forceCustomPlanTx(ctx, tx); err != nil {
		return 0, fmt.Errorf("delete activities: %w", err)
	}
	// Checked selections already locked and revalidated every delete target.
	// The direct path must acquire the same sorted target locks before reading
	// memberships: a fusion may commit new links while that lock waits.
	lockedDeleteIDs := ids
	if selectedIDs == nil {
		lockedDeleteIDs, err = lockOwnedActivityDeleteTargets(ctx, tx, userID, ids)
		if err != nil {
			return 0, fmt.Errorf("delete activities: lock gear deletion targets: %w", err)
		}
	}
	usage, err := snapshotActivityGearForDeleteTx(ctx, tx, userID, lockedDeleteIDs, nil)
	if err != nil {
		return 0, fmt.Errorf("delete activities: snapshot gear: %w", err)
	}

	groupFlags := snapshotRecordingGroupFlagsBestEffort(ctx, tx, userID, ids)
	// Activities whose value decisions use a deleted one as group source
	// are re-checked; queued before the delete clears the reference.
	recheckUsers, err := enqueueValueDecisionDependentsTx(ctx, tx, userID, ids)
	if err != nil {
		return 0, fmt.Errorf("delete activities: %w", err)
	}

	// Photo rows cascade with their activity. Snapshot only this selection's
	// owned photos so bookmark cleanup never becomes an orphan sweep.
	rows, err := tx.Query(ctx, `SELECT p.id::text FROM activity_photos p
		JOIN activities a ON a.id = p.activity_id
		WHERE p.user_id = $1 AND a.user_id = $1 AND a.id = ANY($2::uuid[])`, userID, ids)
	if err != nil {
		return 0, fmt.Errorf("delete activities: collect photo attachments: %w", err)
	}
	photoIDs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, fmt.Errorf("delete activities: collect photo attachments: %w", err)
	}

	query := fmt.Sprintf(`DELETE FROM activities WHERE user_id = $1 AND id IN (%s) RETURNING id::text`,
		strings.Join(placeholders, ", "))
	rows, err = tx.Query(ctx, query, args...)
	if err != nil {
		return 0, fmt.Errorf("delete activities: %w", err)
	}
	deletedIDs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, fmt.Errorf("delete activities: %w", err)
	}
	// Attachments are polymorphic bookmarks without entity FKs. Remove only
	// links to deleted entities, before storage checks for surviving links.
	// A photo moved out of the selection remains live and keeps its bookmarks.
	if _, err := tx.Exec(ctx, `DELETE FROM file_attachments a WHERE a.user_id = $1 AND (
		(a.entity_type = 'activities' AND a.entity_id = ANY($2::uuid[])) OR
		(a.entity_type = 'activity_photos' AND a.entity_id = ANY($3::uuid[]) AND
			NOT EXISTS (SELECT 1 FROM activity_photos p WHERE p.id = a.entity_id)))`, userID, deletedIDs, photoIDs); err != nil {
		return 0, fmt.Errorf("delete activities: remove attachments: %w", err)
	}
	if err := updateParentsAfterDeleteTx(ctx, tx, usage.retainedParentIDs); err != nil {
		return 0, fmt.Errorf("delete activities: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("delete activities: commit: %w", err)
	}
	db.refreshGearAfterActivityDelete(ctx, userID, usage)
	db.refreshGroupsAfterActivityDelete(userID, ids, groupFlags)
	db.StartQueuedRecompute(ctx, recheckUsers...)
	return int64(len(deletedIDs)), nil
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
		affectedIDs, err := activityDeleteIDs(ctx, tx, userID, roots)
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
		currentIDs, err := activityDeleteIDs(refreshCtx, db.Pool, userID, snapshot.retainedRoots)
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
