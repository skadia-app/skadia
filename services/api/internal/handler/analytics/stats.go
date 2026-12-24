package analytics

import (
	"math"
	"net/http"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/httputil"
)

// ---------------------------------------------------------------------------
// Helper: Eddington number calculation
// ---------------------------------------------------------------------------

// calculateEddington returns the Eddington number for a slice of values that
// are already sorted in descending order.
// The Eddington number E is the largest integer such that at least E values
// are >= E.
func calculateEddington(values []float64) int {
	e := 0
	for i, v := range values {
		if v >= float64(i+1) {
			e = i + 1
		} else {
			break
		}
	}
	return e
}

// ---------------------------------------------------------------------------
// Helper: streak calculation
// ---------------------------------------------------------------------------

// streakPeriod represents a contiguous streak interval.
type streakPeriod struct {
	From  string `json:"from"`
	To    string `json:"to"`
	Count int    `json:"count"`
}

// calculateStreaks finds the periods without a gap in the active days, which are
// distinct, ascending and midnight in UTC. start is the first day of the period
// a day belongs to, and length is the number of days in a period. A streak ends
// at the earliest one full period after its last active day, so the current one
// may reach only to the period before today. It includes an activity of tomorrow,
// where a part of the world already is, but none with a later date.
func calculateStreaks(days []time.Time, today time.Time, start func(time.Time) time.Time, length int) (current, longest int, history []streakPeriod) {
	history = []streakPeriod{}
	var from, last, reached time.Time
	count := 0
	flush := func() {
		if count > 0 {
			history = append(history, streakPeriod{From: from.Format(time.DateOnly), To: last.Format(time.DateOnly), Count: count})
			longest = max(longest, count)
		}
	}
	for _, day := range days {
		period := start(day)
		switch {
		case count > 0 && period.Equal(last):
			continue
		case count > 0 && period.Equal(last.AddDate(0, 0, length)):
			count++
		default:
			flush()
			from, count = period, 1
		}
		last = period
		if !day.After(today.AddDate(0, 0, 1)) {
			current, reached = count, period
		}
	}
	flush()
	if reached.Before(start(today).AddDate(0, 0, -length)) {
		current = 0
	}
	return current, longest, history
}

// calculateDayStreaks returns the current and the longest streak of days with an
// activity, and the 20 longest streaks for the chart, the longest first.
func calculateDayStreaks(days []time.Time, today time.Time) (current, longest int, history []streakPeriod) {
	current, longest, history = calculateStreaks(days, today, func(day time.Time) time.Time { return day }, 1)
	slices.SortStableFunc(history, func(a, b streakPeriod) int { return b.Count - a.Count })
	return current, longest, history[:min(20, len(history))]
}

// calculateWeekStreaks returns the current and the longest streak of weeks, from
// Monday to Sunday, with an activity.
func calculateWeekStreaks(days []time.Time, today time.Time) (current, longest int) {
	monday := func(day time.Time) time.Time { return day.AddDate(0, 0, -(int(day.Weekday())+6)%7) }
	current, longest, _ = calculateStreaks(days, today, monday, 7)
	return current, longest
}

// ---------------------------------------------------------------------------
// Handlers
// ---------------------------------------------------------------------------

// lifetimeResponse is the JSON response for GET /lifetime-stats.
type lifetimeResponse struct {
	TotalActivities     int64   `json:"total_activities"`
	TotalDistanceM      float64 `json:"total_distance_m"`
	TotalElevationM     float64 `json:"total_elevation_m"`
	TotalElevationLossM float64 `json:"total_elevation_loss_m"`
	TotalMovingTimeS    int64   `json:"total_moving_time_s"`
	TotalElapsedTimeS   int64   `json:"total_elapsed_time_s"`
	TotalCalories       int64   `json:"total_calories"`
	ActiveDays          int64   `json:"active_days"`
	Countries           int64   `json:"countries"`
	LiftRideCount       int64   `json:"lift_ride_count"`
	LiftAscentM         float64 `json:"lift_ascent_m"`
	LiftDescentM        float64 `json:"lift_descent_m"`
	LiftDistanceM       float64 `json:"lift_distance_m"`
	// Fun metrics use net distance/elevation totals from the database.
	EarthLaps        float64 `json:"earth_laps"`
	MoonTrips        float64 `json:"moon_trips"`
	EverestCount     float64 `json:"everest_count"`      // ascent divided by Everest height
	EverestCountDown float64 `json:"everest_count_down"` // descent divided by Everest height
	// Streaks
	CurrentDayStreak int `json:"current_day_streak"`
	MaxDayStreak     int `json:"max_day_streak"`
}

