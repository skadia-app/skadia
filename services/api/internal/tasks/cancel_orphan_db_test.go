package tasks

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func (env *engineTestEnv) requestCancel(id string) {
	env.t.Helper()
	if _, err := env.pool.Exec(context.Background(),
		`UPDATE background_jobs SET cancel_requested_at = now() WHERE id = $1::uuid`, id); err != nil {
		env.t.Fatal(err)
	}
}

// wantCancelledNoRetry checks that the run jobID ended as cancelled and
// that its schedule continues with its regular next time: no retry, no
// notification.
func (env *engineTestEnv) wantCancelledNoRetry(jobID, scheduleID string, notified int32) {
	env.t.Helper()
	if st, e, _ := env.jobStatus(jobID); st != "failed" || e == nil || *e != CodeCancelled {
		env.t.Fatalf("run = %s %q, want failed %q", st, derefStr(e), CodeCancelled)
	}
	s := env.schedule(scheduleID)
	if s.RetryAttempt != 0 || s.NextTrigger != nil || s.LastError == nil || *s.LastError != CodeCancelled {
		env.t.Fatalf("schedule = retry %d trigger %q error %q, want no retry after a cancel",
			s.RetryAttempt, derefStr(s.NextTrigger), derefStr(s.LastError))
	}
	if s.NextRunAt == nil || time.Until(*s.NextRunAt) < 30*time.Minute {
		env.t.Fatalf("next run = %v, want the regular next time about an hour ahead", s.NextRunAt)
	}
	if notified != 0 {
		env.t.Fatalf("%d notifications for a cancelled run", notified)
	}
}

// A cancel request on a run whose worker died is carried out by the
// reaper: the run ends as cancelled and is not retried, although its task
// retries interrupted runs.
func TestEngine_ReaperEndsCancelRequestedRunOfDeadWorker(t *testing.T) {
	env := newEngineTestEnv(t)
	def := env.register("cxdead", noop, func(d *Definition) {
		d.RetryInterrupted = true
		d.Retry = []time.Duration{time.Minute}
	})
	id := env.insertSchedule(def.Key, Timing{}, nil)
	dead, peer := env.engine("dead"), env.engine("peer")
	var notified atomic.Int32
	peer.hooks.NotifySystemFailure = func(context.Context, pgx.Tx, SystemFailure) error { notified.Add(1); return nil }
	jobID := env.insertEngineRun(dead.WorkerID(), def.Key, id)
	env.requestCancel(jobID)
	env.killWorker(dead.WorkerID(), 10*time.Minute)

	peer.reapJobs(context.Background())
	env.wantCancelledNoRetry(jobID, id, notified.Load())
}

// The own-orphan path of the heartbeat carries out a cancel request the
// same way.
func TestEngine_HeartbeatEndsOwnCancelRequestedOrphanAsCancelled(t *testing.T) {
	env := newEngineTestEnv(t)
	def := env.register("cxown", noop, func(d *Definition) {
		d.RetryInterrupted = true
		d.Retry = []time.Duration{time.Minute}
	})
	id := env.insertSchedule(def.Key, Timing{}, nil)
	a := env.engine("a")
	var notified atomic.Int32
	a.hooks.NotifySystemFailure = func(context.Context, pgx.Tx, SystemFailure) error { notified.Add(1); return nil }
	jobID := env.insertEngineRun(a.WorkerID(), def.Key, id)
	env.requestCancel(jobID)
	ctx := context.Background()
	a.heartbeatOnce(ctx)
	a.heartbeatOnce(ctx)
	env.wantCancelledNoRetry(jobID, id, notified.Load())
}

// A resumable job of a dead worker that an admin asked to cancel is ended
// as cancelled, never taken over and resumed; a cancel that arrives after
// the reaper listed the row stops the takeover.
func TestEngine_ReaperDoesNotResumeCancelRequestedJob(t *testing.T) {
	env := newEngineTestEnv(t)
	resumeType := env.key("resumable")
	dead, r := env.engine("dead"), env.engine("r")
	var resumed atomic.Int32
	r.hooks.Resumable = func(j LegacyJob) bool { return j.JobType == resumeType }
	r.hooks.Resume = func(LegacyJob) { resumed.Add(1) }
	ctx := context.Background()
	env.killWorker(dead.WorkerID(), 200*time.Second)

	listed := env.insertStampedJob(dead.WorkerID(), resumeType, true)
	o := orphanRow{id: listed, userID: SystemUserID, jobType: resumeType, startedAt: time.Now(), worker: dead.WorkerID(), deadLong: true}
	env.requestCancel(listed)
	r.takeOver(ctx, o, LegacyJob{ID: listed, UserID: SystemUserID, JobType: resumeType, StartedAt: o.startedAt})
	if _, _, w := env.jobStatus(listed); *w != dead.WorkerID() || resumed.Load() != 0 {
		t.Fatalf("cancel-requested job taken over by %v (resumed %d)", *w, resumed.Load())
	}

	r.reapJobs(ctx)
	if st, e, w := env.jobStatus(listed); st != "failed" || e == nil || *e != CodeCancelled || *w != dead.WorkerID() {
		t.Fatalf("job = %s %q on %v, want failed %q", st, derefStr(e), *w, CodeCancelled)
	}
	if resumed.Load() != 0 {
		t.Fatalf("cancel-requested job resumed %d times", resumed.Load())
	}
}

func derefStr(p *string) string {
	if p == nil {
		return "<nil>"
	}
	return *p
}
