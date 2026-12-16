package handler

import (
	"context"
	"errors"

	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

func legacyJobStopCode(ctx context.Context) string {
	return tasks.LegacyJobStopCode(ctx)
}

func legacyJobErrorText(ctx context.Context, err error) string {
	return tasks.LegacyJobErrorText(ctx, err)
}

// keepRowForHandOver reports whether a resumable job whose context has ended
// must leave its row running: on an orderly shutdown or after lost ownership
// the reaper hands the row to a live worker, which resumes it. A cancel
// request ends the row instead.
func keepRowForHandOver(ctx context.Context) bool {
	if ctx.Err() == nil {
		return false
	}
	cause := context.Cause(ctx)
	return errors.Is(cause, tasks.ErrCauseShutdown) || errors.Is(cause, tasks.ErrCauseOwnershipLost)
}
