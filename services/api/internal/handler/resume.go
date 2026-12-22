package handler

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/bestefforts"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// resumableJobTypes defines which job types can be automatically resumed after
// a container restart. Only fully idempotent jobs belong here — the resume
// logic deletes prior results and re-runs from scratch.
var resumableJobTypes = map[string]bool{
	"segment_recompute":       true,
	"segment_publish":         true,
	"recalc_best_efforts":     true,
	"recalc_best_efforts_all": true,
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

// ResumeInterruptedJobs restarts the worker of segment recalculation runs
// that a previous process left unfinished. The runs keep their own lease
// (segment_recalculation_runs.claimed_by), so calling it on every instance at
// startup is safe. Interrupted background_jobs rows are handled by the
// scheduler's reaper, which resumes them through IsResumableJob and ResumeJob.
func (h *Handler) ResumeInterruptedJobs(ctx context.Context) {
	h.resumeSegmentRecalculationRuns(ctx)
}

// IsResumableJob reports whether an orphaned background job may be resumed:
// its type is resumable, it is not older than maxResumableJobAge, and this
// deployment can run it. The scheduler fails every other orphan as
// interrupted.
func (h *Handler) IsResumableJob(j tasks.LegacyJob) bool {
	if !resumableJobTypes[j.JobType] {
		return false
	}
	if time.Since(j.StartedAt) > maxResumableJobAge {
		return false
	}
	if !h.resumeJobAllowedByCapabilities(j.JobType) {
		return false
	}
	switch j.JobType {
	case "recalc_best_efforts", "recalc_best_efforts_all":
		return h.BestEfforts != nil
	}
	return true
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
	ctx, cancel := context.WithTimeout(context.Background(), resumeLoadTimeout)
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
	switch job.JobType {
	case "segment_recompute":
		h.resumeSegmentRecompute(*job)
	case "segment_publish":
		h.resumeSegmentPublish(*job)
	case "recalc_best_efforts":
		h.resumeBestEffortsRecalc(*job)
	case "recalc_best_efforts_all":
		h.resumeAllUsersBestEffortsRecalc(*job)
	default:
		h.failUnresumableJob(job.ID)
	}
}

// failUnresumableJob ends a taken-over job that cannot be resumed the way the
// reaper ends an orphan: failed with error 'interrupted', without a
// notification.
func (h *Handler) failUnresumableJob(jobID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = h.DB.CompleteBackgroundJobWithOptions(ctx, jobID, true, tasks.CodeInterrupted, database.CompleteJobOptions{
		SuppressFailureNotification: true,
	})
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
	if err := h.DB.CompleteBackgroundJob(context.Background(), jobID, failed, errText); err != nil {
		slog.Warn("resume: complete job failed", "job_id", jobID, "error", err)
	}
}

func (h *Handler) resumeSegmentRecalculationRuns(ctx context.Context) {
	h.startSegmentRecalculationRuns("segment-recalculation-resume")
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

func (h *Handler) processSegmentRecalculationRuns(ctx context.Context) {
	workerID := "api-segment-recalculation"
	for {
		claim, err := h.DB.ClaimNextSegmentRecalculationActivity(ctx, workerID, 5*time.Minute)
		if err != nil {
			slog.Warn("resume: claim segment recalculation activity failed", "error", err)
			return
		}
		if claim == nil {
			return
		}
		err = h.recomputeSegmentEffortsForActivityInRun(ctx, *claim)
		if err != nil {
			h.endFailedSegmentRecalculation(ctx, *claim, err)
		}
		switch {
		case errors.Is(err, database.ErrSegmentRecalculationObsolete):
			continue
		case err != nil && ctx.Err() != nil:
			return
		}
		h.refreshRecalculatedSegment(ctx, *claim)
	}
}

// endFailedSegmentRecalculation records why a claimed activity was not
// recalculated: a newer run replaced this one, the process is stopping and the
// next worker takes over, or the recalculation failed.
func (h *Handler) endFailedSegmentRecalculation(ctx context.Context, claim database.SegmentRecalculationActivityClaim, cause error) {
	var action string
	var err error
	switch {
	case errors.Is(cause, database.ErrSegmentRecalculationObsolete):
		action, err = "skip obsolete", h.DB.SkipObsoleteSegmentRecalculationActivity(ctx, claim)
	case ctx.Err() != nil:
		releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		action, err = "release", h.DB.ReleaseSegmentRecalculationActivity(releaseCtx, claim)
	default:
		slog.Warn("resume: segment recalculation activity failed",
			"run_id", claim.RunID,
			"segment_id", claim.SegmentID,
			"activity_id", claim.ActivityID,
			"error_code", "activity_failed")
		action, err = "mark failed", h.DB.FailSegmentRecalculationActivity(ctx, claim, cause.Error())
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

func (h *Handler) resumeJobAllowedByCapabilities(jobType string) bool {
	if h.deploymentProfile() != "core" {
		return true
	}
	switch jobType {
	case "segment_recompute", "segment_publish":
		return false
	default:
		return true
	}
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

func (h *Handler) resumeBestEffortsRecalc(job database.BackgroundJob) {
	if h.BestEfforts == nil {
		h.failUnresumableJob(job.ID)
		return
	}
	checkpoint := bestEffortsCheckpointFromJob(job)
	tasks.GoJob(job.ID, func(ctx context.Context) {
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
	tasks.GoJob(job.ID, func(ctx context.Context) {
		runAllUsersBestEffortsRecalcFromCheckpoint(ctx, h.DB, h.BestEfforts, job.ID, checkpoint)
	})
}

// resumeSegmentPublish restarts a segment_publish job from scratch after an interrupted API restart.
// The segment is already public at this point; we re-delete all efforts and rematch all users' activities.
func (h *Handler) resumeSegmentPublish(job database.BackgroundJob) {
	segmentID := ""
	if job.EntityID != nil {
		segmentID = *job.EntityID
	}
	if segmentID == "" {
		slog.Warn("resume: segment_publish job has no entity_id", "job_id", job.ID)
		h.failUnresumableJob(job.ID)
		return
	}

	slog.Info("resume: restarting segment publish recompute",
		"job_id", job.ID, "segment_id", segmentID)

	tasks.GoJob(job.ID, func(ctx context.Context) {
		ids, err := h.DB.ListAllActivityIDsForSegmentRecompute(ctx, segmentID)
		if err != nil {
			slog.Error("resume segment_publish: list activities failed", "job_id", job.ID, "error", err)
			h.finishResumedJob(ctx, job.ID, err)
			return
		}

		if err := h.DB.ResetBackgroundJobProgress(ctx, job.ID, int64(len(ids))); err != nil {
			slog.Warn("resume segment_publish: reset progress failed", "job_id", job.ID, "error", err)
		}

		for i, actID := range ids {
			if ctx.Err() != nil {
				break
			}
			act, err := h.DB.GetActivity(ctx, actID)
			if err != nil || act == nil {
				continue
			}
			if err := h.recomputeSegmentEffortsForActivity(ctx, segmentID, actID, act.UserID); err != nil {
				slog.Warn("resume segment_publish: activity match failed",
					"segment_id", segmentID,
					"activity_id", actID,
					"error", err)
			}
			if i%10 == 0 || i == len(ids)-1 {
				if err := h.DB.UpdateBackgroundJobProgress(ctx, job.ID, int64(i+1)); err != nil {
					slog.Warn("resume segment_publish: progress update failed", "job_id", job.ID, "error", err)
				}
			}
		}
		if ctx.Err() != nil {
			h.finishResumedJob(ctx, job.ID, nil)
			return
		}
		slog.Info("resume segment_publish: recompute done", "job_id", job.ID, "segment_id", segmentID)

		if err := h.DB.UpdateSegmentEffortRanks(ctx, segmentID); err != nil {
			slog.Warn("resume segment_publish: final rank update failed", "segment_id", segmentID, "error", err)
		}

		h.finishResumedJob(ctx, job.ID, nil)
	})
}

// resumeSegmentRecompute restarts a segment recompute job from scratch.
// The matching is idempotent for the activity set selected for recompute.
func (h *Handler) resumeSegmentRecompute(job database.BackgroundJob) {
	segmentID := ""
	if job.EntityID != nil {
		segmentID = *job.EntityID
	}
	if segmentID == "" {
		slog.Warn("resume: segment_recompute job has no entity_id", "job_id", job.ID)
		h.failUnresumableJob(job.ID)
		return
	}

	// A rank refresh (public→private switch) resumes as what it was, not as
	// a re-match of all the user's activities on the segment.
	if segmentRecomputeKind(job.Metadata) == segmentRecomputeEffortRanks {
		slog.Info("resume: restarting segment rank refresh", "job_id", job.ID, "segment_id", segmentID)
		tasks.GoJob(job.ID, func(ctx context.Context) {
			h.runSegmentToPrivateRecompute(ctx, job.ID, segmentID)
		})
		return
	}

	slog.Info("resume: restarting segment recompute",
		"job_id", job.ID, "segment_id", segmentID, "user_id", job.UserID)

	tasks.GoJob(job.ID, func(ctx context.Context) {
		// List activity IDs and reset progress.
		ids, err := h.DB.ListActivityIDsForSegmentRecompute(ctx, job.UserID, segmentID)
		if err != nil {
			slog.Error("resume: list activities failed", "job_id", job.ID, "error", err)
			h.finishResumedJob(ctx, job.ID, err)
			return
		}

		if err := h.DB.ResetBackgroundJobProgress(ctx, job.ID, int64(len(ids))); err != nil {
			slog.Warn("resume: reset progress failed", "job_id", job.ID, "error", err)
		}

		for i, actID := range ids {
			if ctx.Err() != nil {
				break
			}
			if err := h.recomputeSegmentEffortsForActivity(ctx, segmentID, actID, job.UserID); err != nil {
				slog.Warn("resume: activity match failed",
					"segment_id", segmentID,
					"activity_id", actID,
					"error", err)
			}

			if i%10 == 0 || i == len(ids)-1 {
				if err := h.DB.UpdateBackgroundJobProgress(ctx, job.ID, int64(i+1)); err != nil {
					slog.Warn("resume: update progress failed", "job_id", job.ID, "error", err)
				}
			}
		}
		if ctx.Err() != nil {
			h.finishResumedJob(ctx, job.ID, nil)
			return
		}
		slog.Info("resume: segment recompute done", "job_id", job.ID, "segment_id", segmentID)

		if err := h.DB.UpdateSegmentEffortRanks(ctx, segmentID); err != nil {
			slog.Warn("resume: final rank update failed", "segment_id", segmentID, "error", err)
		}

		h.finishResumedJob(ctx, job.ID, nil)
	})
}

// segmentRecomputeKind returns what a segment_recompute row recomputes
// (metadata segmentRecomputeKindKey); "" for the full re-match.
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
