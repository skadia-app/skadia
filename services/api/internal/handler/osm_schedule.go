package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// osmUpdateScheduleKey is the builtin_key of the schedule of the scheduled
// OSM update.
const osmUpdateScheduleKey = "geodata.osm_update"

// osmScheduleBody is the contract of GET/POST /api/v1/admin/osm-schedule.
type osmScheduleBody struct {
	Interval string `json:"interval"` // manual | weekly | monthly
	Weekday  int    `json:"weekday"`  // ISO, 1 = Monday
	Day      int    `json:"day"`      // 1–31, clamped to the month's last day
	Hour     int    `json:"hour"`     // 0–23 in the schedule's zone
	// Custom (GET only) is true when the timing was set under the scheduled
	// jobs and has no exact form here (every day, a fixed interval, a single
	// run); Interval then names the closest of weekly and monthly. A write
	// through this API replaces such a timing.
	Custom bool `json:"custom,omitempty"`
}

// osmScheduleService is the part of the background job engine the
// osm-schedule API uses.
type osmScheduleService interface {
	GetSchedule(ctx context.Context, id string) (tasks.Schedule, error)
	PatchSchedule(ctx context.Context, id string, in tasks.PatchScheduleInput) (tasks.Schedule, error)
}

var _ osmScheduleService = (*tasks.Engine)(nil)

func (h *Handler) osmScheduleService() osmScheduleService {
	if h.OSMSchedules != nil {
		return h.OSMSchedules
	}
	if e := tasks.Default(); e != nil {
		return e
	}
	return nil
}

// osmScheduleMonthlyFrom is the interval from which a fixed interval reads
// as monthly rather than weekly (halfway between a week and a month).
const osmScheduleMonthlyFrom = 19 * 24 * 60 * 60

// osmScheduleInterval maps an enabled schedule's timing to the contract's
// interval: weekly and monthly calendar rhythms (every N weeks or months
// read as their base frequency) map exactly; every other timing maps to the
// closest of weekly and monthly and is reported as custom.
func osmScheduleInterval(kind string, frequency *string, intervalSeconds *int) (interval string, custom bool) {
	if kind == tasks.KindCalendar && frequency != nil {
		switch *frequency {
		case tasks.FreqWeekly, tasks.FreqMonthly:
			return *frequency, false
		}
		return tasks.FreqWeekly, true // daily
	}
	if kind == tasks.KindInterval && intervalSeconds != nil && *intervalSeconds >= osmScheduleMonthlyFrom {
		return tasks.FreqMonthly, true
	}
	return tasks.FreqWeekly, true
}

// GetOSMSchedule returns the timing of the scheduled OSM update.
// GET /api/v1/admin/osm-schedule
//
// A disabled schedule is "manual". A rhythm of every N weeks or months is
// reported as its base frequency. Timings this contract cannot express are
// reported as the closest of weekly and monthly with custom = true.
func (h *Handler) GetOSMSchedule(w http.ResponseWriter, r *http.Request) {
	if !h.requireFeatureConfigured(w, r, capabilities.KeyOSMImport) {
		return
	}
	schedule := osmScheduleBody{Interval: "manual", Weekday: 1, Day: 1, Hour: 3}
	var (
		kind            string
		frequency       *string
		intervalSeconds *int
		weekday         *int
		day             *int
		hour            *int
		enabled         bool
	)
	err := h.DB.Pool.QueryRow(r.Context(), `
		SELECT kind, cal_frequency, interval_seconds, cal_weekday, cal_day,
		       EXTRACT(HOUR FROM cal_time)::int, enabled
		FROM task_schedules WHERE builtin_key = $1`, osmUpdateScheduleKey).
		Scan(&kind, &frequency, &intervalSeconds, &weekday, &day, &hour, &enabled)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", err.Error(), r.URL.Path)
		return
	}
	if err == nil {
		if weekday != nil {
			schedule.Weekday = *weekday
		}
		if day != nil {
			schedule.Day = *day
		}
		if hour != nil {
			schedule.Hour = *hour
		}
		if enabled {
			schedule.Interval, schedule.Custom = osmScheduleInterval(kind, frequency, intervalSeconds)
		}
	}
	httputil.WriteJSON(w, http.StatusOK, schedule)
}

// SetOSMSchedule sets the timing of the scheduled OSM update.
// POST /api/v1/admin/osm-schedule
// Body: { "interval": "weekly"|"monthly"|"manual", "weekday": 1, "day": 1, "hour": 3 }
//
// The write goes through the engine's schedule update, with its validation
// and next-run computation. Every write sets a calendar rhythm of every week
// or month (no anchor) in the schedule's zone. "manual" disables the
// schedule and keeps the hour and, for the kept frequency, its weekday or
// day; the rhythm of a disabled schedule stays weekly or monthly as it was.
func (h *Handler) SetOSMSchedule(w http.ResponseWriter, r *http.Request) {
	if !h.requireFeatureConfigured(w, r, capabilities.KeyOSMImport) {
		return
	}
	var req osmScheduleBody
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", err.Error(), r.URL.Path)
		return
	}
	switch req.Interval {
	case "manual", tasks.FreqWeekly, tasks.FreqMonthly:
	default:
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "interval must be manual|weekly|monthly", r.URL.Path)
		return
	}
	if req.Weekday < 1 || req.Weekday > 7 || req.Day < 1 || req.Day > 31 || req.Hour < 0 || req.Hour > 23 {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "weekday must be 1–7, day 1–31, hour 0–23", r.URL.Path)
		return
	}

	svc := h.osmScheduleService()
	if svc == nil {
		httputil.WriteMachineError(w, http.StatusServiceUnavailable, tasksErrEngineUnavailable,
			"the background job engine is not running", nil)
		return
	}
	var id string
	err := h.DB.Pool.QueryRow(r.Context(),
		`SELECT id::text FROM task_schedules WHERE builtin_key = $1`, osmUpdateScheduleKey).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		httputil.WriteError(w, http.StatusServiceUnavailable, "Service Unavailable",
			"the schedule of the map data update does not exist yet", r.URL.Path)
		return
	}
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", err.Error(), r.URL.Path)
		return
	}
	current, err := svc.GetSchedule(r.Context(), id)
	if err != nil {
		writeTasksError(w, r, err)
		return
	}

	enabled := req.Interval != "manual"
	frequency := req.Interval
	if !enabled {
		frequency = tasks.FreqWeekly
		if current.Timing.Kind == tasks.KindCalendar && current.Timing.Frequency == tasks.FreqMonthly {
			frequency = tasks.FreqMonthly
		}
	}
	timing := tasks.Timing{
		Kind:      tasks.KindCalendar,
		Frequency: frequency,
		Every:     1,
		Weekday:   req.Weekday,
		Day:       req.Day,
		Time:      fmt.Sprintf("%02d:00", req.Hour),
	}
	if current.Timing.Kind == tasks.KindCalendar {
		timing.Timezone = current.Timing.Timezone
	}
	if _, err := svc.PatchSchedule(r.Context(), id, tasks.PatchScheduleInput{Timing: &timing, Enabled: &enabled}); err != nil {
		writeTasksError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}
