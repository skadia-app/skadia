package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

// Lease jobs (database/jobs_lease.go) run in whichever API process claims
// them. Every process runs one lease runner: on start, every minute, when
// a job is inserted and when one of its jobs ends it claims lease jobs
// whose lease is absent or expired, the one that has waited longest first,
// up to its concurrency (LEASE_JOB_CONCURRENCY, at least 2) at a time. A
// job abandoned by a dead process is taken over once its lease expires; a
// job with a live lease is never claimed. On start and every minute it
// also inserts the jobs that pending queue rows lack (ensureJobs).
//
// Long jobs walk a whole selection of a user's activities and can run for
// many minutes. They may hold at most
// concurrency − 1 of a process's slots, so one slot always stays free for
// the short jobs (all others, see leaseJobShortTypes) that follow a single
// user action, such as an elevation switch or a split, of any user.
// Without that reserve two account-wide re-checks would block every short
// job on a single-process deployment until both end. A long job that finds
// no slot stays unclaimed and is taken by the next tick or wake after a
// slot frees, in this process or another.
//
// A short job's queue can be long and refilled while it runs (a re-check
// over many activities feeds the user's derived recompute queue), so a
// short job runs in bounded runs (leaseShortRun): after its budget it
// yields the job, which joins the end of the claim order. The free slot
// then goes to the short job that has waited longest, of any user, and a
// waiting job is claimed within one run budget of the running one.
//
// A worker that panics fails its job instead of ending the process
// (recoverLeaseJob); each worker also recovers a panic of a single item
// and counts that item as failed. A job whose workers' process keeps dying
// (killed, or a crash no recover catches) is recognised by its claim count
// (database.LeaseJob.Crashed): its next worker skips the item in progress,
// so the job cannot crash every process in turn.

const (
	// leaseJobTTL is the lease length; workers renew it at least every
	// third of it.
	leaseJobTTL = 5 * time.Minute
	// leaseJobConnsPerSlot is the share of the connection pool one lease
	// job slot may take: a stream_recompute item holds a pinned connection
	// for the post-process lock and opens its transactions on another, and
	// the heartbeat and the API requests share the pool, so the slots are
	// bounded to a quarter of the pool (half of it in use at most).
	leaseJobConnsPerSlot = 4
)

// LeaseJobTick is how often a process looks for claimable jobs and restores
// the jobs pending queue rows lack. A test that runs a server may shorten it.
var LeaseJobTick = time.Minute

// leaseShortRunTime and leaseShortRunItems bound one run of a short lease
// job (leaseJobShortTypes): after either the job yields.
// Variables for tests.
var (
	leaseShortRunTime  = 30 * time.Second
	leaseShortRunItems = 500
)

// leaseShortRun is the budget of one short-job run.
type leaseShortRun struct {
	start time.Time
	items int
}

func newLeaseShortRun() *leaseShortRun { return &leaseShortRun{start: time.Now()} }

// spent reports whether the run has used its time or items.
func (b *leaseShortRun) spent() bool {
	return b.items >= leaseShortRunItems || time.Since(b.start) >= leaseShortRunTime
}

// leaseJobRunFunc runs a claimed job until it is finished, its lease is
// lost (database.ErrLeaseLost) or ctx ends.
type leaseJobRunFunc func(ctx context.Context, h *Handler, job *database.LeaseJob, workerID string, ttl time.Duration) error

// leaseJobDefinition keeps a worker and its ordinary scheduling class together.
type leaseJobDefinition struct {
	long bool
	run  leaseJobRunFunc
}

