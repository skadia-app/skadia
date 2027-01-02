package tasks

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

// RequestMode says who stands behind a run requested by a task.
type RequestMode int

const (
	// Automatic is the default: no window bypass, triggered_by 'task'.
	Automatic RequestMode = iota
	// Manual passes on an admin's request: like run-now without
	// requested_by and without the RunNow hook.
	Manual
	// Rule is a request a rule makes for a schedule of its owner (rule
	// action run_task): an automatic request — no window bypass, so the
	// maintenance window and the disk rules apply — that is shown as a run
	// the owner requested (next_trigger 'manual', requested_by the owner).
	// A disabled or retired target is refused like a Manual request.
	Rule
	// directRunNow is reserved for RunNow. A forwarded Manual request
	// cannot override the target schedule's switch.
	directRunNow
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
	return e.request(dbaccount.System(ctx, dbaccount.Jobs), `s.builtin_key = $1`, builtinKey, mode, nil, "", nil)
}

// requestCheck runs inside the request transaction on the locked schedule
// row, before the request's own writes; now is the database clock. An error
// refuses the request and rolls the transaction back, unless it is a
// committedRefusal.
type requestCheck func(ctx context.Context, tx pgx.Tx, s scheduleRow, now time.Time) error

// committedRefusal is a requestCheck answer that refuses the request but
// keeps what the check wrote in the request transaction: request commits
// before it returns err.
type committedRefusal struct{ err error }

func (r *committedRefusal) Error() string { return r.err.Error() }
func (r *committedRefusal) Unwrap() error { return r.err }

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
	if err := s.checkRequest(mode); err != nil {
		if mode == Automatic {
			slog.Info("tasks: requested run of a disabled schedule ignored", "task", s.TaskKey, "schedule_id", s.ID)
			return RequestResult{}, nil
		}
		return RequestResult{}, err
	}
	if check != nil {
		if err := check(ctx, tx, s, now); err != nil {
			if refusal, ok := errors.AsType[*committedRefusal](err); ok {
				if cerr := tx.Commit(ctx); cerr != nil {
					return RequestResult{}, cerr
				}
				return RequestResult{}, refusal.err
			}
			return RequestResult{}, err
		}
	}
	res, err := writeRunRequest(ctx, tx, s, running != nil, mode, requestedBy)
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

// writeRunRequest persists an accepted request while the schedule is locked.
func writeRunRequest(ctx context.Context, tx pgx.Tx, s scheduleRow, running bool, mode RequestMode, requestedBy *string) (RequestResult, error) {
	if mode == directRunNow {
		mode = Manual
	}
	var err error
	res := RequestResult{Status: StatusRequested}
	if running {
		res.Status = StatusQueuedAfterCurrent
	}
	if !s.Enabled {
		// One durable request, also when a job is still running. Neither
		// completion nor a legacy worker needs to promote it to a due time.
		_, err = tx.Exec(ctx, `UPDATE task_schedules
			SET disabled_run_requested_at = COALESCE(disabled_run_requested_at, now()),
			    next_run_at = NULL, next_trigger = NULL, rerun_requested = false,
			    ignore_window_once = false, requested_by = $2::uuid, updated_at = now()
			WHERE id = $1::uuid`, s.ID, requestedBy)
	} else if running {
		if mode == Manual {
			_, err = tx.Exec(ctx, `UPDATE task_schedules SET rerun_requested = true, ignore_window_once = true,
				requested_by = $2::uuid, updated_at = now() WHERE id = $1::uuid`, s.ID, requestedBy)
		} else {
			// Automatic and Rule: without the window bypass the completion
			// makes the follow-up run a task-triggered one (planCompletion).
			_, err = tx.Exec(ctx, `UPDATE task_schedules SET rerun_requested = true, updated_at = now() WHERE id = $1::uuid`, s.ID)
		}
	} else {
		switch mode {
		case Manual:
			_, err = tx.Exec(ctx, `UPDATE task_schedules SET next_run_at = now(), next_trigger = 'manual',
				ignore_window_once = true, requested_by = $2::uuid, updated_at = now() WHERE id = $1::uuid`, s.ID, requestedBy)
		case Rule:
			_, err = tx.Exec(ctx, `UPDATE task_schedules SET next_run_at = now(), next_trigger = 'manual',
				requested_by = $2::uuid, updated_at = now() WHERE id = $1::uuid`, s.ID, requestedBy)
		default:
			_, err = tx.Exec(ctx, `UPDATE task_schedules
				   SET next_run_at = now(),
				       next_trigger = CASE WHEN next_trigger = 'manual' THEN 'manual' ELSE 'task' END,
				       updated_at = now()
				 WHERE id = $1::uuid`, s.ID)
		}
	}
	return res, err
}

