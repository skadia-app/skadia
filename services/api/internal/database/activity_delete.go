package database

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
)

func (db *DB) DeleteActivity(ctx context.Context, userID, id string) error {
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
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("delete activity: commit: %w", err)
	}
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
	if _, err := tx.Exec(ctx,
		`DELETE FROM activities WHERE id = $1 AND user_id = $2 AND sport_type = 'multisport'`,
		parentID, userID); err != nil {
		return fmt.Errorf("delete multisport parent: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("delete multisport parent: commit: %w", err)
	}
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
	if _, cleanErr := db.Pool.Exec(ctx, cleanQuery, cleanArgs...); cleanErr != nil {
		slog.Warn("delete activities: failed to clean sport conflict queue", "error", cleanErr)
	}

	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("delete activities: begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := forceCustomPlanTx(ctx, tx); err != nil {
		return 0, fmt.Errorf("delete activities: %w", err)
	}
	groupFlags := snapshotRecordingGroupFlagsBestEffort(ctx, tx, userID, ids)
	// Activities whose value decisions use a deleted one as group source
	// are re-checked; queued before the delete clears the reference.
	recheckUsers, err := enqueueValueDecisionDependentsTx(ctx, tx, userID, ids)
	if err != nil {
		return 0, fmt.Errorf("delete activities: %w", err)
	}

	query := fmt.Sprintf(`DELETE FROM activities WHERE user_id = $1 AND id IN (%s)`,
		strings.Join(placeholders, ", "))
	result, err := tx.Exec(ctx, query, args...)
	if err != nil {
		return 0, fmt.Errorf("delete activities: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("delete activities: commit: %w", err)
	}
	db.refreshGroupsAfterActivityDelete(userID, ids, groupFlags)
	db.StartQueuedRecompute(ctx, recheckUsers...)
	return result.RowsAffected(), nil
}
