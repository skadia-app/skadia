package analytics

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/calendar"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

type AnalyticsFilter struct {
	calendar.Range
	SportPredicates  []sport.Predicate
	SportTypes       []string
	SubTypes         []string
	Tags             []string
	WeatherCondition *string
	TempMin          *float64
	TempMax          *float64
	TimeOfDay        []string
	Intensity        []string
	DistMin          *float64
	DistMax          *float64
	ElevMin          *float64
	ElevMax          *float64
	GearID           *uuid.UUID
	IsCommute        *bool
	IsRace           *bool
	PaceMinSecKm     *float64 // Pace in sec/km (Minimum = schnellste)
	PaceMaxSecKm     *float64 // Pace in sec/km (Maximum = langsamste)
	Countries        []string
	Seasons          []string
	Weekdays         []int
	HRMin            *int
	HRMax            *int
	PowerMin         *int
	PowerMax         *int
	IsElectric       *bool // nil=neutral, true=only ebike, false=exclude ebike
	IsIndoor         *bool // nil=neutral, true=only indoor, false=exclude indoor
	IsVirtual        *bool // nil=neutral, true=only virtual, false=exclude virtual
	// Tri-state tag filters
	IncludeTags []uuid.UUID // outing must have ALL of these tags
	ExcludeTags []uuid.UUID // outing must have NONE of these tags
	// Tri-state gear filters
	IncludeGear []uuid.UUID // unit must use one of these gear items
	ExcludeGear []uuid.UUID // unit must not use any of these gear items
}

// parseDateOnlyBounds reads only the "from" and "to" calendar-date params.
// A missing or invalid lower bound is zero; a missing or invalid upper bound
// is nil, distinct from an explicitly requested 0001-01-01. Callers choose
// their own default upper bound.
func parseDateOnlyBounds(r *http.Request) (from time.Time, to *time.Time) {
	q := r.URL.Query()
	from, _ = time.Parse(time.DateOnly, q.Get("from"))
	if end, err := time.Parse(time.DateOnly, q.Get("to")); err == nil {
		to = &end
	}
	return
}

// parseDateOnly reads only the "from" and "to" query params (YYYY-MM-DD).
// All other query params are silently ignored. This is intentional for
// pure-aggregate handlers whose DB queries do not apply activity filters.
// from defaults to the zero value (no lower bound); to defaults to now.
func parseDateOnly(r *http.Request) (from, to time.Time) {
	from, end := parseDateOnlyBounds(r)
	if end != nil {
		return from, *end
	}
	return from, time.Now()
}

// accountDates is parseDateOnly for values stored per calendar day: without a
// valid "to" the range ends on the account's current day, which can differ from the
// server's. If that day cannot be read, it answers the request and ok is false.
func (h *Handler) accountDates(w http.ResponseWriter, r *http.Request, userID string) (from, to time.Time, ok bool) {
	from, end := parseDateOnlyBounds(r)
	if end != nil {
		return from, *end, true
	}
	to, ok = h.accountToday(w, r, userID)
	return from, to, ok
}

// accountToday returns the current day in the zone of the account as midnight in
// UTC. If it cannot be read, it answers the request and ok is false.
func (h *Handler) accountToday(w http.ResponseWriter, r *http.Request, userID string) (today time.Time, ok bool) {
	now, err := h.DB.AccountNow(r.Context(), userID)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "failed to determine the current day", r.URL.Path)
		return time.Time{}, false
	}
	return database.CalendarDay(now), true
}

func parseOutingFilter(w http.ResponseWriter, r *http.Request) (database.OutingFilter, bool) {
	f, err := parseFilters(r)
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", err.Error(), r.URL.Path)
		return database.OutingFilter{}, false
	}
	return f.outings(false), true
}

func parseFilters(r *http.Request) (AnalyticsFilter, error) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return AnalyticsFilter{}, errors.New("invalid query encoding")
	}
	if len(q["from"]) > 1 || len(q["to"]) > 1 {
		return AnalyticsFilter{}, errors.New("from and to must each occur at most once")
	}
	dates, err := calendar.Parse(q.Get("from"), q.Get("to"))
	if err != nil {
		return AnalyticsFilter{}, err
	}
	f := parseDimensions(q)
	f.Range = dates
	return f, nil
}

