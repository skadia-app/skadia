package database

import (
	"context"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"
)

var ErrActivityDeleteSelectionChanged = errors.New("activity deletion selection changed")

// ActivityDeletionPlan is what deleting a selection of activities does. The IDs
// are canonical, unique and sorted, suitable for postprocess locking.
type ActivityDeletionPlan struct {
	DeletedIDs []string
	// ReleasedIDs are the legs and sources that remain of deleted activities.
	ReleasedIDs []string

	selectedIDs []string
	withParts   bool
}

// PlanActivityDeletion resolves an owned selection. With withParts, the legs
// and sources of the selected activities are deleted too.
func (db *DB) PlanActivityDeletion(ctx context.Context, userID string, selectedIDs []string, withParts bool) (ActivityDeletionPlan, error) {
	return planActivityDeletion(ctx, db.Pool, userID, selectedIDs, withParts)
}

func planActivityDeletion(ctx context.Context, q Querier, userID string, selectedIDs []string, withParts bool) (ActivityDeletionPlan, error) {
	plan := ActivityDeletionPlan{selectedIDs: selectedIDs, withParts: withParts}
	rows, err := q.Query(ctx, `SELECT a.id::text, $3 OR a.id = ANY($2::uuid[]) FROM activities a
		WHERE a.user_id = $1 AND (a.id = ANY($2::uuid[]) OR a.parent_id IN (
			SELECT id FROM activities WHERE user_id = $1 AND id = ANY($2::uuid[])))
		ORDER BY a.id`, userID, selectedIDs, withParts)
	if err != nil {
		return plan, err
	}
	var id string
	var deleted bool
	_, err = pgx.ForEachRow(rows, []any{&id, &deleted}, func() error {
		if deleted {
			plan.DeletedIDs = append(plan.DeletedIDs, id)
		} else {
			plan.ReleasedIDs = append(plan.ReleasedIDs, id)
		}
		return nil
	})
	return plan, err
}

// DeletePlannedActivities deletes what the plan names, but only if the
// selection still resolves to the same plan under row locks. Callers hold
// postprocess locks and snapshot files first; no storage cleanup is safe until
// this transaction commits. Released legs and sources are detached inside it,
// never before.
func (db *DB) DeletePlannedActivities(ctx context.Context, userID string, plan ActivityDeletionPlan) (int64, error) {
	return db.deleteActivities(ctx, userID, plan.DeletedIDs, &plan)
}

func lockPlannedActivitiesTx(ctx context.Context, tx pgx.Tx, userID string, plan ActivityDeletionPlan) error {
	// FOR UPDATE on the parents also conflicts with the FK key-share lock
	// required to attach a new child. Lock every target in a stable order,
	// then re-resolve the selection so concurrent regrouping cannot make a
	// formerly selected child disappear or a new child escape deletion.
	expected := slices.Sorted(slices.Values(slices.Concat(plan.DeletedIDs, plan.ReleasedIDs)))
	locked, err := lockOwnedActivityDeleteTargets(ctx, tx, userID, expected)
	if err != nil {
		return err
	}
	if !slices.Equal(locked, expected) {
		return ErrActivityDeleteSelectionChanged
	}
	current, err := planActivityDeletion(ctx, tx, userID, plan.selectedIDs, plan.withParts)
	if err != nil {
		return err
	}
	if !slices.Equal(current.DeletedIDs, plan.DeletedIDs) || !slices.Equal(current.ReleasedIDs, plan.ReleasedIDs) {
		return ErrActivityDeleteSelectionChanged
	}
	return nil
}