func (h *Handler) GetLifetimeStats(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	filter := ParseFilters(r)
	stats, err := h.DB.GetLifetimeStats(ctx, userID, filter.Outings())
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", err.Error(), r.URL.Path)
		return
	}

	// Streak data (no filters — always lifetime).
	activeDays, today, ok := h.streakDays(w, r, userID)
	if !ok {
		return
	}
	currentStreak, maxStreak, _ := calculateDayStreaks(activeDays, today)

	resp := lifetimeResponse{
		TotalActivities:     stats.TotalActivities,
		TotalDistanceM:      stats.TotalDistanceM,
		TotalElevationM:     stats.TotalElevationM,
		TotalElevationLossM: stats.TotalElevationLossM,
		TotalMovingTimeS:    stats.TotalMovingTimeS,
		TotalElapsedTimeS:   stats.TotalElapsedTimeS,
		TotalCalories:       stats.TotalCalories,
		ActiveDays:          stats.ActiveDays,
		Countries:           stats.Countries,
		LiftRideCount:       stats.LiftRideCount,
		LiftAscentM:         stats.LiftAscentM,
		LiftDescentM:        stats.LiftDescentM,
		LiftDistanceM:       stats.LiftDistanceM,
		EarthLaps:           stats.TotalDistanceM / 40_075_000,
		MoonTrips:           stats.TotalDistanceM / 768_800_000,
		EverestCount:        stats.TotalElevationM / 8849,
		EverestCountDown:    stats.TotalElevationLossM / 8849,
		CurrentDayStreak:    currentStreak,
		MaxDayStreak:        maxStreak,
	}

	httputil.WriteJSON(w, http.StatusOK, resp)
}

// ---------------------------------------------------------------------------
// Eddington
// ---------------------------------------------------------------------------

type eddingtonNextLevel struct {
	Level     int `json:"level"`
	Remaining int `json:"remaining"`
}

type eddingtonResponse struct {
	Metric     string               `json:"metric"`
	Number     int                  `json:"number"`
	NextLevels []eddingtonNextLevel `json:"next_levels"`
	TopValues  []float64            `json:"top_values"`
}

func (h *Handler) GetEddington(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	metric := r.URL.Query().Get("metric")
	if metric == "" {
		metric = "km"
	}

	filter := ParseFilters(r)
	values, err := h.DB.GetEddingtonData(ctx, userID, metric, filter.Outings())
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", err.Error(), r.URL.Path)
		return
	}

	// values are already sorted descending by the DB query.
	e := calculateEddington(values)

	// Compute how many days are needed to reach the next N levels.
	targetOffsets := []int{1, 2, 3, 5, 10}
	var nextLevels []eddingtonNextLevel
	for _, offset := range targetOffsets {
		target := e + offset
		// We need `target` days each with value >= target.
		// Count how many existing days already satisfy value >= target.
		have := 0
		for _, v := range values {
			if v >= float64(target) {
				have++
			} else {
				break // sorted descending
			}
		}
		remaining := max(target-have, 0)
		nextLevels = append(nextLevels, eddingtonNextLevel{
			Level:     target,
			Remaining: remaining,
		})
	}

	// Top 50 values for bar chart visualization.
	topValues := values
	if len(topValues) > 50 {
		topValues = topValues[:50]
	}

	httputil.WriteJSON(w, http.StatusOK, eddingtonResponse{
		Metric:     metric,
		Number:     e,
		NextLevels: nextLevels,
		TopValues:  topValues,
	})
}

// ---------------------------------------------------------------------------
// Distributions
// ---------------------------------------------------------------------------

func (h *Handler) GetDistributions(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	distType := r.URL.Query().Get("type")
	if distType == "" {
		distType = "sport"
	}
	metric := r.URL.Query().Get("metric")
	if metric == "" {
		metric = "count"
	}

	filter := ParseFilters(r)
	rows, err := h.DB.GetDistribution(ctx, userID, distType, metric, filter.Outings())
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", err.Error(), r.URL.Path)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"type":   distType,
		"metric": metric,
		"rows":   rows,
	})
}

// ---------------------------------------------------------------------------
// Yearly overview
// ---------------------------------------------------------------------------

func (h *Handler) GetYearlyOverview(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	rows, err := h.DB.GetYearlyOverview(ctx, userID)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", err.Error(), r.URL.Path)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"rows": rows,
	})
}

// ---------------------------------------------------------------------------
// Streaks
// ---------------------------------------------------------------------------

type streakResponse struct {
	CurrentStreak     int            `json:"current_streak"`
	MaxStreak         int            `json:"max_streak"`
	CurrentWeekStreak int            `json:"current_week_streak"`
	MaxWeekStreak     int            `json:"max_week_streak"`
	StreakHistory     []streakPeriod `json:"streak_history"`
}

// streakDays returns the active days of the user and the current day of the
// account, by which the current streak ends. It writes the error itself.
func (h *Handler) streakDays(w http.ResponseWriter, r *http.Request, userID string) (days []time.Time, today time.Time, ok bool) {
	days, err := h.DB.GetActiveDays(r.Context(), userID)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", err.Error(), r.URL.Path)
		return nil, time.Time{}, false
	}
	today, ok = h.accountToday(w, r, userID)
	return days, today, ok
}

func (h *Handler) GetStreaks(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	days, today, ok := h.streakDays(w, r, userID)
	if !ok {
		return
	}
	currentStreak, maxStreak, history := calculateDayStreaks(days, today)
	currentWeekStreak, maxWeekStreak := calculateWeekStreaks(days, today)

	httputil.WriteJSON(w, http.StatusOK, streakResponse{
		CurrentStreak:     currentStreak,
		MaxStreak:         maxStreak,
		CurrentWeekStreak: currentWeekStreak,
		MaxWeekStreak:     maxWeekStreak,
		StreakHistory:     history,
	})
}

// Ensure math import is used (referenced in potential future helpers).
var _ = math.Round
