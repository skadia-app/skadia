package tasks

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

// takeoverRace is an owner whose heartbeat recovers at TakeoverAfter and a
// peer whose reaper judged the owner's resumable job an orphan.
type takeoverRace struct {
	env          *engineTestEnv
	owner, peer  *testEngine
	resumeType   string
	ownerResumed atomic.Int32
	peerResumed  atomic.Int32
}

func newTakeoverRace(t *testing.T) *takeoverRace {
	env := newEngineTestEnv(t)
	r := &takeoverRace{env: env, resumeType: env.key("resumable")}
	r.owner, r.peer = env.engine("owner"), env.engine("peer")
	for _, e := range []struct {
		eng *testEngine
		n   *atomic.Int32
	}{{r.owner, &r.ownerResumed}, {r.peer, &r.peerResumed}} {
		e.eng.hooks.Resumable = func(j LegacyJob) bool { return j.JobType == r.resumeType }
		e.eng.hooks.Resume = func(LegacyJob) { e.n.Add(1) }
	}
	return r
}

// orphan inserts a resumable job of the owner, makes the owner look dead
// for longer than TakeoverAfter and returns the peer's view of it and the
// owner's.
func (r *takeoverRace) orphan(t *testing.T) (orphanRow, ownRow) {
	t.Helper()
	jobID := r.env.insertStampedJob(r.owner.WorkerID(), r.resumeType, true)
	r.env.killWorker(r.owner.WorkerID(), 200*time.Second)
	orphans, err := r.peer.listOrphans(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range orphans {
		if o.id == jobID {
			own := ownRow{id: jobID, table: "background_jobs", cancellable: true, userID: o.userID,
				jobType: o.jobType, startedAt: o.startedAt, metadata: o.metadata}
			return o, own
		}
	}
	t.Fatalf("job %s not listed as an orphan", jobID)
	return orphanRow{}, ownRow{}
}

func (r *takeoverRace) takeOver(o orphanRow) {
	r.peer.takeOver(context.Background(), o, LegacyJob{ID: o.id, UserID: o.userID, JobType: o.jobType, StartedAt: o.startedAt})
}

// The owner's recovered heartbeat claims the row first: the peer's
// takeover, judged on the earlier row version, matches nothing.
func TestEngine_TakeoverLosesToOwnerResume(t *testing.T) {
	r := newTakeoverRace(t)
	o, own := r.orphan(t)
	if !r.owner.resumeOwn(context.Background(), own) || r.ownerResumed.Load() != 1 {
		t.Fatalf("owner did not resume its job (resumed %d)", r.ownerResumed.Load())
	}
	r.takeOver(o)
	if _, _, w := r.env.jobStatus(o.id); *w != r.owner.WorkerID() || r.peerResumed.Load() != 0 {
		t.Fatalf("job on %s, peer resumed %d: both run it", *w, r.peerResumed.Load())
	}
}

// The peer takes the row over first: the owner's resume, judged on its
// earlier view of its own rows, claims nothing and resumes nothing.
func TestEngine_OwnerResumeLosesToTakeover(t *testing.T) {
	r := newTakeoverRace(t)
	o, own := r.orphan(t)
	r.takeOver(o)
	if _, _, w := r.env.jobStatus(o.id); *w != r.peer.WorkerID() || r.peerResumed.Load() != 1 {
		t.Fatalf("takeover = %s, peer resumed %d", *w, r.peerResumed.Load())
	}
	if !r.owner.resumeOwn(context.Background(), own) {
		t.Fatal("resumeOwn asked to end a row it no longer owns")
	}
	if n := r.ownerResumed.Load(); n != 0 {
		t.Fatalf("owner resumed a job the peer took over (%d)", n)
	}
}

// A takeover that waits for the lock of a concurrent change of the row
// re-checks the row version after the wait and matches nothing.
func TestEngine_TakeoverRechecksRowAfterLockWait(t *testing.T) {
	r := newTakeoverRace(t)
	o, _ := r.orphan(t)
	h := r.env.beginHolder()
	h.exec(t, `UPDATE background_jobs SET updated_at = COALESCE(updated_at, now()) + interval '1 second' WHERE id = $1::uuid`, o.id)
	done := make(chan struct{})
	go func() { r.takeOver(o); close(done) }()
	r.env.waitBlockedBy(h.pid)
	if err := h.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	<-done
	if _, _, w := r.env.jobStatus(o.id); *w != r.owner.WorkerID() || r.peerResumed.Load() != 0 {
		t.Fatalf("job on %s, peer resumed %d after the row changed", *w, r.peerResumed.Load())
	}
}
