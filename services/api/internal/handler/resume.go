package handler

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/backfill"
	"github.com/skadia-app/skadia/services/api/internal/bestefforts"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

type legacyResumeDefinition struct {
	resume              func(*Handler, database.BackgroundJob)
	requiresBestEfforts bool
	// age returns how long the job has been working, for maxResumableJobAge;
	// ok is false when the row cannot be resumed. nil: since its start.
	age func(tasks.LegacyJob) (age time.Duration, ok bool)
	// here says whether this process may run the job (CanResumeJob); nil:
	// every process may.
	here func(*Handler, context.Context) error
}

// legacyResumeCatalog declares which legacy jobs can be resumed after a
// container restart, their required service and their resume function. Only
// fully idempotent jobs belong here.
var legacyResumeCatalog = map[string]legacyResumeDefinition{
	"segment_recompute":       {resume: (*Handler).resumeSegmentCounts},
	"recalc_best_efforts":     {resume: (*Handler).resumeBestEffortsRecalc, requiresBestEfforts: true},
	"recalc_best_efforts_all": {resume: (*Handler).resumeAllUsersBestEffortsRecalc, requiresBestEfforts: true},

	backfill.ActivityEnrichmentsJobType: {
		resume: (*Handler).resumeActivityBackfill, age: activityBackfillAge,
		here: func(h *Handler, ctx context.Context) error { return h.checkRoutingTiles(ctx, nil) },
	},
	backfill.ActivityCountriesJobType: {resume: (*Handler).resumeActivityBackfill, age: activityBackfillAge},
}

var segmentRecalculationWorker singleWorker

// singleWorker runs work at most once at a time in this process. A request
// made while the work is ending repeats it, so that no request is lost.
type singleWorker struct{ running, requested atomic.Bool }

// request passes the work to start in the background, unless it is already
// running, and reports whether it did.
func (w *singleWorker) request(start func(run func(ctx context.Context)), work func(ctx context.Context)) bool {
	w.requested.Store(true)
	if !w.running.CompareAndSwap(false, true) {
		return false
	}
	start(func(ctx context.Context) {
		for {
			func() {
				defer w.running.Store(false)
				w.requested.Store(false)
				work(ctx)
			}()
			if !w.requested.Load() || ctx.Err() != nil || !w.running.CompareAndSwap(false, true) {
				return
			}
		}
	})
	return true
}

// maxResumableJobAge is the maximum age of a job that can be resumed.
// Jobs older than this are considered truly stuck and will be marked as failed.
// Lease jobs (run_params set) are exempt: the stamp trigger leaves them
// without a worker, so the scheduler's reaper never takes them over or ends
// them. They may run for longer, possibly in another live process, and the
// lease runner (lease_jobs.go) claims them once their lease expires.
const maxResumableJobAge = 4 * time.Hour

// IsResumableJob reports whether an orphaned background job may be resumed:
// its type is resumable, it is not older than maxResumableJobAge, and this
// deployment can run it. The scheduler fails every other orphan as
// interrupted.
func (h *Handler) IsResumableJob(j tasks.LegacyJob) bool {
	definition, ok := legacyResumeCatalog[j.JobType]
	if !ok {
		return false
	}
	age := time.Since(j.StartedAt)
	if definition.age != nil {
		if age, ok = definition.age(j); !ok {
			return false
		}
	}
	if age > maxResumableJobAge {
		return false
	}
	return !definition.requiresBestEfforts || h.BestEfforts != nil
}

// CanResumeJob says whether this process may take over a job that
// IsResumableJob accepts. An error that wraps tasks.ErrNotThisWorker leaves the
// job for a process that computes the same results as the one that began it.
func (h *Handler) CanResumeJob(ctx context.Context, j tasks.LegacyJob) error {
	if here := legacyResumeCatalog[j.JobType].here; here != nil {
		return here(h, ctx)
	}
	return nil
}

// resumeLoadTimeout bounds loading a taken-over job (a variable for tests).
var resumeLoadTimeout = 10 * time.Second

