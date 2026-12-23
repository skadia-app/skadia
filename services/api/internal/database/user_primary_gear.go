package database

import (
	"context"
	"fmt"
	"slices"
	"strings"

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
		if err := CheckWorkshopAssignmentsTx(ctx, tx, userID, gearID, activityIDs, "primary"); err != nil {
			return err
		}
		// Take the activity locks in a separate statement. Under READ COMMITTED
		// the subsequent write sees assignments committed while we waited.
		count, pending, err := lockActivitiesForGearChange(ctx, tx, userID, activityIDs)
		if err != nil {
			return err
		}
		if count != len(activityIDs) {
			return ErrNotFound
		}
		if impacted, err = setLockedUserPrimaryGear(ctx, tx, userID, gearID, activityIDs, pending); err != nil {
			return err
		}
		return settleChosenGearTx(ctx, tx, userID, gearID, activityIDs)
	})
	if err != nil {
		return nil, err
	}
	return impacted, nil
}

func setLockedUserPrimaryGear(ctx context.Context, q pgx.Tx, userID, gearID string, activityIDs, pendingGearIDs []string) ([]string, error) {
	// The writes below lock the target and, through foreign keys, the replaced
	// items; the assignment trigger locks gear pending on the activities. Usage
	// refreshes lock gear in ID order, so take all locks that way.
	rows, err := q.Query(ctx, `SELECT DISTINCT gear_id::text FROM activity_gear_assignments
		WHERE user_id=$1 AND activity_id=ANY($2::uuid[]) AND role_key='primary'`, userID, activityIDs)
	if err != nil {
		return nil, err
	}
	affected, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("load replaced primary gear: %w", err)
	}
	owned, err := lockGear(ctx, q, userID, append(affected, gearID), pendingGearIDs...)
	if err != nil {
		return nil, fmt.Errorf("lock primary gear: %w", err)
	}
	if !slices.ContainsFunc(owned, func(id string) bool { return strings.EqualFold(id, gearID) }) {
		return nil, ErrNotFound
	}
	if err := forgetGearRemovalsTx(ctx, q, userID, activityIDs, slices.Repeat([]string{gearID}, len(activityIDs))); err != nil {
		return nil, err
	}
	merged, err := mergeDuplicateTargetsTx(ctx, q, userID, gearID, activityIDs)
	if err != nil {
		return nil, err
	}
	rows, err = q.Query(ctx, `DELETE FROM activity_gear_assignments WHERE user_id=$1 AND activity_id=ANY($2::uuid[]) AND role_key='primary' AND gear_id<>$3 RETURNING activity_id::text, gear_id::text`, userID, activityIDs, gearID)
	if err != nil {
		return nil, err
	}
	var replacedOn, previous []string
	var activityID, previousID string
	if _, err := pgx.ForEachRow(rows, []any{&activityID, &previousID}, func() error {
		replacedOn, previous = append(replacedOn, activityID), append(previous, previousID)
		return nil
	}); err != nil {
		return nil, err
	}
	if err := recordGearRemovalsTx(ctx, q, userID, replacedOn, previous); err != nil {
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
