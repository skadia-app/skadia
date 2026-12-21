package database

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// withOwnedActivityRequestTx checks the parent independently of whether
// it has any observations. The child read uses the same bound transaction.
func (db *DB) withOwnedActivityRequestTx(ctx context.Context, userID, activityID string, read func(pgx.Tx) error) error {
	return db.withRequestTx(ctx, userID, readOwnedActivity(ctx, activityID, read))
}

func readOwnedActivity(ctx context.Context, activityID string, read func(pgx.Tx) error) func(pgx.Tx, string) error {
	return func(tx pgx.Tx, accountID string) error {
		var owned bool
		if err := tx.QueryRow(ctx, `
            SELECT EXISTS (SELECT 1 FROM public.activities WHERE id = $1 AND user_id = $2)
        `, activityID, accountID).Scan(&owned); err != nil {
			return fmt.Errorf("check activity ownership: %w", err)
		}
		if !owned {
			return ErrActivityNotFound
		}
		return read(tx)
	}
}
