package analytics

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

type AnalyticsFilter struct {
	From             time.Time
	To               time.Time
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

// parseDateOnly reads only the "from" and "to" query params (YYYY-MM-DD).
// All other query params are silently ignored. This is intentional for
// pure-aggregate handlers whose DB queries do not apply activity filters.
// from defaults to the zero value (no lower bound); to defaults to now.
func parseDateOnly(r *http.Request) (from, to time.Time) {
	q := r.URL.Query()
	if v := q.Get("from"); v != "" {
		from, _ = time.Parse(time.DateOnly, v)
	}
	to = time.Now()
	if v := q.Get("to"); v != "" {
		if t, err := time.Parse(time.DateOnly, v); err == nil {
			to = t
		}
	}
	return
}

// accountDates is parseDateOnly for values stored per calendar day: without a
// valid "to" the range ends on the account's current day, which can differ from the
// server's. If that day cannot be read, it answers the request and ok is false.
func (h *Handler) accountDates(w http.ResponseWriter, r *http.Request, userID string) (from, to time.Time, ok bool) {
	from, to = parseDateOnly(r)
	if _, err := time.Parse(time.DateOnly, r.URL.Query().Get("to")); err == nil {
		return from, to, true
	}
	now, err := h.DB.AccountNow(r.Context(), userID)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "failed to determine the current day", r.URL.Path)
		return from, to, false
	}
	return from, time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC), true
}

