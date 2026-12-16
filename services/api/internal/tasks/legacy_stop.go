package tasks

import (
	"context"
	"errors"
)

// LegacyJobStopCode returns the status code a GoJob worker stores when its
// context ends, or an empty string while the job is still active.
func LegacyJobStopCode(ctx context.Context) string {
	if ctx.Err() == nil {
		return ""
	}
	cause := context.Cause(ctx)
	switch {
	case errors.Is(cause, ErrCauseShutdown):
		return CodeShutdown
	case errors.Is(cause, ErrCauseOwnershipLost):
		return CodeInterrupted
	default:
		return CodeCancelled
	}
}

// LegacyJobErrorText gives a stop code precedence over errors caused by
// stopping the job. An active job retains its original error message.
func LegacyJobErrorText(ctx context.Context, err error) string {
	if code := LegacyJobStopCode(ctx); code != "" {
		return code
	}
	if err == nil {
		return ""
	}
	return err.Error()
}
