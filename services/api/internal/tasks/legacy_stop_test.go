package tasks

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

func TestLegacyJobErrorText(t *testing.T) {
	failure := errors.New("batch failed")
	if got := LegacyJobErrorText(t.Context(), nil); got != "" {
		t.Errorf("active success = %q", got)
	}
	if got := LegacyJobErrorText(t.Context(), failure); got != failure.Error() {
		t.Errorf("active failure = %q", got)
	}
	for _, tc := range []struct {
		cause error
		want  string
	}{
		{ErrCauseShutdown, CodeShutdown},
		{fmt.Errorf("worker: %w", ErrCauseOwnershipLost), CodeInterrupted},
		{ErrCauseCancelled, CodeCancelled},
		{nil, CodeCancelled},
	} {
		ctx, cancel := context.WithCancelCause(t.Context())
		cancel(tc.cause)
		for _, err := range []error{nil, failure, ctx.Err()} {
			if got := LegacyJobErrorText(ctx, err); got != tc.want {
				t.Errorf("cause %v, error %v = %q, want %q", tc.cause, err, got, tc.want)
			}
		}
	}
}
