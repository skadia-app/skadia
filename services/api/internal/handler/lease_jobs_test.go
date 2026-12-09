package handler

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

// Fair lease scheduling: long jobs (value_check, value_bulk) hold at most
// leaseJobConcurrency − 1 slots of a process, so a short job never waits
// behind them.

// ljFakeRunner is a lease runner on the shared test database that claims
// only the given users' jobs and runs a blocking fake worker per job.
type ljFakeRunner struct {
	r       *leaseJobRunner
	started chan string
	mu      sync.Mutex
	release map[string]chan struct{}
}

func newLJFakeRunner(t *testing.T, h *Handler, users ...string) *ljFakeRunner {
	t.Helper()
	f := &ljFakeRunner{r: newLeaseJobRunner(h), started: make(chan string, 8), release: map[string]chan struct{}{}}
	// Users in the given order: a job of an earlier user is offered first,
	// whatever its age.
	f.r.claim = func(ctx context.Context, workerID string, types []string, ttl time.Duration) (*database.LeaseJob, error) {
		for _, u := range users {
			job, err := h.DB.ClaimUserLeaseJob(ctx, workerID, u, types, ttl)
			if err != nil || job != nil {
				return job, err
			}
		}
		return nil, nil
	}
	worker := func(ctx context.Context, h *Handler, job *database.LeaseJob, workerID string, _ time.Duration) error {
		f.started <- job.ID
		select {
		case <-f.gate(job.ID):
		case <-ctx.Done():
			return ctx.Err()
		}
		return h.DB.CompleteLeaseJob(context.WithoutCancel(ctx), job.ID, workerID, database.LeaseJobCompletion{})
	}
	f.r.handlers = map[string]leaseJobRunFunc{
		database.JobTypeValueCheck:      worker,
		database.JobTypeValueTransition: worker,
	}
	t.Cleanup(func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		for _, ch := range f.release {
			select {
			case <-ch:
			default:
				close(ch)
			}
		}
	})
	return f
}

func (f *ljFakeRunner) gate(jobID string) chan struct{} {
	f.mu.Lock()
	defer f.mu.Unlock()
	ch, ok := f.release[jobID]
	if !ok {
		ch = make(chan struct{})
		f.release[jobID] = ch
	}
	return ch
}

// finish lets the job's worker complete and waits until its slot is free.
func (f *ljFakeRunner) finish(t *testing.T, jobID string, wantFree int) {
	t.Helper()
	close(f.gate(jobID))
	deadline := time.Now().Add(10 * time.Second)
	for len(f.r.slots) > leaseJobConcurrency-wantFree {
		if time.Now().After(deadline) {
			t.Fatalf("slot of %s not freed", jobID)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// awaitWake consumes the wake-up a freed slot sends.
func (f *ljFakeRunner) awaitWake(t *testing.T) {
	t.Helper()
	select {
	case <-f.r.kick:
	case <-time.After(10 * time.Second):
		t.Fatal("a freed slot did not wake the runner")
	}
}

func (f *ljFakeRunner) waitStarted(t *testing.T, want string) {
	t.Helper()
	select {
	case got := <-f.started:
		if got != want {
			t.Fatalf("started %s, want %s", got, want)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("job %s not started", want)
	}
}

func (f *ljFakeRunner) noneStarted(t *testing.T) {
	t.Helper()
	select {
	case got := <-f.started:
		t.Fatalf("job %s started, want none", got)
	default:
	}
}

func ljInsert(t *testing.T, h *Handler, userID, jobType string) string {
	t.Helper()
	id, ok, err := h.DB.InsertLeaseJob(t.Context(), userID, jobType, []byte(`{}`))
	if err != nil || !ok {
		t.Fatalf("insert %s job: %t, %v", jobType, ok, err)
	}
	return id
}

func ljLocked(t *testing.T, e *rvtEnv, jobID string) bool {
	t.Helper()
	var locked bool
	if err := e.pool.QueryRow(e.ctx, `SELECT locked_by IS NOT NULL FROM background_jobs WHERE id = $1`, jobID).Scan(&locked); err != nil {
		t.Fatalf("read job %s: %v", jobID, err)
	}
	return locked
}

// With one running value_check in a 2-slot runner, the last slot goes to
// a value_transition enqueued after a second user's value_check, in the
// same claim pass; the second value_check waits until the first ends and
// is claimed by the pass its end wakes.
func TestLeaseJobRunner_LongJobsLeaveASlotForShortJobs(t *testing.T) {
	if leaseJobConcurrency != 2 {
		t.Skipf("written for 2 slots, have %d", leaseJobConcurrency)
	}
	e := newRVTEnv(t)
	e.vtrCleanupJobs()
	second := insertTestUser(t, e.pool)
	t.Cleanup(func() { _, _ = e.pool.Exec(e.ctx, `DELETE FROM background_jobs WHERE user_id = $1`, second) })
	f := newLJFakeRunner(t, e.h, second, e.userID)
	ctx := t.Context()

	first := ljInsert(t, e.h, e.userID, database.JobTypeValueCheck)
	f.r.claimAll(ctx)
	f.waitStarted(t, first)
	if got := f.r.long.Load(); got != 1 {
		t.Fatalf("long jobs %d, want 1", got)
	}

	// The second user's value_check is older and offered first, but the
	// last slot is reserved for short jobs.
	waiting := ljInsert(t, e.h, second, database.JobTypeValueCheck)
	short := ljInsert(t, e.h, e.userID, database.JobTypeValueTransition)
	f.r.claimAll(ctx)
	f.waitStarted(t, short)
	f.noneStarted(t)
	if ljLocked(t, e, waiting) {
		t.Fatal("second value_check claimed while a long job runs")
	}

	// The short job ends: its slot is free, but still not for a long job.
	f.finish(t, short, 1)
	f.awaitWake(t)
	f.r.claimAll(ctx)
	f.noneStarted(t)
	if ljLocked(t, e, waiting) {
		t.Fatal("second value_check claimed into the short slot")
	}

	// The first value_check ends; its end wakes the runner, and the next
	// pass claims the waiting one.
	f.finish(t, first, 2)
	if got := f.r.long.Load(); got != 0 {
		t.Fatalf("long jobs %d after the end, want 0", got)
	}
	f.awaitWake(t)
	f.r.claimAll(ctx)
	f.waitStarted(t, waiting)
	f.finish(t, waiting, 2)
}
