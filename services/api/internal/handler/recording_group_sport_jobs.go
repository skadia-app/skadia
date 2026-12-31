package handler

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

// The membership itself is the durable queue. Commit one group at a time
// and let other accounts run between batches, even during a large restore.
func (h *Handler) runRecordingSportJob(ctx context.Context, job *database.LeaseJob, workerID string, ttl time.Duration) error {
	run, err := h.startUserLeaseRun(ctx, job, workerID, ttl)
	if run == nil {
		return err
	}
	defer run.Close()
	db := h.DB
	user := job.UserID
	budget := newLeaseShortRun()
	if job.Crashed() {
		if job.Item == "" {
			return run.Error(errors.New(database.LeaseItemCrashedError()), silentLeaseJob)
		}
		if err := db.DelayRecordingSportGroup(run.Ctx(), user, job.Item); err != nil && !errors.Is(err, database.ErrNotFound) {
			if database.IsRecordingGroupBusy(err) {
				return run.RetryLater(LeaseJobTick)
			}
			return run.Error(err, silentLeaseJob)
		}
		if err := run.Advance(); err != nil {
			return run.Error(err, silentLeaseJob)
		}
	}
	busy, err := h.compareRecordingSportBatch(run, job, budget)
	if err != nil {
		return run.Error(err, silentLeaseJob)
	}
	if err := run.Complete(database.LeaseJobCompletion{Notify: silentLeaseJob}); err != nil {
		return err
	}
	h.restartQueuedLeaseJob(ctx, database.JobTypeStreamRecompute, user, 0, db.CountDerivedRecompute, db.InsertStreamRecomputeJob)
	h.restartQueuedLeaseJob(ctx, database.JobTypeSportChanges, user, 0, db.CountSportChanges, db.InsertSportChangeJob)
	// Avoid claiming the same locked group in a tight loop. The next sweep
	// samples again, including groups that arrived during the last commit.
	if !busy {
		h.restartQueuedLeaseJob(ctx, database.JobTypeRecordingGroupSports, user, 0, db.CountRecordingSportGroups, db.InsertRecordingSportJob)
	}
	return nil
}

func (h *Handler) compareRecordingSportBatch(run *database.LeaseRun, job *database.LeaseJob, budget *leaseShortRun) (bool, error) {
	ids, err := h.DB.DueRecordingSportGroups(run.Ctx(), job.UserID, min(64, leaseShortRunItems))
	if err != nil {
		return false, err
	}
	busy := false
	for _, id := range ids {
		if budget.spent() {
			break
		}
		blocked, err := h.runRecordingSportGroup(run, job, id)
		if err != nil {
			return false, err
		}
		busy = busy || blocked
		budget.items++
	}
	return busy, nil
}

// A busy group or a failed delay should wait for the next sweep. Only a
// failure of the lease itself stops processing the rest of the batch.
func (h *Handler) runRecordingSportGroup(run *database.LeaseRun, job *database.LeaseJob, id string) (bool, error) {
	ctx := run.Ctx()
	if ctx.Err() != nil {
		return false, run.Stopped()
	}
	if _, err := run.Begin(id); err != nil {
		return false, err
	}
	err := database.RecoverLeaseItem(job, id, func() error {
		return h.DB.ReconcileRecordingSports(ctx, job.UserID, id)
	})
	if ctx.Err() != nil {
		return false, run.Stopped()
	}
	busy := database.IsRecordingGroupBusy(err)
	if err != nil && !busy && !errors.Is(err, database.ErrNotFound) {
		slog.Warn("recording sport comparison failed", "group_id", id, "error", err)
		retryErr := h.DB.DelayRecordingSportGroup(ctx, job.UserID, id)
		busy = retryErr != nil && !errors.Is(retryErr, database.ErrNotFound)
		if busy && !database.IsRecordingGroupBusy(retryErr) {
			slog.Warn("could not defer recording sport comparison", "group_id", id, "error", retryErr)
		}
	}
	if err := run.Advance(); err != nil {
		return false, err
	}
	return busy, nil
}
