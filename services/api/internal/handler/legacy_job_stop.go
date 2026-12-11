package handler

import (
	"context"
	"errors"

	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// legacyJobStopCode returns the error code a handler-started background job
// stores when its context has ended: "shutdown" for an orderly stop of the
// process, "interrupted" when the process lost ownership of the row, and
// "cancelled" for a cancel request or a context cancelled without a known
// cause. It returns "" while ctx is still active.
func legacyJobStopCode(ctx context.Context) string {
	if ctx.Err() == nil {
		return ""
	}
	cause := context.Cause(ctx)
	switch {
	case errors.Is(cause, tasks.ErrCauseShutdown):
		return tasks.CodeShutdown
	case errors.Is(cause, tasks.ErrCauseOwnershipLost):
		return tasks.CodeInterrupted
	default:
		return tasks.CodeCancelled
	}
}

// legacyJobErrorText returns the error text of a failed job: the stop code
// when ctx has ended (the failure is then a consequence of the stop), else
// err's message.
func legacyJobErrorText(ctx context.Context, err error) string {
	if code := legacyJobStopCode(ctx); code != "" {
		return code
	}
	if err == nil {
		return ""
	}
	return err.Error()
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
