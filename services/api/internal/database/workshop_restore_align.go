package database

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// WorkshopAlignment counts what a restore changed to make the restored rows
// of an account kept in the workshop follow its history.
type WorkshopAlignment struct {
	// Realigned items had another place or state than the history says.
	Realigned int
	// Released activities named gear that is a part by now, or named merged
	// gear twice with contradicting details.
	Released int64
}

// LockWorkshopRestoreTx holds userID for the last step of a restore, in the
// order of every other writer: workshop, activities, equipment, account.
// Equipment another writer added since the restore began is committed and
// visible afterwards, and none can be added until tx ends.
func LockWorkshopRestoreTx(ctx context.Context, tx pgx.Tx, userID string) error {
	if err := lockWorkshop(ctx, tx, userID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `SELECT FROM activities a WHERE a.user_id=$1 AND EXISTS (
 SELECT FROM activity_gear_assignments r JOIN gear g ON g.id=r.gear_id AND g.user_id=r.user_id AND NOT g.`+workshop.NotConvertedSQL+`
  WHERE r.user_id=a.user_id AND r.activity_id=a.id) ORDER BY a.id FOR UPDATE`, userID); err != nil {
		return fmt.Errorf("lock activities of merged gear: %w", err)
	}
	if err := lockWorkshopInventory(ctx, tx, userID); err != nil {
		return err
	}
	if err := ensureWorkshopAccount(ctx, tx, userID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `SELECT FROM workshop_accounts WHERE user_id=$1 FOR UPDATE`, userID); err != nil {
		return fmt.Errorf("lock workshop account for restore: %w", err)
	}
	return nil
}

// AlignWorkshopTx makes the equipment, parts and evidence of userID follow
// its history after a restore added rows next to it. An account that has not
// switched has no history to follow. The caller holds LockWorkshopRestoreTx.
func AlignWorkshopTx(ctx context.Context, tx pgx.Tx, userID string) (WorkshopAlignment, error) {
	var out WorkshopAlignment
	if active, err := workshopActive(ctx, tx, userID); err != nil || !active {
		return out, err
	}
	return alignWorkshop(ctx, tx, userID, false)
}

// alignWorkshop also publishes the history when it is new to the account.
func alignWorkshop(ctx context.Context, tx pgx.Tx, userID string, restored bool) (out WorkshopAlignment, err error) {
	if err = ownWorkshopProjection(ctx, tx, userID); err != nil {
		return out, err
	}
	s, err := loadWorkshopEvidence(ctx, tx, userID)
	if err != nil {
		return out, err
	}
	if out.Released, err = s.moveRestoredEvidence(ctx, tx); err != nil {
		return out, err
	}
	if s.assignments, err = loadWorkshopAssignments(ctx, tx, userID, nil); err != nil {
		return out, err
	}
	before, err := readWorkshopPlaces(ctx, tx, userID)
	if err != nil {
		return out, err
	}
	if restored {
		_, err = s.publish(ctx, tx, s.projection)
	} else {
		err = s.follow(ctx, tx, s.projection)
	}
	if err != nil {
		return out, err
	}
	after, err := readWorkshopPlaces(ctx, tx, userID)
	if err != nil {
		return out, err
	}
	for id, place := range before {
		if after[id] != place {
			out.Realigned++
		}
	}
	return out, nil
}

// readWorkshopPlaces returns the stored place and state of every confirmed
// item of userID.
func readWorkshopPlaces(ctx context.Context, q Querier, userID string) (map[string]string, error) {
	rows, err := q.Query(ctx, `SELECT id::text, coalesce(status,'') FROM gear WHERE user_id=$1 AND `+workshop.ConfirmedSQL+`
 UNION ALL SELECT id::text, concat_ws('|',status,coalesce(gear_id::text,'-'),coalesce(parent_component_id::text,'-'),slot_key)
 FROM gear_components WHERE user_id=$1 AND `+workshop.ConfirmedSQL, userID)
	if err != nil {
		return nil, fmt.Errorf("read places of equipment: %w", err)
	}
	places := map[string]string{}
	var id, place string
	if _, err := pgx.ForEachRow(rows, []any{&id, &place}, func() error { places[id] = place; return nil }); err != nil {
		return nil, fmt.Errorf("read places of equipment: %w", err)
	}
	return places, nil
}

