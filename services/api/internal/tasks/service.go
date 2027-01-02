package tasks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/publicerr"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

// ---------------------------------------------------------------------------
// API shapes (§4.10)
// ---------------------------------------------------------------------------

// TaskInfo is one entry of GET /tasks.
type TaskInfo struct {
	Key             string   `json:"key"`
	JobType         string   `json:"job_type"`
	Scope           string   `json:"scope"`
	Locality        string   `json:"locality"`
	Resource        string   `json:"resource"`
	Requests        []string `json:"requests"`
	Hidden          bool     `json:"hidden"`
	UserSchedulable bool     `json:"user_schedulable"`
	MinIntervalS    int64    `json:"min_interval_s"`
	Enabled         bool     `json:"enabled"`
	DisabledReason  string   `json:"disabled_reason,omitempty"`
	// DisabledReasonCode is a stable code for DisabledReason: the
	// definition's DisabledCode, else DisabledByServerConfig; empty while the
	// task is enabled.
	DisabledReasonCode string       `json:"disabled_reason_code,omitempty"`
	InstanceEveryS     int64        `json:"instance_every_s,omitempty"`
	ParamFields        []ParamField `json:"param_fields"`
	// ScheduleKinds are the timing kinds admins may give schedules of the
	// task, in API order (once, interval, calendar); a kind not listed is
	// refused with 422 schedule_kind_not_offered.
	ScheduleKinds []string `json:"schedule_kinds"`
}

// Schedule is the API shape of a task_schedules row.
type Schedule struct {
	ID                  string          `json:"id"`
	TaskKey             string          `json:"task_key"`
	Builtin             bool            `json:"builtin"`
	TimingLocked        bool            `json:"timing_locked"`
	Required            bool            `json:"required"`
	Retired             bool            `json:"retired"`
	Label               *string         `json:"label"`
	Params              json.RawMessage `json:"params"`
	Timing              Timing          `json:"timing"`
	Enabled             bool            `json:"enabled"`
	RunNowAllowed       bool            `json:"run_now_allowed"`
	RunNowPending       bool            `json:"run_now_pending"`
	NextRunAt           *time.Time      `json:"next_run_at"`
	LastRunAt           *time.Time      `json:"last_run_at"`
	LastStatus          *string         `json:"last_status"`
	LastError           *string         `json:"last_error"`
	LastJobID           *string         `json:"last_job_id"`
	ConsecutiveFailures int             `json:"consecutive_failures"`
	RunningJobID        *string         `json:"running_job_id"`
	RerunRequested      bool            `json:"rerun_requested"`
	OwnerUserID         *string         `json:"owner_user_id,omitempty"`
	// Owner names the owner of a user-scope schedule; nil for system ones.
	Owner *Owner `json:"owner,omitempty"`
	// Interactive marks the once schedule that carries a run its owner
	// started directly (StartUserRun); such schedules are hidden from the
	// owner's schedule list.
	Interactive bool `json:"interactive,omitempty"`
	// LastMessageCode and LastParams are the message of the last run, as
	// Run.MessageCode and Run.Params report it; null and {} without one.
	LastMessageCode *string         `json:"last_message_code"`
	LastParams      json.RawMessage `json:"last_params"`
}

// Run is the API shape of an engine run (background_jobs row with task_key).
type Run struct {
	ID              string          `json:"id"`
	TaskKey         string          `json:"task_key"`
	ScheduleID      *string         `json:"schedule_id"`
	TriggeredBy     *string         `json:"triggered_by"`
	Attempt         int             `json:"attempt"`
	Status          string          `json:"status"`
	Phase           *string         `json:"phase"`
	ProgressCurrent int64           `json:"progress_current"`
	ProgressTotal   int64           `json:"progress_total"`
	StartedAt       time.Time       `json:"started_at"`
	FinishedAt      *time.Time      `json:"finished_at"`
	Error           *string         `json:"error"`
	MessageCode     *string         `json:"message_code"`
	Params          json.RawMessage `json:"params"`
	WorkerID        *string         `json:"worker_id"`
	Cancellable     bool            `json:"cancellable"`
	// Skipped marks a run that ended without work (completed, SkippedError);
	// SkipReason is its reason.
	Skipped    bool    `json:"skipped"`
	SkipReason *string `json:"skip_reason"`
	// CancelRequested is true once a cancellation was requested for a
	// running run; the owning worker stops it at its next heartbeat.
	CancelRequested bool `json:"cancel_requested"`
	// Owner names the user a user-scope run belongs to; nil for system runs.
	Owner *Owner `json:"owner,omitempty"`
}

// Owner is the user a user-scope schedule or run belongs to.
type Owner struct {
	ID          string  `json:"id"`
	Username    string  `json:"username"`
	DisplayName *string `json:"display_name"`
}

