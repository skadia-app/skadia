package tasks

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

// seedBuiltins inserts missing built-in schedules and applies Required,
// TimingFromConfig and RunAtStart (§4.5).
func (e *Engine) seedBuiltins(ctx context.Context) error {
	var errs []error
	for _, def := range e.cat.All() {
		b := def.Builtin
		if b == nil {
			continue
		}
		if err := e.seedBuiltin(ctx, def, b); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", b.Key, err))
		}
	}
	return errors.Join(errs...)
}

func (e *Engine) seedBuiltin(ctx context.Context, def *Definition, b *BuiltinSchedule) error {
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var now time.Time
	if err := tx.QueryRow(ctx, `SELECT now()`).Scan(&now); err != nil {
		return err
	}
	timing := b.Timing
	zone, _ := EffectiveTimezone(e.cfg.Settings)
	timing = timing.Normalize(zone, now)
	next, err := NextRun(timing, now)
	if err != nil {
		return err
	}
	var nextArg any
	if !next.IsZero() {
		nextArg = next
	}
	args := append([]any{def.Key, b.Key, nextArg}, timingArgs(timing)...)
	if _, err := tx.Exec(ctx, `
		INSERT INTO task_schedules (task_key, scope, builtin_key, next_run_at, `+timingColumns+`)
		VALUES ($1, 'system', $2, $3, `+timingValuesClause(4)+`)
		ON CONFLICT (builtin_key) DO NOTHING`, args...); err != nil {
		return fmt.Errorf("seed: %w", err)
	}
	s, err := scanSchedule(tx.QueryRow(ctx, `SELECT `+scheduleCols+`
		FROM task_schedules s WHERE s.builtin_key = $1 FOR UPDATE`, b.Key))
	if err != nil {
		return fmt.Errorf("load: %w", err)
	}
	runningJob, err := ActiveRunID(ctx, tx, s.ID)
	if err != nil {
		return fmt.Errorf("load running job: %w", err)
	}
	if s.Retired {
		return tx.Commit(ctx)
	}
	if s.TaskKey != def.Key {
		return fmt.Errorf("builtin key belongs to task %q", s.TaskKey)
	}
	if b.Required && !s.Enabled {
		var n any
		if runningJob == nil {
			if t, err := NextRun(s.Timing, now); err == nil && !t.IsZero() {
				n = t
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE task_schedules SET enabled = true, next_run_at = $2, updated_at = now() WHERE id = $1::uuid`, s.ID, n); err != nil {
			return err
		}
		s.Enabled = true
		if t, ok := n.(time.Time); ok {
			s.NextRunAt = &t
		} else {
			s.NextRunAt = nil
		}
		slog.Info("tasks: required built-in schedule enabled again", "builtin", b.Key)
	}
	if b.TimingFromConfig && !sameTiming(s.Timing.Normalize(zone, now), timing) {
		targs := append([]any{s.ID}, timingArgs(timing)...)
		if _, err := tx.Exec(ctx, `UPDATE task_schedules SET `+timingSetClause(2)+`, updated_at = now() WHERE id = $1::uuid`, targs...); err != nil {
			return fmt.Errorf("rewrite timing: %w", err)
		}
		s.Timing = timing
		if runningJob == nil && s.NextTrigger == nil && s.Enabled {
			var n any
			if t, err := NextRun(timing, now); err == nil && !t.IsZero() {
				n = t
				s.NextRunAt = &t
			}
			if _, err := tx.Exec(ctx, `UPDATE task_schedules SET next_run_at = $2 WHERE id = $1::uuid`, s.ID, n); err != nil {
				return err
			}
		}
	}
	// An enabled built-in without a due time and without a run (seeded by a
	// migration, or left so by a crash) gets its regular next time here
	// instead of waiting for the reaper's repair.
	if s.Enabled && runningJob == nil && s.NextRunAt == nil && s.NextTrigger == nil &&
		(s.Timing.Kind == KindInterval || s.Timing.Kind == KindCalendar) {
		if t, err := NextRun(s.Timing, now); err == nil && !t.IsZero() {
			if _, err := tx.Exec(ctx, `UPDATE task_schedules SET next_run_at = $2, updated_at = now() WHERE id = $1::uuid`, s.ID, t); err != nil {
				return err
			}
			s.NextRunAt = &t
		}
	}
	// RunAtStart never replaces a pending retry, request or manual run: it
	// applies only to a schedule waiting for its regular time.
	if b.RunAtStart && s.Enabled && runningJob == nil && s.NextTrigger == nil &&
		(s.LastRunAt == nil || now.Sub(*s.LastRunAt) >= e.t.StartRecent) {
		target := now.Add(jitter(e.t.StartJitter))
		if s.NextRunAt == nil || s.NextRunAt.After(target) {
			if _, err := tx.Exec(ctx, `UPDATE task_schedules SET next_run_at = $2, next_trigger = 'start', updated_at = now() WHERE id = $1::uuid`, s.ID, target); err != nil {
				return err
			}
		}
	}
	return tx.Commit(ctx)
}

// sameTiming compares two normalized timings.
func sameTiming(a, b Timing) bool {
	ar, br := a.RunAt, b.RunAt
	a.RunAt, b.RunAt = nil, nil
	if !reflect.DeepEqual(a, b) {
		return false
	}
	if (ar == nil) != (br == nil) {
		return false
	}
	return ar == nil || ar.Equal(*br)
}

// BeginShutdown puts the engine into closing (§4.4): no claim pass, Poke
// does nothing, the claim, reaper and instance loops stop; it marks the
// running engine runs of this worker with metadata.shutdown_at and only then
// cancels the local job set with cause shutdown. Call it before
// shutdown.Shutdown; the heartbeat keeps running until FinishShutdown.
func (e *Engine) BeginShutdown(ctx context.Context) {
	ctx = dbaccount.System(ctx, dbaccount.Jobs)
	if !e.closing.CompareAndSwap(false, true) {
		return
	}
	e.loopsCancel(ErrCauseShutdown)
	// Wait for an in-flight claim pass: its run is registered before we cancel.
	e.claimMu.Lock()
	e.claimMu.Unlock() //nolint:staticcheck // empty critical section waits for the pass
	sctx, cancel := e.stmtCtx(ctx)
	tag, err := e.pool.Exec(sctx, `
		UPDATE background_jobs
		   SET metadata = COALESCE(metadata, '{}'::jsonb) || jsonb_build_object('shutdown_at', now())
		 WHERE worker_id = $1 AND status = 'running' AND task_key IS NOT NULL`, e.cfg.WorkerID)
	cancel()
	if err != nil {
		slog.Warn("tasks: marking runs for shutdown failed", "error", err)
	} else if tag.RowsAffected() > 0 {
		slog.Info("tasks: running runs marked for shutdown", "count", tag.RowsAffected())
	}
	n := e.cancelAllLocal(ErrCauseShutdown)
	slog.Info("tasks: engine closing", "worker_id", e.cfg.WorkerID, "cancelled_jobs", n)
}

// FinishShutdown stops the heartbeat after shutdown.Shutdown returned. With
// drained (everything ended in time) and an empty local job set the own
// task_workers row is deleted; otherwise the lease simply expires once the
// process is gone, so no peer takes over work this process may still be
// writing. The heartbeat runs until right before the deletion. Call it only
// after the process stopped accepting requests that can start jobs.
func (e *Engine) FinishShutdown(ctx context.Context, drained bool) {
	ctx = dbaccount.System(ctx, dbaccount.Jobs)
	e.BeginShutdown(ctx)
	e.loopsWG.Wait()
	e.hbCancel()
	e.hbWG.Wait()
	if n := e.LocalJobCount(); drained && n > 0 {
		slog.Warn("tasks: jobs still running after the drain, keeping the worker row until its lease ends", "jobs", n)
		drained = false
	}
	if drained && e.registered.Load() {
		sctx, cancel := e.stmtCtx(ctx)
		if _, err := e.pool.Exec(sctx, `DELETE FROM task_workers WHERE worker_id = $1`, e.cfg.WorkerID); err != nil {
			slog.Warn("tasks: deleting own worker row failed", "error", err)
		}
		cancel()
	}
	e.hbMu.Lock()
	e.dropHBLocked()
	e.hbMu.Unlock()
}

// Closing reports whether BeginShutdown was called.
func (e *Engine) Closing() bool { return e.closing.Load() }

// instanceLoop runs one Locality Instance task on this process.
func (e *Engine) instanceLoop(def *Definition) {
	ctx := e.loopsCtx
	for {
		e.runInstance(ctx, def)
		if !sleepCtx(ctx, def.InstanceEvery) {
			return
		}
	}
}

func (e *Engine) runInstance(ctx context.Context, def *Definition) {
	e.runInstanceWithRecorder(ctx, def, func(text string) error {
		return e.recordInstanceFailure(def, text)
	})
}

// recordInstanceFailure stores one failure entry. It uses its own context so
// that a cancelled run can still be recorded.
func (e *Engine) recordInstanceFailure(def *Definition, text string) error {
	ctx, cancel := e.stmtCtx(dbaccount.System(context.Background(), dbaccount.Jobs))
	defer cancel()
	_, err := e.pool.Exec(ctx, `
		INSERT INTO background_jobs (user_id, job_type, status, task_key, triggered_by, worker_id, error, finished_at)
		VALUES ($1, $2, 'failed', $3, 'schedule', $4, $5, now())`,
		SystemUserID, def.JobType, def.Key, e.cfg.WorkerID, text)
	return err
}

func (e *Engine) runInstanceWithRecorder(ctx context.Context, def *Definition, record func(string) error) {
	if ctx.Err() != nil {
		return
	}
	rctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	if def.MaxRuntime > 0 {
		t := time.AfterFunc(def.MaxRuntime, func() { cancel(ErrCauseTimeout) })
		defer t.Stop()
	}
	err, panicked := safeRun(rctx, def, RunContext{UserID: SystemUserID, TriggeredBy: TriggerSchedule, Reporter: noopReporter{}, Params: []byte("{}")})
	if err == nil || ctx.Err() != nil {
		return
	}
	if _, ok := errors.AsType[*SkippedError](err); ok {
		return
	}
	e.metrics.InstanceRunFailures.WithLabelValues(def.Key).Inc()
	slog.Warn("tasks: instance run failed", "task", def.Key, "error", err)
	e.instMu.Lock()
	last, seen := e.instFailRowAt[def.Key]
	write := !seen || e.now().Sub(last) >= time.Hour
	e.instMu.Unlock()
	if !write {
		return
	}
	text := truncate(err.Error(), 2000)
	if out := classify(err, panicked, rctx); out.code != "" {
		text = out.code
	}
	if ierr := record(text); ierr != nil {
		slog.Warn("tasks: recording failed instance run failed", "task", def.Key, "error", ierr)
		return
	}
	// Each definition has one serial instance loop. Throttle only a row
	// successfully recorded; a failed write should not suppress the next one.
	e.instMu.Lock()
	e.instFailRowAt[def.Key] = e.now()
	e.instMu.Unlock()
}
