package tasks

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

// localJob is one entry of the local job set: a job this process can cancel.
type localJob struct {
	id        string
	engineRun bool
	cancel    context.CancelCauseFunc

	mu         sync.Mutex
	unitLabel  string
	unitStart  time.Time
	unitLimit  time.Duration // <= 0: no limit
	maxRuntime time.Duration
	diskPaused bool
}

func (j *localJob) beginUnit(label string, limit time.Duration, now time.Time) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.unitLabel = label
	j.unitStart = now
	switch {
	case limit == 0:
		j.unitLimit = j.maxRuntime
	case limit < 0:
		j.unitLimit = 0
	default:
		j.unitLimit = limit
	}
}

// overLimit reports whether the current unit ran longer than its limit.
func (j *localJob) overLimit(now time.Time) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.engineRun && j.unitLimit > 0 && now.Sub(j.unitStart) > j.unitLimit
}

func (j *localJob) setDiskPaused(p bool) {
	j.mu.Lock()
	j.diskPaused = p
	j.mu.Unlock()
}

func (j *localJob) isDiskPaused() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.diskPaused
}

func (e *Engine) addJob(j *localJob) {
	e.mu.Lock()
	e.jobs[j.id] = j
	e.mu.Unlock()
	if e.closing.Load() {
		j.cancel(ErrCauseShutdown)
	}
}

func (e *Engine) removeJob(j *localJob) {
	e.mu.Lock()
	if cur, ok := e.jobs[j.id]; ok && cur == j {
		delete(e.jobs, j.id)
	}
	e.mu.Unlock()
}

func (e *Engine) localJob(id string) *localJob {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.jobs[id]
}

// localIDs copies the ids of the local job set.
func (e *Engine) localIDs() map[string]bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make(map[string]bool, len(e.jobs))
	for id := range e.jobs {
		out[id] = true
	}
	return out
}

func (e *Engine) localJobs() []*localJob {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Collect(maps.Values(e.jobs))
}

// cancelLocal cancels the local job id with cause; false when not local.
func (e *Engine) cancelLocal(id string, cause error) bool {
	j := e.localJob(id)
	if j == nil {
		return false
	}
	j.cancel(cause)
	return true
}

// cancelAllLocal cancels the whole local job set with cause.
func (e *Engine) cancelAllLocal(cause error) int {
	jobs := e.localJobs()
	for _, j := range jobs {
		j.cancel(cause)
	}
	return len(jobs)
}

// LocalJobCount returns the size of the local job set.
func (e *Engine) LocalJobCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.jobs)
}

// bindSpawnerContext propagates the cancellation of a shutdown-manager
// context into the job context with a cause: shutdown when the manager is
// closed, cancelled otherwise (shutdown.Cancel(id)).
func (e *Engine) bindSpawnerContext(sctx context.Context, cancel context.CancelCauseFunc) (stop func() bool) {
	return context.AfterFunc(sctx, func() {
		if e.spawner.IsClosed() || e.closing.Load() {
			cancel(ErrCauseShutdown)
		} else {
			cancel(ErrCauseCancelled)
		}
	})
}

// spawnLocalJob starts an already registered local job and handles its
// cancellation and removal when the callback returns.
func (e *Engine) spawnLocalJob(j *localJob, ctx context.Context, fn func(context.Context)) {
	e.spawner.Go(j.id, func(sctx context.Context) {
		stop := e.bindSpawnerContext(sctx, j.cancel)
		defer stop()
		defer e.removeJob(j)
		defer j.cancel(nil)
		fn(ctx)
	})
}

// GoJob runs fn for the legacy job row jobID (status running, inserted by
// the caller): it registers the id in the local job set, marks the row
// cancellable and runs fn through the shutdown manager. fn's context carries
// a cause when cancelled (context.Cause): cancelled, ownership_lost or
// shutdown. fn ends its own row as before.
func (e *Engine) GoJob(jobID string, fn func(ctx context.Context)) {
	ctx, cancel := context.WithCancelCause(context.Background())
	j := &localJob{id: jobID, cancel: cancel}
	e.addJob(j)
	uctx, ucancel := e.stmtCtx(dbaccount.System(context.Background(), dbaccount.Jobs))
	if _, err := e.pool.Exec(uctx,
		`UPDATE background_jobs SET cancellable = true WHERE id = $1::uuid AND status = 'running'`, jobID); err != nil {
		slog.Warn("tasks: could not mark job cancellable", "job_id", jobID, "error", err)
	}
	ucancel()
	e.spawnLocalJob(j, ctx, fn)
}