// ResumeJob starts the resume function of a job the scheduler has taken
// over. The function runs through tasks.GoJob; the row is already owned by
// this process.
//
// When loading the row fails (for example a timeout under load), the row
// stays running: it is this worker's and nothing runs it, so the
// scheduler's heartbeat resumes it again after two heartbeats. That retry
// ends once IsResumableJob refuses the job for its age
// (maxResumableJobAge); the heartbeat then fails the row as interrupted.
// Only a row that is gone or of a type without resume function is failed
// here.
func (h *Handler) ResumeJob(j tasks.LegacyJob) {
	ctx, cancel := context.WithTimeout(dbaccount.System(context.Background(), dbaccount.Jobs), resumeLoadTimeout)
	job, err := h.DB.GetBackgroundJobByType(ctx, j.UserID, j.JobType, j.ID)
	cancel()
	if err != nil {
		slog.Warn("resume: loading taken-over job failed, retrying later", "job_id", j.ID, "job_type", j.JobType, "error", err)
		return
	}
	if job == nil {
		slog.Warn("resume: taken-over job is gone", "job_id", j.ID, "job_type", j.JobType)
		h.failUnresumableJob(j.ID)
		return
	}
	if job.Status != "running" {
		return
	}
	definition, ok := legacyResumeCatalog[job.JobType]
	if !ok {
		h.failUnresumableJob(job.ID)
		return
	}
	definition.resume(h, *job)
}

// failUnresumableJob ends a taken-over job that cannot be resumed the way the
// reaper ends an orphan: failed with error 'interrupted', without a
// notification.
func (h *Handler) failUnresumableJob(jobID string) {
	if err := h.endJob(jobID, true, tasks.CodeInterrupted, database.CompleteJobOptions{
		SuppressFailureNotification: true,
	}); err != nil {
		slog.Warn("resume: fail unresumable job", "job_id", jobID, "error", err)
	}
}

// finishResumedJob ends the row of a resume function whose work returned.
// When the process is stopping or lost the row, the row stays running so
// that the reaper hands it to a live worker; otherwise it is completed, as
// failed with the stop code when ctx was cancelled.
func (h *Handler) finishResumedJob(ctx context.Context, jobID string, workErr error) {
	if keepRowForHandOver(ctx) {
		slog.Info("resume: job stopped, left for the next worker", "job_id", jobID, "reason", legacyJobStopCode(ctx))
		return
	}
	failed := workErr != nil || ctx.Err() != nil
	errText := ""
	if failed {
		errText = legacyJobErrorText(ctx, workErr)
	}
	if err := h.endJob(jobID, failed, errText, database.CompleteJobOptions{}); err != nil {
		slog.Warn("resume: complete job failed", "job_id", jobID, "error", err)
	}
}

// segmentRecalculationInterval is how often every server process looks for
// segment recalculations left behind.
const segmentRecalculationInterval = time.Minute

// RunSegmentRecalculations starts the worker of segment recalculation runs now
// and at every interval until ctx ends. That way, runs go on after a process has
// died or the database was unavailable, without waiting for a new request. The
// runs keep their own claims, so this is safe on every instance.
//
// Interrupted background_jobs rows are handled by the scheduler's reaper, which
// resumes them through IsResumableJob and ResumeJob.
func (h *Handler) RunSegmentRecalculations(ctx context.Context) {
	h.runSegmentRecalculations(ctx, segmentRecalculationInterval)
}