// checkRequest is the schedule policy shared by the API view, the locked
// request and the worker. Only a direct click may override the switch.
func (s scheduleRow) checkRequest(mode RequestMode) error {
	switch {
	case s.Retired:
		return conflict(ErrCodeRetired, "schedule is retired")
	case mode != directRunNow:
		if !s.Enabled {
			return conflict(ErrCodeDisabled, "schedule is disabled")
		}
	case s.Timing.Kind == KindEvent:
		return conflict(ErrCodeRunNowNotOffered, "an event schedule runs when its event arrives")
	case s.Interactive:
		return notFound(ErrCodeNotFound)
	case !s.Enabled && ((s.LastError != nil && *s.LastError == CodeOwnerNotAllow) ||
		(s.Timing.Kind == KindOnce && s.LastRunAt != nil)):
		return conflict(ErrCodeDisabled, "schedule is disabled")
	}
	return nil
}

// RunNow requests one run independently of the schedule switch. Task
// availability, the RunNow hook and the user start gap still apply.
func (e *Engine) RunNow(ctx context.Context, scheduleID, requestedBy string) (RequestResult, error) {
	s, _, err := e.loadSchedule(ctx, scheduleID)
	if err != nil {
		return RequestResult{}, err
	}
	if err := s.checkRequest(directRunNow); err != nil {
		return RequestResult{}, err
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
	var owner string
	if s.UserID != nil {
		owner = *s.UserID
	}
	return e.request(ctx, `s.id = $1::uuid`, scheduleID, directRunNow, by, owner,
		func(ctx context.Context, tx pgx.Tx, s scheduleRow, now time.Time) error {
			if err := tooSoon(s, now); err != nil {
				return err
			}
			return checkDisabledOnce(ctx, tx, def, owner, s, now)
		})
}

// A disabled one-off otherwise occupies no schedule slot. Reserve
// it and apply the same spacing as when planning a date.
func checkDisabledOnce(ctx context.Context, tx pgx.Tx, def *Definition, owner string, s scheduleRow, now time.Time) error {
	if s.Scope != ScopeUser || s.Enabled || s.Timing.Kind != KindOnce || s.DisabledRunRequestedAt != nil {
		return nil
	}
	if err := checkUserLimit(ctx, tx, owner, s.ID); err != nil {
		return err
	}
	err := checkOnceGap(ctx, tx, def, owner, s.ID, now)
	if gap, ok := AsError(err); ok && gap.Code == ErrCodeOnceTooClose {
		gap.Class, gap.Code = ClassTooManyRequests, ErrCodeTooSoon
	}
	return err
}

// ruleMarkerInterval is the least time between two run requests a rule
// action makes for one schedule.
const ruleMarkerInterval = time.Hour

// RuleRunNow requests a run of the user schedule scheduleID for a rule of
// its owner userID (rule action run_task) as a Rule request: the maintenance
// window and the disk rules apply, the run is shown with next_trigger
// 'manual' and requested_by = the owner, no RunNow hook. A rule starts only
// manual, interval and calendar schedules. Everything below runs in one
// transaction under the owner's schedule lock and the schedule's row lock,
// so that concurrent rule calls on several schedules of one task, on this
// instance or another, request one run:
//
//   - The schedule must be enabled (ErrCodeDisabled) and not retired
//     (ErrCodeRetired); its kind is checked again (ErrCodeRunNowNotOffered).
//   - At most one request per schedule and hour: the request sets the
//     schedule's last_rule_triggered_at when the last mark is older than the
//     hour; otherwise the answer is ErrCodeRuleMarker and nothing is written.
//     Callers skip that answer silently.
//   - MinInterval/4 since the last start of the schedule and since the
//     owner's last start of the task by any schedule; and no schedule of the
//     owner and task, this one included, that is requested or due within that
//     gap (also when the gap is zero: then a schedule due now). A refusal
//     here is ErrCodeTooSoon (429) and keeps the hourly mark.
//
// The mark is rolled back with the request on a technical error. A schedule
// that is not the user's own user schedule, or is the hidden schedule of a
// direct start, is ErrCodeNotFound; a once or event schedule
// ErrCodeRunNowNotOffered; a task this server does not offer users
// ErrCodeUnknownTask, one its configuration switched off ErrCodeTaskDisabled.
func (e *Engine) RuleRunNow(ctx context.Context, userID, scheduleID string) (RequestResult, error) {
	if !isUUID(userID) {
		return RequestResult{}, notFound(ErrCodeNotFound)
	}
	s, _, err := e.loadSchedule(ctx, scheduleID)
	if err != nil {
		return RequestResult{}, err
	}
	// Scope, owner and the direct-start marker never change; kind, enabled
	// and retired are checked again under the lock.
	if s.Scope != ScopeUser || s.UserID == nil || *s.UserID != userID || s.Interactive {
		return RequestResult{}, notFound(ErrCodeNotFound)
	}
	if err := ruleTargetKind(s); err != nil {
		return RequestResult{}, err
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
	gap := max(def.MinInterval/4, 0)
	tooSoon := func(reason string) error {
		return &committedRefusal{err: &Error{Class: ClassTooManyRequests, Code: ErrCodeTooSoon,
			Message: "last run started too recently",
			Details: map[string]any{"min_gap_s": int64(gap.Seconds()), "conflict": reason}}}
	}
	check := func(ctx context.Context, tx pgx.Tx, s scheduleRow, now time.Time) error {
		if err := ruleTargetKind(s); err != nil {
			return err
		}
		var marked bool
		err := tx.QueryRow(ctx, `
			UPDATE task_schedules SET last_rule_triggered_at = now()
			 WHERE id = $1::uuid
			   AND (last_rule_triggered_at IS NULL OR last_rule_triggered_at < now() - make_interval(secs => $2))
			RETURNING true`, s.ID, ruleMarkerInterval.Seconds()).Scan(&marked)
		if errors.Is(err, pgx.ErrNoRows) {
			return &Error{Class: ClassTooManyRequests, Code: ErrCodeRuleMarker,
				Message: "a rule requested a run of this schedule within the last hour"}
		}
		if err != nil {
			return fmt.Errorf("rule request marker: %w", err)
		}
		if gap > 0 {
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
		}
		var pending bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM task_schedules
			                WHERE scope = 'user' AND user_id = $1::uuid AND task_key = $2
			                  AND enabled AND NOT retired
			                  AND (rerun_requested OR next_run_at <= now() + make_interval(secs => $3)))`,
			userID, s.TaskKey, gap.Seconds()).Scan(&pending); err != nil {
			return err
		}
		if pending {
			return tooSoon("pending_request")
		}
		return nil
	}
	return e.request(ctx, `s.id = $1::uuid`, scheduleID, Rule, &userID, userID, check)
}

// ruleTargetKind refuses the schedule kinds a rule does not start: an event
// schedule runs when its event arrives, and a rule-started run would consume
// a once schedule's fixed date.
func ruleTargetKind(s scheduleRow) error {
	switch s.Timing.Kind {
	case KindManual, KindInterval, KindCalendar:
		return nil
	default:
		return conflict(ErrCodeRunNowNotOffered, "a rule starts only manual, interval and calendar schedules")
	}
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
// heartbeat; a local job is cancelled at once. A job set running by an
// unstamped session (see endUnstampedRun) is ended at once.
func (e *Engine) CancelRun(ctx context.Context, id string) error {
	return e.cancelRun(ctx, id, "")
}

// cancelRun is CancelRun; a non-empty ownerID limits it to the jobs of that
// user (background_jobs.user_id), any other job counts as not found, and
// leaves jobs of unstamped sessions alone.
func (e *Engine) cancelRun(ctx context.Context, id, ownerID string) error {
	if _, err := uuid.Parse(id); err != nil {
		return notFound(ErrCodeNotFound)
	}
	var status, jobType string
	var cancellable, leaseJob bool
	var worker *string
	err := e.pool.QueryRow(ctx, `SELECT status, cancellable, worker_id, job_type, run_params IS NOT NULL FROM background_jobs
		WHERE id = $1::uuid AND ($2 = '' OR user_id = $2)`, id, ownerID).
		Scan(&status, &cancellable, &worker, &jobType, &leaseJob)
	if errors.Is(err, pgx.ErrNoRows) {
		return notFound(ErrCodeNotFound)
	}
	if err != nil {
		return err
	}
	if status != "running" {
		return conflict(ErrCodeNotRunning, "job is not running")
	}
	if worker == nil && !leaseJob && jobType != foreignServiceJobType && ownerID == "" {
		return e.endUnstampedRun(ctx, id)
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

// endUnstampedRun ends, as cancelled, a running job that an unstamped
// session set running (a server of an earlier version, a command-line run).
// No worker owns it, so a cancel request would never be acted on. The
// reaper ends such a row by itself only once no session of its writer is
// connected, which it cannot tell behind a shared address (Unix socket, NAT,
// connection pooler) while other unstamped sessions come from there. An
// administrator's cancel is the way out for those: it ends the row without
// a notification. A process that still runs the job is not stopped by it.
// Lease jobs and the ML service's rows are not ended here.
func (e *Engine) endUnstampedRun(ctx context.Context, id string) error {
	tag, err := e.pool.Exec(ctx, `
		UPDATE background_jobs
		   SET status = 'failed', finished_at = now(), error = $2, updated_at = now()
		 WHERE id = $1::uuid AND status = 'running' AND worker_id IS NULL
		   AND run_params IS NULL AND job_type <> $3`, id, CodeCancelled, foreignServiceJobType)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return conflict(ErrCodeNotRunning, "job is not running")
	}
	slog.Info("tasks: job of an unstamped session ended by cancel", "job_id", id)
	return nil
}