// runReporter is the Reporter of an engine run.
type runReporter struct {
	mapProgress bool
	e           *Engine
	jobID       string
	job         *localJob

	mu           sync.Mutex
	progress     int64
	progressSet  bool
	lastProgress time.Time
	lastWritten  int64
}

func (r *runReporter) exec(sql string, args ...any) {
	ctx, cancel := r.e.stmtCtx(context.Background())
	defer cancel()
	all := append([]any{r.jobID, r.e.cfg.WorkerID}, args...)
	pool := r.e.pool
	if r.mapProgress && r.e.cfg.MapPool != nil {
		pool = r.e.cfg.MapPool
	}
	if _, err := pool.Exec(dbaccount.System(ctx, dbaccount.Jobs), sql, all...); err != nil {
		slog.Debug("tasks: reporter write failed", "job_id", r.jobID, "error", err)
	}
}

const reporterWhere = ` WHERE id = $1::uuid AND status = 'running' AND worker_id = $2`

func (r *runReporter) SetPhase(phase string) {
	r.exec(`UPDATE background_jobs SET phase = $3, updated_at = now()`+reporterWhere, phase)
}

func (r *runReporter) SetTotal(total int64) {
	r.exec(`UPDATE background_jobs SET progress_total = $3, updated_at = now()`+reporterWhere, total)
}

func (r *runReporter) SetProgress(current int64) {
	r.mu.Lock()
	r.progress, r.progressSet = current, true
	now := r.e.now()
	// A retry or new phase must clear a visible count immediately, even
	// if the next progress update is minutes away.
	write := (current == 0 && r.lastWritten > 0) || now.Sub(r.lastProgress) >= r.e.t.ProgressEvery
	if write {
		r.lastProgress = now
		r.lastWritten = current
	}
	r.mu.Unlock()
	if write {
		r.exec(`UPDATE background_jobs SET progress_current = $3, updated_at = now()`+reporterWhere, current)
	}
}

// SetMessage sets the message of the run (an i18n key and its params),
// replacing an earlier one; an empty code removes it. A run that fails with
// an ordinary error sets or removes its message before it returns, so that
// an informational message set earlier does not stand for the failure. The
// engine code of a failed run (cancelled, timeout, …) takes precedence over
// the message anyway (runMessageCodeExpr).
func (r *runReporter) SetMessage(code string, params map[string]any) {
	if code == "" {
		r.exec(`UPDATE background_jobs
		           SET metadata = COALESCE(metadata, '{}'::jsonb) - 'message_code' - 'params',
		               updated_at = now()` + reporterWhere)
		return
	}
	if params == nil {
		params = map[string]any{}
	}
	r.exec(`UPDATE background_jobs
	           SET metadata = COALESCE(metadata, '{}'::jsonb) || jsonb_build_object('message_code', $3::text, 'params', $4::jsonb),
	               updated_at = now()`+reporterWhere, code, mustJSON(params))
}

func (r *runReporter) BeginUnit(label string, limit time.Duration) {
	r.job.beginUnit(label, limit, r.e.now())
}

func (r *runReporter) PauseDiskGuard(paused bool) { r.job.setDiskPaused(paused) }

// finalProgress returns the last reported progress, if any.
func (r *runReporter) finalProgress() (int64, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.progress, r.progressSet
}

// noopReporter is used by instance-local runs, which have no row.
type noopReporter struct{}

func (noopReporter) SetPhase(string)                   {}
func (noopReporter) SetTotal(int64)                    {}
func (noopReporter) SetProgress(int64)                 {}
func (noopReporter) SetMessage(string, map[string]any) {}
func (noopReporter) BeginUnit(string, time.Duration)   {}
func (noopReporter) PauseDiskGuard(bool)               {}
