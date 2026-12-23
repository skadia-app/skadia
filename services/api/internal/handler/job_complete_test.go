package handler

import (
	"context"
	"errors"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

type failingCompleter struct {
	failures int
	calls    int
	failed   bool
	errText  string
}

func (c *failingCompleter) CompleteBackgroundJobWithOptions(ctx context.Context, _ string, failed bool, errText string, _ database.CompleteJobOptions) error {
	c.calls++
	if _, bounded := ctx.Deadline(); !bounded {
		return errors.New("completion without a time limit")
	}
	if c.calls <= c.failures {
		return errors.New("database not reachable")
	}
	c.failed, c.errText = failed, errText
	return nil
}

// A completion that fails is tried again: nothing else ends the row while
// the process lives.
func TestCompleteJobRetriesAFailedUpdate(t *testing.T) {
	for _, tt := range []struct {
		name      string
		failures  int
		wantCalls int
		wantErr   bool
	}{
		{"first attempt succeeds", 0, 1, false},
		{"succeeds after two failures", completeJobAttempts - 1, completeJobAttempts, false},
		{"gives up", completeJobAttempts, completeJobAttempts, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			db := &failingCompleter{failures: tt.failures}
			err := completeJob(db, 0, "job", true, "stopped", database.CompleteJobOptions{})
			if (err != nil) != tt.wantErr || db.calls != tt.wantCalls {
				t.Fatalf("err = %v after %d calls, want error %v after %d calls", err, db.calls, tt.wantErr, tt.wantCalls)
			}
			if !tt.wantErr && (!db.failed || db.errText != "stopped") {
				t.Fatalf("completed with failed=%v error=%q, want the outcome of the run", db.failed, db.errText)
			}
		})
	}
}
