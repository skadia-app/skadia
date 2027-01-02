package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

// User-facing service of the engine (§10.3): the tasks a user may schedule,
// the user's own schedules and runs, and the direct start of a run. Every
// method is owner-scoped: a schedule or run of another user or of the system
// counts as not found.

// UserScheduleLimit is the number of schedules one user may have. Disabled
// once schedules count while pending or running. Direct starts (StartUserRun)
// and event schedules do not count.
const UserScheduleLimit = 10

// UserTaskInfo is one entry of the user's GET /tasks.
type UserTaskInfo struct {
	Key string `json:"key"`
	// ScheduleKinds are the timing kinds the user may give schedules of the
	// task (event schedules aside, see EventKeys).
	ScheduleKinds     []string `json:"schedule_kinds"`
	MinIntervalS      int64    `json:"min_interval_s"`
	EventMinIntervalS int64    `json:"event_min_interval_s"`
	// EventKeys are the events an event schedule of the task may follow.
	EventKeys []string `json:"event_keys"`
	Enabled   bool     `json:"enabled"`
	// DisabledReasonCode is set while the server configuration switches the
	// task off (TaskInfo.DisabledReasonCode).
	DisabledReasonCode string `json:"disabled_reason_code,omitempty"`
}

// StartResult answers a direct start (StartUserRun). Status is
// StatusRequested with the schedule that carries the run, or
// StatusAlreadyRunning with the schedule and, once it exists, the job of
// the run that is already waiting or running.
type StartResult struct {
	Status     string `json:"status"`
	ScheduleID string `json:"schedule_id,omitempty"`
	JobID      string `json:"job_id,omitempty"`
}

// userLockName is the advisory-lock name that serialises the schedule
// writes of one user across instances, so that two concurrent requests
// cannot both pass the limits.
func userLockName(userID string) string { return "skadia.tasks.user_schedules." + userID }

func lockUser(ctx context.Context, tx pgx.Tx, userID string) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, userLockName(userID))
	return err
}

func isUUID(s string) bool {
	_, err := uuid.Parse(s)
	return err == nil
}

// userTask returns the definition of a task users may schedule.
func (e *Engine) userTask(key string) (*Definition, error) {
	def, ok := e.cat.Lookup(key)
	if !ok || !userSchedulable(def) {
		return nil, notFound(ErrCodeUnknownTask)
	}
	return def, nil
}

func userSchedulable(def *Definition) bool {
	return def.Scope == ScopeUser && def.UserSchedulable && def.Locality == Cluster
}

// userNow returns the database clock and the user's zone, see
// database.ReadAccountTimeZone.
func userNow(ctx context.Context, q database.Querier, userID string) (time.Time, string, error) {
	zone, err := database.ReadAccountTimeZone(ctx, q, userID)
	if err != nil {
		return time.Time{}, "", err
	}
	var now time.Time
	if err := q.QueryRow(ctx, `SELECT now()`).Scan(&now); err != nil {
		return time.Time{}, "", err
	}
	return now, zone, nil
}

// ListUserTasks returns the tasks users may schedule (GET /tasks).
func (e *Engine) ListUserTasks() []UserTaskInfo {
	out := []UserTaskInfo{}
	for _, d := range e.cat.All() {
		if !userSchedulable(d) {
			continue
		}
		info := UserTaskInfo{
			Key: d.Key, ScheduleKinds: d.offeredKinds(), MinIntervalS: int64(d.MinInterval.Seconds()),
			EventMinIntervalS: int64(d.EventMinInterval.Seconds()), EventKeys: slices.Clone(d.EventKeys), Enabled: true,
		}
		if info.EventKeys == nil {
			info.EventKeys = []string{}
		}
		if d.Enabled != nil {
			if ok, _ := d.Enabled(); !ok {
				info.Enabled = false
				info.DisabledReasonCode = d.DisabledCode
				if info.DisabledReasonCode == "" {
					info.DisabledReasonCode = DisabledByServerConfig
				}
			}
		}
		out = append(out, info)
	}
	return out
}

