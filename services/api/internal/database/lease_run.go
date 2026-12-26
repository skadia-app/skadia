package database

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"
	"time"
)

// LeaseRun is one worker's run of a claimed lease job, shared by every
// lease job worker. It stores the worker's progress in the job row and
// keeps the lease alive: a heartbeat renews it every third of its length,
// also while one item runs longer than the lease, and ends the run's
// context (Ctx) with ErrLeaseLost as soon as another worker holds the job,
// so the item in progress stops before its next write.
//
// The worker owns the state the run stores (the state function passed to
// StartLeaseRun reads it); it changes that state only between Lock and
// Unlock, because the heartbeat stores it concurrently. The state function
// is called with the lock held and must not take it.
type LeaseRun struct {
	db       *DB
	job      *LeaseJob
	workerID string
	ttl      time.Duration
	state    func() LeaseState

	// ctx is the caller's context; runCtx ends with it or on a lost lease.
	ctx    context.Context
	runCtx context.Context
	cancel context.CancelCauseFunc
	hb     sync.WaitGroup

	mu sync.Mutex
	// retries counts consecutive transient failures (LeaseJobLoopError);
	// a successful store resets it.
	retries  int
	lastSeen time.Time
}

// StartLeaseRun starts the run of job, claimed by workerID with lease ttl,
// and its heartbeat. state returns what the run stores. The caller must
// Close the run.
func (db *DB) StartLeaseRun(ctx context.Context, job *LeaseJob, workerID string, ttl time.Duration, state func() LeaseState) *LeaseRun {
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	r := &LeaseRun{
		db: db, job: job, workerID: workerID, ttl: ttl, state: state,
		ctx:      ctx,
		retries:  LeaseJobRetries(job.Metadata),
		lastSeen: time.Now(),
	}
	r.runCtx, r.cancel = context.WithCancelCause(ctx)
	r.hb.Go(r.heartbeat)
	return r
}

// Ctx is the run's context: it ends when the caller's context ends or the
// lease is lost.
func (r *LeaseRun) Ctx() context.Context { return r.runCtx }

// Close stops the heartbeat. The job row stays as last stored.
func (r *LeaseRun) Close() {
	r.cancel(nil)
	r.hb.Wait()
}

// Lock and Unlock guard the worker's state against the heartbeat.
func (r *LeaseRun) Lock()   { r.mu.Lock() }
func (r *LeaseRun) Unlock() { r.mu.Unlock() }

func (r *LeaseRun) storeLocked(ctx context.Context, keepItem bool, item string) (bool, error) {
	cancel, err := r.db.storeLease(ctx, r.job.ID, r.workerID, r.state(), keepItem, item, r.ttl)
	if err == nil {
		r.retries = 0
		r.lastSeen = time.Now()
	}
	return cancel, err
}

// Advance stores the state, clears the item in progress and renews the
// lease; ErrLeaseLost when another worker holds the job now.
func (r *LeaseRun) Advance() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, err := r.storeLocked(r.runCtx, false, "")
	return err
}

// Begin stores the state with item as the item in progress (the one a
// later worker skips when this process dies on it, see LeaseJob.Crashed)
// and renews the lease. cancel reports a cancel request of the user
// (RequestLeaseJobCancel). ErrLeaseLost when another worker holds the job
// now or it is no longer running.
func (r *LeaseRun) Begin(item string) (cancel bool, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.storeLocked(r.runCtx, false, item)
}

// Yield stores the state and gives the job back without finishing it, at
// the end of the claim order (YieldLeaseJob).
func (r *LeaseRun) Yield() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.db.YieldLeaseJob(context.WithoutCancel(r.ctx), r.job.ID, r.workerID, r.state())
}

