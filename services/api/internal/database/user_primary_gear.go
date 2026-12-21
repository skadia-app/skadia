package database

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
)

// SetUserPrimaryGearTx assigns one owned item to all requested activities.
// It records a correction ("this activity was done with gearID"): the gear on
// each primary row is replaced, so the previous primary gear leaves the
// activity. Other rows of gearID on those activities are dropped, so the gear
// is counted once. Return the distinct gear IDs to refresh after commit,
// including the target when usage changed. An assignment to the same gear
// still sets source=user.
// Lock activities in ID order and update each target in place so a
// replacement cannot inherit the previous item's overrides.
func SetUserPrimaryGearTx(ctx context.Context, db interface {
	Begin(context.Context) (pgx.Tx, error)
}, userID, gearID string, activityIDs []string) ([]string, error) {
	if len(activityIDs) == 0 {
		return nil, ErrNotFound
	}
	var impacted []string
	err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		// Take the activity locks in a separate statement. Under READ COMMITTED
		// the subsequent write sees assignments committed while we waited.
		tag, err := tx.Exec(ctx, `SELECT id FROM activities WHERE user_id=$1 AND id=ANY($2::uuid[]) ORDER BY id FOR UPDATE`, userID, activityIDs)
		if err != nil {
			return fmt.Errorf("lock activities for primary gear: %w", err)
		}
		if tag.RowsAffected() != int64(len(activityIDs)) {
			return ErrNotFound
		}
		impacted, err = setLockedUserPrimaryGear(ctx, tx, userID, gearID, activityIDs)
		return err
	})
	if err != nil {
		return nil, err
	}
	return impacted, nil
}

func setLockedUserPrimaryGear(ctx context.Context, q pgx.Tx, userID, gearID string, activityIDs []string) ([]string, error) {
	var owned bool
	if err := q.QueryRow(ctx, `SELECT EXISTS(SELECT FROM gear WHERE id=$1 AND user_id=$2)`, gearID, userID).Scan(&owned); err != nil {
		return nil, err
	}
	if !owned {
		return nil, ErrNotFound
	}
	merged, err := mergeDuplicateTargetsTx(ctx, q, userID, gearID, activityIDs)
	if err != nil {
		return nil, err
	}
	rows, err := q.Query(ctx, `DELETE FROM activity_gear_assignments WHERE user_id=$1 AND activity_id=ANY($2::uuid[]) AND role_key='primary' AND gear_id<>$3 RETURNING gear_id::text`, userID, activityIDs, gearID)
	if err != nil {
		return nil, err
	}
	previous, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	var changed bool
	err = q.QueryRow(ctx, `WITH promoted AS (
	 UPDATE activity_gear_assignments SET role_key='primary',source='user',updated_at=now()
	 WHERE user_id=$1 AND activity_id=ANY($2::uuid[]) AND gear_id=$3
	 RETURNING activity_id,OLD.role_key AS prior
	), inserted AS (
	 INSERT INTO activity_gear_assignments(user_id,activity_id,gear_id,role_key,source)
	 SELECT $1,id,$3,'primary','user' FROM unnest($2::uuid[]) id WHERE NOT EXISTS(SELECT FROM promoted WHERE activity_id=id)
	 RETURNING activity_id
	)
	SELECT EXISTS(SELECT FROM promoted WHERE prior<>'primary') OR EXISTS(SELECT FROM inserted)`, userID, activityIDs, gearID).Scan(&changed)
	if err != nil {
		return nil, fmt.Errorf("assign primary gear: %w", err)
	}
	if !changed && !merged && len(previous) == 0 {
		return nil, nil
	}
	slices.Sort(previous)
	return append(slices.Compact(previous), gearID), nil
}
