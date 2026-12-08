package handler

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

// Lease jobs (database/jobs_lease.go) run in whichever API process claims
// them. Every process runs one lease runner: on start, every minute and
// when a job is enqueued it claims lease jobs whose lease is absent or
// expired, up to leaseJobConcurrency at a time. A job abandoned by a dead
// process is taken over once its lease expires; a job with a live lease is
// never claimed.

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

func leaseJobTypes() []string {
	out := make([]string, 0, len(leaseJobHandlers))
	for t := range leaseJobHandlers {
		out = append(out, t)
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
		h:       h,
		db:      h.DB,
		process: host + "/" + uuid.NewString(),
		slots:   make(chan struct{}, leaseJobConcurrency),
		kick:    make(chan struct{}, 1),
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

// EnqueueValueCheckJob inserts a value_check job for the user and wakes
// this process's lease runner (started by the server; any process's runner
// claims the job within a tick otherwise). It returns started = false and
// no id when a value_check job is already running for the user. Only the
// device value rules apply starts it; nothing starts a value_check run
// automatically.
func (h *Handler) EnqueueValueCheckJob(ctx context.Context, userID string, activityIDs []string, dryRun bool) (string, bool, error) {
	params, err := json.Marshal(database.ValueCheckJobParams{UserID: userID, ActivityIDs: activityIDs, DryRun: dryRun})
	if err != nil {
		return "", false, err
	}
	id, started, err := h.DB.InsertLeaseJob(ctx, userID, database.JobTypeValueCheck, params)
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

// claimAll claims jobs while a slot is free and a job is claimable.
func (r *leaseJobRunner) claimAll(ctx context.Context) {
	for ctx.Err() == nil {
		select {
		case r.slots <- struct{}{}:
		default:
			return
		}
		workerID := r.process + "/" + uuid.NewString()
		job, err := r.db.ClaimLeaseJob(ctx, workerID, leaseJobTypes(), leaseJobTTL)
		if err != nil || job == nil {
			<-r.slots
			if err != nil && ctx.Err() == nil {
				slog.Warn("lease jobs: claim failed", "error", err)
			}
			return
		}
		slog.Info("lease jobs: claimed", "job_id", job.ID, "job_type", job.JobType, "user_id", job.UserID, "worker", workerID, "cursor", job.Cursor)
		shutdown.Go("lease-job-"+job.ID, func(ctx context.Context) {
			defer func() { <-r.slots }()
			r.run(ctx, job, workerID)
		})
	}
}

func (r *leaseJobRunner) run(ctx context.Context, job *database.LeaseJob, workerID string) {
	run := leaseJobHandlers[job.JobType]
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
