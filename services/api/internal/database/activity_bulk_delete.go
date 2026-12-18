package database

import (
	"context"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"
)

var ErrActivityDeleteSelectionChanged = errors.New("activity deletion selection changed")

// ActivityDeleteIDs resolves an owned selection and its immediate children.
// IDs are canonical, unique and sorted, suitable for postprocess locking.
func (db *DB) ActivityDeleteIDs(ctx context.Context, userID string, selectedIDs []string) ([]string, error) {
	return activityDeleteIDs(ctx, db.Pool, userID, selectedIDs)
}

func activityDeleteIDs(ctx context.Context, q Querier, userID string, selectedIDs []string) ([]string, error) {
	rows, err := q.Query(ctx, `SELECT a.id::text FROM activities a
		WHERE a.user_id = $1 AND (a.id = ANY($2::uuid[]) OR a.parent_id IN (
			SELECT id FROM activities WHERE user_id = $1 AND id = ANY($2::uuid[])))
		ORDER BY a.id`, userID, selectedIDs)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// DeleteSelectedActivities deletes a previously resolved selection only if it
// still matches under row locks. Callers hold postprocess locks and snapshot
// files first; no storage cleanup is safe until this transaction commits.
func (db *DB) DeleteSelectedActivities(ctx context.Context, userID string, selectedIDs, expectedIDs []string) (int64, error) {
	return db.deleteActivities(ctx, userID, expectedIDs, selectedIDs, expectedIDs)
}

// DeleteActivitySelection deletes the parent and optionally its sources after
// revalidating all previously locked IDs. Retained sources are detached by the
// parent foreign key inside the deletion transaction, never before it commits.
func (db *DB) DeleteActivitySelection(ctx context.Context, userID, id string, expectedIDs []string, deleteSources bool) error {
	ids := []string{id}
	if deleteSources {
		ids = expectedIDs
	}
	_, err := db.deleteActivities(ctx, userID, ids, []string{id}, expectedIDs)
	return err
}

func lockActivityDeleteSelection(ctx context.Context, tx pgx.Tx, userID string, selectedIDs, expectedIDs []string) error {
	// FOR UPDATE on the parents also conflicts with the FK key-share lock
	// required to attach a new child. Lock every target in a stable order,
	// then re-resolve the selection so concurrent regrouping cannot make a
	// formerly selected child disappear or a new child escape deletion.
	rows, err := tx.Query(ctx, `SELECT id::text FROM activities
		WHERE user_id = $1 AND id = ANY($2::uuid[]) ORDER BY id FOR UPDATE`, userID, expectedIDs)
	if err != nil {
		return err
	}
	locked, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	expected := slices.Clone(expectedIDs)
	slices.Sort(expected)
	expected = slices.Compact(expected)
	if !slices.Equal(locked, expected) {
		return ErrActivityDeleteSelectionChanged
	}
	current, err := activityDeleteIDs(ctx, tx, userID, selectedIDs)
	if err != nil {
		return err
	}
	if !slices.Equal(current, expected) {
		return ErrActivityDeleteSelectionChanged
	}
	return nil
}