func parseDimensions(q url.Values) AnalyticsFilter {
	f := AnalyticsFilter{}
	f.parseSports(q.Get("sport_type"), q.Get("sub_type"))
	if v := q.Get("tags"); v != "" {
		f.Tags = strings.Split(v, ",")
	}
	if v := q.Get("weather"); v != "" {
		f.WeatherCondition = &v
	}
	f.TempMin = parseOptFloat(q.Get("temp_min"))
	f.TempMax = parseOptFloat(q.Get("temp_max"))
	if v := q.Get("time_of_day"); v != "" {
		f.TimeOfDay = strings.Split(v, ",")
	}
	if v := q.Get("intensity"); v != "" {
		f.Intensity = strings.Split(v, ",")
	}
	f.DistMin = parseOptFloat(q.Get("dist_min"))
	f.DistMax = parseOptFloat(q.Get("dist_max"))
	f.ElevMin = parseOptFloat(q.Get("elev_min"))
	f.ElevMax = parseOptFloat(q.Get("elev_max"))
	if v := q.Get("gear_id"); v != "" {
		if uid, err := uuid.Parse(v); err == nil {
			f.GearID = &uid
		}
	}
	f.IsCommute = parseOptBool(q.Get("is_commute"))
	f.IsRace = parseOptBool(q.Get("is_race"))
	f.IsElectric = parseOptBool(q.Get("is_electric"))
	f.IsIndoor = parseOptBool(q.Get("is_indoor"))
	f.IsVirtual = parseOptBool(q.Get("is_virtual"))
	f.PaceMinSecKm = parseOptFloat(q.Get("pace_min")) // sec/km
	f.PaceMaxSecKm = parseOptFloat(q.Get("pace_max")) // sec/km
	if v := q.Get("country"); v != "" {
		f.Countries = normalizeCountryCodes(strings.Split(v, ","))
	}
	if v := q.Get("season"); v != "" {
		f.Seasons = strings.Split(v, ",")
	}
	if v := q.Get("weekday"); v != "" {
		for d := range strings.SplitSeq(v, ",") {
			if n, err := strconv.Atoi(d); err == nil {
				f.Weekdays = append(f.Weekdays, n)
			}
		}
	}
	f.HRMin = parseOptInt(q.Get("hr_min"))
	f.HRMax = parseOptInt(q.Get("hr_max"))
	f.PowerMin = parseOptInt(q.Get("power_min"))
	f.PowerMax = parseOptInt(q.Get("power_max"))

	// The statistics ignore ids that are invalid.
	f.IncludeTags, _ = httputil.ParseUUIDs(q.Get("include_tags"))
	f.ExcludeTags, _ = httputil.ParseUUIDs(q.Get("exclude_tags"))
	f.IncludeGear, _ = httputil.ParseUUIDs(q.Get("include_gear"))
	f.ExcludeGear, _ = httputil.ParseUUIDs(q.Get("exclude_gear"))

	return f
}

func (f *AnalyticsFilter) parseSports(sports, subtypes string) {
	if v := sports; v != "" {
		if strings.Contains(v, ":") {
			if preds, err := sport.PredicatesFromFilterTokens(v); err == nil {
				f.SportPredicates = preds
			}
		} else {
			f.SportTypes, f.SubTypes = splitSportTypeFilter(v)
		}
	}
	if v := subtypes; v != "" {
		f.SubTypes = strings.Split(v, ",")
	}
}

func splitSportTypeFilter(raw string) ([]string, []string) {
	sportSet := map[string]struct{}{}
	bareSportSet := map[string]struct{}{}
	subSet := map[string]struct{}{}

	for token := range strings.SplitSeq(raw, ",") {
		token = strings.TrimSpace(token)
		if token == "" {
			continue
		}
		if sportKey, subKey, ok := strings.Cut(token, ":"); ok {
			sportKey = strings.TrimSpace(sportKey)
			subKey = strings.TrimSpace(subKey)
			if sportKey == "" || subKey == "" {
				continue
			}
			sportSet[sportKey] = struct{}{}
			subSet[subKey] = struct{}{}
			continue
		}
		sportSet[token] = struct{}{}
		bareSportSet[token] = struct{}{}
	}

	sports := make([]string, 0, len(sportSet))
	for token := range strings.SplitSeq(raw, ",") {
		token = strings.TrimSpace(token)
		if token == "" {
			continue
		}
		sportKey, _, _ := strings.Cut(token, ":")
		sportKey = strings.TrimSpace(sportKey)
		if _, ok := sportSet[sportKey]; ok {
			sports = append(sports, sportKey)
			delete(sportSet, sportKey)
		}
	}

	if len(bareSportSet) > 0 {
		return sports, nil
	}
	subs := make([]string, 0, len(subSet))
	for token := range strings.SplitSeq(raw, ",") {
		_, subKey, ok := strings.Cut(strings.TrimSpace(token), ":")
		if !ok {
			continue
		}
		subKey = strings.TrimSpace(subKey)
		if _, ok := subSet[subKey]; ok {
			subs = append(subs, subKey)
			delete(subSet, subKey)
		}
	}
	return sports, subs
}