func (h *Handler) runSegmentRecalculations(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		h.startSegmentRecalculationRuns("interval")
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (h *Handler) startSegmentRecalculationRuns(reason string) {
	jobID := "segment-recalculation-runs-" + uuid.NewString()
	started := segmentRecalculationWorker.request(func(run func(ctx context.Context)) {
		shutdown.Go(jobID, run)
	}, h.processSegmentRecalculationRuns)
	if !started {
		slog.Debug("segment recalculation worker already running", "reason", reason)
		return
	}
	slog.Debug("segment recalculation worker started", "job_id", jobID, "reason", reason)
}

// segmentRecalculationRetryPause is the pause of a worker while the activities
// left are locked by others.
const segmentRecalculationRetryPause = time.Second

func (h *Handler) processSegmentRecalculationRuns(ctx context.Context) {
	ctx = dbaccount.System(ctx, dbaccount.Jobs)
	var lookedForAbandoned time.Time
	for ctx.Err() == nil {
		// A worker can be busy for hours.
		if time.Since(lookedForAbandoned) >= segmentRecalculationInterval {
			h.finishAbandonedSegmentRecalculations(ctx)
			lookedForAbandoned = time.Now()
		}
		empty, err := h.DB.ClaimEmptySegmentRecalculation(ctx, h.DB.WorkerID())
		if err != nil {
			slog.Warn("resume: claim empty segment recalculation failed", "error", err)
			return
		}
		if empty != nil {
			h.finishSegmentRecalculation(ctx, *empty)
			continue
		}
		claim, err := h.DB.ClaimNextSegmentRecalculationActivity(ctx, h.DB.WorkerID(), 5*time.Minute)
		if err != nil {
			slog.Warn("resume: claim segment recalculation activity failed", "error", err)
			return
		}
		if claim != nil {
			h.processSegmentRecalculationActivity(ctx, *claim)
		} else if !h.waitForLockedSegmentRecalculation(ctx) {
			return
		}
	}
}

// waitForLockedSegmentRecalculation pauses if another process has locked what is
// left. It may be stopped before it gets to it. Without anything left, it
// returns false.
func (h *Handler) waitForLockedSegmentRecalculation(ctx context.Context) bool {
	waiting, err := h.DB.SegmentRecalculationActivityWaiting(ctx)
	if err != nil {
		slog.Warn("resume: look for waiting segment recalculation activities failed", "error", err)
	}
	if !waiting {
		return false
	}
	select {
	case <-ctx.Done():
	case <-time.After(segmentRecalculationRetryPause):
	}
	return true
}

var errSegmentRecalculationAttempts = errors.New("earlier attempts did not come to an end")

func (h *Handler) processSegmentRecalculationActivity(ctx context.Context, claim database.SegmentRecalculationActivityClaim) {
	err := errSegmentRecalculationAttempts
	if !claim.GiveUp {
		err = h.recomputeSegmentEffortsForActivityInRun(ctx, claim)
	}
	if err != nil {
		h.endFailedSegmentRecalculation(ctx, claim, err)
		if ctx.Err() != nil {
			return
		}
	}
	h.refreshOrFinishSegmentRecalculation(ctx, claim)
}

func segmentComparison(ctx context.Context) context.Context {
	return dbaccount.System(ctx, database.JobOrigin("segment_recalculation").Purpose)
}

// endingContext is for a short statement that ends a piece of work. It still
// runs while the process is stopping, so that no other worker has to wait for
// the claim to expire.
func endingContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
}

// refreshOrFinishSegmentRecalculation finishes the run of a processed activity if
// it was the last one. Before that, it refreshes the counts and observations of
// the segment now and then, not after every activity.
func (h *Handler) refreshOrFinishSegmentRecalculation(ctx context.Context, claim database.SegmentRecalculationActivityClaim) {
	claimCtx, cancelClaim := endingContext(ctx)
	defer cancelClaim()
	finish, err := h.DB.ClaimProcessedSegmentRecalculation(claimCtx, claim.RunID, h.DB.WorkerID())
	if err != nil {
		slog.Warn("segment recalculation run: read progress failed", "run_id", claim.RunID, "error", err)
		return
	}
	if finish != nil {
		h.finishSegmentRecalculation(ctx, *finish)
		return
	}
	if ctx.Err() != nil {
		return // the next worker goes on with the run
	}
	due, err := h.DB.SegmentRecalculationRefreshDue(ctx, claim.RunID)
	if err != nil {
		slog.Warn("segment recalculation run: read progress failed", "run_id", claim.RunID, "error", err)
	}
	if !due {
		return
	}
	refreshCtx, cancel := context.WithTimeout(ctx, database.SegmentRecalculationFinishTimeout)
	defer cancel()
	if err := h.DB.RefreshSegmentResultsFully(refreshCtx, claim.SegmentID); err != nil {
		slog.Warn("segment recalculation run: refresh of the segment failed", "segment_id", claim.SegmentID, "error", err)
	}
}

