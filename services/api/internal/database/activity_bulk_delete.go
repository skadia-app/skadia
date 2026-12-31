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
	// ReleasedIDs are the legs and sources of deleted activities that remain,
	// because the caller keeps them or because another activity needs them.
	ReleasedIDs []string

	selectedIDs []string
	withParts   bool
}

// PlanActivityDeletion resolves an owned selection. Without withParts, only the
// selected activities are deleted and their direct legs and sources released.
// With it, everything they consist of is deleted at every level: legs of a
// multisport activity and sources of a merged one. A part that also belongs to
// an activity that is not deleted remains, with all its own parts. A selected
// activity is deleted in any case.
func (db *DB) PlanActivityDeletion(ctx context.Context, userID string, selectedIDs []string, withParts bool) (ActivityDeletionPlan, error) {
	return planActivityDeletion(ctx, db.Pool, userID, selectedIDs, withParts)
}

func planActivityDeletion(ctx context.Context, q Querier, userID string, selectedIDs []string, withParts bool) (ActivityDeletionPlan, error) {
	plan := ActivityDeletionPlan{selectedIDs: selectedIDs, withParts: withParts}
	rows, err := q.Query(ctx, `WITH RECURSIVE piece AS (
			SELECT id FROM activities WHERE user_id = $1 AND id = ANY($2::uuid[])
			UNION
			SELECT part.id FROM piece, `+activityPartsSQL("piece.id")+` part
			WHERE $3 OR piece.id = ANY($2::uuid[])
		), needed AS (
			SELECT piece.id FROM piece
			WHERE $3 AND piece.id <> ALL($2::uuid[]) AND EXISTS (
				SELECT FROM (
					SELECT parent_id AS id FROM activities WHERE id = piece.id
					UNION ALL
					SELECT merged_id FROM activity_fusion_memberships WHERE user_id = $1 AND source_id = piece.id
				) link JOIN activities whole ON whole.id = link.id
				WHERE whole.user_id = $1 AND whole.id NOT IN (SELECT id FROM piece))
			UNION
			SELECT part.id FROM needed, `+activityPartsSQL("needed.id")+` part
			WHERE part.id <> ALL($2::uuid[])
		)
		SELECT id::text, id = ANY($2::uuid[]) OR ($3 AND id NOT IN (SELECT id FROM needed))
		FROM piece ORDER BY id`, userID, selectedIDs, withParts)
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
	// FOR UPDATE also conflicts with the FK key-share lock required to attach
	// a leg or a source to an activity, or to merge it into another one. Lock
	// every target in a stable order, then re-resolve the selection so
	// concurrent regrouping or merging cannot make a formerly selected part
	// disappear or a new one escape deletion.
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
