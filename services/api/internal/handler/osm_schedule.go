package handler

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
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
}

// GetOSMSchedule returns the timing of the scheduled OSM update.
// GET /api/v1/admin/osm-schedule
//
// A disabled schedule is "manual". A rhythm of every N weeks or months is
// reported as its base frequency. Timings this contract cannot express
// (daily, interval) are reported by their own name.
func (h *Handler) GetOSMSchedule(w http.ResponseWriter, r *http.Request) {
	if !h.requireFeatureConfigured(w, r, capabilities.KeyOSMImport) {
		return
	}
	schedule := osmScheduleBody{Interval: "manual", Weekday: 1, Day: 1, Hour: 3}
	var (
		kind      string
		frequency *string
		weekday   *int
		day       *int
		hour      *int
		enabled   bool
	)
	err := h.DB.Pool.QueryRow(r.Context(), `
		SELECT kind, cal_frequency, cal_weekday, cal_day,
		       EXTRACT(HOUR FROM cal_time)::int, enabled
		FROM task_schedules WHERE builtin_key = $1`, osmUpdateScheduleKey).
		Scan(&kind, &frequency, &weekday, &day, &hour, &enabled)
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
		switch {
		case !enabled:
			schedule.Interval = "manual"
		case kind != "calendar":
			schedule.Interval = kind
		case frequency != nil:
			schedule.Interval = *frequency
		}
	}
	httputil.WriteJSON(w, http.StatusOK, schedule)
}

// SetOSMSchedule sets the timing of the scheduled OSM update.
// POST /api/v1/admin/osm-schedule
// Body: { "interval": "weekly"|"monthly"|"manual", "weekday": 1, "day": 1, "hour": 3 }
//
// "manual" disables the schedule and keeps the given weekday, day and hour.
// Every write sets a rhythm of every week or month (cal_every = 1, no
// anchor). When the schedule's own next run time may have changed, it is
// cleared; the engine's schedule repair computes it from the new timing.
// A pending run requested by an admin or by a job is kept.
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
	case "manual", "weekly", "monthly":
	default:
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "interval must be manual|weekly|monthly", r.URL.Path)
		return
	}
	if req.Weekday < 1 || req.Weekday > 7 || req.Day < 1 || req.Day > 31 || req.Hour < 0 || req.Hour > 23 {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "weekday must be 1–7, day 1–31, hour 0–23", r.URL.Path)
		return
	}

	enabled := req.Interval != "manual"
	var frequency *string
	if enabled {
		frequency = &req.Interval
	}
	// The schedule's own next time is dropped when the timing or the
	// enabled state changes; a pending request (next_trigger set) stays,
	// except on a disabled schedule, which nothing claims.
	tag, err := h.DB.Pool.Exec(r.Context(), `
		UPDATE task_schedules s SET
			kind          = 'calendar',
			cal_frequency = COALESCE($2::text, CASE WHEN s.kind = 'calendar' THEN s.cal_frequency END, 'weekly'),
			cal_every     = 1,
			cal_anchor    = NULL,
			cal_weekday   = $3::smallint,
			cal_day       = $4::smallint,
			cal_time      = make_time($5::int, 0, 0),
			timezone      = COALESCE(s.timezone, 'UTC'),
			enabled       = $6::boolean,
			next_run_at   = CASE
				WHEN NOT $6 THEN NULL
				WHEN NOT s.enabled THEN NULL
				WHEN s.next_trigger IS NOT NULL THEN s.next_run_at
				WHEN s.kind = 'calendar'
				     AND s.cal_frequency IS NOT DISTINCT FROM COALESCE($2::text, s.cal_frequency)
				     AND s.cal_every = 1
				     AND s.cal_weekday IS NOT DISTINCT FROM $3
				     AND s.cal_day IS NOT DISTINCT FROM $4
				     AND s.cal_time IS NOT DISTINCT FROM make_time($5::int, 0, 0) THEN s.next_run_at
				ELSE NULL
			END,
			next_trigger  = CASE WHEN NOT $6 OR NOT s.enabled THEN NULL ELSE s.next_trigger END,
			updated_at    = now()
		WHERE s.builtin_key = $1`,
		osmUpdateScheduleKey, frequency, req.Weekday, req.Day, req.Hour, enabled)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", err.Error(), r.URL.Path)
		return
	}
	if tag.RowsAffected() == 0 {
		httputil.WriteError(w, http.StatusServiceUnavailable, "Service Unavailable",
			"the schedule of the map data update does not exist yet", r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}