// outings translates the filter for the statistics. Conditions on what was done
// apply to each unit, so that of a triathlon only the matching legs stay.
// Conditions on the outing apply to all of it, and limits of distance and
// elevation to what the units left add up to.
func (f *AnalyticsFilter) outings(rolling bool) database.OutingFilter {
	var out database.OutingFilter
	f.addUnitConditions(&out)
	f.addOutingConditions(&out, rolling)

	out.DistanceBetween(f.DistMin, f.DistMax)
	if f.ElevMin != nil {
		out.Totals("outing.elevation_gain_m >= " + out.Arg(*f.ElevMin))
	}
	if f.ElevMax != nil {
		out.Totals("outing.elevation_gain_m <= " + out.Arg(*f.ElevMax))
	}
	return out
}

func (f *AnalyticsFilter) addUnitConditions(out *database.OutingFilter) {
	if len(f.SportPredicates) > 0 {
		out.Sports(f.SportPredicates)
	} else {
		out.SportTypes(f.SportTypes)
	}
	out.SubTypes(f.SubTypes)
	if f.PaceMinSecKm != nil {
		// Pace in s/km is 1000 / speed in m/s: the fastest pace is the highest speed.
		out.Units("a.avg_speed_ms <= " + out.Arg(1000.0 / *f.PaceMinSecKm))
	}
	if f.PaceMaxSecKm != nil {
		out.Units("a.avg_speed_ms >= " + out.Arg(1000.0 / *f.PaceMaxSecKm))
	}
	if f.GearID != nil {
		out.Gear([]uuid.UUID{*f.GearID})
	}
	out.Gear(f.IncludeGear)
	out.WithoutGear(f.ExcludeGear)
	if len(f.Intensity) > 0 {
		out.Units("a.intensity = ANY(" + out.Arg(f.Intensity) + ")")
	}
	if f.HRMin != nil {
		out.Units("a.avg_heart_rate >= " + out.Arg(*f.HRMin))
	}
	if f.HRMax != nil {
		out.Units("a.avg_heart_rate <= " + out.Arg(*f.HRMax))
	}
	if f.PowerMin != nil {
		out.Units("a.avg_power_w >= " + out.Arg(*f.PowerMin))
	}
	if f.PowerMax != nil {
		out.Units("a.avg_power_w <= " + out.Arg(*f.PowerMax))
	}
	out.Modifiers(f.IsElectric, f.IsIndoor, f.IsVirtual)
}

func (f *AnalyticsFilter) addOutingConditions(out *database.OutingFilter, rolling bool) {
	// Rolling charts still use timestamp filters, including their weekdays.
	day := "outing.outing_day"
	condition := out.Totals
	if rolling {
		day = "a.started_at"
		condition = out.Whole
	} else {
		out.LocalDates(f.Range)
	}
	if len(f.Weekdays) > 0 {
		condition("EXTRACT(DOW FROM " + day + ") = ANY(" + out.Arg(f.Weekdays) + ")")
	}
	var months []int
	for _, season := range f.Seasons {
		switch season {
		case "fruehling":
			months = append(months, 3, 4, 5)
		case "sommer":
			months = append(months, 6, 7, 8)
		case "herbst":
			months = append(months, 9, 10, 11)
		case "winter":
			months = append(months, 12, 1, 2)
		}
	}
	if len(months) > 0 {
		condition("EXTRACT(MONTH FROM " + day + ") = ANY(" + out.Arg(months) + ")")
	}
	// Weather filters require an activity_weather join that preserves one row per activity.
	// Keep the parsed parameters ignored until that query shape is implemented.
	_ = f.TempMin
	_ = f.TempMax
	_ = f.WeatherCondition

	if len(f.TimeOfDay) > 0 {
		out.Any("a.time_of_day && " + out.Arg(f.TimeOfDay))
	}
	out.Countries(f.Countries)
	if len(f.Tags) > 0 {
		out.Any("a.tags && " + out.Arg(f.Tags))
	}
	out.Commute(f.IsCommute)
	out.Race(f.IsRace)
	// The outing must have all of these tags, each at any of its recordings.
	for _, tag := range f.IncludeTags {
		out.AnyTag([]uuid.UUID{tag})
	}
	out.NoTag(f.ExcludeTags)
}

func normalizeCountryCodes(values []string) []string {
	seen := map[string]struct{}{}
	out := make([]string, 0, len(values))
	for _, value := range values {
		code := strings.ToUpper(strings.TrimSpace(value))
		if len(code) != 2 || code[0] < 'A' || code[0] > 'Z' || code[1] < 'A' || code[1] > 'Z' {
			continue
		}
		if _, ok := seen[code]; ok {
			continue
		}
		seen[code] = struct{}{}
		out = append(out, code)
	}
	return out
}

func parseOptFloat(s string) *float64 {
	if s == "" {
		return nil
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return nil
	}
	return &v
}

func parseOptInt(s string) *int {
	if s == "" {
		return nil
	}
	v, err := strconv.Atoi(s)
	if err != nil {
		return nil
	}
	return &v
}

func parseOptBool(s string) *bool {
	if s == "" {
		return nil
	}
	v := s == "true" || s == "1"
	return &v
}
