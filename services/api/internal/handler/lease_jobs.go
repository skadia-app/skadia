package handler

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

// Lease jobs (database/jobs_lease.go) run in whichever API process claims
// them. Every process runs one lease runner: on start, every minute, when
// a job is enqueued and when one of its jobs ends it claims lease jobs
// whose lease is absent or expired, up to leaseJobConcurrency at a time. A
// job abandoned by a dead process is taken over once its lease expires; a
// job with a live lease is never claimed.
//
// Long jobs (leaseJobLongTypes) walk a whole selection of a user's
// activities and can run for many minutes. They may hold at most
// leaseJobConcurrency − 1 of a process's slots, so one slot always stays
// free for the short jobs (stream_recompute, value_transition) that follow
// a single user action, such as an elevation switch or a split, of any
// user. Without that reserve two account-wide re-checks would block every
// short job on a single-process deployment until both end. A long job that
// finds no slot stays unclaimed and is taken by the next tick or wake
// after a slot frees, in this process or another.

const (
	// leaseJobTTL is the lease length; workers renew it at least every
	// third of it.
	leaseJobTTL = 5 * time.Minute
	// leaseJobTick is how often a process looks for claimable jobs.
	leaseJobTick = time.Minute
	// leaseJobConcurrency caps the lease jobs one process runs at once.
	leaseJobConcurrency = 2
)

// leaseJobRunFunc runs a claimed job until it is finished, its lease is
// lost (database.ErrLeaseLost) or ctx ends.
type leaseJobRunFunc func(ctx context.Context, h *Handler, job *database.LeaseJob, workerID string, ttl time.Duration) error

// leaseJobHandlers maps the lease job types to their workers.
var leaseJobHandlers = map[string]leaseJobRunFunc{
	database.JobTypeValueCheck: func(ctx context.Context, h *Handler, job *database.LeaseJob, workerID string, ttl time.Duration) error {
		return h.DB.RunValueCheckJob(ctx, job, workerID, ttl)
	},
	database.JobTypeStreamRecompute: func(ctx context.Context, h *Handler, job *database.LeaseJob, workerID string, ttl time.Duration) error {
		return h.runStreamRecomputeJob(ctx, job, workerID, ttl)
	},
	database.JobTypeValueTransition: func(ctx context.Context, h *Handler, job *database.LeaseJob, workerID string, ttl time.Duration) error {
		return h.runValueTransitionJob(ctx, job, workerID, ttl)
	},
	database.JobTypeValueBulk: func(ctx context.Context, h *Handler, job *database.LeaseJob, workerID string, ttl time.Duration) error {
		return h.runValueBulkJob(ctx, job, workerID, ttl)
	},
}

// leaseJobLongTypes are the lease job types that walk a selection of a
// user's activities (see the package comment above on fair scheduling).
var leaseJobLongTypes = map[string]bool{
	database.JobTypeValueCheck: true,
	database.JobTypeValueBulk:  true,
}

// leaseJobMaxLong caps the long jobs one process runs at once: one slot
// stays free for short jobs.
const leaseJobMaxLong = leaseJobConcurrency - 1

func leaseJobTypes() []string {
	out := make([]string, 0, len(leaseJobHandlers))
	for t := range leaseJobHandlers {
		out = append(out, t)
	}
	return out
}

// leaseJobShortTypes are the lease job types that are not long.
func leaseJobShortTypes() []string {
	out := make([]string, 0, len(leaseJobHandlers))
	for t := range leaseJobHandlers {
		if !leaseJobLongTypes[t] {
			out = append(out, t)
		}
	}
	return out
}

type leaseJobRunner struct {
	h  *Handler
	db *database.DB
	// process identifies this API process; each claim gets its own worker
	// id below it, so a job re-claimed by the same process after its lease
	// expired never has two live holders.
	process string
	slots   chan struct{}
	kick    chan struct{}
	// long counts the running long jobs (leaseJobLongTypes). claimAll is
	// its only incrementer and runs on the loop goroutine alone; workers
	// decrement it when they end, which only frees capacity.
	long atomic.Int32
	// claim and handlers are ClaimLeaseJob and leaseJobHandlers in
	// production; tests replace them to stay within their own user and to
	// block a worker.
	claim    func(ctx context.Context, workerID string, types []string, ttl time.Duration) (*database.LeaseJob, error)
	handlers map[string]leaseJobRunFunc
}

var (
	leaseRunnerOnce sync.Once
	leaseRunner     *leaseJobRunner
)

func newLeaseJobRunner(h *Handler) *leaseJobRunner {
	host, _ := os.Hostname()
	if host == "" {
		host = "api"
	}
	return &leaseJobRunner{
		h:        h,
		db:       h.DB,
		process:  host + "/" + uuid.NewString(),
		slots:    make(chan struct{}, leaseJobConcurrency),
		kick:     make(chan struct{}, 1),
		claim:    h.DB.ClaimLeaseJob,
		handlers: leaseJobHandlers,
	}
}