// finishAbandonedSegmentRecalculations finishes the runs without open activities
// that no worker is finishing. After a failure, the others wait for the next
// interval: a run that cannot be finished must not hold up the activities.
func (h *Handler) finishAbandonedSegmentRecalculations(ctx context.Context) {
	for ctx.Err() == nil {
		finish, err := h.DB.ClaimAbandonedSegmentRecalculation(ctx, h.DB.WorkerID())
		if err != nil {
			slog.Warn("resume: look for unfinished segment recalculations failed", "error", err)
			return
		}
		if finish == nil || !h.finishSegmentRecalculation(ctx, *finish) {
			return
		}
	}
}

// finishSegmentRecalculation refreshes the counts and observations of the segment
// of a claimed run and then ends the run. If that fails or the process is
// stopping, the run stays unfinished for another try, unless it is to be given
// up. It reports whether the segment was refreshed.
func (h *Handler) finishSegmentRecalculation(ctx context.Context, finish database.SegmentRecalculationFinish) bool {
	refreshCtx, cancel := context.WithTimeout(ctx, database.SegmentRecalculationFinishTimeout)
	defer cancel()
	refreshErr := h.DB.RefreshSegmentResultsFully(refreshCtx, finish.SegmentID)
	if refreshErr != nil {
		giveUp := finish.GiveUp && ctx.Err() == nil
		slog.Warn("segment recalculation run: refresh of the segment failed",
			"run_id", finish.RunID, "segment_id", finish.SegmentID, "given_up", giveUp, "error", refreshErr)
		if !giveUp {
			return false
		}
	}
	endCtx, cancelEnd := endingContext(ctx)
	defer cancelEnd()
	if err := h.DB.FinishSegmentRecalculation(endCtx, finish.RunID, refreshErr != nil); err != nil {
		slog.Warn("segment recalculation run: end failed", "run_id", finish.RunID, "error", err)
	}
	return refreshErr == nil
}

// endFailedSegmentRecalculation ends a claimed activity that was not
// recalculated. When the process is stopping, the next worker takes it over.
func (h *Handler) endFailedSegmentRecalculation(ctx context.Context, claim database.SegmentRecalculationActivityClaim, cause error) {
	var action string
	var err error
	if ctx.Err() != nil {
		releaseCtx, cancel := endingContext(ctx)
		defer cancel()
		action, err = "release", h.DB.ReleaseSegmentRecalculationActivity(releaseCtx, claim)
	} else {
		slog.Warn("resume: segment recalculation activity failed",
			"run_id", claim.RunID,
			"segment_id", claim.SegmentID,
			"activity_id", claim.ActivityID,
			"error", cause)
		// What held up the recalculation may still hold the activity.
		failCtx, cancel := context.WithTimeout(ctx, segmentEffortTimeout)
		defer cancel()
		action, err = "mark failed", h.DB.FailSegmentRecalculationActivity(segmentComparison(failCtx), claim)
	}
	if err != nil {
		slog.Warn("resume: end segment recalculation activity failed", "action", action, "run_id", claim.RunID, "error", err)
	}
}

func (h *Handler) deploymentProfile() string {
	if h != nil && h.Config != nil && h.Config.DeploymentProfile != "" {
		return h.Config.DeploymentProfile
	}
	return "full"
}

func bestEffortsCheckpointFromJob(job database.BackgroundJob) allUsersBestEffortsCheckpoint {
	var checkpoint allUsersBestEffortsCheckpoint
	if len(job.Metadata) == 0 {
		return checkpoint
	}
	if err := json.Unmarshal(job.Metadata, &checkpoint); err != nil {
		slog.Warn("resume: best-efforts checkpoint metadata invalid", "job_id", job.ID, "error", err)
	}
	return checkpoint
}

// jobContext uses the same source on the initial run and on takeover.
// An empty id means there is no background_jobs row to end on refusal.
func (h *Handler) jobContext(parent context.Context, id, kind, owner string) (context.Context, bool) {
	ctx, err := database.JobOrigin(kind).Bind(parent, h.DB.Accounts, owner)
	if err != nil && id != "" {
		h.failUnresumableJob(id)
	}
	return ctx, err == nil
}

// detachedJob keeps the caller's identity and restrictions, but leaves the
// run independent of the request and of shutdown registration.
func (h *Handler) detachedJob(parent context.Context, id, kind, owner string) (context.Context, bool) {
	work, ok := h.jobContext(parent, id, kind, owner)
	return dbaccount.Detach(work), ok
}

