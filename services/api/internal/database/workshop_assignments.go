package database

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// TryLockWorkshopAssignmentsTx avoids waiting on a workshop writer while
// fusion holds source activity locks that the writer might need.
func TryLockWorkshopAssignmentsTx(ctx context.Context, tx pgx.Tx, userID string) (bool, error) {
	return tryLockWorkshop(ctx, tx, userID)
}

// Use the same key as CommitWorkshop even when the account does not exist
// yet. A concurrent takeover must see the assignment or precede its check.
func LockWorkshopAssignmentsTx(ctx context.Context, tx pgx.Tx, userID string) error {
	return lockWorkshop(ctx, tx, userID)
}

// Existing entry points also accept a pool. Keep the lock, validation and
// write on one connection and in the caller's transaction when supplied.
func withAssignmentTx(ctx context.Context, q Querier, fn func(pgx.Tx) error) error {
	switch v := q.(type) {
	case pgx.Tx:
		return fn(v)
	case *pgxpool.Pool:
		return pgx.BeginFunc(ctx, v, fn)
	default:
		return errors.New("gear assignment requires a transaction or pool")
	}
}

// assignmentLifecycle takes the workshop lock, so the history holds until tx
// ends, and reads the lifecycle of the account.
func assignmentLifecycle(ctx context.Context, tx pgx.Tx, userID string) (*workshop.Lifecycle, error) {
	if err := lockWorkshop(ctx, tx, userID); err != nil {
		return nil, err
	}
	return readLifecycle(ctx, tx, userID)
}

// readLifecycle returns the lifecycle of an account kept in the workshop.
// Other accounts have none.
func readLifecycle(ctx context.Context, tx pgx.Tx, userID string) (*workshop.Lifecycle, error) {
	if active, err := workshopActive(ctx, tx, userID); err != nil || !active {
		return nil, err
	}
	ops, err := loadWorkshopOperations(ctx, tx, userID)
	if err != nil {
		return nil, err
	}
	p, err := workshop.Replay(ops)
	if err != nil {
		return nil, err
	}
	return &p.Lifecycle, nil
}

type WorkshopAssignmentConflict struct {
	State string
}

func (c *WorkshopAssignmentConflict) Error() string {
	if c.State == workshop.StatusUnknown {
		return "Gear status is unknown at activity start. Check its history in the workshop."
	}
	return fmt.Sprintf("Gear was %s at activity start. Correct its history in the workshop or choose other gear.", c.State)
}

// CheckWorkshopAssignmentsTx checks a whole manual selection before any
// writes. Re-saving an existing role preserves historical evidence. Only a
// recorded stored or retired state rejects an assignment: an unknown state,
// as before the takeover, is no contradiction, and the explicit assignment
// is itself evidence of use.
func CheckWorkshopAssignmentsTx(ctx context.Context, tx pgx.Tx, userID, gearID string, activityIDs []string, roleKey string) error {
	l, err := assignmentLifecycle(ctx, tx, userID)
	if err != nil {
		return err
	}
	if l != nil {
		return checkAssignmentHistory(ctx, tx, userID, gearID, activityIDs, roleKey, l)
	}
	ok, err := legacyAssignmentAvailable(ctx, tx, userID, gearID)
	if err == nil && !ok {
		err = ErrNotFound
	}
	return err
}

// Preserve the importer's existing handling of missing legacy references.
func legacyAssignmentAvailable(ctx context.Context, tx pgx.Tx, userID, gearID string) (bool, error) {
	var ok bool
	err := tx.QueryRow(ctx, `SELECT NOT EXISTS(SELECT FROM gear
 WHERE user_id=$1 AND id=NULLIF($2,'')::uuid AND review_status='converted')`, userID, gearID).Scan(&ok)
	return ok, err
}

func checkAssignmentHistory(ctx context.Context, tx pgx.Tx, userID, gearID string, activityIDs []string, roleKey string, l *workshop.Lifecycle) error {
	rows, err := tx.Query(ctx, `SELECT g.id,a.started_at,EXISTS(
 SELECT FROM activity_gear_assignments aga WHERE aga.user_id=a.user_id AND aga.activity_id=a.id AND aga.gear_id=g.id AND aga.role_key=$4)
 FROM activities a JOIN gear g ON a.user_id=g.user_id AND g.id=$2 AND g.`+workshop.NotConvertedSQL+`
 WHERE a.user_id=$1 AND a.id=ANY($3::uuid[]) ORDER BY a.id FOR UPDATE OF a`, userID, gearID, activityIDs, roleKey)
	if err != nil {
		return err
	}
	defer rows.Close()
	var count int
	var conflict *WorkshopAssignmentConflict
	for rows.Next() {
		var id string
		var started time.Time
		var existing bool
		if err := rows.Scan(&id, &started, &existing); err != nil {
			return err
		}
		count++
		if !existing && conflict == nil {
			if state := l.AssignmentState(id, started); state != workshop.StatusActive && state != workshop.StatusUnknown {
				conflict = &WorkshopAssignmentConflict{State: state}
			}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if count == 0 || count != len(activityIDs) {
		return ErrNotFound
	}
	if conflict != nil {
		return conflict
	}
	return nil
}

// settleChosenGearTx drops the proposals that a choice of primary gear answers:
// that of the chosen item and those for the primary role. Items proposed next
// to the primary gear stay open.
func settleChosenGearTx(ctx context.Context, tx pgx.Tx, userID, gearID string, activityIDs []string) error {
	if _, err := tx.Exec(ctx, `DELETE FROM workshop_assignment_reviews
		WHERE user_id=$1 AND activity_id=ANY($2::uuid[]) AND (gear_id=$3 OR role_key='primary')`, userID, activityIDs, gearID); err != nil {
		return fmt.Errorf("settle gear proposals: %w", err)
	}
	return nil
}
