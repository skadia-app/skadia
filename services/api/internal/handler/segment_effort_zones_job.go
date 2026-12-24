package handler

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

// segmentEffortZonesBatch is the number of queued checks a job reads at once.
const segmentEffortZonesBatch = 50

// runSegmentEffortZonesJob checks the queued segments of a user against the
// privacy zones (database.RunEffortZoneCheck), one segment after the other. A
// failed one waits for the next run and does not stop the others. The run is
// bounded like that of every short job (leaseShortRun).
func (h *Handler) runSegmentEffortZonesJob(ctx context.Context, job *database.LeaseJob, workerID string, ttl time.Duration) error {
	if problem := userLeaseJobProblem(job); problem != "" {
		return h.failUserLeaseJob(ctx, job, workerID, problem)
	}
	if job.Crashed() && job.Item == "" {
		return h.failUserLeaseJob(ctx, job, workerID, database.LeaseItemCrashedError())
	}
	zones := &effortZonesRun{db: h.DB, job: job, progress: job.ProgressCurrent}
	zones.run = h.DB.StartLeaseRun(ctx, job, workerID, ttl, func() database.LeaseState {
		return database.LeaseState{Progress: zones.progress}
	})
	defer zones.run.Close()
	spent, err := zones.drain()
	if err != nil {
		return zones.run.Error(err, silentLeaseJob)
	}
	if spent {
		return zones.run.Yield()
	}
	if err := zones.run.Complete(database.LeaseJobCompletion{Notify: silentLeaseJob}); err != nil {
		return err
	}
	h.restartQueuedLeaseJob(ctx, database.JobTypeSegmentEffortZones, job.UserID, len(zones.failed),
		h.DB.CountEffortZoneChecks, h.DB.InsertEffortZoneJob)
	return nil
}

// effortZonesRun is one run of the job.
type effortZonesRun struct {
	db  *database.DB
	run *database.LeaseRun
	job *database.LeaseJob
	// progress is the number of segments done so far; guarded by run.
	progress int64
	// failed are the segments that failed in this run.
	failed []string
}

// drain works through the queue until it is empty or the budget of the run is
// spent. It returns an error only if the job cannot go on.
func (z *effortZonesRun) drain() (spent bool, err error) {
	if z.job.Crashed() {
		if err := z.giveUpCrashed(); err != nil {
			return false, err
		}
	}
	budget := newLeaseShortRun()
	for !budget.spent() {
		checks, err := z.db.ClaimEffortZoneChecks(z.run.Ctx(), z.job.UserID, segmentEffortZonesBatch, z.failed)
		if err != nil || len(checks) == 0 {
			return false, err
		}
		for _, check := range checks {
			if err := z.check(check); err != nil {
				return false, err
			}
			if budget.items++; budget.spent() {
				break
			}
		}
	}
	return true, nil
}

// giveUpCrashed drops the check on which the workers' process kept dying.
func (z *effortZonesRun) giveUpCrashed() error {
	check, err := z.db.GetEffortZoneCheck(z.run.Ctx(), z.job.UserID, z.job.Item)
	if err != nil {
		return err
	}
	if check != nil {
		if err := z.db.GiveUpEffortZoneCheck(z.run.Ctx(), *check, errors.New(database.LeaseItemCrashedError())); err != nil {
			return err
		}
	}
	return z.advance()
}

func (z *effortZonesRun) check(check database.EffortZoneCheck) error {
	if _, err := z.run.Begin(check.SegmentID); err != nil {
		return err
	}
	err := database.RecoverLeaseItem(z.job, check.SegmentID, func() error { return z.db.RunEffortZoneCheck(z.run.Ctx(), check) })
	if z.run.Ctx().Err() != nil {
		return z.run.Ctx().Err()
	}
	if err != nil {
		slog.Warn("segment_effort_zones job: segment failed",
			"job_id", z.job.ID, "user_id", z.job.UserID, "segment_id", check.SegmentID, "error", err)
		z.failed = append(z.failed, check.SegmentID)
		if err := z.db.FailEffortZoneCheck(z.run.Ctx(), check, err); err != nil {
			return err
		}
	}
	return z.advance()
}

func (z *effortZonesRun) advance() error {
	z.run.Lock()
	z.progress++
	z.run.Unlock()
	return z.run.Advance()
}
