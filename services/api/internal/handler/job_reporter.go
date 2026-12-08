package handler

import (
	"context"
	"math"
	"sync"
	"sync/atomic"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

type tileJobProgressUpdater interface {
	UpdateBackgroundJobTotal(ctx context.Context, jobID string, total int64) error
	UpdateBackgroundJobPhase(ctx context.Context, jobID, phase string) error
	UpdateBackgroundJobProgress(ctx context.Context, jobID string, current int64) error
}

// newTileBuildProgressCallback returns a RebuildTiles progress callback that
// resets progress_current and sets progress_total on discovery, updates phase
// for landmark preprocessing, and monotonically increments progress_current
// once per finished tile with serialized writes across concurrent workers.
func newTileBuildProgressCallback(updater tileJobProgressUpdater, jobID string) func(tileID uint32, step string, pct int) {
	var progressMu sync.Mutex
	var tilesBuilt atomic.Int64
	var countedTiles sync.Map // tileID -> true, prevents double-counting
	return func(tileID uint32, step string, pct int) {
		if step == "discovering" {
			progressMu.Lock()
			defer progressMu.Unlock()
			_ = updater.UpdateBackgroundJobProgress(context.Background(), jobID, 0)
			_ = updater.UpdateBackgroundJobTotal(context.Background(), jobID, int64(pct))
		} else if tileID == math.MaxUint32 {
			_ = updater.UpdateBackgroundJobPhase(context.Background(), jobID, step)
		} else if pct == 100 {
			if _, loaded := countedTiles.LoadOrStore(tileID, true); !loaded {
				progressMu.Lock()
				defer progressMu.Unlock()
				n := tilesBuilt.Add(1)
				_ = updater.UpdateBackgroundJobProgress(context.Background(), jobID, n)
			}
		}
	}
}

type jobReporterDB interface {
	UpdateBackgroundJobPhase(ctx context.Context, jobID, phase string) error
	UpdateBackgroundJobTotal(ctx context.Context, jobID string, total int64) error
	UpdateBackgroundJobProgress(ctx context.Context, jobID string, current int64) error
	CompleteBackgroundJob(ctx context.Context, jobID string, failed bool, errorText string) error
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
	_ = r.reporterOps().UpdateBackgroundJobPhase(context.Background(), r.jobID, phase)
}

func (r *jobReporter) SetTotal(total int64) {
	_ = r.reporterOps().UpdateBackgroundJobTotal(context.Background(), r.jobID, total)
}

func (r *jobReporter) SetProgress(current int64) {
	_ = r.reporterOps().UpdateBackgroundJobProgress(context.Background(), r.jobID, current)
}

func (r *jobReporter) Fail(errMsg string) {
	r.failed = true
	if code := r.stopCode(); code != "" {
		errMsg = code
	}
	dbCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = r.reporterOps().CompleteBackgroundJob(dbCtx, r.jobID, true, errMsg)
}

func (r *jobReporter) Complete() {
	r.CompleteWithError("")
}

// CompleteWithError marks the job completed while optionally preserving a
// non-fatal warning/partial-failure message in background_jobs.error.
func (r *jobReporter) CompleteWithError(errMsg string) {
	dbCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = r.reporterOps().CompleteBackgroundJob(dbCtx, r.jobID, false, errMsg)
}

// failStoppedJob ends the row of a job whose context has ended with the stop
// code, unless the job's own code already ended it (the completion only
// matches a running row).
func failStoppedJob(ctx context.Context, r *jobReporter) {
	if code := legacyJobStopCode(ctx); code != "" {
		r.Fail(code)
	}
}