// leaseJobCatalog is the shared source for dispatch and fair scheduling.
// Long jobs may not occupy the slot reserved for short jobs. A workshop
// takeover walks an account's whole gear history, starts from the sweep,
// and also stays off the reserved slot.
var leaseJobCatalog = map[string]leaseJobDefinition{
	database.JobTypeLoadRecompute: {long: true, run: func(ctx context.Context, h *Handler, job *database.LeaseJob, workerID string, ttl time.Duration) error {
		return h.runLoadRecompute(ctx, job, workerID, ttl)
	}},
	database.JobTypeValueCheck: {long: true, run: func(ctx context.Context, h *Handler, job *database.LeaseJob, workerID string, ttl time.Duration) error {
		return h.DB.RunValueCheckJob(ctx, job, workerID, ttl)
	}},
	database.JobTypeStreamRecompute: {run: func(ctx context.Context, h *Handler, job *database.LeaseJob, workerID string, ttl time.Duration) error {
		return h.runStreamRecomputeJob(ctx, job, workerID, ttl)
	}},
	database.JobTypeCountingRefresh: {run: func(ctx context.Context, h *Handler, job *database.LeaseJob, workerID string, ttl time.Duration) error {
		return h.runCountingRefreshJob(ctx, job, workerID, ttl)
	}},
	database.JobTypeValueTransition: {run: func(ctx context.Context, h *Handler, job *database.LeaseJob, workerID string, ttl time.Duration) error {
		return h.runValueTransitionJob(ctx, job, workerID, ttl)
	}},
	database.JobTypeValueBulk: {long: true, run: func(ctx context.Context, h *Handler, job *database.LeaseJob, workerID string, ttl time.Duration) error {
		return h.runValueBulkJob(ctx, job, workerID, ttl)
	}},
	database.JobTypeSegmentEffortZones: {run: func(ctx context.Context, h *Handler, job *database.LeaseJob, workerID string, ttl time.Duration) error {
		return h.runSegmentEffortZonesJob(ctx, job, workerID, ttl)
	}},
	database.JobTypeRecordingGroupSports: {run: func(ctx context.Context, h *Handler, job *database.LeaseJob, workerID string, ttl time.Duration) error {
		return h.runRecordingSportJob(ctx, job, workerID, ttl)
	}},
	database.JobTypeSportChanges: {run: func(ctx context.Context, h *Handler, job *database.LeaseJob, workerID string, ttl time.Duration) error {
		return h.runSportChangeJob(ctx, job, workerID, ttl)
	}},
	database.JobTypePrivacyTracks: {long: true, run: func(ctx context.Context, h *Handler, job *database.LeaseJob, workerID string, ttl time.Duration) error {
		return h.runPrivacyTracksJob(ctx, job, workerID, ttl)
	}},
	database.JobTypeWorkshopTakeover: {long: true, run: func(ctx context.Context, h *Handler, job *database.LeaseJob, workerID string, ttl time.Duration) error {
		return h.runWorkshopTakeoverJob(ctx, job, workerID, ttl)
	}},
}

// leaseJobHandlers is the dispatch projection of the catalog, with the same
// function map shape used by the runner's injected handlers.
var leaseJobHandlers = func() map[string]leaseJobRunFunc {
	handlers := make(map[string]leaseJobRunFunc, len(leaseJobCatalog))
	for kind, definition := range leaseJobCatalog {
		handlers[kind] = definition.run
	}
	return handlers
}()

func leaseJobTypes() []string {
	out := make([]string, 0, len(leaseJobCatalog))
	for t := range leaseJobCatalog {
		out = append(out, t)
	}
	return out
}