// DisabledByServerConfig is TaskInfo.DisabledReasonCode of a task that the
// server configuration switched off (Definition.Enabled).
const DisabledByServerConfig = "server_config"

// Worker is one entry of GET /task-workers.
type Worker struct {
	WorkerID    string    `json:"worker_id"`
	Hostname    string    `json:"hostname"`
	StartedAt   time.Time `json:"started_at"`
	HeartbeatAt time.Time `json:"heartbeat_at"`
	Alive       bool      `json:"alive"`
	RunsTasks   bool      `json:"runs_tasks"`
	Volumes     []string  `json:"volumes"`
}

// Settings is the body of GET /task-settings: an object keyed by the
// setting keys.
type Settings struct {
	Timezone               string                     `json:"tasks.timezone"`
	MaintenanceWindow      settings.MaintenanceWindow `json:"tasks.maintenance_window"`
	MinFreeDiskGB          int64                      `json:"tasks.min_free_disk_gb"`
	DatabaseOnDataVolume   bool                       `json:"tasks.database_on_data_volume"`
	GeodataMaxRuntimeHours int                        `json:"tasks.geodata_max_runtime_hours"`
}

// SettingsInput is the body of PUT /task-settings: the full object of
// Settings; every key is required.
type SettingsInput struct {
	Timezone               *string                     `json:"tasks.timezone"`
	MaintenanceWindow      *settings.MaintenanceWindow `json:"tasks.maintenance_window"`
	MinFreeDiskGB          *int64                      `json:"tasks.min_free_disk_gb"`
	DatabaseOnDataVolume   *bool                       `json:"tasks.database_on_data_volume"`
	GeodataMaxRuntimeHours *int                        `json:"tasks.geodata_max_runtime_hours"`
}

// SettingsWriter persists settings; *settings.SettingsStore satisfies it.
type SettingsWriter interface {
	Put(ctx context.Context, updates map[string]*string, adminID string) (map[string]string, error)
}

// CreateScheduleInput is the body of POST /task-schedules.
type CreateScheduleInput struct {
	TaskKey string          `json:"task_key"`
	Label   *string         `json:"label,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Timing  Timing          `json:"timing"`
}

// PatchScheduleInput is the body of PATCH /task-schedules/{id}; nil fields
// stay. Label set to an empty string clears it.
type PatchScheduleInput struct {
	Label   *string         `json:"label,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Timing  *Timing         `json:"timing,omitempty"`
	Enabled *bool           `json:"enabled,omitempty"`
}

// RunFilter is the query of GET /task-runs.
type RunFilter struct {
	TaskKey       string
	ScheduleID    string
	Status        string
	IncludeHidden bool
	Limit         int
	Before        string // cursor "<started_at RFC3339>,<id>"
	// UserID limits the list to the runs of one user (background_jobs.user_id).
	UserID string
	// Scope limits the list to system runs ("system") or to runs of any user
	// ("user"); "" lists both.
	Scope string
}

// ---------------------------------------------------------------------------
// Tasks
// ---------------------------------------------------------------------------

// ListTasks returns the catalogue (GET /tasks).
func (e *Engine) ListTasks() []TaskInfo {
	defs := e.cat.All()
	out := make([]TaskInfo, 0, len(defs))
	for _, d := range defs {
		ti := TaskInfo{
			Key: d.Key, JobType: d.JobType, Scope: d.Scope, Locality: d.Locality.String(), Resource: d.Resource,
			Requests: d.Requests, Hidden: d.Hidden, UserSchedulable: d.UserSchedulable,
			MinIntervalS: int64(d.MinInterval.Seconds()), Enabled: true, ParamFields: d.ParamFields,
			ScheduleKinds: d.offeredKinds(),
		}
		if ti.Requests == nil {
			ti.Requests = []string{}
		}
		if ti.ParamFields == nil {
			ti.ParamFields = []ParamField{}
		}
		if d.Enabled != nil {
			ti.Enabled, ti.DisabledReason = d.Enabled()
			if ti.Enabled {
				ti.DisabledReason = ""
			} else {
				ti.DisabledReasonCode = d.DisabledCode
				if ti.DisabledReasonCode == "" {
					ti.DisabledReasonCode = DisabledByServerConfig
				}
			}
		}
		if d.Locality == Instance {
			ti.InstanceEveryS = int64(d.InstanceEvery.Seconds())
		}
		out = append(out, ti)
	}
	return out
}

// ---------------------------------------------------------------------------
// Schedules
// ---------------------------------------------------------------------------

// lastRunCols is appended to scheduleCols (and runningJobCol) where the API
// shape needs the message of the last run.
var lastRunCols = `(SELECT ` + runMessageCodeExpr + ` FROM background_jobs j WHERE j.id = s.last_job_id),
	(SELECT ` + runParamsExpr + ` FROM background_jobs j WHERE j.id = s.last_job_id)`

