package tasks

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

func TestClaimedUserRunKeepsOwnerAndContext(t *testing.T) {
	const owner = "00000000-0000-4000-8000-000000000001"
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	reporter := &noopReporter{}
	started := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	wantErr := errors.New("ordinary callback result")
	cr := claimedRun{
		jobID: "job", userID: owner, accountOwned: true, triggeredBy: TriggerStart,
		params: []byte(`{"mode":"standard"}`), event: []byte(`{"areas":["example"]}`),
		continuesSince: started,
	}
	cr.def = &Definition{Scope: ScopeUser, Run: func(runCtx context.Context, rc RunContext) error {
		if got, ok := dbaccount.Viewer(runCtx); !ok || got != owner {
			t.Errorf("callback did not retain its established owner")
		}
		if rc.JobID != cr.jobID || rc.UserID != owner || rc.TriggeredBy != cr.triggeredBy ||
			string(rc.Params) != string(cr.params) || string(rc.Event) != string(cr.event) ||
			rc.Reporter != reporter || rc.Period != cr.period || !rc.ContinuesSince.Equal(started) {
			t.Errorf("callback metadata did not match the claimed run")
		}
		if context.Cause(runCtx) != nil {
			t.Error("callback context began cancelled")
		}
		cancel(ErrCauseShutdown)
		if !errors.Is(context.Cause(runCtx), ErrCauseShutdown) {
			t.Error("callback lost the job cancellation cause")
		}
		return wantErr
	}}
	if err, panicked := cr.run(ctx, reporter); err != wantErr || panicked {
		t.Fatalf("callback result = %v, %v; want %v, false", err, panicked, wantErr)
	}
}
