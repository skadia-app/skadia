package handler

import (
	"context"
	"log/slog"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

type jobReporterDB interface {
	UpdateBackgroundJobPhase(ctx context.Context, jobID, phase string) error
	UpdateBackgroundJobTotal(ctx context.Context, jobID string, total int64) error
	UpdateBackgroundJobProgress(ctx context.Context, jobID string, current int64) error
	jobCompleter
}

// jobReporter implements osmregions.ProgressReporter by delegating to background_jobs.
type jobReporter struct {
	db     *database.DB
	ops    jobReporterDB // optional override for unit tests
	jobID  string
	failed bool
	// stop is the job's context. Once it has ended, a failure the pipeline
	// reports is a consequence of the stop: the row ends with the stop code
	// (shutdown, cancelled, interrupted) instead of the pipeline's message,
	// so that a cancel or an orderly shutdown is not reported as a failure.
	stop context.Context
}

// Map jobs borrow the map pool for progress and completion. The handler
// retains ownership of both pools.
func (h *Handler) mapJobReporter(ctx context.Context, jobID string) *jobReporter {
	db := &database.DB{Pool: h.DB.MapPool(), Accounts: h.DB.Accounts}
	return &jobReporter{db: db, jobID: jobID, stop: ctx}
}

// stopCode returns the stop code of the job's context, or "" while it runs.
func (r *jobReporter) stopCode() string {
	if r == nil || r.stop == nil {
		return ""
	}
	return legacyJobStopCode(r.stop)
}

func (r *jobReporter) reporterOps() jobReporterDB {
	if r.ops != nil {
		return r.ops
	}
	return r.db
}

func (r *jobReporter) SetPhase(phase string) {
	if err := r.reporterOps().UpdateBackgroundJobPhase(dbaccount.System(context.Background(), dbaccount.Jobs), r.jobID, phase); err != nil {
		slog.Warn("job reporter: failed to update phase", "error", err, "job_id", r.jobID)
	}
}

func (r *jobReporter) SetTotal(total int64) {
	_ = r.reporterOps().UpdateBackgroundJobTotal(dbaccount.System(context.Background(), dbaccount.Jobs), r.jobID, total)
}

func (r *jobReporter) SetProgress(current int64) {
	if err := r.reporterOps().UpdateBackgroundJobProgress(dbaccount.System(context.Background(), dbaccount.Jobs), r.jobID, current); err != nil {
		slog.Warn("job reporter: failed to update progress", "error", err, "job_id", r.jobID)
	}
}

func (r *jobReporter) Fail(errMsg string) {
	r.failed = true
	if code := r.stopCode(); code != "" {
		errMsg = code
	}
	r.end(true, errMsg)
}

func (r *jobReporter) Complete() {
	r.CompleteWithError("")
}

// CompleteWithError marks the job completed while optionally preserving a
// non-fatal warning/partial-failure message in background_jobs.error.
func (r *jobReporter) CompleteWithError(errMsg string) {
	r.end(false, errMsg)
}

// end ends the row of the job, see completeJob.
func (r *jobReporter) end(failed bool, errMsg string) {
	if err := completeJob(r.reporterOps(), completeJobPause, r.jobID, failed, errMsg, database.CompleteJobOptions{}); err != nil {
		slog.Error("job reporter: the job could not be ended", "job_id", r.jobID, "error", err)
	}
}

// failStoppedJob ends the row of a job whose context has ended with the stop
// code, unless the job's own code already ended it (the completion only
// matches a running row).
func failStoppedJob(ctx context.Context, r *jobReporter) {
	// The job already reported its failure; after the stop that report
	// carried the code.
	if r.failed {
		return
	}
	if code := legacyJobStopCode(ctx); code != "" {
		r.Fail(code)
	}
}