// ListUserSchedules returns the user's own schedules (GET /task-schedules).
// The schedules of direct starts and once schedules that have run and ended
// are left out; their runs stay in the run history.
func (e *Engine) ListUserSchedules(ctx context.Context, userID string) ([]Schedule, error) {
	if !isUUID(userID) {
		return []Schedule{}, nil
	}
	return e.querySchedules(ctx, scheduleViewSelect+`
		WHERE s.scope = 'user' AND s.user_id = $1::uuid AND NOT s.interactive
		  AND NOT (s.kind = 'once' AND NOT s.enabled AND s.last_run_at IS NOT NULL
		           AND `+runningJobCol+` IS NULL)
		ORDER BY s.created_at, s.id`, userID)
}

// GetUserSchedule returns one of the user's own schedules, the schedule of
// a direct start included.
func (e *Engine) GetUserSchedule(ctx context.Context, userID, id string) (Schedule, error) {
	if !isUUID(userID) || !isUUID(id) {
		return Schedule{}, notFound(ErrCodeNotFound)
	}
	out, err := e.scanScheduleView(e.pool.QueryRow(ctx, scheduleViewSelect+`
		WHERE s.id = $1::uuid AND s.scope = 'user' AND s.user_id = $2::uuid`, id, userID))
	if errors.Is(err, pgx.ErrNoRows) {
		return Schedule{}, notFound(ErrCodeNotFound)
	}
	return out, err
}

// countsTowardLimit reports whether a timing requires a slot by itself.
// A direct click on a disabled one-off reserves its slot separately.
func countsTowardLimit(kind string, enabled, interactive bool) bool {
	return !interactive && kind != KindEvent && (kind != KindOnce || enabled)
}

// checkUserLimit refuses another counted schedule of the user when the
// limit is reached; excludeID is the schedule being changed.
func checkUserLimit(ctx context.Context, tx pgx.Tx, userID, excludeID string) error {
	var n int
	if err := tx.QueryRow(ctx, `
		SELECT count(*) FROM task_schedules s
		 WHERE scope = 'user' AND user_id = $1::uuid AND NOT interactive AND kind <> 'event'
		   AND NOT (kind = 'once' AND NOT enabled AND disabled_run_requested_at IS NULL
		            AND `+runningJobCol+` IS NULL)
		   AND id::text <> $2`, userID, excludeID).Scan(&n); err != nil {
		return err
	}
	if n >= UserScheduleLimit {
		return &Error{Class: ClassConflict, Code: ErrCodeScheduleLimit,
			Message: fmt.Sprintf("at most %d schedules per user", UserScheduleLimit),
			Details: map[string]any{"limit": UserScheduleLimit}}
	}
	return nil
}

// checkUserTiming applies the rules of user schedules to a normalized,
// non-event timing: the kind must be offered, a rhythm must not be tighter
// than MinInterval, and an enabled once schedule must lie in the future and
// keep MinInterval/4 from the user's last run of the task and from the
// user's other pending once schedules of it. A manual schedule has no timing
// to check: the run-now limits bound its runs. selfID is the schedule being
// changed ("" on create).
func checkUserTiming(ctx context.Context, tx pgx.Tx, def *Definition, userID, selfID string, t Timing, enabled bool, now time.Time) error {
	if err := checkKindOffered(def, t.Kind); err != nil {
		return err
	}
	switch t.Kind {
	case KindInterval, KindCalendar:
		if def.MinInterval > 0 && periodOf(t) < def.MinInterval {
			return &Error{Class: ClassUnprocessable, Code: ErrCodeIntervalBelowMinimum,
				Message: fmt.Sprintf("the schedule must not run more often than every %s", def.MinInterval),
				Details: map[string]any{"min_interval_s": int64(def.MinInterval.Seconds())}}
		}
	case KindOnce:
		if !enabled {
			return nil
		}
		if t.RunAt == nil || !t.RunAt.After(now) {
			return invalid(ErrCodeOncePast, "run_at lies in the past")
		}
		return checkOnceGap(ctx, tx, def, userID, selfID, *t.RunAt)
	case KindManual:
		// Started only by requests; RunNow and RuleRunNow bound them.
	}
	return nil
}

