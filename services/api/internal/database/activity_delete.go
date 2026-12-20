package database

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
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
	affectedGearIDs, err := listGearIDsForDeletedActivitiesOn(ctx, tx, userID, []string{id})
	if err != nil {
		return fmt.Errorf("delete activity: collect gear ids: %w", err)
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
	db.refreshGearAfterActivityDelete(ctx, userID, affectedGearIDs)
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

func (db *DB) refreshGearAfterActivityDelete(ctx context.Context, userID string, gearIDs []string) {
	if len(gearIDs) == 0 {
		return
	}
	gearCtx, gearCancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer gearCancel()
	if err := db.RefreshGearUsageForIDs(gearCtx, userID, gearIDs); err != nil {
		slog.Warn("delete activity: refresh gear usage failed", "user_id", userID, "error", err)
	}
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
	groupFlags := snapshotRecordingGroupFlagsBestEffort(ctx, tx, userID, ids)
	// Activities whose value decisions use a deleted one as group source
	// are re-checked; queued before the delete clears the reference.
	recheckUsers, err := enqueueValueDecisionDependentsTx(ctx, tx, userID, ids)
	if err != nil {
		return 0, fmt.Errorf("delete activities: %w", err)
	}
	affectedGearIDs, err := listGearIDsForDeletedActivitiesOn(ctx, tx, userID, ids)
	if err != nil {
		return 0, fmt.Errorf("delete activities: collect gear ids: %w", err)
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
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("delete activities: commit: %w", err)
	}
	if len(deletedIDs) > 0 {
		db.refreshGearAfterActivityDelete(ctx, userID, affectedGearIDs)
	}
	db.refreshGroupsAfterActivityDelete(userID, ids, groupFlags)
	db.StartQueuedRecompute(ctx, recheckUsers...)
	return int64(len(deletedIDs)), nil
}
