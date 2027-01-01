package tasks

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"
)

func autoHeartbeat(c *Config) { c.manualHeartbeat = false }

func (env *engineTestEnv) heartbeatAge(worker string) time.Duration {
	env.t.Helper()
	var secs float64
	err := env.pool.QueryRow(context.Background(),
		`SELECT EXTRACT(EPOCH FROM now() - heartbeat_at) FROM task_workers WHERE worker_id = $1`, worker).Scan(&secs)
	if err != nil {
		env.t.Fatalf("worker %s: %v", worker, err)
	}
	return time.Duration(secs * float64(time.Second))
}

func (env *engineTestEnv) workerRowExists(worker string) bool {
	env.t.Helper()
	var n int
	_ = env.pool.QueryRow(context.Background(), `SELECT count(*) FROM task_workers WHERE worker_id = $1`, worker).Scan(&n)
	return n == 1
}

// The heartbeat runs from the registration on, before Start, so a long
// startup does not look like a dead worker; Deregister removes the row of a
// startup that failed after the registration.
func TestEngine_HeartbeatFromRegistrationAndDeregister(t *testing.T) {
	env := newEngineTestEnv(t)
	a := env.engine("a", autoHeartbeat)
	env.killWorker(a.WorkerID(), 80*time.Second)
	waitFor(t, "heartbeat before Start", func() bool { return env.heartbeatAge(a.WorkerID()) < 10*time.Second })
	a.Deregister(context.Background())
	if env.workerRowExists(a.WorkerID()) {
		t.Fatal("Deregister kept the worker row")
	}
	if err := a.Start(context.Background()); err == nil {
		t.Fatal("Start after Deregister succeeded")
	}
	time.Sleep(200 * time.Millisecond)
	if env.workerRowExists(a.WorkerID()) {
		t.Fatal("the heartbeat registered the row again after Deregister")
	}
}

// A job started after the drain keeps the worker row: deleting it would let
// a peer take the job over at once while this process still runs it.
func TestEngine_FinishShutdownKeepsRowWithLocalJobs(t *testing.T) {
	env := newEngineTestEnv(t)
	a := env.engine("a")
	jobID := env.insertStampedJob(a.WorkerID(), env.key("late"), true)
	release := make(chan struct{})
	a.GoJob(jobID, func(context.Context) { <-release })
	a.FinishShutdown(context.Background(), true)
	if !env.workerRowExists(a.WorkerID()) {
		t.Fatal("worker row deleted while a local job ran")
	}
	close(release)
	waitFor(t, "job end", func() bool { return a.LocalJobCount() == 0 })
}

