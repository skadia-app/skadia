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
	if code := knownStopCode(context.Cause(ctx)); code != "" {
		return code
	}
	return CodeCancelled
}

// knownStopCode maps the cancellation causes shared by scheduled and legacy
// jobs. Each runner decides when these causes take precedence over its result.
func knownStopCode(cause error) string {
	switch {
	case errors.Is(cause, ErrCauseShutdown):
		return CodeShutdown
	case errors.Is(cause, ErrCauseOwnershipLost):
		return CodeInterrupted
	case errors.Is(cause, ErrCauseCancelled):
		return CodeCancelled
	default:
		return ""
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
