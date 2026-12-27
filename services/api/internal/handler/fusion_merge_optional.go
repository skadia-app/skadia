package handler

import (
	"context"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

// optionalFusionStep runs a part of the merge whose loss the user can accept
// or repair. ok is false after a failure: the step was rolled back as a unit
// and logged under action, and the caller adds the warning for the response.
// An error means that the whole merge must be rolled back.
func optionalFusionStep(ctx context.Context, tx pgx.Tx, action string, step func(pgx.Tx) error, logAttrs ...any) (ok bool, err error) {
	stepErr, err := database.RunOptionalStep(ctx, tx, step)
	if err != nil {
		return false, err
	}
	// Retrying a blocked merge preserves data a warning cannot recover.
	if database.IsRecordingGroupBusy(stepErr) {
		return false, stepErr
	}
	if stepErr != nil {
		slog.Warn("fusion-merge: optional step failed",
			append([]any{"action", action, "error", stepErr}, logAttrs...)...)
		return false, nil
	}
	return true, nil
}
