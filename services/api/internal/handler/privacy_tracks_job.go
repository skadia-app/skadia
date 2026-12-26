package handler

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
)

// A run rebuilds one account from the beginning. A newer request gets its
// own run, including when it arrives between the last write and completion.
func (h *Handler) runPrivacyTracksJob(ctx context.Context, job *database.LeaseJob, workerID string, ttl time.Duration) error {
	if problem := userLeaseJobProblem(job); problem != "" {
		return h.failUserLeaseJob(ctx, job, workerID, problem)
	}
	db := h.DB
	run := db.StartLeaseRun(ctx, job, workerID, ttl, func() database.LeaseState { return database.LeaseState{} })
	defer run.Close()
	at, exhausted, err := db.PrivacyTrackRequest(run.Ctx(), job.UserID)
	if err != nil {
		return run.SingleItemError(trackRefreshError{err}, silentLeaseJob)
	}
	completion := database.LeaseJobCompletion{Notify: silentLeaseJob}
	finish := func(failed bool) error {
		if failed {
			completion.Failed = true
			completion.Error = "track refresh failed"
		}
		if err := run.Complete(completion); err != nil {
			return err
		}
		h.restartQueuedLeaseJob(ctx, database.JobTypePrivacyTracks, job.UserID, 0, db.CountPrivacyTrackRefreshes, db.InsertPrivacyTrackJob)
		return nil
	}
	if at.IsZero() || exhausted {
		return finish(exhausted)
	}
	item := at.UTC().Format(time.RFC3339Nano)
	if previousTrackRequest(job, at, item) {
		// Reset the claim count before processing a different request.
		return run.Yield()
	}
	if job.Crashed() {
		err = errors.New(database.LeaseItemCrashedError())
	} else {
		if _, err = run.Begin(item); err != nil {
			return run.SingleItemError(trackRefreshError{err}, silentLeaseJob)
		}
		err = database.RecoverLeaseItem(job, item, func() error {
			return db.RecomputeAllTrackPublic(run.Ctx(), job.UserID)
		})
	}
	if run.Ctx().Err() != nil {
		return run.Stopped()
	}
	if database.IsTransientDBError(err) {
		return run.SingleItemError(trackRefreshError{err}, silentLeaseJob)
	}
	reason := importdiag.LogReason(err)
	if err != nil {
		slog.Warn("privacy track refresh failed", "job_id", job.ID, "reason", reason)
	}
	if err := db.FinishPrivacyTrackRefresh(run.Ctx(), job, workerID, at, reason); err != nil {
		return run.SingleItemError(trackRefreshError{err}, silentLeaseJob)
	}

	return finish(err != nil)
}

// A worker can die before recording its item. In that case the job start
// separates requests we can attribute the crash to from newer changes.
func previousTrackRequest(job *database.LeaseJob, at time.Time, item string) bool {
	if job.Item != "" {
		return job.Item != item
	}
	return job.Crashed() && at.After(job.StartedAt)
}

// Keep the cause for retry classification without exposing driver text.
type trackRefreshError struct{ cause error }

func (e trackRefreshError) Error() string { return importdiag.LogReason(e.cause) }
func (e trackRefreshError) Unwrap() error { return e.cause }
