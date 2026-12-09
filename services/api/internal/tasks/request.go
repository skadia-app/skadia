package tasks

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// RequestMode says who stands behind a run requested by a task.
type RequestMode int

const (
	// Automatic is the rule: no window bypass, triggered_by 'task'.
	Automatic RequestMode = iota
	// Manual passes on an admin's request: like run-now without
	// requested_by and without the RunNow hook.
	Manual
)

// Request statuses.
const (
	StatusRequested          = "requested"
	StatusQueuedAfterCurrent = "queued_after_current"
	// StatusAlreadyRunning answers a direct start (StartUserRun) while a run
	// of the same job type of the user runs or a direct start still waits.
	StatusAlreadyRunning = "already_running"
)

// RequestResult is the answer to a run request.
type RequestResult struct {
	Status string `json:"status"`
}

// RequestRun requests a run of the built-in schedule builtinKey (§4.5). An
// Automatic request leaves a disabled or retired target alone (logged, no
// error); a Manual one refuses it with a 409 error.
func (e *Engine) RequestRun(ctx context.Context, builtinKey string, mode RequestMode) (RequestResult, error) {
	return e.request(ctx, `s.builtin_key = $1`, builtinKey, mode, nil, nil)
}

// request applies a run request to the schedule selected by where/arg.
// check runs on the locked row before any write (run-now rules).
func (e *Engine) request(ctx context.Context, where, arg string, mode RequestMode, requestedBy *string,
	check func(s scheduleRow, now time.Time) error) (RequestResult, error) {
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		return RequestResult{}, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var now time.Time
	s, err := scanSchedule(tx.QueryRow(ctx, `SELECT `+scheduleCols+`, now()
		FROM task_schedules s WHERE `+where+` FOR UPDATE`, arg), &now)
	if errors.Is(err, pgx.ErrNoRows) {
		return RequestResult{}, notFound(ErrCodeNotFound)
	}
	if err != nil {
		return RequestResult{}, fmt.Errorf("load schedule: %w", err)
	}
	// The active run is read in a statement of its own, after the lock: a
	// statement that waited for the lock keeps its old snapshot and would
	// miss a claim or a completion that committed meanwhile.
	running, err := ActiveRunID(ctx, tx, s.ID)
	if err != nil {
		return RequestResult{}, err
	}
	if !s.Enabled || s.Retired {
		if mode == Automatic {
			slog.Info("tasks: requested run of a disabled schedule ignored", "task", s.TaskKey, "schedule_id", s.ID)
			return RequestResult{}, nil
		}
		if s.Retired {
			return RequestResult{}, conflict(ErrCodeRetired, "schedule is retired")
		}
		return RequestResult{}, conflict(ErrCodeDisabled, "schedule is disabled")
	}
	if check != nil {
		if err := check(s, now); err != nil {
			return RequestResult{}, err
		}
	}
	var res RequestResult
	if running != nil {
		res.Status = StatusQueuedAfterCurrent
		if mode == Manual {
			_, err = tx.Exec(ctx, `UPDATE task_schedules SET rerun_requested = true, ignore_window_once = true,
				requested_by = $2::uuid, updated_at = now() WHERE id = $1::uuid`, s.ID, requestedBy)
		} else {
			_, err = tx.Exec(ctx, `UPDATE task_schedules SET rerun_requested = true, updated_at = now() WHERE id = $1::uuid`, s.ID)
		}
	} else {
		res.Status = StatusRequested
		if mode == Manual {
			_, err = tx.Exec(ctx, `UPDATE task_schedules SET next_run_at = now(), next_trigger = 'manual',
				ignore_window_once = true, requested_by = $2::uuid, updated_at = now() WHERE id = $1::uuid`, s.ID, requestedBy)
		} else {
			_, err = tx.Exec(ctx, `UPDATE task_schedules
				   SET next_run_at = now(),
				       next_trigger = CASE WHEN next_trigger = 'manual' THEN 'manual' ELSE 'task' END,
				       updated_at = now()
				 WHERE id = $1::uuid`, s.ID)
		}
	}
	if err != nil {
		return RequestResult{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return RequestResult{}, err
	}
	if res.Status == StatusRequested {
		e.Poke()
	}
	return res, nil
}

// RunNow is the run-now of an admin or a schedule's owner (POST
// …/run-now): it refuses retired schedules, event schedules (they run when
// their event arrives; without one a run would have nothing to follow),
// disabled schedules and tasks the server configuration switched off
// (Definition.Enabled), calls the task's RunNow hook, then requests a manual
// run with requested_by. User-scope schedules are refused within
// MinInterval/4 of their last start (429), measured on the database clock.
func (e *Engine) RunNow(ctx context.Context, scheduleID, requestedBy string) (RequestResult, error) {
	s, _, err := e.loadSchedule(ctx, scheduleID)
	if err != nil {
		return RequestResult{}, err
	}
	if s.Retired {
		return RequestResult{}, conflict(ErrCodeRetired, "schedule is retired")
	}
	if s.Timing.Kind == KindEvent {
		return RequestResult{}, conflict(ErrCodeRunNowNotOffered, "an event schedule runs when its event arrives")
	}
	if !s.Enabled {
		return RequestResult{}, conflict(ErrCodeDisabled, "schedule is disabled")
	}
	def, ok := e.cat.Lookup(s.TaskKey)
	if !ok || def.Locality != Cluster {
		return RequestResult{}, conflict(ErrCodeUnknownTask, "task %q is not known to this server", s.TaskKey)
	}
	if def.Enabled != nil {
		// The claim would leave such a run due for good.
		if ok, reason := def.Enabled(); !ok {
			return RequestResult{}, conflict(ErrCodeTaskDisabled, "task is switched off by the server configuration: %s", reason)
		}
	}
	tooSoon := func(s scheduleRow, now time.Time) error {
		if s.Scope == ScopeUser && def.MinInterval > 0 && s.LastRunAt != nil &&
			now.Sub(*s.LastRunAt) < def.MinInterval/4 {
			return &Error{Class: ClassTooManyRequests, Code: ErrCodeTooSoon, Message: "last run started too recently"}
		}
		return nil
	}
	var now time.Time
	if err := e.pool.QueryRow(ctx, `SELECT now()`).Scan(&now); err != nil {
		return RequestResult{}, err
	}
	if err := tooSoon(s, now); err != nil {
		return RequestResult{}, err
	}
	if def.RunNow != nil {
		if err := def.RunNow(ctx); err != nil {
			return RequestResult{}, &Error{Class: ClassConflict, Code: ErrCodeRunNowRefused, Message: err.Error()}
		}
	}
	var by *string
	if requestedBy != "" {
		by = &requestedBy
	}
	return e.request(ctx, `s.id = $1::uuid`, scheduleID, Manual, by, tooSoon)
}

// AdminRunNow is POST /task-schedules/{id}/run-now: system scope only.
func (e *Engine) AdminRunNow(ctx context.Context, id, adminID string) (RequestResult, error) {
	s, _, err := e.loadSchedule(ctx, id)
	if err != nil {
		return RequestResult{}, err
	}
	if s.Scope != ScopeSystem {
		return RequestResult{}, conflict(ErrCodeUserScope, "run-now is for system schedules")
	}
	return e.RunNow(ctx, id, adminID)
}

func (e *Engine) loadSchedule(ctx context.Context, id string) (scheduleRow, bool, error) {
	if _, err := uuid.Parse(id); err != nil {
		return scheduleRow{}, false, notFound(ErrCodeNotFound)
	}
	var running *string
	s, err := scanSchedule(e.pool.QueryRow(ctx, `SELECT `+scheduleCols+`, `+runningJobCol+`
		FROM task_schedules s WHERE s.id = $1::uuid`, id), &running)
	if errors.Is(err, pgx.ErrNoRows) {
		return scheduleRow{}, false, notFound(ErrCodeNotFound)
	}
	if err != nil {
		return scheduleRow{}, false, err
	}
	s.RunningJobID = running
	return s, running != nil, nil
}

// CancelRun requests the cancellation of a running job (POST
// /task-runs/{id}/cancel). The owning worker cancels it at its next
// heartbeat; a local job is cancelled at once.
func (e *Engine) CancelRun(ctx context.Context, id string) error {
	return e.cancelRun(ctx, id, "")
}

// cancelRun is CancelRun; a non-empty ownerID limits it to the jobs of that
// user (background_jobs.user_id), any other job counts as not found.
func (e *Engine) cancelRun(ctx context.Context, id, ownerID string) error {
	if _, err := uuid.Parse(id); err != nil {
		return notFound(ErrCodeNotFound)
	}
	var status string
	var cancellable bool
	var worker *string
	err := e.pool.QueryRow(ctx, `SELECT status, cancellable, worker_id FROM background_jobs
		WHERE id = $1::uuid AND ($2 = '' OR user_id = $2)`, id, ownerID).
		Scan(&status, &cancellable, &worker)
	if errors.Is(err, pgx.ErrNoRows) {
		return notFound(ErrCodeNotFound)
	}
	if err != nil {
		return err
	}
	if status != "running" {
		return conflict(ErrCodeNotRunning, "job is not running")
	}
	if !cancellable || worker == nil {
		return conflict(ErrCodeNotCancellable, "job cannot be cancelled")
	}
	tag, err := e.pool.Exec(ctx, `
		UPDATE background_jobs SET cancel_requested_at = COALESCE(cancel_requested_at, now()), updated_at = now()
		 WHERE id = $1::uuid AND status = 'running' AND cancellable AND worker_id IS NOT NULL`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return conflict(ErrCodeNotRunning, "job is not running")
	}
	e.cancelLocal(id, ErrCauseCancelled)
	return nil
}