// checkOnceGap reads the last start and pending requests in one snapshot.
// A claim moves a request between the two tables in one transaction.
func checkOnceGap(ctx context.Context, tx pgx.Tx, def *Definition, userID, selfID string, at time.Time) error {
	gap := def.MinInterval / 4
	if gap <= 0 {
		return nil
	}
	var last *time.Time
	var pending bool
	if err := tx.QueryRow(ctx, `
		SELECT (SELECT max(started_at) FROM background_jobs WHERE task_key = $2 AND user_id = $1::text),
		       EXISTS (SELECT 1 FROM task_schedules
		                WHERE scope = 'user' AND user_id = $1::text::uuid AND task_key = $2 AND kind = 'once'
		                  AND NOT interactive AND id::text <> $3
		                  AND ((enabled AND run_at > $4 AND run_at < $5)
		                       OR ((disabled_run_requested_at IS NOT NULL OR (enabled AND next_trigger = 'manual'))
		                           AND now() > $4 AND now() < $5)))`,
		userID, def.Key, selfID, at.Add(-gap), at.Add(gap)).Scan(&last, &pending); err != nil {
		return err
	}
	conflict := "pending_once"
	if last != nil && at.Sub(*last) < gap {
		conflict = "last_run"
	} else if !pending {
		return nil
	}
	return &Error{Class: ClassUnprocessable, Code: ErrCodeOnceTooClose,
		Message: fmt.Sprintf("a single run must keep %s from the last and from other planned runs", gap),
		Details: map[string]any{"min_gap_s": int64(gap.Seconds()), "conflict": conflict}}
}