// runEngineFailureExpr is true for a run that failed with an engine code
// (columns of background_jobs aliased j).
var runEngineFailureExpr = `j.status = 'failed' AND j.error = ANY('{` + engineCodesLiteral + `}'::text[])`

// runMessageCodeExpr is the message key of a run: the engine code of a
// failure, else the run's own message key. The engine code wins: the run
// may have set an informational message before it was cancelled, timed out
// or stopped, and that message must not hide why it ended (columns of
// background_jobs aliased j).
var runMessageCodeExpr = `CASE WHEN ` + runEngineFailureExpr + ` THEN j.error ELSE j.metadata->>'message_code' END`

// runParamsExpr is the params of runMessageCodeExpr's message: none for an
// engine code, else the run's own.
var runParamsExpr = `CASE WHEN ` + runEngineFailureExpr + ` THEN NULL ELSE j.metadata->'params' END`

// scheduleOwnerJoin joins the owner of a user-scope schedule (aliased s) as
// u; scheduleOwnerCols selects its columns for scheduleView.
const (
	scheduleOwnerJoin = `LEFT JOIN users u ON s.scope = 'user' AND u.id = s.user_id`
	scheduleOwnerCols = `u.id::text, u.username, u.display_name`
)

// scheduleView is a schedule row with what the API shape adds to it.
type scheduleView struct {
	scheduleRow
	lastMessageCode *string
	lastParams      []byte
	ownerID         *string
	ownerName       *string
	ownerDisplay    *string
}

// viewDest returns the scan destinations of runningJobCol, lastRunCols and
// scheduleOwnerCols, in this order, after scheduleCols.
func (v *scheduleView) viewDest(running **string) []any {
	return []any{running, &v.lastMessageCode, &v.lastParams, &v.ownerID, &v.ownerName, &v.ownerDisplay}
}

// scheduleViewSelect selects a scheduleView from task_schedules aliased s.
var scheduleViewSelect = `SELECT ` + scheduleCols + `, ` + runningJobCol + `, ` + lastRunCols + `, ` + scheduleOwnerCols + `
	FROM task_schedules s ` + scheduleOwnerJoin

func (e *Engine) toScheduleView(v scheduleView) Schedule {
	out := e.toSchedule(v.scheduleRow)
	out.LastMessageCode = v.lastMessageCode
	if len(v.lastParams) > 0 && string(v.lastParams) != "null" {
		out.LastParams = v.lastParams
	}
	if v.ownerID != nil {
		out.Owner = &Owner{ID: *v.ownerID, DisplayName: v.ownerDisplay}
		if v.ownerName != nil {
			out.Owner.Username = *v.ownerName
		}
	}
	return out
}

// scanScheduleView scans one row selected with scheduleViewSelect.
func (e *Engine) scanScheduleView(row rowScanner) (Schedule, error) {
	var v scheduleView
	var running *string
	s, err := scanSchedule(row, v.viewDest(&running)...)
	if err != nil {
		return Schedule{}, err
	}
	s.RunningJobID = running
	v.scheduleRow = s
	return e.toScheduleView(v), nil
}

func (e *Engine) toSchedule(s scheduleRow) Schedule {
	def, _ := e.cat.Lookup(s.TaskKey)
	out := Schedule{
		ID: s.ID, TaskKey: s.TaskKey, Builtin: s.BuiltinKey != nil, Retired: s.Retired, Label: s.Label,
		Params: s.Params, Timing: s.Timing, Enabled: s.Enabled, NextRunAt: s.NextRunAt, LastRunAt: s.LastRunAt,
		LastStatus: s.LastStatus, LastError: s.LastError, LastJobID: s.LastJobID,
		ConsecutiveFailures: s.ConsecutiveFailures, RunningJobID: s.RunningJobID,
		RerunRequested: s.RerunRequested, Interactive: s.Interactive,
		RunNowAllowed: s.checkRequest(directRunNow) == nil,
		RunNowPending: s.DisabledRunRequestedAt != nil || (s.Enabled && s.IgnoreWindowOnce &&
			(s.RerunRequested || (s.NextTrigger != nil && *s.NextTrigger == TriggerManual))),
	}
	if len(out.Params) == 0 {
		out.Params = json.RawMessage("{}")
	}
	out.LastParams = json.RawMessage("{}")
	if s.Scope == ScopeUser {
		out.OwnerUserID = s.UserID
	}
	if out.Builtin && def != nil && def.Builtin != nil && def.Builtin.Key == *s.BuiltinKey {
		out.TimingLocked = def.Builtin.TimingFromConfig
		out.Required = def.Builtin.Required
	}
	return out
}

