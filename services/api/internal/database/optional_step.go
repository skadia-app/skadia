package database

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// RunOptionalStep runs step in a savepoint of tx, for work the transaction can
// do without. A failed step is rolled back as a unit and returned as stepErr;
// tx stays usable and the caller decides what to do without the step. txErr
// means that tx cannot continue: the savepoint could not be opened, restored
// or released, or the work was canceled. The caller must then roll back.
//
// step must run its statements on the transaction it receives. It must return
// their errors, because PostgreSQL refuses to release a savepoint after an
// error that was swallowed. Results belong to the caller only if both errors
// are nil.
func RunOptionalStep(ctx context.Context, tx pgx.Tx, step func(pgx.Tx) error) (stepErr, txErr error) {
	sp, err := tx.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin savepoint: %w", err)
	}
	if err := step(sp); err != nil {
		if rollbackErr := sp.Rollback(ctx); rollbackErr != nil {
			return nil, fmt.Errorf("roll back savepoint: %w", errors.Join(err, rollbackErr))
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
		return nil, fmt.Errorf("release savepoint: %w", err)
	}
	return nil, nil
}
