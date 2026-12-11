package tasks

import (
	"context"
	"testing"
	"time"
)

// After its own heartbeat failed, the reaper judges no peer until its
// heartbeat works again and ReapSettle has passed: a peer whose heartbeat
// is stale because of the same outage keeps its rows until it has had the
// chance to heartbeat.
func TestEngine_ReaperWaitsForOwnHeartbeatToSettle(t *testing.T) {
	env := newEngineTestEnv(t)
	settle := 1500 * time.Millisecond
	r := env.engine("r", func(c *Config) { c.Timing.ReapSettle = settle })
	peer := env.engine("peer")
	ctx := context.Background()
	jobID := env.insertStampedJob(peer.WorkerID(), env.key("peerjob"), false)
	// The peer's heartbeat is older than the lease, as after an outage.
	env.killWorker(peer.WorkerID(), 10*time.Minute)

	// Registered just now: the heartbeat has not settled yet.
	r.ReapOnce(ctx)
	if st, _, _ := env.jobStatus(jobID); st != "running" {
		t.Fatalf("row reaped right after the registration: %s", st)
	}
	time.Sleep(settle)
	r.hbFault.Store(true)
	r.heartbeatOnce(ctx)
	r.ReapOnce(ctx)
	if st, _, _ := env.jobStatus(jobID); st != "running" {
		t.Fatalf("row reaped while the own heartbeat fails: %s", st)
	}
	r.hbFault.Store(false)
	r.heartbeatOnce(ctx)
	r.ReapOnce(ctx)
	if st, _, _ := env.jobStatus(jobID); st != "running" {
		t.Fatalf("row reaped right after the own heartbeat recovered: %s", st)
	}
	time.Sleep(settle)
	r.heartbeatOnce(ctx)
	r.ReapOnce(ctx)
	if st, e, _ := env.jobStatus(jobID); st != "failed" || e == nil || *e != CodeInterrupted {
		t.Fatalf("row after the heartbeat settled = %s %q, want failed %q", st, derefStr(e), CodeInterrupted)
	}
}

// The reaper loop wakes when the own heartbeat has settled, not a whole
// Reaper interval later.
func TestEngine_ReaperLoopWakesWhenHeartbeatSettled(t *testing.T) {
	env := newEngineTestEnv(t)
	settle := 1500 * time.Millisecond
	dead := env.engine("dead")
	jobID := env.insertStampedJob(dead.WorkerID(), env.key("orphan"), false)
	env.killWorker(dead.WorkerID(), 10*time.Minute)
	r := env.engine("r", func(c *Config) {
		c.RunsTasks = false
		c.Timing.ReapSettle = settle
	})
	start := time.Now()
	if err := r.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(settle / 2)
	if st, _, _ := env.jobStatus(jobID); st != "running" {
		t.Fatalf("row reaped before the heartbeat settled: %s", st)
	}
	waitFor(t, "row reaped once the heartbeat settled", func() bool {
		st, _, _ := env.jobStatus(jobID)
		return st == "failed"
	})
	if took := time.Since(start); took < settle {
		t.Fatalf("reaped after %v, before ReapSettle %v", took, settle)
	}
}