// GetSchedule returns one schedule.
func (e *Engine) GetSchedule(ctx context.Context, id string) (Schedule, error) {
	if _, err := uuid.Parse(id); err != nil {
		return Schedule{}, notFound(ErrCodeNotFound)
	}
	out, err := e.scanScheduleView(e.pool.QueryRow(ctx, scheduleViewSelect+` WHERE s.id = $1::uuid`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return Schedule{}, notFound(ErrCodeNotFound)
	}
	return out, err
}

// ListSchedules returns the schedules of scope ("system", "user" or "" for both).
func (e *Engine) ListSchedules(ctx context.Context, scope string) ([]Schedule, error) {
	if scope != "" && scope != ScopeSystem && scope != ScopeUser {
		return nil, invalid(ErrCodeInvalidRequest, "scope must be system or user")
	}
	return e.querySchedules(ctx, scheduleViewSelect+`
		WHERE ($1 = '' OR s.scope = $1)
		ORDER BY s.task_key, s.created_at, s.id`, scope)
}

// querySchedules runs a query that starts with scheduleViewSelect.
func (e *Engine) querySchedules(ctx context.Context, sql string, args ...any) ([]Schedule, error) {
	rows, err := e.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Schedule{}
	for rows.Next() {
		sched, err := e.scanScheduleView(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sched)
	}
	return out, rows.Err()
}

// normalizeTiming applies defaults (zone from tasks.timezone, anchor = today)
// and validates.
func (e *Engine) normalizeTiming(t Timing, now time.Time) (Timing, error) {
	zone, _ := EffectiveTimezone(e.cfg.Settings)
	return normalizeTimingIn(t, zone, now)
}

// normalizeTimingIn applies defaults with zone as the default zone and
// validates.
func normalizeTimingIn(t Timing, zone string, now time.Time) (Timing, error) {
	n := t.Normalize(zone, now)
	if err := n.Validate(); err != nil {
		return n, invalid(ErrCodeInvalidTiming, "%s", strings.TrimPrefix(err.Error(), ErrInvalidTiming.Error()+": "))
	}
	return n, nil
}

// PreviewTiming returns the next three run times of t (POST /task-schedules/preview).
func (e *Engine) PreviewTiming(t Timing) ([]time.Time, error) {
	now := e.now()
	n, err := e.normalizeTiming(t, now)
	if err != nil {
		return nil, err
	}
	runs, err := NextRuns(n, now, 3)
	if err != nil {
		return nil, invalid(ErrCodeInvalidTiming, "%v", err)
	}
	return runs, nil
}

func validateParams(def *Definition, raw json.RawMessage) (json.RawMessage, error) {
	if len(bytes.TrimSpace(raw)) == 0 || string(bytes.TrimSpace(raw)) == "null" {
		raw = json.RawMessage("{}")
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return nil, invalid(ErrCodeInvalidParams, "params must be a JSON object")
	}
	if def.ValidateParams != nil {
		if err := def.ValidateParams(raw); err != nil {
			return nil, invalid(ErrCodeInvalidParams, "%v", err)
		}
	}
	return raw, nil
}

// mergeParamFields validates a built-in's params patch against ParamFields
// and merges it into current.
func mergeParamFields(def *Definition, current, patch json.RawMessage) (json.RawMessage, error) {
	var p map[string]any
	if err := json.Unmarshal(patch, &p); err != nil || p == nil {
		return nil, invalid(ErrCodeInvalidParams, "params must be a JSON object")
	}
	cur := map[string]any{}
	if len(current) > 0 {
		_ = json.Unmarshal(current, &cur)
	}
	for k, v := range p {
		idx := slices.IndexFunc(def.ParamFields, func(f ParamField) bool { return f.Key == k })
		if idx < 0 {
			return nil, conflict(ErrCodeBuiltin, "param %q is not editable", k)
		}
		f := def.ParamFields[idx]
		switch f.Kind {
		case ParamKindBool:
			if _, ok := v.(bool); !ok {
				return nil, invalid(ErrCodeInvalidParams, "param %q must be a boolean", k)
			}
		case ParamKindEnum:
			s, ok := v.(string)
			if !ok || !slices.Contains(f.Options, s) {
				return nil, invalid(ErrCodeInvalidParams, "param %q must be one of %s", k, strings.Join(f.Options, ", "))
			}
		}
		cur[k] = v
	}
	merged := mustJSON(cur)
	if def.ValidateParams != nil {
		if err := def.ValidateParams(merged); err != nil {
			return nil, invalid(ErrCodeInvalidParams, "%v", err)
		}
	}
	return merged, nil
}

// checkKindOffered refuses a timing kind the task does not offer for admin
// schedules (Definition.ScheduleKinds) with 422 schedule_kind_not_offered.
func checkKindOffered(def *Definition, kind string) error {
	if def.OffersKind(kind) {
		return nil
	}
	return unprocessable(ErrCodeKindNotOffered, "task %q offers no %s schedules", def.Key, kind)
}

// CreateSchedule creates a system-scope schedule (POST /task-schedules).
func (e *Engine) CreateSchedule(ctx context.Context, in CreateScheduleInput) (Schedule, error) {
	def, ok := e.cat.Lookup(in.TaskKey)
	if !ok {
		return Schedule{}, notFound(ErrCodeUnknownTask)
	}
	if def.Scope != ScopeSystem || def.Locality != Cluster {
		return Schedule{}, invalid(ErrCodeInvalidRequest, "task %q cannot have admin schedules", def.Key)
	}
	var now time.Time
	if err := e.pool.QueryRow(ctx, `SELECT now()`).Scan(&now); err != nil {
		return Schedule{}, err
	}
	timing, err := e.normalizeTiming(in.Timing, now)
	if err != nil {
		return Schedule{}, err
	}
	if timing.Kind == KindEvent {
		return Schedule{}, invalid(ErrCodeInvalidTiming, "event schedules cannot be created here")
	}
	if err := checkKindOffered(def, timing.Kind); err != nil {
		return Schedule{}, err
	}
	if timing.Kind == KindOnce && !timing.RunAt.After(now) {
		return Schedule{}, invalid(ErrCodeOncePast, "run_at lies in the past")
	}
	params, err := validateParams(def, in.Params)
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
	args := append([]any{def.Key, label, params, nextArg}, timingArgs(timing)...)
	var id string
	if err := e.pool.QueryRow(ctx, `
		INSERT INTO task_schedules (task_key, scope, label, params, next_run_at, `+timingColumns+`)
		VALUES ($1, 'system', $2, $3::jsonb, $4, `+timingValuesClause(5)+`)
		RETURNING id::text`, args...).Scan(&id); err != nil {
		return Schedule{}, fmt.Errorf("create schedule: %w", err)
	}
	e.Poke()
	return e.GetSchedule(ctx, id)
}

// PatchSchedule edits a schedule (PATCH /task-schedules/{id}).
func (e *Engine) PatchSchedule(ctx context.Context, id string, in PatchScheduleInput) (Schedule, error) {
	if _, err := uuid.Parse(id); err != nil {
		return Schedule{}, notFound(ErrCodeNotFound)
	}
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		return Schedule{}, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var now time.Time
	s, err := scanSchedule(tx.QueryRow(ctx, `SELECT `+scheduleCols+`, now()
		FROM task_schedules s WHERE s.id = $1::uuid FOR UPDATE`, id), &now)
	if errors.Is(err, pgx.ErrNoRows) {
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
	if s.Scope == ScopeUser {
		if in.Label != nil || in.Params != nil || in.Timing != nil || in.Enabled == nil || *in.Enabled {
			return Schedule{}, conflict(ErrCodeUserScope, "user schedules can only be disabled")
		}
	}
	builtin := s.BuiltinKey != nil
	var bdef *BuiltinSchedule
	if builtin && known && def.Builtin != nil && def.Builtin.Key == *s.BuiltinKey {
		bdef = def.Builtin
	}
	if !known && (in.Params != nil || in.Timing != nil || (in.Enabled != nil && *in.Enabled)) {
		return Schedule{}, conflict(ErrCodeUnknownTask, "task %q is not known to this server", s.TaskKey)
	}
	if builtin {
		if in.Label != nil {
			return Schedule{}, conflict(ErrCodeBuiltin, "built-in schedules have no label")
		}
		if in.Timing != nil && bdef != nil && bdef.TimingFromConfig {
			return Schedule{}, conflict(ErrCodeTimingLocked, "the timing of this schedule is set by the server configuration")
		}
		if in.Enabled != nil && !*in.Enabled && bdef != nil && bdef.Required {
			return Schedule{}, conflict(ErrCodeRequired, "this schedule cannot be disabled")
		}
	}

	label, params, timing := s.Label, s.Params, s.Timing
	timingChanged := false
	if in.Label != nil {
		if strings.TrimSpace(*in.Label) == "" {
			label = nil
		} else {
			label = in.Label
		}
	}
	if in.Params != nil {
		if builtin {
			if params, err = mergeParamFields(def, s.Params, in.Params); err != nil {
				return Schedule{}, err
			}
		} else if params, err = validateParams(def, in.Params); err != nil {
			return Schedule{}, err
		}
	}
	if in.Timing != nil {
		n, err := e.normalizeTiming(*in.Timing, now)
		if err != nil {
			return Schedule{}, err
		}
		if n.Kind != s.Timing.Kind && (n.Kind == KindEvent || s.Timing.Kind == KindEvent) {
			return Schedule{}, invalid(ErrCodeInvalidTiming, "event timing cannot be changed here")
		}
		if !builtin {
			if err := checkKindOffered(def, n.Kind); err != nil {
				return Schedule{}, err
			}
		}
		timingChanged = !sameTiming(n, s.Timing)
		timing = n
	}
	st, err := planPatch(s, timing, in.Enabled, timingChanged, running != nil, now)
	if err != nil {
		return Schedule{}, err
	}
	return e.writePatch(ctx, tx, s.ID, label, params, timing, st)
}

// patchedState is the due state of a schedule after a PATCH.
type patchedState struct {
	cancelRequest bool
	enabled       bool
	next          *time.Time
	nextTrigger   *string
	rerun         bool
	retryAttempt  int
}

// planPatch computes the due state of schedule s after a PATCH that leaves
// it with timing and enabled (§4.5 enable / disable). active says whether a
// run of it is running: completion then computes the next time.
func planPatch(s scheduleRow, timing Timing, switchTo *bool, timingChanged, active bool, now time.Time) (patchedState, error) {
	enabled := s.Enabled
	if switchTo != nil {
		enabled = *switchTo
	}
	st := patchedState{enabled: enabled, next: s.NextRunAt, nextTrigger: s.NextTrigger, rerun: s.RerunRequested,
		retryAttempt: s.RetryAttempt}
	becameEnabled := enabled && !s.Enabled
	// A pending request takes precedence over the date, but changing or
	// enabling a once schedule must still validate its date.
	if !active && enabled && timing.Kind == KindOnce && (becameEnabled || timingChanged) &&
		(timing.RunAt == nil || !timing.RunAt.After(now)) {
		return st, invalid(ErrCodeOncePast, "run_at lies in the past")
	}
	switch {
	case !enabled:
		st.cancelRequest = switchTo != nil
		st.next, st.nextTrigger, st.rerun = nil, nil, false
	case active:
		// Completion computes the next time from the (new) timing.
	case becameEnabled || (timingChanged && s.NextTrigger == nil):
		switch timing.Kind {
		case KindInterval, KindCalendar:
			n, err := NextRun(timing, now)
			if err != nil {
				return st, invalid(ErrCodeInvalidTiming, "%v", err)
			}
			st.next = &n
		case KindOnce:
			st.next = timing.RunAt
		case KindEvent:
			if s.PendingEvent != nil {
				st.next = &now
			} else {
				st.next = nil
			}
		case KindManual:
			// No timing of its own: a time the old timing planned is
			// dropped, a pending request (next_trigger set) stays. Enabling
			// alone leaves next_run_at as it is.
			if timingChanged && s.NextTrigger == nil {
				st.next = nil
			}
		}
		if becameEnabled {
			st.nextTrigger = nil
		}
	}
	if becameEnabled {
		// The retry chain of the failure before the disabling is over.
		st.retryAttempt = 0
	}
	return st, nil
}

// writePatch stores a patched schedule. Disabling a user-scope schedule
// drops a pending event payload, so that it cannot fire after the schedule
// is enabled again.
func (e *Engine) writePatch(ctx context.Context, tx pgx.Tx, id string, label *string, params []byte, timing Timing, st patchedState) (Schedule, error) {
	args := append([]any{id, label, params, st.enabled, st.next, st.nextTrigger, st.rerun, st.retryAttempt, st.cancelRequest}, timingArgs(timing)...)
	if _, err := tx.Exec(ctx, `
		UPDATE task_schedules
		   SET label = $2, params = $3::jsonb, enabled = $4, next_run_at = $5, next_trigger = $6,
		       rerun_requested = $7, retry_attempt = $8, `+timingSetClause(10)+`,
		       ignore_window_once = CASE WHEN $4 THEN ignore_window_once ELSE false END,
		       disabled_run_requested_at = CASE WHEN $9 THEN NULL ELSE disabled_run_requested_at END,
		       requested_by = CASE WHEN $9 THEN NULL ELSE requested_by END,
		       pending_event = CASE WHEN NOT $4 AND scope = 'user' THEN NULL ELSE pending_event END,
		       updated_at = now()
		 WHERE id = $1::uuid`, args...); err != nil {
		return Schedule{}, fmt.Errorf("update schedule: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Schedule{}, err
	}
	e.Poke()
	return e.GetSchedule(ctx, id)
}

// DeleteSchedule deletes an admin-created system schedule.
func (e *Engine) DeleteSchedule(ctx context.Context, id string) error {
	s, _, err := e.loadSchedule(ctx, id)
	if err != nil {
		return err
	}
	if s.BuiltinKey != nil {
		return conflict(ErrCodeBuiltin, "built-in schedules cannot be deleted")
	}
	if s.Scope == ScopeUser {
		return conflict(ErrCodeUserScope, "user schedules cannot be deleted here")
	}
	_, err = e.pool.Exec(ctx, `DELETE FROM task_schedules WHERE id = $1::uuid AND builtin_key IS NULL AND scope = 'system'`, id)
	return err
}

// ---------------------------------------------------------------------------
// Runs
// ---------------------------------------------------------------------------

// ParseRunCursor parses "<started_at RFC3339>,<id>".
func ParseRunCursor(c string) (time.Time, string, error) {
	before, after, ok := strings.CutLast(c, ",")
	if !ok {
		return time.Time{}, "", invalid(ErrCodeInvalidRequest, "before must be <started_at>,<id>")
	}
	t, err := time.Parse(time.RFC3339Nano, before)
	if err != nil {
		return time.Time{}, "", invalid(ErrCodeInvalidRequest, "before: invalid time")
	}
	if _, err := uuid.Parse(after); err != nil {
		return time.Time{}, "", invalid(ErrCodeInvalidRequest, "before: invalid id")
	}
	return t, after, nil
}

// RunCursor returns the keyset cursor of r.
func RunCursor(r Run) string { return r.StartedAt.UTC().Format(time.RFC3339Nano) + "," + r.ID }

// engineCodes are error codes the engine stores; ListRuns reports them as
// message_code of a failed run, before a message the run set itself
// (runMessageCodeExpr).
var engineCodes = []string{CodeCancelled, CodeTimeout, CodeDiskLow, CodeInterrupted, CodeShutdown, CodePanic, "ownership_lost", "insufficient_disk"}

// engineCodesLiteral is engineCodes as the body of a text[] literal (the
// codes contain no characters that need quoting).
var engineCodesLiteral = strings.Join(engineCodes, ",")

// ListRuns returns engine runs newest first (GET /task-runs). message_code
// is the engine code of a failure, else the run's own message key
// (runMessageCodeExpr).
func (e *Engine) ListRuns(ctx context.Context, f RunFilter) ([]Run, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	limit = min(limit, 200)
	var beforeT *time.Time
	var beforeID *string
	if f.Before != "" {
		t, id, err := ParseRunCursor(f.Before)
		if err != nil {
			return nil, err
		}
		beforeT, beforeID = &t, &id
	}
	if f.ScheduleID != "" {
		if _, err := uuid.Parse(f.ScheduleID); err != nil {
			return nil, invalid(ErrCodeInvalidRequest, "schedule_id must be a UUID")
		}
	}
	if f.Scope != "" && f.Scope != ScopeSystem && f.Scope != ScopeUser {
		return nil, invalid(ErrCodeInvalidRequest, "scope must be system or user")
	}
	hidden := e.cat.hiddenKeys()
	if hidden == nil {
		hidden = []string{}
	}
	rows, err := e.pool.Query(ctx, `
		SELECT id::text, task_key, schedule_id::text, triggered_by, attempt, status, phase,
		       progress_current, progress_total, started_at, finished_at, error,
		       `+runMessageCodeExpr+`,
		       `+runParamsExpr+`, worker_id, cancellable,
		       COALESCE(metadata->'skipped' = 'true'::jsonb, false), metadata->>'skip_reason',
		       status = 'running' AND cancel_requested_at IS NOT NULL,
		       o.owner_id::text, o.owner_name, o.owner_display
		  FROM background_jobs j
		  LEFT JOIN LATERAL (
		       SELECT u.id AS owner_id, u.username AS owner_name, u.display_name AS owner_display FROM users u
		        WHERE u.id = CASE WHEN j.user_id ~* '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
		                          THEN j.user_id::uuid END) o ON true
		 WHERE task_key IS NOT NULL
		   AND ($1 = '' OR task_key = $1)
		   AND ($2 = '' OR schedule_id = NULLIF($2, '')::uuid)
		   AND ($3 = '' OR status = $3)
		   AND ($4 OR NOT (task_key = ANY($5::text[])) OR status = 'failed')
		   AND ($6::timestamptz IS NULL OR (started_at, id) < ($6::timestamptz, $7::uuid))
		   AND ($9 = '' OR j.user_id = $9)
		   AND ($10 = '' OR ($10 = 'system') = (j.user_id = '`+SystemUserID+`'))
		 ORDER BY started_at DESC, id DESC
		 LIMIT $8`,
		f.TaskKey, f.ScheduleID, f.Status, f.IncludeHidden, hidden, beforeT, beforeID, limit, f.UserID, f.Scope)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Run, error) {
		var x Run
		var params []byte
		var ownerID, ownerName, ownerDisplay *string
		err := r.Scan(&x.ID, &x.TaskKey, &x.ScheduleID, &x.TriggeredBy, &x.Attempt, &x.Status, &x.Phase,
			&x.ProgressCurrent, &x.ProgressTotal, &x.StartedAt, &x.FinishedAt, &x.Error,
			&x.MessageCode, &params, &x.WorkerID, &x.Cancellable,
			&x.Skipped, &x.SkipReason, &x.CancelRequested, &ownerID, &ownerName, &ownerDisplay)
		if ownerID != nil {
			x.Owner = &Owner{ID: *ownerID, DisplayName: ownerDisplay}
			if ownerName != nil {
				x.Owner.Username = *ownerName
			}
		}
		if len(params) > 0 {
			x.Params = params
		} else {
			x.Params = json.RawMessage("{}")
		}
		return x, err
	})
	if err != nil {
		return nil, err
	}
	if out == nil {
		out = []Run{}
	}
	return out, nil
}

// ---------------------------------------------------------------------------
// Workers and settings
// ---------------------------------------------------------------------------

// ListWorkers returns the registered workers (GET /task-workers).
func (e *Engine) ListWorkers(ctx context.Context) ([]Worker, error) {
	rows, err := e.pool.Query(ctx, `
		SELECT worker_id, hostname, started_at, heartbeat_at,
		       heartbeat_at > now() - make_interval(secs => $1), runs_tasks, volumes
		  FROM task_workers ORDER BY started_at, worker_id`, e.leaseSeconds())
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Worker, error) {
		var w Worker
		err := r.Scan(&w.WorkerID, &w.Hostname, &w.StartedAt, &w.HeartbeatAt, &w.Alive, &w.RunsTasks, &w.Volumes)
		if w.Volumes == nil {
			w.Volumes = []string{}
		}
		return w, err
	})
	if out == nil {
		out = []Worker{}
	}
	return out, err
}