// moveRestoredEvidence repeats what a merge or conversion did with the
// evidence of its record: an older archive restores activities and documents
// at the record that was merged or converted since.
func (s *workshopSnapshot) moveRestoredEvidence(ctx context.Context, tx pgx.Tx) (released int64, err error) {
	for _, item := range s.items {
		if item.Review != workshop.ReviewConverted {
			continue
		}
		var n int64
		if primary, merged := s.projection.Merges[item.Target]; merged {
			n, err = moveRestoredMergeEvidence(ctx, tx, s.owner, item.Target, primary.ID)
		} else if part := s.projection.Redirects[item.Target.ID]; item.Target.Kind == workshop.GearTarget && part != "" {
			n, err = moveConvertedEvidenceTx(ctx, tx, s.owner, item.Target.ID, part)
			if err == nil {
				err = dropConvertedGearSetups(ctx, tx, s.owner, item.Target.ID)
			}
		}
		if err != nil {
			return released, err
		}
		released += n
	}
	return released, nil
}

// moveRestoredMergeEvidence moves the restored evidence of a merged record.
// The merge asked about activities that used both items with contradicting
// details. A restore cannot ask: it keeps the primary role, or else the
// details at the kept item, and counts the released assignment.
func moveRestoredMergeEvidence(ctx context.Context, tx pgx.Tx, owner string, source workshop.Target, primary string) (int64, error) {
	if source.Kind == workshop.GearTarget {
		// A merge demands that setups are settled first and leaves those of
		// the source alone. Restored ones follow it here.
		for _, m := range gearMergeMoves {
			if m.table == "bike_setups" {
				if _, err := tx.Exec(ctx, m.sql, owner, primary, source.ID); err != nil {
					return 0, fmt.Errorf("move setups of merged gear: %w", err)
				}
			}
		}
	}
	released, err := uniteRestoredUses(ctx, tx, owner, primary, source)
	if err != nil {
		return 0, err
	}
	return released, moveMergedEvidenceTx(ctx, tx, owner, source, primary)
}

// uniteRestoredUses unites the assignments of activities that name both
// items of a merge, one activity at a time, so that one contradiction
// releases one assignment.
func uniteRestoredUses(ctx context.Context, tx pgx.Tx, owner, primary string, source workshop.Target) (released int64, err error) {
	if source.Kind != workshop.GearTarget {
		return 0, nil
	}
	rows, err := tx.Query(ctx, `SELECT DISTINCT a.activity_id::text FROM activity_gear_assignments a
 JOIN activity_gear_assignments b ON b.activity_id=a.activity_id AND b.user_id=a.user_id
 WHERE a.user_id=$1 AND a.gear_id=$2 AND b.gear_id=$3 ORDER BY 1`, owner, source.ID, primary)
	if err != nil {
		return 0, fmt.Errorf("read activities of both merged items: %w", err)
	}
	shared, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, fmt.Errorf("read activities of both merged items: %w", err)
	}
	for _, activity := range shared {
		err := pgx.BeginFunc(ctx, tx, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `UPDATE activity_gear_assignments SET gear_id=$3 WHERE user_id=$1 AND gear_id=$2 AND activity_id=$4`, owner, source.ID, primary, activity); err != nil {
				return err
			}
			_, err := mergeDuplicateTargetsTx(ctx, tx, owner, primary, []string{activity})
			return err
		})
		if _, conflict := errors.AsType[*GearAssignmentConflict](err); conflict {
			var tag pgconn.CommandTag
			tag, err = tx.Exec(ctx, `DELETE FROM activity_gear_assignments WHERE id IN (
 SELECT id FROM activity_gear_assignments WHERE user_id=$1 AND activity_id=$4 AND gear_id IN ($2,$3)
 ORDER BY (role_key='primary') DESC, (gear_id=$3) DESC, created_at, id OFFSET 1)`, owner, source.ID, primary, activity)
			released += tag.RowsAffected()
		}
		if err != nil {
			return released, fmt.Errorf("unite uses of merged gear: %w", err)
		}
	}
	return released, nil
}

// dropConvertedGearSetups removes the restored setups of gear that is no longer
// equipment. Nothing shows them any more.
func dropConvertedGearSetups(ctx context.Context, tx pgx.Tx, owner, gearID string) error {
	if _, err := tx.Exec(ctx, `DELETE FROM bike_setups s USING gear g WHERE g.id=s.gear_id AND g.user_id=$1 AND g.id=$2`, owner, gearID); err != nil {
		return fmt.Errorf("drop setups of converted gear: %w", err)
	}
	return nil
}