// Self-fencing must happen before the lease ends even when the heartbeat
// statement hangs on a blocked connection until its timeout.
func TestEngine_SelfFencingWithBlockedHeartbeat(t *testing.T) {
	env := newEngineTestEnv(t)
	a := env.engine("a", autoHeartbeat, func(c *Config) {
		c.Timing.FenceAfter = 300 * time.Millisecond
		c.Timing.StatementTO = 20 * time.Second // the blocked statement hangs far past the fencing
	})
	env.engine("peer")
	waitFor(t, "peers known", func() bool { return a.peersKnown.Load() })
	jobID := env.insertStampedJob(a.WorkerID(), env.key("blocked"), false)
	causeCh := make(chan error, 1)
	a.GoJob(jobID, func(ctx context.Context) { <-ctx.Done(); causeCh <- context.Cause(ctx) })

	h := env.beginHolder()
	h.exec(t, `SELECT 1 FROM task_workers WHERE worker_id = $1 FOR UPDATE`, a.WorkerID())
	env.waitBlockedBy(h.pid)
	start := time.Now()
	select {
	case cause := <-causeCh:
		if !errors.Is(cause, ErrCauseOwnershipLost) {
			t.Fatalf("cause = %v", cause)
		}
		if d := time.Since(start); d > 5*time.Second {
			t.Fatalf("fenced after %v", d)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("instance with a blocked heartbeat did not fence itself")
	}
	if !a.claimPaused() {
		t.Fatal("claiming must pause")
	}
	_ = h.Rollback(context.Background())
	waitFor(t, "heartbeat recovered", func() bool { return !a.claimPaused() && !a.fenced.Load() })
	_, _ = env.pool.Exec(context.Background(), `UPDATE background_jobs SET status = 'failed' WHERE id = $1::uuid`, jobID)
}

// A resumable legacy job stopped by self-fencing leaves its row running for
// a takeover. When the heartbeat recovers before the lease ends, no peer
// takes it over, so this worker resumes it instead of failing it.
func TestEngine_ResumesOwnJobAfterFencingRecovery(t *testing.T) {
	env := newEngineTestEnv(t)
	resumeType := env.key("resumable")
	a := env.engine("a", func(c *Config) { c.Timing.FenceAfter = 500 * time.Millisecond })
	var resumed atomic.Int32
	a.hooks.Resumable = func(j LegacyJob) bool { return j.JobType == resumeType }
	a.hooks.Resume = func(j LegacyJob) {
		resumed.Add(1)
		a.GoJob(j.ID, func(ctx context.Context) { <-ctx.Done() })
	}
	env.engine("peer")
	ctx := context.Background()
	a.heartbeatOnce(ctx) // learns peersKnown
	jobID := env.insertStampedJob(a.WorkerID(), resumeType, true)
	a.GoJob(jobID, func(ctx context.Context) { <-ctx.Done() }) // leaves the row running, like a resume function
	a.hbFault.Store(true)
	time.Sleep(550 * time.Millisecond)
	a.heartbeatOnce(ctx)
	waitFor(t, "fenced job gone", func() bool { return a.LocalJobCount() == 0 })
	a.hbFault.Store(false)
	a.heartbeatOnce(ctx)
	a.heartbeatOnce(ctx)
	st, _, w := env.jobStatus(jobID)
	if st != "running" || *w != a.WorkerID() || resumed.Load() != 1 || a.LocalJobCount() != 1 {
		t.Fatalf("job = %s on %v, resumed %d, local %d", st, w, resumed.Load(), a.LocalJobCount())
	}
	_, _ = env.pool.Exec(ctx, `UPDATE background_jobs SET status = 'failed' WHERE id = $1::uuid`, jobID)
	a.cancelLocal(jobID, ErrCauseCancelled)
}

// A worker that lost and regained its heartbeat does not resume its own job
// when it may no longer run it: no peer takes the row, so the job ends. A
// failed check leaves the row for the next look.
func TestEngine_ResumeOwnAsksCanResume(t *testing.T) {
	env := newEngineTestEnv(t)
	a := env.engine("a")
	var answer error
	a.hooks.Resumable = func(LegacyJob) bool { return true }
	a.hooks.CanResume = func(context.Context, LegacyJob) error { return answer }
	a.hooks.Resume = func(LegacyJob) { t.Error("resumed a job this worker may not run") }
	row := ownRow{id: env.insertStampedJob(a.WorkerID(), env.key("resumable"), true)}
	for _, tc := range []struct {
		err  error
		keep bool
	}{{errors.New("no answer"), true}, {fmt.Errorf("%w: test", ErrNotThisWorker), false}} {
		answer = tc.err
		if keep := a.resumeOwn(context.Background(), row); keep != tc.keep {
			t.Errorf("%v: row kept = %v, want %v", tc.err, keep, tc.keep)
		}
	}
	_, _ = env.pool.Exec(context.Background(), `UPDATE background_jobs SET status = 'failed' WHERE id = $1::uuid`, row.id)
}

// Without an alive task worker a non-worker fails resumable orphans after
// TakeoverAfter instead of leaving them running for hours.
func TestEngine_NonWorkerFailsResumableOrphanWithoutTaskWorkers(t *testing.T) {
	env := newEngineTestEnv(t)
	resumeType := env.key("resumable")
	dead := env.engine("dead", func(c *Config) { c.RunsTasks = false })
	nw := env.engine("nw", func(c *Config) { c.RunsTasks = false })
	nw.hooks.Resumable = func(j LegacyJob) bool { return j.JobType == resumeType }
	nw.hooks.Resume = func(LegacyJob) { t.Error("a non-worker resumed a job") }
	ctx := context.Background()
	jobID := env.insertStampedJob(dead.WorkerID(), resumeType, true)
	env.killWorker(dead.WorkerID(), 200*time.Second)

	// An alive task worker elsewhere takes it over: the non-worker leaves it.
	tw := env.engine("tw")
	nw.reapJobs(ctx)
	if st, _, _ := env.jobStatus(jobID); st != "running" {
		t.Fatalf("non-worker ended a job a task worker can take over: %s", st)
	}
	env.killWorker(tw.WorkerID(), 200*time.Second)
	nw.reapJobs(ctx)
	if st, e, _ := env.jobStatus(jobID); st != "failed" || *e != CodeInterrupted {
		t.Fatalf("orphan = %s %v", st, e)
	}
}