// leaseJobShortTypes are the lease job types that are not long.
func leaseJobShortTypes() []string {
	out := make([]string, 0, len(leaseJobCatalog))
	for t, definition := range leaseJobCatalog {
		if !definition.long {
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
	// maxLong caps the long jobs the runner runs at once: one slot (of
	// cap(slots)) stays free for short jobs.
	maxLong int
	// long counts the running long jobs. claimAll is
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

// leaseJobConcurrency is the number of lease job slots of this process:
// configured (HandlerConfig.LeaseJobConcurrency, default
// config.DefaultLeaseJobConcurrency) bounded by the connection pool size
// maxConns (0 without a pool) through boundLeaseJobConcurrency. It needs
// neither Config nor a pool.
func (h *Handler) leaseJobConcurrency() (n, configured int, maxConns int32) {
	configured = config.DefaultLeaseJobConcurrency
	if h.Config != nil && h.Config.LeaseJobConcurrency > 0 {
		configured = h.Config.LeaseJobConcurrency
	}
	if h.DB != nil && h.DB.Pool != nil {
		maxConns = h.DB.ProcessConnections()
	}
	return boundLeaseJobConcurrency(configured, maxConns), configured, maxConns
}

// boundLeaseJobConcurrency limits configured slots to maxConns /
// leaseJobConnsPerSlot (no limit without a pool size), and to at least
// config.MinLeaseJobConcurrency (one slot for long jobs, one kept for
// short jobs). The pool bound lowered the value when the result is below
// configured.
func boundLeaseJobConcurrency(configured int, maxConns int32) int {
	n := configured
	if maxConns > 0 {
		n = min(n, int(maxConns)/leaseJobConnsPerSlot)
	}
	return max(n, config.MinLeaseJobConcurrency)
}

// leaseJobExtraConns is the number of pool connections this process's
// value_check runs may use for extra workers on top of their slots
// (database.SetValueCheckExtraWorkers; each extra worker holds one
// connection at a time). boundLeaseJobConcurrency gives every slot a share
// of leaseJobConnsPerSlot connections of which half is in use at most, so
// as many slots as the pool allows use maxConns/2 at most and the other
// half stays with the API requests. The slots that exist use slots ×
// leaseJobConnsPerSlot/2 of that half; the rest of it is the extra budget:
//
//	extra = max(0, maxConns/2 − slots × leaseJobConnsPerSlot/2)
//
// So the lease jobs together never use more than half of the pool. With
// the default pool of 40 and 2 slots that is 16; a pool of 4 (2 slots,
// the minimum, already above the pool bound) gives 0, so every run checks
// one activity at a time. Without a pool size (maxConns 0) there is no
// budget. A run's follow-up refresh after a totals change, which may hold
// a second connection, runs one at a time per run as before.
func leaseJobExtraConns(maxConns int32, slots int) int {
	if maxConns <= 0 {
		return 0
	}
	return max(0, int(maxConns)/2-slots*(leaseJobConnsPerSlot/2))
}

func newLeaseJobRunner(h *Handler) *leaseJobRunner {
	host, _ := os.Hostname()
	if host == "" {
		host = "api"
	}
	n, configured, maxConns := h.leaseJobConcurrency()
	if n < configured {
		slog.Warn("lease jobs: LEASE_JOB_CONCURRENCY exceeds what the database pool can serve; running fewer",
			"configured", configured, "effective", n,
			"pool_max_conns", maxConns, "conns_per_slot", leaseJobConnsPerSlot)
	}
	return &leaseJobRunner{
		h:        h,
		db:       h.DB,
		process:  host + "/" + uuid.NewString(),
		slots:    make(chan struct{}, n),
		kick:     make(chan struct{}, 1),
		maxLong:  n - 1,
		claim:    h.DB.ClaimLeaseJob,
		handlers: leaseJobHandlers,
	}
}

// StartLeaseJobRunner starts this process's lease job runner once.
func (h *Handler) StartLeaseJobRunner() {
	leaseRunnerOnce.Do(func() {
		r := newLeaseJobRunner(h)
		leaseRunner = r
		_, _, maxConns := h.leaseJobConcurrency()
		h.DB.SetValueCheckExtraWorkers(leaseJobExtraConns(maxConns, cap(r.slots)))
		h.DB.SetLeaseJobWake(func(string) { r.wake() })
		h.DB.SetValueTotalsChangedHook(h.refreshActivityMetaCompanion)
		shutdown.Service("lease-job-runner", r.loop)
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

// loop restores missing jobs and claims on start and every tick, and only
// claims on a wake-up: a wake-up follows a job insert or a freed slot,
// which the account-wide sweeps of ensureJobs do not need to see.
func (r *leaseJobRunner) loop(ctx context.Context) {
	t := time.NewTicker(LeaseJobTick)
	defer t.Stop()
	sweep := true
	for {
		if sweep {
			r.ensureJobs(ctx)
		}
		r.claimAll(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			sweep = true
		case <-r.kick:
			sweep = false
		}
	}
}

// silentLeaseJob completes the jobs of the server's own queues without a
// notification. A failed one leaves its rows queued and the sweep starts the
// next, so notifying would repeat every tick.
var silentLeaseJob = database.CompleteJobOptions{SuppressSuccessNotification: true, SuppressFailureNotification: true}

// failUserLeaseJob ends such a job as failed.
func (h *Handler) failUserLeaseJob(ctx context.Context, job *database.LeaseJob, workerID, msg string) error {
	slog.Error("lease jobs: job failed", "job_id", job.ID, "job_type", job.JobType, "user_id", job.UserID, "error", msg)
	return h.DB.CompleteLeaseJob(context.WithoutCancel(ctx), job.ID, workerID,
		database.LeaseJobCompletion{Failed: true, Error: msg, Notify: silentLeaseJob})
}

// startUserLeaseRun starts a job that needs no progress counters. A nil
// run means that the invalid job has already been handled.
func (h *Handler) startUserLeaseRun(ctx context.Context, job *database.LeaseJob, workerID string, ttl time.Duration) (*database.LeaseRun, error) {
	if problem := userLeaseJobProblem(job); problem != "" {
		return nil, h.failUserLeaseJob(ctx, job, workerID, problem)
	}
	return h.DB.StartLeaseRun(ctx, job, workerID, ttl, func() database.LeaseState { return database.LeaseState{} }), nil
}

// userLeaseJobProblem returns why a job with database.UserLeaseJobParams
// cannot run, or "".
func userLeaseJobProblem(job *database.LeaseJob) string {
	var params database.UserLeaseJobParams
	if err := json.Unmarshal(job.Params, &params); err != nil {
		return "invalid params"
	}
	if params.UserID != job.UserID {
		return "params user does not match the job user"
	}
	if _, err := uuid.Parse(job.UserID); err != nil {
		return "invalid user"
	}
	return ""
}

// ensureJobs inserts the jobs that pending queue rows lack (a crash between
// commit and job insert, or a lost race with a completing job), so every tick
// restores correctness without relying on the in-process wake-up. It also
// starts the workshop takeover of accounts that are due.
func (r *leaseJobRunner) ensureJobs(ctx context.Context) {
	r.ensureJobsOf(ctx, database.JobTypeStreamRecompute, r.db.EnsureDerivedRecomputeJobs)
	r.ensureJobsOf(ctx, database.JobTypeCountingRefresh, r.db.EnsureCountingRefreshJobs)
	r.ensureJobsOf(ctx, database.JobTypeValueTransition, r.db.EnsureValueTransitionJobs)
	r.ensureJobsOf(ctx, database.JobTypeSegmentEffortZones, r.db.EnsureEffortZoneJobs)
	r.ensureJobsOf(ctx, database.JobTypeRecordingGroupSports, r.db.EnsureRecordingSportJobs)
	r.ensureJobsOf(ctx, database.JobTypeSportChanges, r.db.EnsureSportChangeJobs)
	r.ensureJobsOf(ctx, database.JobTypePrivacyTracks, r.db.EnsurePrivacyTrackJobs)
	r.ensureWorkshopTakeoverJobs(ctx)
}

// ensureJobsOf runs one sweep of ensureJobs and logs its outcome.
func (r *leaseJobRunner) ensureJobsOf(ctx context.Context, jobType string, ensure func(context.Context) (int, error)) {
	n, err := ensure(ctx)
	if err != nil && ctx.Err() == nil {
		slog.Warn("lease jobs: sweep failed", "job_type", jobType, "error", err)
	}
	if n > 0 {
		slog.Info("lease jobs: jobs started", "job_type", jobType, "count", n)
	}
}

// claimAll claims jobs while a slot is free and a job is claimable. While
// maxLong long jobs run it offers only the short types, so the last free
// slot goes to a short job; the longest-waiting-first order of
// ClaimLeaseJob applies within the offered types.
func (r *leaseJobRunner) claimAll(ctx context.Context) {
	for ctx.Err() == nil {
		select {
		case r.slots <- struct{}{}:
		default:
			return
		}
		types := leaseJobTypes()
		if int(r.long.Load()) >= r.maxLong {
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
		long := leaseJobCatalog[job.JobType].long
		if long {
			r.long.Add(1)
		}
		slog.Info("lease jobs: claimed", "job_id", job.ID, "job_type", job.JobType, "user_id", job.UserID, "worker", workerID, "cursor", job.Cursor, "claims", job.Claims)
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
	defer r.recoverLeaseJob(ctx, job, workerID)
	run := r.handlers[job.JobType]
	var params database.UserLeaseJobParams
	var asserted []string
	if r.db.Accounts.Enabled() && json.Unmarshal(job.Params, &params) == nil && params.UserID != "" {
		asserted = append(asserted, params.UserID)
	}
	work, err := database.JobOrigin(job.JobType).Bind(ctx, r.db.Accounts, job.UserID, asserted...)
	if err == nil && run != nil {
		err = run(work, r.h, job, workerID, leaseJobTTL)
	} else if err == nil {
		err = r.h.failUserLeaseJob(ctx, job, workerID, "unknown lease job type")
	}
	if dbaccount.Refused(err) {
		err = r.h.failUserLeaseJob(ctx, job, workerID, "invalid job identity")
	}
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

// recoverLeaseJob fails a job whose worker panicked outside an item (the
// workers recover each item themselves), like the other recovered
// background jobs, instead of letting the panic end the process. A short
// job fails silently: its queue rows stay, and the sweep starts the next
// job.
func (r *leaseJobRunner) recoverLeaseJob(ctx context.Context, job *database.LeaseJob, workerID string) {
	rec := recover()
	if rec == nil {
		return
	}
	slog.Error("lease jobs: worker panicked", "job_id", job.ID, "job_type", job.JobType, "user_id", job.UserID,
		"worker", workerID, "panic", rec, "stack", string(debug.Stack()))
	c := database.LeaseJobCompletion{Failed: true, Error: fmt.Sprintf("panic: %v", rec)}
	if !leaseJobCatalog[job.JobType].long {
		c.Notify = database.CompleteJobOptions{SuppressSuccessNotification: true, SuppressFailureNotification: true}
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := r.db.CompleteLeaseJob(cctx, job.ID, workerID, c); err != nil && !errors.Is(err, database.ErrLeaseLost) {
		slog.Warn("lease jobs: failing a panicked job failed", "job_id", job.ID, "error", err)
	}
}
