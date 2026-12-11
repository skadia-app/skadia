package tasks

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

// When the heartbeat stays out past FenceAfter while a claim transaction
// runs, the claimed run is not started: it ends through the shutdown branch
// (due again at once, no failure counted), and the pass claims nothing more.
func TestEngine_ClaimPausedDuringClaimStartsNothing(t *testing.T) {
	env := newEngineTestEnv(t)
	var a *testEngine
	var started atomic.Int32
	var lost atomic.Bool
	run := func(context.Context, RunContext) error { started.Add(1); return nil }
	first := env.register("pausefirst", run, func(d *Definition) {
		d.Enabled = func() (bool, string) {
			// The heartbeat was last sent long ago, as when it failed
			// while this claim transaction ran.
			if lost.CompareAndSwap(false, true) {
				a.lastHB.Store(time.Now().Add(-2 * a.t.FenceAfter).UnixNano())
			}
			return true, ""
		}
	})
	second := env.register("pausesecond", run)
	early, late := time.Now().Add(-2*time.Second), time.Now().Add(-time.Second)
	id1 := env.insertSchedule(first.Key, Timing{}, &early)
	id2 := env.insertSchedule(second.Key, Timing{}, &late)
	a = env.engine("a")

	a.claimPass(context.Background())

	runs := env.runs(id1)
	if len(runs) != 1 || runs[0].status != "failed" || runs[0].err == nil || *runs[0].err != CodeShutdown {
		t.Fatalf("runs of the claimed schedule = %+v, want one ended as %q", runs, CodeShutdown)
	}
	s := env.schedule(id1)
	if s.NextRunAt == nil || time.Until(*s.NextRunAt) > time.Minute || s.ConsecutiveFailures != 0 {
		t.Fatalf("schedule = next %v failures %d, want due again without a failure", s.NextRunAt, s.ConsecutiveFailures)
	}
	if n := len(env.runs(id2)); n != 0 {
		t.Fatalf("pass claimed %d more runs while claiming paused", n)
	}
	time.Sleep(100 * time.Millisecond)
	if n := started.Load(); n != 0 || a.LocalJobCount() != 0 {
		t.Fatalf("%d runs started (local %d) while claiming paused", n, a.LocalJobCount())
	}
}
