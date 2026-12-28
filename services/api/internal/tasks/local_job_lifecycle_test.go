package tasks

import (
	"context"
	"testing"
)

func TestLocalJobRegistration(t *testing.T) {
	for _, tc := range []struct {
		name    string
		closing bool
		cause   error
	}{
		{name: "open"},
		{name: "closing", closing: true, cause: ErrCauseShutdown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := &Engine{jobs: make(map[string]*localJob)}
			e.closing.Store(tc.closing)
			ctx, cancel := context.WithCancelCause(context.Background())
			defer cancel(nil)
			j := &localJob{id: "local-job", cancel: cancel}

			e.addJob(j)
			if got := e.localJob(j.id); got != j {
				t.Fatalf("registered job = %p, want %p", got, j)
			}
			if got := context.Cause(ctx); got != tc.cause {
				t.Fatalf("cancellation cause = %v, want %v", got, tc.cause)
			}
			e.removeJob(j)
			if got := e.LocalJobCount(); got != 0 {
				t.Fatalf("jobs after removing the entry = %d, want 0", got)
			}
		})
	}
}
