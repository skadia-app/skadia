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
	return e.request(ctx, `s.builtin_key = $1`, builtinKey, mode, nil, "", nil)
}

// requestCheck runs inside the request transaction on the locked schedule
// row, before any write; now is the database clock.
type requestCheck func(ctx context.Context, tx pgx.Tx, s scheduleRow, now time.Time) error

// request applies a run request to the schedule selected by where/arg.
// check runs on the locked row before any write (run-now rules). A
// non-empty lockUserID takes the user's schedule lock (lockUser) before the
// row lock, so that checks across the user's schedules see no concurrent
// request of another instance.
func (e *Engine) request(ctx context.Context, where, arg string, mode RequestMode, requestedBy *string,
	lockUserID string, check requestCheck) (RequestResult, error) {
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		return RequestResult{}, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if lockUserID != "" {
		if err := lockUser(ctx, tx, lockUserID); err != nil {
			return RequestResult{}, err
		}
	}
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
		if err := check(ctx, tx, s, now); err != nil {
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
	return e.request(ctx, `s.id = $1::uuid`, scheduleID, Manual, by, "",
		func(_ context.Context, _ pgx.Tx, s scheduleRow, now time.Time) error { return tooSoon(s, now) })
}

// ruleMarkerInterval is the least time between two run requests a rule
// action makes for one schedule.
const ruleMarkerInterval = time.Hour

// RuleRunNow requests a run of the user schedule scheduleID for a rule of
// its owner userID (rule action run_task, §11.4), with the semantics of
// RunNow — a manual request with requested_by = the owner, no RunNow hook —
// and these limits:
//
//   - At most one request per schedule and hour: the request first sets the
//     schedule's last_rule_triggered_at in one conditional UPDATE; when no
//     row comes back (another rule call took the marker within the hour, on
//     this instance or another) the answer is ErrCodeRuleMarker and nothing
//     is requested. Callers skip that answer silently.
//   - MinInterval/4 since the last start of the schedule and since the
//     owner's last start of the task by any schedule, and no other schedule
//     of the owner and task with a pending request (ErrCodeTooSoon, 429).
//     These are checked under the owner's schedule lock, so that concurrent
//     rule calls on several schedules of one task request one run.
//
// A schedule that is not the user's own user schedule, or is the hidden
// schedule of a direct start, is ErrCodeNotFound; a disabled one
// ErrCodeDisabled; an event schedule ErrCodeRunNowNotOffered; a retired one
// ErrCodeRetired; a task this server does not offer users ErrCodeUnknownTask,
// one its configuration switched off ErrCodeTaskDisabled.
func (e *Engine) RuleRunNow(ctx context.Context, userID, scheduleID string) (RequestResult, error) {
	if !isUUID(userID) {
		return RequestResult{}, notFound(ErrCodeNotFound)
	}
	s, _, err := e.loadSchedule(ctx, scheduleID)
	if err != nil {
		return RequestResult{}, err
	}
	if s.Scope != ScopeUser || s.UserID == nil || *s.UserID != userID || s.Interactive {
		return RequestResult{}, notFound(ErrCodeNotFound)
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
	if !ok || !userSchedulable(def) {
		return RequestResult{}, conflict(ErrCodeUnknownTask, "task %q is not known to this server", s.TaskKey)
	}
	if def.Enabled != nil {
		if ok, reason := def.Enabled(); !ok {
			return RequestResult{}, conflict(ErrCodeTaskDisabled, "task is switched off by the server configuration: %s", reason)
		}
	}
	var marked string
	err = e.pool.QueryRow(ctx, `
		UPDATE task_schedules SET last_rule_triggered_at = now()
		 WHERE id = $1::uuid AND user_id = $2::uuid AND enabled
		   AND (last_rule_triggered_at IS NULL OR last_rule_triggered_at < now() - make_interval(secs => $3))
		RETURNING id::text`, scheduleID, userID, ruleMarkerInterval.Seconds()).Scan(&marked)
	if errors.Is(err, pgx.ErrNoRows) {
		return RequestResult{}, &Error{Class: ClassTooManyRequests, Code: ErrCodeRuleMarker,
			Message: "a rule requested a run of this schedule within the last hour"}
	}
	if err != nil {
		return RequestResult{}, fmt.Errorf("rule request marker: %w", err)
	}
	gap := def.MinInterval / 4
	tooSoon := func(reason string) error {
		return &Error{Class: ClassTooManyRequests, Code: ErrCodeTooSoon, Message: "last run started too recently",
			Details: map[string]any{"min_gap_s": int64(gap.Seconds()), "conflict": reason}}
	}
	check := func(ctx context.Context, tx pgx.Tx, s scheduleRow, now time.Time) error {
		if gap <= 0 {
			return nil
		}
		if s.LastRunAt != nil && now.Sub(*s.LastRunAt) < gap {
			return tooSoon("last_run")
		}
		var last *time.Time
		if err := tx.QueryRow(ctx, `SELECT max(started_at) FROM background_jobs WHERE task_key = $1 AND user_id = $2`,
			s.TaskKey, userID).Scan(&last); err != nil {
			return err
		}
		if last != nil && now.Sub(*last) < gap {
			return tooSoon("last_run")
		}
		var pending bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM task_schedules
			                WHERE scope = 'user' AND user_id = $1::uuid AND task_key = $2 AND id <> $3::uuid
			                  AND enabled AND NOT retired
			                  AND (rerun_requested OR (next_run_at IS NOT NULL AND next_trigger = 'manual')))`,
			userID, s.TaskKey, s.ID).Scan(&pending); err != nil {
			return err
		}
		if pending {
			return tooSoon("pending_request")
		}
		return nil
	}
	return e.request(ctx, `s.id = $1::uuid`, scheduleID, Manual, &userID, userID, check)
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