// GetSettings returns the effective tasks.* settings.
func (e *Engine) GetSettings() Settings {
	zone, _ := EffectiveTimezone(e.cfg.Settings)
	gb, _ := strconv.ParseInt(settingValue(e.cfg.Settings, SettingMinFreeDiskGB), 10, 64)
	h, _ := strconv.Atoi(settingValue(e.cfg.Settings, SettingGeodataMaxRuntimeH))
	return Settings{
		Timezone:               zone,
		MaintenanceWindow:      effectiveWindow(e.cfg.Settings),
		MinFreeDiskGB:          gb,
		DatabaseOnDataVolume:   effectiveDatabaseOnDataVolume(e.cfg.Settings),
		GeodataMaxRuntimeHours: h,
	}
}

// PutSettings validates and stores the full settings object (PUT
// /task-settings). A missing key or an invalid value (e.g. a window whose
// start equals its end) is a 400 error with code invalid_settings.
func (e *Engine) PutSettings(ctx context.Context, p SettingsInput, adminID string) (Settings, error) {
	if p.Timezone == nil || p.MaintenanceWindow == nil || p.MinFreeDiskGB == nil ||
		p.DatabaseOnDataVolume == nil || p.GeodataMaxRuntimeHours == nil {
		return Settings{}, invalid(ErrCodeInvalidSettings, "all task settings are required")
	}
	w, ok := e.cfg.Settings.(SettingsWriter)
	if !ok || w == nil {
		return Settings{}, errors.New("tasks: settings store is not writable")
	}
	updates := map[string]*string{}
	set := func(key, v string) {
		updates[key] = &v
	}
	if p.Timezone != nil {
		set(SettingTimezone, *p.Timezone)
	}
	if p.MaintenanceWindow != nil {
		set(SettingMaintenanceWindow, string(mustJSON(*p.MaintenanceWindow)))
	}
	if p.MinFreeDiskGB != nil {
		set(SettingMinFreeDiskGB, strconv.FormatInt(*p.MinFreeDiskGB, 10))
	}
	if p.DatabaseOnDataVolume != nil {
		set(SettingDatabaseOnDataVolume, strconv.FormatBool(*p.DatabaseOnDataVolume))
	}
	if p.GeodataMaxRuntimeHours != nil {
		set(SettingGeodataMaxRuntimeH, strconv.Itoa(*p.GeodataMaxRuntimeHours))
	}
	for key, v := range updates {
		if err := settings.KeysByKey[key].Validate(*v); err != nil {
			return Settings{}, invalid(ErrCodeInvalidSettings, "%v", err)
		}
	}
	if len(updates) > 0 {
		if _, err := w.Put(ctx, updates, adminID); err != nil {
			if errors.Is(err, settings.ErrValidation) {
				return Settings{}, invalid(ErrCodeInvalidSettings, "%v", err)
			}
			return Settings{}, err
		}
	}
	return e.GetSettings(), nil
}

// Format historical messages only at the API boundary. Scheduling and
// diagnostics continue to use the original records.
func (s Schedule) MarshalJSON() ([]byte, error) {
	type wire Schedule
	s.LastError = publicerr.Stored(s.LastError)
	return json.Marshal(wire(s))
}

func (r Run) MarshalJSON() ([]byte, error) {
	type wire Run
	r.Error = publicerr.Stored(r.Error)
	return json.Marshal(wire(r))
}