// checkEventTiming applies the rules of event schedules on create: the task
// must follow the event, and the user has at most one event schedule per
// task and event key.
func checkEventTiming(ctx context.Context, tx pgx.Tx, def *Definition, userID string, t Timing) error {
	if !slices.Contains(def.EventKeys, t.EventKey) {
		return invalid(ErrCodeInvalidTiming, "task %q cannot follow event %q", def.Key, t.EventKey)
	}
	var exists bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM task_schedules
		                WHERE scope = 'user' AND user_id = $1::uuid AND task_key = $2
		                  AND kind = 'event' AND event_key = $3)`,
		userID, def.Key, t.EventKey).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return conflict(ErrCodeEventScheduleExists, "an event schedule of this task already exists")
	}
	return nil
}

// CreateUserSchedule creates a schedule of the user (POST /task-schedules).
// The zone of a calendar timing defaults to the user's zone. An event
// timing ({kind: "event", event_key}) is accepted for the keys of the
// task's EventKeys, once per user, task and key, and does not count toward
// the limit.
func (e *Engine) CreateUserSchedule(ctx context.Context, userID string, in CreateScheduleInput) (Schedule, error) {
	if !isUUID(userID) {
		return Schedule{}, invalid(ErrCodeInvalidRequest, "invalid user")
	}
	def, err := e.userTask(in.TaskKey)
	if err != nil {
		return Schedule{}, err
	}
	params, err := validateParams(def, in.Params)
	if err != nil {
		return Schedule{}, err
	}
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		return Schedule{}, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := lockUser(ctx, tx, userID); err != nil {
		return Schedule{}, err
	}
	now, zone, err := userNow(ctx, tx, userID)
	if err != nil {
		return Schedule{}, err
	}
	timing, err := normalizeTimingIn(in.Timing, zone, now)
	if err != nil {
		return Schedule{}, err
	}
	if timing.Kind == KindEvent {
		err = checkEventTiming(ctx, tx, def, userID, timing)
	} else if err = checkUserTiming(ctx, tx, def, userID, "", timing, true, now); err == nil {
		err = checkUserLimit(ctx, tx, userID, "")
	}
	if err != nil {
		return Schedule{}, err
	}
	next, err := NextRun(timing, now)
	if err != nil {
		return Schedule{}, invalid(ErrCodeInvalidTiming, "%v", err)
	}
	var nextArg any
	if !next.IsZero() {
		nextArg = next
	}
	label := in.Label
	if label != nil && strings.TrimSpace(*label) == "" {
		label = nil
	}
	args := append([]any{def.Key, userID, label, params, nextArg}, timingArgs(timing)...)
	var id string
	if err := tx.QueryRow(ctx, `
		INSERT INTO task_schedules (task_key, scope, user_id, label, params, next_run_at, `+timingColumns+`)
		VALUES ($1, 'user', $2::uuid, $3, $4::jsonb, $5, `+timingValuesClause(6)+`)
		RETURNING id::text`, args...).Scan(&id); err != nil {
		return Schedule{}, fmt.Errorf("create user schedule: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Schedule{}, err
	}
	e.Poke()
	return e.GetSchedule(ctx, id)
}

// PatchUserSchedule edits a schedule of the user (PATCH
// /task-schedules/{id}). The rules of CreateUserSchedule are checked again
// when the timing changes or the schedule is enabled; the timing of an event
// schedule cannot be changed. Disabling an event schedule drops a pending
// event payload. The schedule of a direct start is not editable (not found).
func (e *Engine) PatchUserSchedule(ctx context.Context, userID, id string, in PatchScheduleInput) (Schedule, error) {
	if !isUUID(userID) || !isUUID(id) {
		return Schedule{}, notFound(ErrCodeNotFound)
	}
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		return Schedule{}, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := lockUser(ctx, tx, userID); err != nil {
		return Schedule{}, err
	}
	s, err := scanSchedule(tx.QueryRow(ctx, `SELECT `+scheduleCols+` FROM task_schedules s
		WHERE s.id = $1::uuid AND s.scope = 'user' AND s.user_id = $2::uuid FOR UPDATE`, id, userID))
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && s.Interactive) {
		return Schedule{}, notFound(ErrCodeNotFound)
	}
	if err != nil {
		return Schedule{}, err
	}
	running, err := ActiveRunID(ctx, tx, s.ID)
	if err != nil {
		return Schedule{}, err
	}
	if s.Retired {
		return Schedule{}, conflict(ErrCodeRetired, "schedule is retired")
	}
	def, known := e.cat.Lookup(s.TaskKey)
	if !known || !userSchedulable(def) {
		if in.Params != nil || in.Timing != nil || (in.Enabled != nil && *in.Enabled) {
			return Schedule{}, conflict(ErrCodeUnknownTask, "task %q is not known to this server", s.TaskKey)
		}
		def = nil
	}
	now, zone, err := userNow(ctx, tx, userID)
	if err != nil {
		return Schedule{}, err
	}

	label, params, timing, enabled := s.Label, []byte(s.Params), s.Timing, s.Enabled
	if in.Label != nil {
		if strings.TrimSpace(*in.Label) == "" {
			label = nil
		} else {
			label = in.Label
		}
	}
	if in.Params != nil {
		if params, err = validateParams(def, in.Params); err != nil {
			return Schedule{}, err
		}
	}
	timingChanged := false
	if in.Timing != nil {
		n, err := normalizeTimingIn(*in.Timing, zone, now)
		if err != nil {
			return Schedule{}, err
		}
		timingChanged = !sameTiming(n, s.Timing)
		if timingChanged && (n.Kind == KindEvent || s.Timing.Kind == KindEvent) {
			return Schedule{}, invalid(ErrCodeInvalidTiming, "the timing of an event schedule cannot be changed")
		}
		timing = n
	}
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	becameEnabled := enabled && !s.Enabled
	if timing.Kind != KindEvent && def != nil && (timingChanged || becameEnabled) {
		if err := checkUserTiming(ctx, tx, def, userID, s.ID, timing, enabled, now); err != nil {
			return Schedule{}, err
		}
	}
	if countsTowardLimit(timing.Kind, enabled, false) && !countsTowardLimit(s.Timing.Kind, s.Enabled, false) {
		if err := checkUserLimit(ctx, tx, userID, s.ID); err != nil {
			return Schedule{}, err
		}
	}
	st, err := planPatch(s, timing, in.Enabled, timingChanged, running != nil, now)
	if err != nil {
		return Schedule{}, err
	}
	return e.writePatch(ctx, tx, s.ID, label, params, timing, st)
}

// DeleteUserSchedule deletes a schedule of the user (DELETE
// /task-schedules/{id}). A run of it that is running continues; its run
// row stays in the history.
func (e *Engine) DeleteUserSchedule(ctx context.Context, userID, id string) error {
	if !isUUID(userID) || !isUUID(id) {
		return notFound(ErrCodeNotFound)
	}
	tag, err := e.pool.Exec(ctx, `DELETE FROM task_schedules WHERE id = $1::uuid AND scope = 'user' AND user_id = $2::uuid`, id, userID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return notFound(ErrCodeNotFound)
	}
	return nil
}

// UserRunNow requests a run of a schedule of the user (POST
// /task-schedules/{id}/run-now) with the rules of RunNow: refused while the
// schedule's last run started less than MinInterval/4 ago (429).
func (e *Engine) UserRunNow(ctx context.Context, userID, id string) (RequestResult, error) {
	if !isUUID(userID) {
		return RequestResult{}, notFound(ErrCodeNotFound)
	}
	s, _, err := e.loadSchedule(ctx, id)
	if err != nil {
		return RequestResult{}, err
	}
	if s.Scope != ScopeUser || s.UserID == nil || *s.UserID != userID || s.Interactive {
		return RequestResult{}, notFound(ErrCodeNotFound)
	}
	return e.RunNow(ctx, id, userID)
}

// PreviewUserTiming returns the next three run times of t, with the user's
// zone as the default zone (POST /task-schedules/preview).
func (e *Engine) PreviewUserTiming(ctx context.Context, userID string, t Timing) ([]time.Time, error) {
	if !isUUID(userID) {
		return nil, invalid(ErrCodeInvalidRequest, "invalid user")
	}
	now, zone, err := userNow(ctx, e.pool, userID)
	if err != nil {
		return nil, err
	}
	n, err := normalizeTimingIn(t, zone, now)
	if err != nil {
		return nil, err
	}
	runs, err := NextRuns(n, now, 3)
	if err != nil {
		return nil, invalid(ErrCodeInvalidTiming, "%v", err)
	}
	return runs, nil
}

// ListUserRuns returns the user's own engine runs newest first (GET
// /task-runs); f.UserID and f.Scope are set by it.
func (e *Engine) ListUserRuns(ctx context.Context, userID string, f RunFilter) ([]Run, error) {
	if !isUUID(userID) {
		return []Run{}, nil
	}
	f.UserID, f.Scope, f.IncludeHidden = userID, "", true
	return e.ListRuns(ctx, f)
}

// CancelUserRun requests the cancellation of one of the user's running jobs
// (POST /task-runs/{id}/cancel): engine runs and cancellable jobs started by
// handlers alike. A job of another user or of the system is not found; then
// the rules of CancelRun apply.
func (e *Engine) CancelUserRun(ctx context.Context, userID, id string) error {
	if !isUUID(userID) {
		return notFound(ErrCodeNotFound)
	}
	return e.cancelRun(ctx, id, userID)
}

// StartUserRun starts a run of the user-scope task taskKey for its owner
// directly (the "start" of a page): it creates a once schedule due now,
// marked interactive, and pokes the engine. Such schedules are hidden from
// the schedule list and exempt from the limits; the run starts with the
// next claim pass of a task worker (up to its claim interval when this
// instance is not one).
//
// While a run of the task's job type of the user runs, or a direct start
// of the task still waits for its run (also one the scheduler starts again
// after a server shutdown), nothing is created and the answer is
// StatusAlreadyRunning with that schedule and job. A direct start whose
// run failed and waits for its retry is started again now with params.
//
// The user keeps one direct-start schedule per task: a finished one (its
// once run ended, so it is disabled) is enabled again with params instead
// of adding a row per start, and its runs stay linked to it. The owner may
// withdraw a waiting direct start with DeleteUserSchedule.
func (e *Engine) StartUserRun(ctx context.Context, userID, taskKey string, params json.RawMessage) (StartResult, error) {
	if !isUUID(userID) {
		return StartResult{}, invalid(ErrCodeInvalidRequest, "invalid user")
	}
	def, ok := e.cat.Lookup(taskKey)
	if !ok || def.Scope != ScopeUser || def.Locality != Cluster {
		return StartResult{}, notFound(ErrCodeUnknownTask)
	}
	if def.Enabled != nil {
		if ok, reason := def.Enabled(); !ok {
			return StartResult{}, conflict(ErrCodeTaskDisabled, "task is switched off by the server configuration: %s", reason)
		}
	}
	params, err := validateParams(def, params)
	if err != nil {
		return StartResult{}, err
	}
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		return StartResult{}, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := lockUser(ctx, tx, userID); err != nil {
		return StartResult{}, err
	}
	var jobID string
	var jobSchedule *string
	err = tx.QueryRow(ctx, `
		SELECT id::text, schedule_id::text FROM background_jobs
		 WHERE user_id = $1 AND job_type = $2 AND status = 'running'
		 ORDER BY started_at LIMIT 1`, userID, def.JobType).Scan(&jobID, &jobSchedule)
	switch {
	case err == nil:
		res := StartResult{Status: StatusAlreadyRunning, JobID: jobID}
		if jobSchedule != nil {
			res.ScheduleID = *jobSchedule
		}
		return res, nil
	case !errors.Is(err, pgx.ErrNoRows):
		return StartResult{}, err
	}
	var (
		pendingID   string
		enabled     bool
		due         bool
		nextTrigger *string
	)
	err = tx.QueryRow(ctx, `
		SELECT id::text, enabled, next_run_at IS NOT NULL, next_trigger FROM task_schedules
		 WHERE scope = 'user' AND user_id = $1::uuid AND task_key = $2 AND interactive AND NOT retired
		 ORDER BY enabled DESC, created_at DESC LIMIT 1
		 FOR UPDATE`, userID, def.Key).Scan(&pendingID, &enabled, &due, &nextTrigger)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		if err := tx.QueryRow(ctx, `
			INSERT INTO task_schedules (task_key, scope, user_id, params, interactive, kind, run_at, next_run_at,
			                            next_trigger, ignore_window_once, requested_by)
			VALUES ($1, 'user', $2::uuid, $3::jsonb, true, 'once', now(), now(), 'manual', true, $2::uuid)
			RETURNING id::text`, def.Key, userID, params).Scan(&pendingID); err != nil {
			return StartResult{}, fmt.Errorf("create direct start: %w", err)
		}
	case err != nil:
		return StartResult{}, err
	default:
		// A claim that committed after the check above has started a run
		// of this schedule: the lock waited for it, the row is current.
		running, err := ActiveRunID(ctx, tx, pendingID)
		if err != nil {
			return StartResult{}, err
		}
		if running != nil {
			return StartResult{Status: StatusAlreadyRunning, ScheduleID: pendingID, JobID: *running}, nil
		}
		retryWait := nextTrigger != nil && *nextTrigger == TriggerRetry
		if enabled && due && !retryWait {
			return StartResult{Status: StatusAlreadyRunning, ScheduleID: pendingID}, nil
		}
		// A failed run that waits for its retry, or a finished direct
		// start: start it again now, as a fresh start with the new params.
		if _, err := tx.Exec(ctx, `
			UPDATE task_schedules
			   SET params = $2::jsonb, enabled = true, run_at = now(), next_run_at = now(), next_trigger = 'manual',
			       ignore_window_once = true, requested_by = $3::uuid, retry_attempt = 0, rerun_requested = false,
			       updated_at = now()
			 WHERE id = $1::uuid`, pendingID, params, userID); err != nil {
			return StartResult{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return StartResult{}, err
	}
	e.Poke()
	return StartResult{Status: StatusRequested, ScheduleID: pendingID}, nil
}

// StartUserRun starts a run for its owner through the default engine
// (Engine.StartUserRun).
func StartUserRun(ctx context.Context, userID, taskKey string, params json.RawMessage) (StartResult, error) {
	e := defaultEngine.Load()
	if e == nil {
		return StartResult{}, ErrNoEngine
	}
	return e.StartUserRun(ctx, userID, taskKey, params)
}

// OwnerActive is the production Hooks.UserPermitted: the owner of a user
// schedule must have an active account that is not deleted. A schedule of
// an owner that fails it is disabled at claim with owner_not_permitted.
func OwnerActive(ctx context.Context, tx pgx.Tx, userID string, _ *Definition) (bool, error) {
	var active bool
	err := tx.QueryRow(ctx, `SELECT is_active IS TRUE AND deleted_at IS NULL FROM users WHERE id = $1::uuid`, userID).Scan(&active)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return active, err
}
