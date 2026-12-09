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

func TestRecheckQueuedTotals_CallsHook(t *testing.T) {
	e := newRecheckEnv(t)
	e.setSwitch(true)
	ref := vtReference(t, vtDefaultHike())
	id := e.activity(vtAct{})
	e.apply(id, TotalsOptions{File: vtImpossibleDistance(ref), SkipCheck: true})
	recheckDrain(e)
	calls := recordTotalsChanged(t, e)
	enqueue := func() {
		t.Helper()
		tx, err := e.pool.Begin(e.ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := enqueueValueRecheckIDsTx(e.ctx, tx, []string{id}, false); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(e.ctx); err != nil {
			t.Fatal(err)
		}
	}

	enqueue()
	recheckDrain(e)
	got := calls()
	if len(got) != 1 || got[0].activityID != id || got[0].userID != e.user {
		t.Fatalf("hook calls %+v", got)
	}
	// Nothing left to change: no further call.
	enqueue()
	recheckDrain(e)
	if got := calls(); len(got) != 1 {
		t.Fatalf("unchanged re-check called the hook: %+v", got)
	}
}
