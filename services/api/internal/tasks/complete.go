package tasks

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/publicerr"
)

type outcomeKind int

const (
	outcomeSuccess outcomeKind = iota
	outcomeSkipped
	outcomeFailed
	outcomeShutdown
)

// outcome is how a run ended.
type outcome struct {
	kind outcomeKind
	code string // engine error code for failures (cancelled, timeout, …); "" for an ordinary error
	text string // error text of an ordinary failure
	skip *SkippedError
	// permanent marks an ordinary failure the task reported as
	// PermanentError: never retried.
	permanent bool
	// notified marks an ordinary failure the task reported as
	// NotifiedError: its final failure sends no generic notification.
	notified bool
	// traceless marks a success that leaves no row (ErrNothingToDo).
	traceless bool
}

func (o outcome) errorText() string {
	switch o.kind {
	case outcomeShutdown:
		return CodeShutdown
	case outcomeFailed:
		if o.code != "" {
			return o.code
		}
		return truncate(o.text, 2000)
	}
	return ""
}

func (o outcome) runStatus() string {
	if o.kind == outcomeFailed || o.kind == outcomeShutdown {
		return "failed"
	}
	return "completed"
}

func (o outcome) metricStatus() string {
	switch o.kind {
	case outcomeSkipped:
		return "skipped"
	case outcomeFailed:
		return "failed"
	case outcomeShutdown:
		return "shutdown"
	}
	return "completed"
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// minSkipRetry is the earliest a skipped run is due again, so a task that
// skips with RetryAfter 0 does not run in every claim pass.
const minSkipRetry = time.Minute

// classify derives the outcome from Run's result and the run context. A run
// stopped by the engine for its time limit or for low disk space fails with
// that code whatever Run returned, so a task that swallows the
// cancellation cannot hide the cause.
func classify(runErr error, panicked bool, ctx context.Context) outcome {
	if panicked {
		return outcome{kind: outcomeFailed, code: CodePanic}
	}
	if ctx.Err() != nil {
		switch cause := context.Cause(ctx); {
		case errors.Is(cause, ErrCauseTimeout):
			return outcome{kind: outcomeFailed, code: CodeTimeout}
		case errors.Is(cause, ErrCauseDiskLow):
			return outcome{kind: outcomeFailed, code: CodeDiskLow}
		}
	}
	if runErr == nil {
		return outcome{kind: outcomeSuccess}
	}
	if errors.Is(runErr, ErrNothingToDo) {
		return outcome{kind: outcomeSuccess, traceless: true}
	}
	if se, ok := errors.AsType[*SkippedError](runErr); ok {
		return outcome{kind: outcomeSkipped, skip: se}
	}
	if ctx.Err() != nil {
		switch code := knownStopCode(context.Cause(ctx)); code {
		case CodeShutdown:
			return outcome{kind: outcomeShutdown}
		case CodeInterrupted, CodeCancelled:
			return outcome{kind: outcomeFailed, code: code}
		}
	}
	return outcome{kind: outcomeFailed, text: publicerr.Text(runErr), permanent: IsPermanent(runErr), notified: IsNotified(runErr)}
}

// runInfo is what completion knows about the run row it ended.
type runInfo struct {
	jobID       string
	userID      string
	taskKey     string
	jobType     string
	triggeredBy string
	event       []byte
	startedAt   time.Time
}

// schedUpdate is the new state of a schedule after a completion.
type schedUpdate struct {
	next                *time.Time
	nextTrigger         *string
	ignoreWindowOnce    bool
	rerunRequested      bool
	retryAttempt        int
	consecutiveFailures int
	lastStatus          *string
	lastError           *string
	enabled             bool
	pendingEvent        []byte
	requestedBy         *string
	notify              bool // final failure of a run that should notify
}

// retryAllowed reports whether a failed attempt gets another one.
func retryAllowed(def *Definition, o outcome, attempt int) bool {
	if def == nil || o.kind != outcomeFailed || o.code == CodeCancelled || o.permanent {
		return false
	}
	if o.code == CodeInterrupted && !def.RetryInterrupted {
		return false
	}
	if o.code == CodeTimeout && def.TimeoutFinal {
		return false
	}
	return attempt < len(def.Retry)
}

// regularNext is the schedule's own next run after a run ended at now.
func regularNext(s scheduleRow, def *Definition, now time.Time) *time.Time {
	switch s.Timing.Kind {
	case KindInterval, KindCalendar:
		next, err := NextRun(s.Timing, now)
		if err != nil || next.IsZero() {
			slog.Warn("tasks: cannot compute next run", "schedule_id", s.ID, "error", err)
			return nil
		}
		return &next
	case KindEvent:
		if s.PendingEvent == nil {
			return nil
		}
		next := now.Add(10 * time.Minute)
		if def != nil && s.LastRunAt != nil {
			if alt := s.LastRunAt.Add(def.EventMinInterval); alt.After(next) {
				next = alt
			}
		}
		return &next
	}
	return nil // once; manual runs only when requested
}

func nilIfNull(b []byte) []byte {
	if len(b) == 0 || string(b) == "null" {
		return nil
	}
	return b
}

// planCompletion computes the schedule update of §4.9.
func planCompletion(s scheduleRow, def *Definition, o outcome, run runInfo, now time.Time) schedUpdate {
	u := schedUpdate{
		next:                s.NextRunAt,
		nextTrigger:         s.NextTrigger,
		ignoreWindowOnce:    s.IgnoreWindowOnce,
		rerunRequested:      s.RerunRequested,
		retryAttempt:        s.RetryAttempt,
		consecutiveFailures: s.ConsecutiveFailures,
		lastStatus:          s.LastStatus,
		lastError:           s.LastError,
		enabled:             s.Enabled,
		pendingEvent:        s.PendingEvent,
		requestedBy:         s.RequestedBy,
	}
	final := false
	retrying := false
	switch o.kind {
	case outcomeShutdown:
		manual := run.triggeredBy == TriggerManual || (s.RerunRequested && s.IgnoreWindowOnce)
		n := now
		u.next = &n
		if manual {
			u.nextTrigger = new(TriggerManual)
			u.ignoreWindowOnce = true
		} else {
			u.nextTrigger = new(TriggerStart)
		}
		u.rerunRequested = false
		u.pendingEvent = mergeEvents(run.event, s.PendingEvent)
	case outcomeSuccess, outcomeSkipped:
		if o.skip != nil && o.skip.PreserveFailures && !o.skip.Final {
			n := now.Add(max(o.skip.RetryAfter, minSkipRetry))
			u.next, u.nextTrigger = &n, nil
			if s.RetryAttempt > 0 {
				u.nextTrigger = new(TriggerRetry)
			}
			u.pendingEvent = mergeEvents(run.event, s.PendingEvent)
			break
		}
		u.consecutiveFailures = 0
		u.retryAttempt = 0
		u.lastError = nil
		u.nextTrigger = nil
		if o.kind == outcomeSkipped {
			u.lastStatus = new("skipped")
			if o.skip != nil {
				u.lastError = new(truncate(o.skip.Reason, 2000))
			}
			if o.skip != nil && o.skip.Final {
				// Trying again soon cannot help: continue as after a success.
				u.next = regularNext(s, def, now)
				final = true
			} else {
				var after time.Duration
				if o.skip != nil {
					after = o.skip.RetryAfter
				}
				n := now.Add(max(after, minSkipRetry))
				u.next = &n
				// The run that is due again works on the same event.
				if ev := nilIfNull(run.event); ev != nil {
					u.pendingEvent = mergeEvents(ev, s.PendingEvent)
				}
			}
		} else {
			u.lastStatus = new("completed")
			u.next = regularNext(s, def, now)
			final = true
		}
	case outcomeFailed:
		u.lastStatus = new("failed")
		u.lastError = new(o.errorText())
		if (s.Enabled || run.triggeredBy != TriggerManual) && retryAllowed(def, o, s.RetryAttempt) {
			retrying = true
			n := now.Add(def.Retry[s.RetryAttempt])
			u.next = &n
			u.retryAttempt = s.RetryAttempt + 1
			u.nextTrigger = new(TriggerRetry)
			if ev := nilIfNull(run.event); ev != nil {
				u.pendingEvent = mergeEvents(ev, s.PendingEvent)
			}
		} else {
			final = true
			u.consecutiveFailures = s.ConsecutiveFailures + 1
			u.retryAttempt = 0
			u.nextTrigger = nil
			u.next = regularNext(s, def, now)
			u.notify = o.code != CodeCancelled && !o.notified
		}
	}
	// The regular next run of an event schedule is due because an event
	// arrived during the run.
	if final && s.Timing.Kind == KindEvent && u.next != nil {
		u.nextTrigger = new(TriggerEvent)
	}
	// A request made during the run wins in every branch but shutdown,
	// which has already folded it in.
	if o.kind != outcomeShutdown && s.RerunRequested {
		n := now
		u.next = &n
		if s.IgnoreWindowOnce {
			u.nextTrigger = new(TriggerManual)
		} else {
			u.nextTrigger = new(TriggerTask)
		}
		u.rerunRequested = false
	}
	// once: disabled after success, final skip or final failure unless a
	// follow-up is due.
	if s.Timing.Kind == KindOnce && final && !s.RerunRequested && !retrying {
		u.enabled = false
		u.next = nil
		u.nextTrigger = nil
	}
	if !s.Enabled || s.Retired {
		u.next = nil
		u.nextTrigger = nil
		u.rerunRequested = false
		// An event kept for a schedule switched off during its run must
		// not start a run when it is switched on again.
		if s.Timing.Kind == KindEvent {
			u.pendingEvent = nil
		}
	}
	if u.nextTrigger == nil || *u.nextTrigger != TriggerManual {
		if s.DisabledRunRequestedAt == nil {
			u.requestedBy = nil
		}
		if u.next == nil || u.nextTrigger == nil {
			u.ignoreWindowOnce = false
		}
	}
	return u
}

// completion is one call of completeRun.
type completion struct {
	unstarted      *scheduleRow // state before a claim fenced before Run
	jobID          string
	expectedWorker string
	out            outcome
	progress       *int64
	meta           map[string]any
}

func (c completion) loadSchedule(ctx context.Context, tx pgx.Tx, scheduleID string) (scheduleRow, error) {
	// A fenced worker never called Run. Return its click, including
	// eligibility for a one-off. A later edit or cancellation wins.
	if before := c.unstarted; before != nil && before.DisabledRunRequestedAt != nil {
		if _, err := tx.Exec(ctx, `
				UPDATE task_schedules
				   SET last_run_at = $2, last_job_id = $3::uuid, disabled_run_requested_at = $4
				 WHERE id = $1::uuid AND last_job_id = $5::uuid AND NOT enabled AND NOT retired
				   AND updated_at = last_run_at`,
			before.ID, before.LastRunAt, before.LastJobID, before.DisabledRunRequestedAt, c.jobID); err != nil {
			return scheduleRow{}, fmt.Errorf("return unstarted request: %w", err)
		}
	}
	return scanSchedule(tx.QueryRow(ctx, `SELECT `+scheduleCols+` FROM task_schedules s WHERE s.id = $1::uuid FOR UPDATE`, scheduleID))
}

// completeRun ends a run row and updates its schedule in one transaction
// (§4.9). The run transition is conditional on status running and the
// expected worker; when it matches no row nothing else is written and false
// is returned.
func (e *Engine) completeRun(ctx context.Context, c completion) (bool, error) {
	ctx = dbaccount.System(ctx, dbaccount.Jobs)
	meta := c.meta
	if meta == nil {
		meta = map[string]any{}
	}
	if c.out.kind == outcomeSkipped {
		meta["skipped"] = true
		if c.out.skip != nil {
			meta["skip_reason"] = c.out.skip.Reason
		}
	}
	var errText *string
	if t := c.out.errorText(); t != "" {
		errText = &t
	}
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	var (
		run        runInfo
		scheduleID *string
		taskKey    *string
		trig       *string
		now        time.Time
	)
	// The schedule is locked before the run row. Deleting a schedule locks
	// it and then, through the foreign key background_jobs.schedule_id (ON
	// DELETE SET NULL), its run rows; the reverse order here would deadlock
	// with such a delete. A schedule deleted meanwhile is not found below.
	if _, err := tx.Exec(ctx, `
		SELECT 1 FROM task_schedules s
		 WHERE s.id = (SELECT j.schedule_id FROM background_jobs j WHERE j.id = $1::uuid)
		   FOR UPDATE OF s`, c.jobID); err != nil {
		return false, fmt.Errorf("lock schedule: %w", err)
	}
	err = tx.QueryRow(ctx, `
		UPDATE background_jobs
		   SET status = $3, finished_at = now(), error = $4,
		       metadata = COALESCE(metadata, '{}'::jsonb) || $5::jsonb,
		       progress_current = COALESCE($6, progress_current),
		       updated_at = now()
		 WHERE id = $1::uuid AND status = 'running' AND worker_id = $2
		RETURNING id::text, user_id, job_type, task_key, schedule_id::text, triggered_by, metadata->'event', started_at, now()`,
		c.jobID, c.expectedWorker, c.out.runStatus(), errText, mustJSON(meta), c.progress,
	).Scan(&run.jobID, &run.userID, &run.jobType, &taskKey, &scheduleID, &trig, &run.event, &run.startedAt, &now)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("complete run: %w", err)
	}
	if taskKey != nil {
		run.taskKey = *taskKey
	}
	if trig != nil {
		run.triggeredBy = *trig
	}
	def, _ := e.cat.Lookup(run.taskKey)

	notify := false
	deleteRow := c.out.traceless
	if scheduleID != nil {
		s, serr := c.loadSchedule(ctx, tx, *scheduleID)
		switch {
		case errors.Is(serr, pgx.ErrNoRows):
		case serr != nil:
			return false, fmt.Errorf("load schedule: %w", serr)
		default:
			u := planCompletion(s, def, c.out, run, now)
			notify = u.notify
			if _, err := tx.Exec(ctx, `
				UPDATE task_schedules
				   SET next_run_at = $2, next_trigger = $3, ignore_window_once = $4, rerun_requested = $5,
				       retry_attempt = $6, consecutive_failures = $7, last_status = $8, last_error = $9,
				       enabled = $10, pending_event = $11::jsonb, requested_by = $12::uuid, updated_at = now(),
				       disabled_run_requested_at = CASE WHEN disabled_run_requested_at IS NOT NULL THEN now() END
				 WHERE id = $1::uuid`,
				s.ID, u.next, u.nextTrigger, u.ignoreWindowOnce, u.rerunRequested, u.retryAttempt,
				u.consecutiveFailures, u.lastStatus, u.lastError, u.enabled, u.pendingEvent, u.requestedBy,
			); err != nil {
				return false, fmt.Errorf("update schedule: %w", err)
			}
			if c.out.kind == outcomeSuccess && def != nil && def.Hidden {
				if p := periodOf(s.Timing); s.Timing.Kind == KindInterval && p > 0 && p < time.Hour {
					deleteRow = true
				}
			}
			if deleteRow {
				// The schedule must not point at the deleted row.
				if _, err := tx.Exec(ctx, `UPDATE task_schedules SET last_job_id = NULL WHERE id = $1::uuid AND last_job_id = $2::uuid`,
					s.ID, run.jobID); err != nil {
					return false, fmt.Errorf("clear last job: %w", err)
				}
			}
		}
	} else if c.out.kind == outcomeFailed && c.out.code != CodeCancelled && !c.out.notified {
		notify = true
	}
	if deleteRow {
		if _, err := tx.Exec(ctx, `DELETE FROM background_jobs WHERE id = $1::uuid`, run.jobID); err != nil {
			return false, fmt.Errorf("delete run without a trace: %w", err)
		}
	}
	if def != nil && def.Ended != nil {
		end := def.Ended
		if def.Work.Purpose != "" && e.cfg.Accounts.Enabled() {
			end = func(ctx context.Context, sp pgx.Tx) error {
				return dbaccount.InSystem(ctx, sp, def.Work.Purpose, func(ctx context.Context) error { return def.Ended(ctx, sp) })
			}
		}
		if err := inSavepoint(ctx, tx, end); err != nil {
			slog.Warn("tasks: end hook failed", "job_id", run.jobID, "task", run.taskKey, "error", err)
		}
	}
	if run.userID == SystemUserID {
		if notify && e.hooks.NotifySystemFailure != nil {
			e.notifyInSavepoint(ctx, tx, SystemFailure{
				JobID: run.jobID, TaskKey: run.taskKey, JobType: run.jobType, ErrorText: c.out.errorText(),
			})
		}
	} else if send, failed := userRunNotice(def, c.out, run, notify); send && e.hooks.NotifyUserRun != nil {
		e.notifyUserInSavepoint(ctx, tx, UserRun{
			JobID: run.jobID, UserID: run.userID, TaskKey: run.taskKey, JobType: run.jobType, Failed: failed,
		})
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	label := run.taskKey
	e.metrics.RunsTotal.WithLabelValues(label, c.out.metricStatus()).Inc()
	e.metrics.RunDuration.WithLabelValues(label).Observe(now.Sub(run.startedAt).Seconds())
	return true, nil
}

// notifyInSavepoint runs the failure notification in a savepoint: the
// notification is best effort, so its failure is logged and rolled back
// without rolling back the completion.
func (e *Engine) notifyInSavepoint(ctx context.Context, tx pgx.Tx, f SystemFailure) {
	err := inSavepoint(ctx, tx, func(ctx context.Context, sp pgx.Tx) error {
		return e.hooks.NotifySystemFailure(ctx, sp, f)
	})
	if err != nil {
		slog.Warn("tasks: failure notification failed", "job_id", f.JobID, "task", f.TaskKey, "error", err)
	}
}

// userRunNotice decides whether the owner of a user-scope run is told that
// it ended, and whether as a failure. finalFailure is the completion's
// verdict that the run failed for good and should notify (not retried, not
// cancelled, not already notified by the task). A successful run notifies
// unless an event started it without the owner asking: such runs come
// unasked, so only their failures are worth a notification. Skips,
// shutdowns, runs without a trace and tasks with OwnNotices never notify.
func userRunNotice(def *Definition, o outcome, run runInfo, finalFailure bool) (send, failed bool) {
	if o.traceless || def != nil && def.OwnNotices {
		return false, false
	}
	switch o.kind {
	case outcomeSuccess:
		return !eventDriven(run), false
	case outcomeFailed:
		return finalFailure, true
	}
	return false, false
}

// eventDriven reports whether the run works on an event its owner did not
// ask for: it carries an event payload (also as a retry or after a restart)
// and was not requested by hand.
func eventDriven(run runInfo) bool {
	return nilIfNull(run.event) != nil && run.triggeredBy != TriggerManual
}

// notifyUserInSavepoint runs the owner notification in a savepoint, best
// effort like notifyInSavepoint.
func (e *Engine) notifyUserInSavepoint(ctx context.Context, tx pgx.Tx, r UserRun) {
	err := inSavepoint(ctx, tx, func(ctx context.Context, sp pgx.Tx) error {
		return e.hooks.NotifyUserRun(ctx, sp, r)
	})
	if err != nil {
		slog.Warn("tasks: owner notification failed", "job_id", r.JobID, "task", r.TaskKey, "error", err)
	}
}

// inSavepoint runs fn in a savepoint of tx: a failure of fn is rolled back
// without rolling back tx.
func inSavepoint(ctx context.Context, tx pgx.Tx, fn func(ctx context.Context, sp pgx.Tx) error) error {
	sp, err := tx.Begin(ctx)
	if err != nil {
		return err
	}
	if err = fn(ctx, sp); err == nil {
		err = sp.Commit(ctx)
	}
	if err != nil {
		_ = sp.Rollback(ctx)
	}
	return err
}

// completeWithRetry retries completeRun a few times on transient errors;
// the reaper covers what still fails. While the engine closes, the budget
// shrinks so the completion does not hold up the drain.
func (e *Engine) completeWithRetry(c completion) bool {
	for attempt := range 5 {
		closing := e.closing.Load()
		timeout := 30 * time.Second
		if closing {
			timeout = e.t.StatementTO
		}
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		ok, err := e.completeRun(ctx, c)
		cancel()
		if err == nil {
			return ok
		}
		slog.Warn("tasks: completing run failed", "job_id", c.jobID, "attempt", attempt+1, "error", err)
		if dbaccount.Refused(err) || closing && attempt >= 1 {
			return false
		}
		if !sleepCtx(e.hbCtx, time.Duration(attempt+1)*time.Second) {
			return false
		}
	}
	return false
}
