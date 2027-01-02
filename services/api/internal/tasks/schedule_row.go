package tasks

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
)

// scheduleRow mirrors a task_schedules row.
type scheduleRow struct {
	ID                  string
	TaskKey             string
	Scope               string
	UserID              *string
	BuiltinKey          *string
	Retired             bool
	Label               *string
	Params              []byte
	Timing              Timing
	PendingEvent        []byte
	Enabled             bool
	NextRunAt           *time.Time
	RerunRequested      bool
	IgnoreWindowOnce    bool
	NextTrigger         *string
	RequestedBy         *string
	RetryAttempt        int
	LastRunAt           *time.Time
	LastStatus          *string
	LastError           *string
	LastJobID           *string
	ConsecutiveFailures int
	// DisabledRunRequestedAt survives completion by older workers.
	DisabledRunRequestedAt *time.Time
	// Interactive marks the once schedule of a run its owner started
	// directly (StartUserRun).
	Interactive  bool
	RunningJobID *string
}

// scheduleCols selects a scheduleRow from task_schedules aliased s.
const scheduleCols = `s.id::text, s.task_key, s.scope, s.user_id::text, s.builtin_key, s.retired, s.label, s.params,
	s.kind, s.interval_seconds, s.cal_frequency, s.cal_every, to_char(s.cal_anchor, 'YYYY-MM-DD'),
	s.cal_weekday, s.cal_day, to_char(s.cal_time, 'HH24:MI'), s.timezone, s.run_at, s.event_key,
	s.pending_event, s.enabled, s.next_run_at, s.disabled_run_requested_at, s.rerun_requested, s.ignore_window_once, s.next_trigger,
	s.requested_by::text, s.retry_attempt, s.last_run_at, s.last_status, s.last_error, s.last_job_id::text,
	s.consecutive_failures, s.interactive`

// runningJobCol is appended to scheduleCols where the running job id is
// needed for display. It must not decide a write on a row locked by the same
// statement (see ActiveRunID).
const runningJobCol = `(SELECT j.id::text FROM background_jobs j WHERE j.schedule_id = s.id AND j.status = 'running' ORDER BY j.started_at LIMIT 1)`

// scanTmp holds nullable timing columns until finish() copies them into Timing.
type scanTmp struct {
	interval *int32
	freq     *string
	every    int16
	anchor   *string
	weekday  *int16
	day      *int16
	clock    *string
	tz       *string
	eventKey *string
}

type rowScanner interface{ Scan(dest ...any) error }

// scanSchedule scans a row selected with scheduleCols (+ extra destinations).
func scanSchedule(row rowScanner, extra ...any) (scheduleRow, error) {
	var r scheduleRow
	var t scanTmp
	dest := []any{
		&r.ID, &r.TaskKey, &r.Scope, &r.UserID, &r.BuiltinKey, &r.Retired, &r.Label, &r.Params,
		&r.Timing.Kind, &t.interval, &t.freq, &t.every, &t.anchor,
		&t.weekday, &t.day, &t.clock, &t.tz, &r.Timing.RunAt, &t.eventKey,
		&r.PendingEvent, &r.Enabled, &r.NextRunAt, &r.DisabledRunRequestedAt, &r.RerunRequested, &r.IgnoreWindowOnce, &r.NextTrigger,
		&r.RequestedBy, &r.RetryAttempt, &r.LastRunAt, &r.LastStatus, &r.LastError, &r.LastJobID,
		&r.ConsecutiveFailures, &r.Interactive,
	}
	if err := row.Scan(append(dest, extra...)...); err != nil {
		return r, err
	}
	if t.interval != nil {
		r.Timing.IntervalSeconds = int(*t.interval)
	}
	if t.freq != nil {
		r.Timing.Frequency = *t.freq
	}
	if r.Timing.Kind == KindCalendar {
		r.Timing.Every = int(t.every)
	}
	if t.anchor != nil {
		r.Timing.Anchor = *t.anchor
	}
	if t.weekday != nil {
		r.Timing.Weekday = int(*t.weekday)
	}
	if t.day != nil {
		r.Timing.Day = int(*t.day)
	}
	if t.clock != nil {
		r.Timing.Time = *t.clock
	}
	if t.tz != nil {
		r.Timing.Timezone = *t.tz
	}
	if t.eventKey != nil {
		r.Timing.EventKey = *t.eventKey
	}
	if r.Timing.Kind != KindOnce {
		r.Timing.RunAt = nil
	}
	return r, nil
}

// timingArgs returns the column values of t in the order of timingColumns.
func timingArgs(t Timing) []any {
	var interval, weekday, day any
	var freq, anchor, clock, tz, eventKey any
	every := 1
	if t.Kind == KindInterval {
		interval = t.IntervalSeconds
	}
	if t.Kind == KindCalendar {
		freq = t.Frequency
		every = max(t.Every, 1)
		if t.Anchor != "" {
			anchor = t.Anchor
		}
		if t.Weekday != 0 {
			weekday = t.Weekday
		}
		if t.Day != 0 {
			day = t.Day
		}
		clock = t.Time
	}
	if t.Timezone != "" {
		tz = t.Timezone
	}
	var runAt any
	if t.Kind == KindOnce && t.RunAt != nil {
		runAt = *t.RunAt
	}
	if t.Kind == KindEvent {
		eventKey = t.EventKey
	}
	return []any{t.Kind, interval, freq, every, anchor, weekday, day, clock, tz, runAt, eventKey}
}

// timingColumns are the task_schedules columns written by timingArgs.
const timingColumns = `kind, interval_seconds, cal_frequency, cal_every, cal_anchor, cal_weekday, cal_day, cal_time, timezone, run_at, event_key`

// timingSetClause assigns timingArgs placed at $n…$n+10.
func timingSetClause(n int) string {
	p := func(i int) string { return "$" + strconv.Itoa(n+i) }
	return `kind = ` + p(0) + `, interval_seconds = ` + p(1) + `::integer, cal_frequency = ` + p(2) +
		`::text, cal_every = ` + p(3) + `::smallint, cal_anchor = ` + p(4) + `::date, cal_weekday = ` + p(5) +
		`::smallint, cal_day = ` + p(6) + `::smallint, cal_time = ` + p(7) + `::time, timezone = ` + p(8) +
		`::text, run_at = ` + p(9) + `::timestamptz, event_key = ` + p(10) + `::text`
}

// timingValuesClause is the VALUES fragment for timingArgs at $n…$n+10.
func timingValuesClause(n int) string {
	p := func(i int) string { return "$" + strconv.Itoa(n+i) }
	return p(0) + `, ` + p(1) + `::integer, ` + p(2) + `::text, ` + p(3) + `::smallint, ` + p(4) + `::date, ` +
		p(5) + `::smallint, ` + p(6) + `::smallint, ` + p(7) + `::time, ` + p(8) + `::text, ` + p(9) +
		`::timestamptz, ` + p(10) + `::text`
}

// ActiveRunID returns the id of the running job of schedule id, or nil. Call
// it in a statement of its own after the schedule row is locked: a statement
// that waited for the row lock re-checks only the locked row, so a subquery
// in it would still see the state before a concurrent claim or completion.
func ActiveRunID(ctx context.Context, tx pgx.Tx, id string) (*string, error) {
	var running string
	err := tx.QueryRow(ctx, `SELECT id::text FROM background_jobs WHERE schedule_id = $1::uuid AND status = 'running'
		ORDER BY started_at LIMIT 1`, id).Scan(&running)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &running, nil
}