func (h *Handler) goDetachedJob(parent context.Context, id, kind, owner string, run func(context.Context)) {
	if ctx, ok := h.detachedJob(parent, id, kind, owner); ok {
		dbaccount.Go(ctx, run)
	}
}

func (h *Handler) goLegacyJob(parent context.Context, id, kind, owner string, run func(context.Context)) {
	if work, ok := h.jobContext(parent, id, kind, owner); ok {
		tasks.GoJobContext(work, id, run)
	}
}

func (h *Handler) goLocalJob(parent context.Context, name, id, kind, owner string, run func(context.Context)) {
	if work, ok := h.jobContext(parent, id, kind, owner); ok {
		dbaccount.GoManaged(work, name, run)
	}
}

func (h *Handler) resumeBestEffortsRecalc(job database.BackgroundJob) {
	if h.BestEfforts == nil {
		h.failUnresumableJob(job.ID)
		return
	}
	checkpoint := bestEffortsCheckpointFromJob(job)
	h.goLegacyJob(context.Background(), job.ID, job.JobType, job.UserID, func(ctx context.Context) {
		err := h.BestEfforts.RecalcAllFromCheckpoint(ctx, job.UserID, checkpoint.LastActivityID, func(ctx context.Context, progress bestefforts.RecalcProgress) {
			_ = h.DB.UpdateBackgroundJobProgress(ctx, job.ID, int64(progress.Done))
			if progress.Total > 0 {
				_ = h.DB.UpdateBackgroundJobTotal(ctx, job.ID, int64(progress.Total))
			}
			updateAllUsersBestEffortsCheckpoint(ctx, h.DB, job.ID, allUsersBestEffortsCheckpoint{
				LastUserID:     job.UserID,
				LastActivityID: progress.LastProcessedActivityID,
				UserDone:       progress.Done,
				UserTotal:      progress.Total,
				TotalUsers:     1,
			})
		})
		if err != nil && ctx.Err() == nil {
			slog.Error("resume: best-efforts recalc failed", "job_id", job.ID, "user_id", job.UserID, "error", err)
		}
		h.finishResumedJob(ctx, job.ID, err)
	})
}

func (h *Handler) resumeAllUsersBestEffortsRecalc(job database.BackgroundJob) {
	if h.BestEfforts == nil {
		h.failUnresumableJob(job.ID)
		return
	}
	checkpoint := bestEffortsCheckpointFromJob(job)
	h.goLegacyJob(context.Background(), job.ID, job.JobType, job.UserID, func(ctx context.Context) {
		runAllUsersBestEffortsRecalcFromCheckpoint(ctx, h.DB, h.BestEfforts, job.ID, checkpoint)
	})
}

// resumeSegmentCounts restarts the refresh of the counts of a segment that became
// private. Older rows of the same type stood for matching all activities
// again; recalculation runs do that now, so such a row ends as interrupted.
func (h *Handler) resumeSegmentCounts(job database.BackgroundJob) {
	if job.EntityID == nil || *job.EntityID == "" || segmentRecomputeKind(job.Metadata) != segmentRecomputeEffortRanks {
		slog.Warn("resume: segment_recompute job is no refresh of counts", "job_id", job.ID)
		h.failUnresumableJob(job.ID)
		return
	}
	segmentID := *job.EntityID
	slog.Info("resume: restarting refresh of segment counts", "job_id", job.ID, "segment_id", segmentID)
	h.goLegacyJob(context.Background(), job.ID, job.JobType, job.UserID, func(ctx context.Context) {
		h.runSegmentToPrivateRecompute(ctx, job.ID, segmentID)
	})
}

// segmentRecomputeKind returns what a segment_recompute row recomputes
// (metadata segmentRecomputeKindKey); "" for the older full re-match.
func segmentRecomputeKind(metadata []byte) string {
	if len(metadata) == 0 {
		return ""
	}
	var m map[string]any
	if err := json.Unmarshal(metadata, &m); err != nil {
		return ""
	}
	kind, _ := m[segmentRecomputeKindKey].(string)
	return kind
}
