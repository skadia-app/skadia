package database

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// ErrActivityDetailRead distinguishes child-data failures from failures while
// loading the parent so callers can retain endpoint-specific error responses.
var ErrActivityDetailRead = errors.New("read activity details")

// GetOwnedLengths reads swim lengths in the activity's account-bound transaction.
func (db *DB) GetOwnedLengths(ctx context.Context, userID, activityID string) ([]model.LengthResponse, error) {
	return readOwnedActivityDetails(db, ctx, userID, activityID, getLengths)
}

// GetOwnedClimbProEvents reads climb events in the activity's account-bound transaction.
func (db *DB) GetOwnedClimbProEvents(ctx context.Context, userID, activityID string) ([]model.ClimbProEventResponse, error) {
	return readOwnedActivityDetails(db, ctx, userID, activityID, getClimbProEvents)
}

func readOwnedActivityDetails[T any](db *DB, ctx context.Context, userID, activityID string, read func(context.Context, pgx.Tx, string) ([]T, error)) ([]T, error) {
	var result []T
	err := db.withOwnedActivityRequestTx(ctx, userID, activityID, withActivityDetailReadError(func(tx pgx.Tx) error {
		var err error
		result, err = read(ctx, tx, activityID)
		return err
	}))
	if err != nil {
		return nil, err
	}
	return result, nil
}

// withActivityDetailReadError keeps child failures distinct from parent or
// transaction setup failures.
func withActivityDetailReadError(read func(pgx.Tx) error) func(pgx.Tx) error {
	return func(tx pgx.Tx) error {
		if err := read(tx); err != nil {
			return fmt.Errorf("%w: %w", ErrActivityDetailRead, err)
		}
		return nil
	}
}
