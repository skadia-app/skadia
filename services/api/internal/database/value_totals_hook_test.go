package database

import (
	"context"
	"sync"
	"testing"
	"time"
)

type hookCall struct{ userID, activityID string }

// recordTotalsChanged installs a recording value-totals-changed hook.
func recordTotalsChanged(t *testing.T, e *vtEnv) func() []hookCall {
	t.Helper()
	var mu sync.Mutex
	var calls []hookCall
	e.db.SetValueTotalsChangedHook(func(_ context.Context, userID, activityID string) {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, hookCall{userID, activityID})
	})
	t.Cleanup(func() { e.db.SetValueTotalsChangedHook(nil) })
	return func() []hookCall {
		mu.Lock()
		defer mu.Unlock()
		return append([]hookCall(nil), calls...)
	}
}

func TestValueCheckJob_HookCalledForChangedActivityOnly(t *testing.T) {
	e := newVTEnv(t)
	e.setSwitch(true)
	ref := vtReference(t, vtDefaultHike())

	bad := e.activity(vtAct{})
	e.apply(bad, TotalsOptions{File: vtImpossibleDistance(ref), SkipCheck: true})
	good := e.activity(vtAct{})
	e.apply(good, TotalsOptions{File: vtPlausible(ref), SkipCheck: true})
	calls := recordTotalsChanged(t, e)

	// A dry run never calls the hook.
	dry := e.valueCheckJob(ValueCheckJobParams{DryRun: true})
	j := e.claim("w-a", time.Minute)
	if err := e.db.RunValueCheckJob(e.ctx, j, "w-a", time.Minute); err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if got := calls(); len(got) != 0 {
		t.Fatalf("dry run called the hook: %+v", got)
	}
	e.exec(`DELETE FROM background_jobs WHERE id = $1`, dry)

	// The real run changes one of the two activities.
	e.valueCheckJob(ValueCheckJobParams{})
	j = e.claim("w-b", time.Minute)
	if err := e.db.RunValueCheckJob(e.ctx, j, "w-b", time.Minute); err != nil {
		t.Fatalf("run: %v", err)
	}
	got := calls()
	if len(got) != 1 || got[0].activityID != bad || got[0].userID != e.user {
		t.Fatalf("hook calls %+v, want one for %s", got, bad)
	}
}

func TestReapplyActivityTotals_CallsHook(t *testing.T) {
	e := newVTEnv(t)
	e.setSwitch(true)
	ref := vtReference(t, vtDefaultHike())
	id := e.activity(vtAct{})
	e.apply(id, TotalsOptions{File: vtImpossibleDistance(ref), SkipCheck: true})
	calls := recordTotalsChanged(t, e)

	if n := e.db.ReapplyActivityTotals(e.ctx, []string{id}); n != 1 {
		t.Fatalf("changed = %d, want 1", n)
	}
	got := calls()
	if len(got) != 1 || got[0].activityID != id || got[0].userID != e.user {
		t.Fatalf("hook calls %+v", got)
	}
	// Nothing left to change: no further call.
	e.db.ReapplyActivityTotals(e.ctx, []string{id})
	if got := calls(); len(got) != 1 {
		t.Fatalf("unchanged re-apply called the hook: %+v", got)
	}
}