// StartLeaseJobRunner starts this process's lease job runner once.
func (h *Handler) StartLeaseJobRunner() {
	leaseRunnerOnce.Do(func() {
		r := newLeaseJobRunner(h)
		leaseRunner = r
		h.DB.SetDerivedRecomputeWake(func(string) { r.wake() })
		h.DB.SetValueTotalsChangedHook(h.refreshActivityMetaCompanion)
		shutdown.Go("lease-job-runner", r.loop)
	})
}

// EnqueueValueCheckJob inserts a value_check job for the user with params
// p (UserID is set to userID) and wakes this process's lease runner
// (started by the server; any process's runner claims the job within a
// tick otherwise). A dry run carries the phase value_check_preview from
// its insert on. It returns started = false and no id when a value_check
// job is already running for the user. Two requests start it, both
// through startValueCheck: the device value rules apply and the re-check
// the user starts over a selection of their activities; nothing starts a
// value_check run automatically for a whole account.
func (h *Handler) EnqueueValueCheckJob(ctx context.Context, userID string, p database.ValueCheckJobParams) (string, bool, error) {
	p.UserID = userID
	params, err := json.Marshal(p)
	if err != nil {
		return "", false, err
	}
	phase := ""
	if p.DryRun {
		phase = database.JobPhaseValueCheckPreview
	}
	id, started, err := h.DB.InsertLeaseJobWithPhase(ctx, userID, database.JobTypeValueCheck, phase, params)
	if err != nil || !started {
		return id, started, err
	}
	h.wakeLeaseJobs()
	return id, true, nil
}

func (r *leaseJobRunner) wake() {
	select {
	case r.kick <- struct{}{}:
	default:
	}
}

func (r *leaseJobRunner) loop(ctx context.Context) {
	t := time.NewTicker(leaseJobTick)
	defer t.Stop()
	for {
		r.ensureJobs(ctx)
		r.claimAll(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-r.kick:
		}
	}
}

// ensureJobs inserts the stream_recompute and value_transition jobs that
// pending queue rows lack (a crash between commit and job insert, or a
// lost race with a completing job), so every tick restores correctness
// without relying on the in-process wake-up.
func (r *leaseJobRunner) ensureJobs(ctx context.Context) {
	n, err := r.db.EnsureDerivedRecomputeJobs(ctx)
	switch {
	case err != nil:
		if ctx.Err() == nil {
			slog.Warn("lease jobs: stream recompute sweep failed", "error", err)
		}
	case n > 0:
		slog.Info("lease jobs: stream recompute jobs restored", "count", n)
	}
	n, err = r.db.EnsureValueTransitionJobs(ctx)
	switch {
	case err != nil:
		if ctx.Err() == nil {
			slog.Warn("lease jobs: value transition sweep failed", "error", err)
		}
	case n > 0:
		slog.Info("lease jobs: value transition jobs restored", "count", n)
	}
}

// claimAll claims jobs while a slot is free and a job is claimable. While
// leaseJobMaxLong long jobs run it offers only the short types, so the
// last free slot goes to a short job; the oldest-first order of
// ClaimLeaseJob applies within the offered types.
func (r *leaseJobRunner) claimAll(ctx context.Context) {
	for ctx.Err() == nil {
		select {
		case r.slots <- struct{}{}:
		default:
			return
		}
		types := leaseJobTypes()
		if int(r.long.Load()) >= leaseJobMaxLong {
			types = leaseJobShortTypes()
		}
		workerID := r.process + "/" + uuid.NewString()
		job, err := r.claim(ctx, workerID, types, leaseJobTTL)
		if err != nil || job == nil {
			<-r.slots
			if err != nil && ctx.Err() == nil {
				slog.Warn("lease jobs: claim failed", "error", err)
			}
			return
		}
		long := leaseJobLongTypes[job.JobType]
		if long {
			r.long.Add(1)
		}
		slog.Info("lease jobs: claimed", "job_id", job.ID, "job_type", job.JobType, "user_id", job.UserID, "worker", workerID, "cursor", job.Cursor)
		shutdown.Go("lease-job-"+job.ID, func(ctx context.Context) {
			defer func() {
				if long {
					r.long.Add(-1)
				}
				<-r.slots
				// Offer the freed slot at once: a long job may be waiting
				// for it (fair scheduling above).
				r.wake()
			}()
			r.run(ctx, job, workerID)
		})
	}
}

func (r *leaseJobRunner) run(ctx context.Context, job *database.LeaseJob, workerID string) {
	run := r.handlers[job.JobType]
	err := run(ctx, r.h, job, workerID, leaseJobTTL)
	switch {
	case err == nil:
	case errors.Is(err, database.ErrLeaseLost):
		slog.Warn("lease jobs: lease lost, stopping", "job_id", job.ID, "job_type", job.JobType, "worker", workerID)
	case ctx.Err() != nil:
		// Shutdown: hand the job to another process right away.
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if rerr := r.db.ReleaseLeaseJob(rctx, job.ID, workerID); rerr != nil {
			slog.Warn("lease jobs: release failed", "job_id", job.ID, "error", rerr)
		}
	default:
		slog.Error("lease jobs: job ended with error", "job_id", job.ID, "job_type", job.JobType, "error", err)
	}
}
