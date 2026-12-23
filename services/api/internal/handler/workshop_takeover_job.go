package handler

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

// workshopTakeoverSweepLimit bounds the takeover jobs one sweep starts; the
// next tick continues with the remaining accounts.
const workshopTakeoverSweepLimit = 50

// workshopAutoTakeover reports whether the background job may switch
// accounts to the dated workshop history. Only an explicit "true" enables
// it.
func (h *Handler) workshopAutoTakeover() bool {
	return h.Settings.Get(settings.WorkshopAutoTakeoverKey).Value == "true"
}

// runWorkshopTakeoverJob switches one account to the dated workshop
// history (database.RunWorkshopTakeover). The outcome is kept in
// workshop_takeover_checks, so the job completes without a notification;
// a transient failure is retried by the sweep after its backoff.
func (h *Handler) runWorkshopTakeoverJob(ctx context.Context, job *database.LeaseJob, workerID string, ttl time.Duration) error {
	db := h.DB
	fail := func(msg string) error { return h.failUserLeaseJob(ctx, job, workerID, msg) }
	if problem := userLeaseJobProblem(job); problem != "" {
		return fail(problem)
	}
	if job.Crashed() {
		msg := database.LeaseItemCrashedError()
		if err := db.RecordWorkshopTakeoverFailure(context.WithoutCancel(ctx), job.UserID, errors.New(msg)); err != nil {
			slog.Error("workshop_takeover job: storing the outcome failed", "job_id", job.ID, "user_id", job.UserID, "error", err)
		}
		return fail(msg)
	}

	var result database.WorkshopTakeoverResult
	run := db.StartLeaseRun(ctx, job, workerID, ttl, func() database.LeaseState {
		b, _ := json.Marshal(result)
		return database.LeaseState{Metadata: b}
	})
	defer run.Close()
	if _, err := run.Begin("account"); err != nil {
		return run.Error(err, silentLeaseJob)
	}
	var out database.WorkshopTakeoverResult
	var runErr error
	if perr := database.RecoverLeaseItem(job, "account", func() error {
		out, runErr = db.RunWorkshopTakeover(run.Ctx(), job.UserID, database.WorkshopTakeoverOptions{Enabled: h.workshopAutoTakeover})
		return nil
	}); perr != nil {
		runErr = perr
		if err := db.RecordWorkshopTakeoverFailure(context.WithoutCancel(ctx), job.UserID, perr); err != nil {
			slog.Error("workshop_takeover job: storing the outcome failed", "job_id", job.ID, "user_id", job.UserID, "error", err)
		}
	}
	if run.Ctx().Err() != nil {
		return run.Stopped()
	}
	run.Lock()
	result = out
	run.Unlock()
	meta, _ := json.Marshal(out)
	completion := database.LeaseJobCompletion{Metadata: meta, Notify: silentLeaseJob}
	if runErr != nil {
		level := slog.LevelWarn
		if out.Outcome == database.WorkshopTakeoverFailed || errors.Is(runErr, database.ErrLeaseItemPanicked) {
			level = slog.LevelError
		}
		slog.Log(ctx, level, "workshop_takeover job: attempt failed", "job_id", job.ID, "user_id", job.UserID,
			"outcome", out.Outcome, "reason", out.Reason, "error", runErr)
		completion.Failed = true
		completion.Error = "workshop takeover failed"
	} else if out.Outcome != "" && out.Outcome != database.WorkshopTakeoverActivated {
		slog.Info("workshop_takeover job: account stays on the legacy data",
			"job_id", job.ID, "user_id", job.UserID, "outcome", out.Outcome, "reason", out.Reason)
	}
	return run.Complete(completion)
}

// ensureWorkshopTakeoverJobs starts takeover jobs for due accounts while
// the automatic takeover is on.
func (r *leaseJobRunner) ensureWorkshopTakeoverJobs(ctx context.Context) {
	if !r.h.workshopAutoTakeover() {
		return
	}
	r.ensureJobsOf(ctx, database.JobTypeWorkshopTakeover, func(ctx context.Context) (int, error) {
		return r.db.EnsureWorkshopTakeoverJobs(ctx, workshopTakeoverSweepLimit)
	})
}
