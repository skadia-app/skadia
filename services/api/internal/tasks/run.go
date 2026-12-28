package tasks

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"runtime/debug"
	"time"
)

// claimedRun is a run inserted by a claim pass, ready to start.
type claimedRun struct {
	jobID          string
	def            *Definition
	scheduleID     string
	userID         string
	triggeredBy    string
	params         json.RawMessage
	event          json.RawMessage
	period         time.Duration
	continuesSince time.Time
}

// startRun registers the run in the local job set and starts it through the
// spawner. The single completion happens after Run returned.
func (e *Engine) startRun(cr claimedRun) {
	ctx, cancel := context.WithCancelCause(context.Background())
	j := &localJob{id: cr.jobID, engineRun: true, cancel: cancel, maxRuntime: cr.def.MaxRuntime}
	j.beginUnit("", 0, e.now())
	e.addJob(j)
	if e.closing.Load() {
		cancel(ErrCauseShutdown)
	}
	e.spawner.Go(cr.jobID, func(sctx context.Context) {
		stop := e.bindSpawnerContext(sctx, cancel)
		defer stop()
		defer e.removeJob(j)
		defer cancel(nil)

		rep := &runReporter{e: e, mapProgress: cr.def.MapProgress, jobID: cr.jobID, job: j}
		rc := RunContext{
			JobID:          cr.jobID,
			UserID:         cr.userID,
			Params:         cr.params,
			Event:          cr.event,
			Reporter:       rep,
			TriggeredBy:    cr.triggeredBy,
			Period:         cr.period,
			ContinuesSince: cr.continuesSince,
		}
		var peak int64
		guardDone := make(chan struct{})
		guardCtx, guardCancel := context.WithCancel(ctx)
		if cr.def.DiskGuard {
			go func() {
				defer close(guardDone)
				peak = e.diskGuard(guardCtx, cr.def, j)
			}()
		} else {
			close(guardDone)
		}
		runErr, panicked := safeRun(ctx, cr.def, rc)
		guardCancel()
		<-guardDone

		out := classify(runErr, panicked, ctx)
		if out.kind == outcomeFailed && out.code == "" {
			slog.Warn("tasks: run failed", "task", cr.def.Key, "job_id", cr.jobID, "error", runErr)
		}
		meta := map[string]any{}
		// A live worker that fenced itself can still complete its job. A
		// peer ending an orphan uses the same error code without this mark.
		if out.code == CodeInterrupted {
			meta["ownership_lost"] = true
		}
		if peak > 0 {
			meta["db_size_peak_bytes"] = peak
		}
		var progress *int64
		if p, ok := rep.finalProgress(); ok {
			progress = &p
		}
		e.completeWithRetry(completion{
			jobID:          cr.jobID,
			expectedWorker: e.cfg.WorkerID,
			out:            out,
			progress:       progress,
			meta:           meta,
		})
	})
}

// safeRun calls def.Run and turns a panic into a failure with the stack in
// the log.
func safeRun(ctx context.Context, def *Definition, rc RunContext) (err error, panicked bool) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("tasks: run panicked", "task", def.Key, "job_id", rc.JobID, "panic", fmt.Sprint(r), "stack", string(debug.Stack()))
			err, panicked = fmt.Errorf("panic: %v", r), true
		}
	}()
	return def.Run(ctx, rc), false
}

// diskGuard cancels the run with a *DiskLowError (cause disk_low) when a file system of its
// volumes falls below half the reserve, and samples the database size. It
// returns the peak database size seen.
func (e *Engine) diskGuard(ctx context.Context, def *Definition, j *localJob) int64 {
	vols := def.NeedsVolumes
	if def.VolumesFn != nil {
		if v, err := def.VolumesFn(ctx); err == nil {
			vols = v
		}
	}
	var peak int64
	sample := func() {
		sctx, cancel := e.stmtCtx(ctx)
		defer cancel()
		var size int64
		if err := e.pool.QueryRow(sctx, `SELECT pg_database_size(current_database())`).Scan(&size); err == nil {
			peak = max(peak, size)
		}
	}
	check := func() bool {
		if j.isDiskPaused() {
			return true
		}
		if low := e.disk.lowSpace(vols); low != nil {
			slog.Warn("tasks: free disk space below half the reserve, stopping run", "task", def.Key, "job_id", j.id,
				"volume", low.Volume, "free_bytes", low.Free, "limit_bytes", low.Limit)
			j.cancel(low)
			return false
		}
		return true
	}
	sample()
	if !check() {
		return peak
	}
	ticker := time.NewTicker(e.t.DiskGuard)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return peak
		case <-ticker.C:
			sample()
			if !check() {
				return peak
			}
		}
	}
}