// RetryLater gives the job back without finishing it, because something the
// job needs is busy. Nobody can claim it before backoff has passed, and it
// does not count as a failure. The job row stays as last stored.
func (r *LeaseRun) RetryLater(backoff time.Duration) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.db.RetryLeaseJobLater(context.WithoutCancel(r.ctx), r.job.ID, r.workerID, r.retries, backoff)
}

// Complete finishes the job (CompleteLeaseJob), also after the run's
// context ended.
func (r *LeaseRun) Complete(c LeaseJobCompletion) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.db.CompleteLeaseJob(context.WithoutCancel(r.ctx), r.job.ID, r.workerID, c)
}

// Stopped maps the end of the run's context: ErrLeaseLost for a lost
// lease, else the caller's context error.
func (r *LeaseRun) Stopped() error {
	if errors.Is(context.Cause(r.runCtx), ErrLeaseLost) {
		return ErrLeaseLost
	}
	if err := r.ctx.Err(); err != nil {
		return err
	}
	return r.runCtx.Err()
}

// Error handles an error of the job loop: Stopped once the run's context
// ended, else LeaseJobLoopError (a transient failure releases the job for a
// retry, any other fails it with notify).
func (r *LeaseRun) Error(err error, notify CompleteJobOptions) error {
	return r.loopError(err, notify, &r.retries)
}

// SingleItemError handles a job with no intermediate progress. Begin and
// heartbeats renew its lease, but do not complete any part of the work.
func (r *LeaseRun) SingleItemError(err error, notify CompleteJobOptions) error {
	retries := LeaseJobRetries(r.job.Metadata)
	return r.loopError(err, notify, &retries)
}

func (r *LeaseRun) loopError(err error, notify CompleteJobOptions, retries *int) error {
	if r.runCtx.Err() != nil {
		return r.Stopped()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.db.LeaseJobLoopError(r.ctx, r.job, r.workerID, retries, err, notify)
}

// heartbeat renews the lease every third of its length while no other
// store did; it ends the run's context when the lease is lost.
func (r *LeaseRun) heartbeat() {
	t := time.NewTicker(max(r.ttl/3, time.Second))
	defer t.Stop()
	for {
		select {
		case <-r.runCtx.Done():
			return
		case <-t.C:
		}
		r.mu.Lock()
		var err error
		if time.Since(r.lastSeen) >= r.ttl/3 {
			_, err = r.storeLocked(r.runCtx, true, "")
		}
		r.mu.Unlock()
		if err == nil {
			continue
		}
		if errors.Is(err, ErrLeaseLost) {
			r.cancel(ErrLeaseLost)
			return
		}
		if r.runCtx.Err() == nil {
			slog.Warn("lease job: lease renewal failed", "job_id", r.job.ID, "job_type", r.job.JobType, "error", err)
		}
	}
}

// ErrLeaseItemPanicked marks the error of an item whose processing
// panicked (RecoverLeaseItem).
var ErrLeaseItemPanicked = errors.New("lease job item panicked")

// RecoverLeaseItem runs one item of a lease job and turns a panic into an
// error (wrapping ErrLeaseItemPanicked), logged with its stack, so one
// item cannot end the process: the worker counts the item as failed like
// any other failure. The deferred cleanups of fn (locks, transactions)
// run while the panic unwinds.
func RecoverLeaseItem(job *LeaseJob, item string, fn func() error) (err error) {
	defer func() {
		if rec := recover(); rec != nil {
			slog.Error("lease job: item panicked",
				"job_id", job.ID, "job_type", job.JobType, "user_id", job.UserID, "item", item,
				"panic", rec, "stack", string(debug.Stack()))
			err = fmt.Errorf("%w: %v", ErrLeaseItemPanicked, rec)
		}
	}()
	return fn()
}

// LeaseItemCrashedError is the error text an item gets when the workers
// processing it died LeaseJobMaxCrashes times (LeaseJob.Crashed).
func LeaseItemCrashedError() string {
	return fmt.Sprintf("the process ended %d times while processing this item", LeaseJobMaxCrashes)
}