func ParseFilters(r *http.Request) AnalyticsFilter {
	q := r.URL.Query()
	f := AnalyticsFilter{}

	if v := q.Get("from"); v != "" {
		f.From, _ = time.Parse("2006-01-02", v)
	}
	if v := q.Get("to"); v != "" {
		f.To, _ = time.Parse("2006-01-02", v)
	}
	if f.To.IsZero() {
		f.To = time.Now()
	}
	if v := q.Get("sport_type"); v != "" {
		if strings.Contains(v, ":") {
			if preds, err := sport.PredicatesFromFilterTokens(v); err == nil {
				f.SportPredicates = preds
			}
		} else {
			f.SportTypes, f.SubTypes = splitSportTypeFilter(v)
		}
	}
	if v := q.Get("sub_type"); v != "" {
		f.SubTypes = strings.Split(v, ",")
	}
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

	if v := q.Get("include_tags"); v != "" {
		for s := range strings.SplitSeq(v, ",") {
			if s = strings.TrimSpace(s); s != "" {
				if uid, err := uuid.Parse(s); err == nil {
					f.IncludeTags = append(f.IncludeTags, uid)
				}
			}
		}
	}
	if v := q.Get("exclude_tags"); v != "" {
		for s := range strings.SplitSeq(v, ",") {
			if s = strings.TrimSpace(s); s != "" {
				if uid, err := uuid.Parse(s); err == nil {
					f.ExcludeTags = append(f.ExcludeTags, uid)
				}
			}
		}
	}
	if v := q.Get("include_gear"); v != "" {
		for s := range strings.SplitSeq(v, ",") {
			if s = strings.TrimSpace(s); s != "" {
				if uid, err := uuid.Parse(s); err == nil {
					f.IncludeGear = append(f.IncludeGear, uid)
				}
			}
		}
	}
	if v := q.Get("exclude_gear"); v != "" {
		for s := range strings.SplitSeq(v, ",") {
			if s = strings.TrimSpace(s); s != "" {
				if uid, err := uuid.Parse(s); err == nil {
					f.ExcludeGear = append(f.ExcludeGear, uid)
				}
			}
		}
	}

	return f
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

// systemTagSQL is the condition that an activity a has the system tag with the
// code.
func systemTagSQL(code string) string {
	return "a.id IN (SELECT at.activity_id FROM activity_tags at JOIN tags t ON t.id = at.tag_id" +
		" WHERE t.system_code = '" + code + "' AND t.user_id = $1 AND t.is_system)"
}

// unitGearSQL is the condition that a unit a was done with one of the gear items
// in the placeholder gear.
func unitGearSQL(gear string) string {
	return database.UnitGearSQL("a.id", "whole.id") + " = ANY(" + gear + "::uuid[])"
}

// Outings translates the filter for the statistics. Conditions on what was done
// apply to each unit, so that of a triathlon only the matching legs stay.
// Conditions on the outing apply to all of it, and limits of distance and
// elevation to what the units left add up to.
func (f *AnalyticsFilter) Outings() database.OutingFilter {
	var out database.OutingFilter
	f.addUnitConditions(&out)
	f.addOutingConditions(&out)

	if f.DistMin != nil {
		out.Totals("outing.distance_m >= " + out.Arg(*f.DistMin*1000))
	}
	if f.DistMax != nil {
		out.Totals("outing.distance_m <= " + out.Arg(*f.DistMax*1000))
	}
	if f.ElevMin != nil {
		out.Totals("outing.elevation_gain_m >= " + out.Arg(*f.ElevMin))
	}
	if f.ElevMax != nil {
		out.Totals("outing.elevation_gain_m <= " + out.Arg(*f.ElevMax))
	}
	return out
}

// addSportCondition keeps the units of one of the sports. The sport multisport
// stands for all units of multisport activities.
func (f *AnalyticsFilter) addSportCondition(out *database.OutingFilter) {
	var sports []string
	for _, pred := range f.SportPredicates {
		switch {
		case pred.SubType != nil:
			sports = append(sports, "(a.sport_type = "+out.Arg(pred.Sport)+" AND COALESCE(a.sub_type, '') = "+out.Arg(*pred.SubType)+")")
		case pred.Sport == "multisport":
			sports = append(sports, database.MultisportUnitSQL)
		default:
			sports = append(sports, "a.sport_type = "+out.Arg(pred.Sport))
		}
	}
	if len(sports) == 0 && len(f.SportTypes) > 0 {
		sports = append(sports, "a.sport_type = ANY("+out.Arg(f.SportTypes)+")")
		if slices.Contains(f.SportTypes, "multisport") {
			sports = append(sports, database.MultisportUnitSQL)
		}
	}
	if len(sports) > 0 {
		out.Units(strings.Join(sports, " OR "))
	}
}

func (f *AnalyticsFilter) addUnitConditions(out *database.OutingFilter) {
	f.addSportCondition(out)
	if len(f.SubTypes) > 0 {
		out.Units("a.sub_type = ANY(" + out.Arg(f.SubTypes) + ")")
	}
	if f.PaceMinSecKm != nil {
		// Pace in s/km is 1000 / speed in m/s: the fastest pace is the highest speed.
		out.Units("a.avg_speed_ms <= " + out.Arg(1000.0 / *f.PaceMinSecKm))
	}
	if f.PaceMaxSecKm != nil {
		out.Units("a.avg_speed_ms >= " + out.Arg(1000.0 / *f.PaceMaxSecKm))
	}
	if f.GearID != nil {
		out.Units(unitGearSQL(out.Arg([]uuid.UUID{*f.GearID})))
	}
	if len(f.IncludeGear) > 0 {
		out.Units(unitGearSQL(out.Arg(f.IncludeGear)))
	}
	if len(f.ExcludeGear) > 0 {
		out.Units("(" + unitGearSQL(out.Arg(f.ExcludeGear)) + ") IS NOT TRUE")
	}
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
	if f.IsElectric != nil {
		out.Units("a.is_electric = " + out.Arg(*f.IsElectric))
	}
	if f.IsIndoor != nil {
		out.Units("a.is_indoor = " + out.Arg(*f.IsIndoor))
	}
	if f.IsVirtual != nil {
		out.Units("a.is_virtual = " + out.Arg(*f.IsVirtual))
	}
}

func (f *AnalyticsFilter) addOutingConditions(out *database.OutingFilter) {
	// An outing is on the date on which it began, also for the legs after midnight.
	if !f.From.IsZero() {
		out.Whole("a.started_at >= " + out.Arg(f.From))
	}
	if !f.To.IsZero() {
		out.Whole("a.started_at <= " + out.Arg(f.To))
	}
	if len(f.Weekdays) > 0 {
		out.Whole("EXTRACT(DOW FROM a.started_at) = ANY(" + out.Arg(f.Weekdays) + ")")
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
		out.Whole("EXTRACT(MONTH FROM a.started_at) = ANY(" + out.Arg(months) + ")")
	}
	// Weather filters require an activity_weather join that preserves one row per activity.
	// Keep the parsed parameters ignored until that query shape is implemented.
	_ = f.TempMin
	_ = f.TempMax
	_ = f.WeatherCondition

	if len(f.TimeOfDay) > 0 {
		out.Any("a.time_of_day && " + out.Arg(f.TimeOfDay))
	}
	if len(f.Countries) > 0 {
		out.Any("a.visited_country_codes && " + out.Arg(f.Countries) + "::text[]")
	}
	if len(f.Tags) > 0 {
		out.Any("a.tags && " + out.Arg(f.Tags))
	}
	for _, flag := range []struct {
		want *bool
		code string
	}{{f.IsCommute, "is_commute"}, {f.IsRace, "race"}} {
		switch {
		case flag.want == nil:
		case *flag.want:
			out.Any(systemTagSQL(flag.code))
		default:
			out.None(systemTagSQL(flag.code))
		}
	}
	// The outing must have all of these tags, each at any of its parts.
	for _, tag := range f.IncludeTags {
		out.Any("a.id IN (SELECT at.activity_id FROM activity_tags at WHERE at.tag_id = " + out.Arg(tag) + ")")
	}
	if len(f.ExcludeTags) > 0 {
		out.None("a.id IN (SELECT at.activity_id FROM activity_tags at WHERE at.tag_id = ANY(" + out.Arg(f.ExcludeTags) + "::uuid[]))")
	}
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
