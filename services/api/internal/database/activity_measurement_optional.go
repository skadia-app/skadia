package database

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// optionalActivityMeasurementRead separates a best-effort leaf read failure
// from a transaction failure. A caller may skip the leaf only after its
// savepoint rolled back cleanly; it must never retry on the owner pool.
func optionalActivityMeasurementRead(ctx context.Context, tx pgx.Tx, read func(pgx.Tx) error) (readErr error, txErr error) {
	sp, err := tx.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin optional measurement read: %w", err)
	}
	if err := read(sp); err != nil {
		if rollbackErr := sp.Rollback(ctx); rollbackErr != nil {
			return nil, fmt.Errorf("roll back optional measurement read: %w", errors.Join(err, rollbackErr))
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, err
		}
		return err, nil
	}
	if err := sp.Commit(ctx); err != nil {
		return nil, fmt.Errorf("release optional measurement read: %w", err)
	}
	return nil, nil
}
