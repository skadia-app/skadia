package tools

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/calendar"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// The sums, series, comparisons and records of the assistant read the same
// query as the statistics of the app (database.CountedOutingsSQL).

// activityMetric is the SQL of a metric over rows o of outings, and over rows u
// of units for a value per sport. An average of values that belong to a single
// sport has no form over outings. It leaves out the changes between the
// disciplines, with and without a grouping (database.OutingFilter.UnitWithSportSQL).
type activityMetric struct {
	outings, units string
}

func activitySumSQL(name, alias, column string, threshold int, format string) string {
	sum := func(prefix string) string { return "COALESCE(SUM(" + alias + "." + prefix + column + "), 0)" }
	return liftValuesSQL(name, sum("net_"), sum(""), threshold, format)
}

func sumMetric(column string, threshold int, format string) activityMetric {
	return activityMetric{activitySumSQL("value", "o", column, threshold, format), activitySumSQL("value", "u", column, threshold, format)}
}

// Only outings with known distance enter the average. A sport may have
// several legs in one outing, so count that outing only once.
func averageDistanceSQL(alias, count string) string {
	average := func(prefix string) string {
		return fmt.Sprintf("SUM(%[1]s.%[2]sdistance_m) / NULLIF(%[3]s FILTER (WHERE %[1]s.distance_m IS NOT NULL), 0)", alias, prefix, count)
	}
	return liftValuesSQL("value", average("net_"), average(""), distanceThresholdM, "ROUND((%s / 1000.0)::numeric, 2)::float8")
}

var activityMetrics = map[string]activityMetric{
	"total_distance":  sumMetric("distance_m", distanceThresholdM, "%s / 1000.0"),
	"total_elevation": sumMetric("elevation_gain_m", elevationThresholdM, "%s"),
	"avg_distance":    {averageDistanceSQL("o", "COUNT(*)"), averageDistanceSQL("u", "COUNT(DISTINCT u.outing_id)")},
	"total_duration":  {"COALESCE(SUM(o.elapsed_time_s), 0) / 3600.0 AS value", "COALESCE(SUM(u.elapsed_time_s), 0) / 3600.0 AS value"},
	"count":           {"COUNT(*) AS value", "COUNT(DISTINCT u.outing_id) AS value"},
	"avg_heart_rate":  {units: "ROUND(AVG(u.avg_heart_rate)::numeric, 1)::float8 AS value"},
	"avg_speed":       {units: "ROUND((AVG(u.avg_speed_ms) * 3.6)::numeric, 2)::float8 AS value"},
	"avg_power":       {units: "ROUND(AVG(u.avg_power_w)::numeric, 1)::float8 AS value"},
}

// overTime returns the parts of a query for the metric that is not grouped by
// sport: the source of the rows with its condition, the value and
// the number of activities.
func (m activityMetric) overTime(filter database.OutingFilter) (from, value, count string) {
	if m.outings != "" {
		return "outings o", m.outings, "COUNT(*)"
	}
	return "units u WHERE " + filter.UnitWithSportSQL(), m.units, "COUNT(DISTINCT u.outing_id)"
}

func (m activityMetric) aggregateSQL(filter database.OutingFilter, group string) string {
	sql := "WITH " + database.CountedOutingsSQL(database.CountingTotals, filter) + " "
	if group == "sport" || group == "sport_tuple" {
		label, keys := "u.sport_type AS period", "u.sport_type"
		order := "value DESC NULLS LAST, period"
		if group == "sport_tuple" {
			label = "CASE WHEN u.sub_type IS NULL OR u.sub_type = '' THEN u.sport_type ELSE u.sport_type || '/' || u.sub_type END AS period, u.sport_type, u.sub_type"
			keys += ", u.sub_type"
			order += ", u.sport_type, u.sub_type NULLS LAST"
		}
		return sql + fmt.Sprintf("SELECT %s, %s, COUNT(DISTINCT u.outing_id) AS activity_count FROM units u WHERE %s GROUP BY %s ORDER BY %s", label, m.units, filter.UnitWithSportSQL(), keys, order)
	}
	from, value, count := m.overTime(filter)
	values := fmt.Sprintf("%s, %s AS activity_count FROM %s", value, count, from)
	if group == "none" {
		return sql + "SELECT " + values
	}
	return sql + fmt.Sprintf("SELECT to_char(%s::timestamp, 'YYYY-MM-DD') AS period, %s GROUP BY period ORDER BY period", database.OutingPeriodSQL(group), values)
}

// activityOutingFilter translates the criteria for the statistics. They mean the
// same as in the filter of the app: sport, modifiers and gear select the legs of
// a multisport activity, date, title, tag, commute and countries the activity as
// a whole. The distance limits a result, so for records that of each ranked leg,
// and otherwise that of the selected legs together. The second result is the title pattern.
func activityOutingFilter(area database.CountingArea, criteria activitySelectionCriteria) (database.OutingFilter, string) {
	var filter database.OutingFilter
	switch {
	case criteria.SportType != "":
		filter.Sports([]sport.Predicate{{Sport: criteria.SportType, SubType: criteria.SubType}})
	case criteria.SubType != nil:
		filter.Units("COALESCE(a.sub_type, '') = " + filter.Arg(*criteria.SubType))
	}
	filter.Modifiers(criteria.IsElectric, criteria.IsIndoor, criteria.IsVirtual)
	filter.Commute(criteria.IsCommute)
	filter.Countries(criteria.CountryCodes)
	if area == database.CountingRecords {
		if criteria.MinDistanceKM != nil {
			filter.Units("a.distance_m >= " + filter.Arg(*criteria.MinDistanceKM*1000))
		}
		if criteria.MaxDistanceKM != nil {
			filter.Units("a.distance_m <= " + filter.Arg(*criteria.MaxDistanceKM*1000))
		}
	} else {
		filter.DistanceBetween(criteria.MinDistanceKM, criteria.MaxDistanceKM)
	}
	if criteria.GearID != "" {
		filter.Gear([]uuid.UUID{criteria.gear})
	}
	if criteria.TagName != "" {
		filter.Any(taggedActivitySQL(filter.Arg(criteria.TagName)))
	}
	pattern := ""
	if criteria.TitleSearch != "" {
		pattern = filter.Arg("%" + database.EscapeLike(criteria.TitleSearch) + "%")
		filter.Any(ownTitleMatches(pattern))
	}
	return filter, pattern
}

type activityAggregate struct {
	criteria    activitySelectionCriteria
	defaultDays int
	metrics     []string
	// several says that the call named a list, whose answer is a list as well.
	several         bool
	groupKey, group string
}

func (a activityAggregate) bySport() bool { return a.group == "sport" || a.group == "sport_tuple" }

// countsUnits says that every metric reads the legs with a sport and not whole
// outings, which can count without one.
func (a activityAggregate) countsUnits() bool {
	return a.bySport() || !slices.ContainsFunc(a.metrics, func(name string) bool { return activityMetrics[name].outings != "" })
}

// A call with metric and metrics gets all of them, each once.
func (a aggregateStatsArgs) aggregate() activityAggregate {
	metrics := make([]string, 0, len(a.Metrics)+1)
	if a.Metric != "" || len(a.Metrics) == 0 {
		metrics = append(metrics, activityMetricName(a.Metric))
	}
	for _, name := range a.Metrics {
		if !slices.Contains(metrics, name) {
			metrics = append(metrics, name)
		}
	}
	return activityAggregate{a.criteria(a.AllHistory), defaultActivitySelectionDays, metrics, len(a.Metrics) > 0, "group_by", a.groupBy()}
}

func (a aggregateTimeSeriesArgs) aggregate() activityAggregate {
	return activityAggregate{a.criteria(false), defaultActivityTrendDays, []string{activityMetricName(a.Metric)}, false, "bucket", a.bucket()}
}

func activityMetricName(name string) string {
	if metricUnits[name] == "" {
		return "count"
	}
	return name
}

// A direct tool call has no turn to carry the profile. Read it only
// when needed, using the existing account reader, never the statistics role.
func statisticsToday(ctx context.Context, deps *Deps, userID string) (time.Time, error) {
	if day, ok := agent.TurnDay(ctx); ok {
		if day.IsZero() {
			return time.Time{}, fmt.Errorf("account day unavailable")
		}
		return day, nil
	}
	if deps == nil || deps.DB == nil || deps.DB.Pool == nil {
		return time.Time{}, fmt.Errorf("account profile unavailable")
	}
	if deps.services != nil {
		return deps.services.day()
	}
	var zone string
	err := deps.DB.Pool.QueryRow(ctx, "SELECT COALESCE(timezone, '') FROM users WHERE id=$1 AND deleted_at IS NULL", userID).Scan(&zone)
	if err != nil {
		return time.Time{}, fmt.Errorf("read account profile: %w", err)
	}
	return calendar.AccountDay(time.Now(), zone), nil
}

// accountToday is statisticsToday for a period that may not need it.
func accountToday(ctx context.Context, deps *Deps, userID string) func() (time.Time, error) {
	return func() (time.Time, error) { return statisticsToday(ctx, deps, userID) }
}

type statisticsSelection struct {
	filter database.OutingFilter
	activityWindow
}

// The list bounds each recording, while records and statistics bound the
// whole outing. All three expose exactly the window they used.
type activityWindow struct {
	filters  activitySelectionCriteria
	criteria map[string]any
	dates    calendar.Range
}

func prepareWindow(criteria activitySelectionCriteria, defaultDays int, today func() (time.Time, error)) (activityWindow, error) {
	c, err := normalizeActivityFilters(criteria)
	if err != nil {
		return activityWindow{}, err
	}
	dates, err := calendar.ParseFields(c.DateFrom, c.DateTo, "date_from", "date_to", false)
	if err != nil {
		return activityWindow{}, agent.ToolInputError(err.Error())
	}
	applied := c.applyPeriodDefault(defaultDays)
	if c.Days != nil {
		day, err := today()
		if err != nil {
			return activityWindow{}, err
		}
		window, err := calendar.LastDays(day, *c.Days)
		if err != nil {
			return activityWindow{}, agent.ToolInputError(err.Error())
		}
		dates = dates.Intersect(window)
	}
	return activityWindow{c, activitySelectionCriteriaResponse(c, applied), dates}, nil
}

// periodWithStart is the period of a search that always has a start: without one it
// covers the last days, today included, also if only the end is given.
func periodWithStart(from, to string, days int, today func() (time.Time, error)) (calendar.Range, error) {
	dates, err := calendar.ParseFields(from, to, "date_from", "date_to", false)
	if err != nil {
		return calendar.Range{}, agent.ToolInputError(err.Error())
	}
	if dates.From != "" {
		return dates, nil
	}
	day, err := today()
	if err != nil {
		return calendar.Range{}, err
	}
	window, err := calendar.LastDays(day, days)
	if err != nil {
		return calendar.Range{}, agent.ToolInputError(err.Error())
	}
	return calendar.Range{From: window.From, To: cmp.Or(dates.To, window.To)}, nil
}

// dayConditions bounds the local start day of single recordings.
func dayConditions(dates calendar.Range, conditions []string, params []any) ([]string, []any) {
	for _, bound := range []struct{ op, day string }{{">=", dates.From}, {"<=", dates.To}} {
		if bound.day != "" {
			params = append(params, bound.day)
			conditions = append(conditions, fmt.Sprintf("local_day %s $%d::date", bound.op, len(params)))
		}
	}
	return conditions, params
}

func (w activityWindow) withWindowCriteria(result map[string]any) map[string]any {
	result["criteria"] = w.criteria
	if w.filters.Days != nil {
		result["effective_range"] = nil
		if !w.dates.Empty() {
			result["effective_range"] = w.dates
		}
	}
	return result
}

// latestMatch says in an empty result whether the filters match in any other
// period, and when they last did. Results with a match leave it out.
type latestMatch struct {
	checked bool
	day     *string
}

func (m latestMatch) addTo(result map[string]any) {
	switch {
	case m.day != nil:
		result["latest_match_date"] = *m.day
	case m.checked:
		result["no_match_in_any_period"] = true
	}
}

// readLatestMatch reads the day with the query for the same filters without a
// period. A search of the whole history has already looked everywhere.
func (w activityWindow) readLatestMatch(ctx context.Context, tx pgx.Tx, query func(activityWindow) (string, []any)) (latestMatch, error) {
	latest := latestMatch{checked: true}
	if w.dates == (calendar.Range{}) {
		return latest, nil
	}
	w.dates = calendar.Range{}
	sql, params := query(w)
	// The empty result stands on its own, also if the search through the whole
	// history takes too long for the database.
	err := pgx.BeginFunc(ctx, tx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, sql, params...).Scan(&latest.day)
	})
	if failed, ok := errors.AsType[*pgconn.PgError](err); ok && failed.Code == "57014" && ctx.Err() == nil {
		return latestMatch{}, nil
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return latestMatch{}, fmt.Errorf("read the latest match: %w", err)
	}
	return latest, nil
}

// latestOutingDay reads the newest day among the rows the statistics count,
// outings or the units with a sport.
func latestOutingDay(area database.CountingArea, userID string, w activityWindow, cal database.OutingCalendar, units bool) (string, []any) {
	filter, _ := activityOutingFilter(area, w.filters)
	filter = cal.Apply(filter)
	from := "outings"
	if units {
		from = "units u WHERE " + filter.UnitWithSportSQL()
	}
	return "WITH " + database.CountedOutingsSQL(area, filter) + " SELECT to_char(MAX(outing_day), 'YYYY-MM-DD') FROM " + from, filter.QueryArgs(userID)
}

func latestRankedDay(userID string, w activityWindow, cal database.OutingCalendar) (string, []any) {
	return latestOutingDay(database.CountingRecords, userID, w, cal, true)
}

func (a activityAggregate) prepare(today func() (time.Time, error)) (statisticsSelection, error) {
	w, err := prepareWindow(a.criteria, a.defaultDays, today)
	if err != nil {
		return statisticsSelection{}, err
	}
	filter, _ := activityOutingFilter(database.CountingTotals, w.filters)
	filter.LocalDates(w.dates)
	return statisticsSelection{filter, w}, nil
}

func (a activityAggregate) query(metric, userID string, s statisticsSelection, cal database.OutingCalendar) (string, []any) {
	filter := cal.Apply(s.filter)
	return activityMetrics[metric].aggregateSQL(filter, a.group), filter.QueryArgs(userID)
}

func withStatistics(ctx context.Context, deps *Deps, userID string, read func(pgx.Tx, database.OutingCalendar) error) error {
	if strings.TrimSpace(userID) == "" {
		return fmt.Errorf("RLS context not initialized: userID is required")
	}
	pool, err := readonlyPool(deps)
	if err != nil {
		return err
	}
	return withReadonlyPoolUserRepeatableReadTx(ctx, pool, userID, func(tx pgx.Tx) error {
		cal, err := database.ReadOutingCalendar(ctx, tx, userID)
		if err != nil {
			return err
		}
		return read(tx, cal)
	})
}

func statisticsRows(ctx context.Context, tx pgx.Tx, sql string, args []any) ([]map[string]any, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return collectToolRows(rows)
}

// Units hold 0 for the net value of an unknown measurement, because sums need
// it. A single record has to keep it unknown.
const (
	unitNetDistance = "CASE WHEN distance_m IS NOT NULL THEN net_distance_m END"
	unitNetAscent   = "CASE WHEN elevation_gain_m IS NOT NULL THEN net_elevation_gain_m END"
)

func (args queryRecordsArgs) query(userID string, w activityWindow, cal database.OutingCalendar) (string, []any) {
	filter, pattern := activityOutingFilter(database.CountingRecords, w.filters)
	filter.LocalDates(w.dates)
	filter = cal.Apply(filter)
	params := filter.QueryArgs(userID)
	recordType := args.recordType()
	order := recordOrderSQL[recordType] + ", started_at DESC NULLS LAST, id"
	// Ranked before the activities are read, so only the listed ones are.
	prefix := ""
	if pattern != "" {
		prefix = outingTitleMatches(pattern, true) + ", "
	}
	sql := "WITH " + prefix + database.CountedOutingsSQL(database.CountingRecords, filter) + ", ranked AS (" +
		fmt.Sprintf("SELECT id, outing_id, outing_day, "+unitNetDistance+" AS net_distance_m, "+unitNetAscent+" AS net_elevation_gain_m, row_number() OVER (ORDER BY %s) AS position FROM units u WHERE %s ORDER BY %s LIMIT %d", order, filter.UnitWithSportSQL(), order, args.limit()) + ") " +
		"SELECT " + activityRowColumns(pattern, "net.outing_id") + ", a.sport_type, a.sub_type, a.started_at, local_day, net.outing_day, " +
		activityMeasures + ", a.elapsed_time_s, a.avg_heart_rate, a.max_heart_rate, " +
		"a.avg_speed_ms, a.avg_power_w, a.is_electric, a.is_indoor, a.is_virtual, " + commuteColumn(w.filters.IsCommute) + ", " + excludedFromStatsSQL + ", " +
		recordValueSQL[recordType] + " AS record_value " +
		`FROM ranked net JOIN activities a ON a.id = net.id AND a.user_id = $1
		LEFT JOIN activities whole ON whole.id = net.outing_id AND whole.id <> a.id AND whole.user_id = a.user_id ` +
		cal.RecordingDayJoinSQL(&params) + " ORDER BY net.position"
	return sql, params
}

func buildComparePeriodSQL(userID string, period calendar.Range, criteria activitySelectionCriteria, cal database.OutingCalendar) (string, []any) {
	filter, _ := activityOutingFilter(database.CountingTotals, criteria)
	filter.LocalDates(period)
	filter = cal.Apply(filter)
	sql := "WITH " + database.CountedOutingsSQL(database.CountingTotals, filter) + " SELECT COUNT(*) AS count, " +
		activitySumSQL("total_distance_km", "o", "distance_m", distanceThresholdM, "ROUND((%s / 1000.0)::numeric, 1)::float8") + ", " +
		"COALESCE(SUM(o.elapsed_time_s), 0)::bigint AS total_duration_s, " +
		"(SELECT ROUND(AVG(u.avg_heart_rate)::numeric, 1)::float8 FROM units u WHERE " + filter.UnitWithSportSQL() + ") AS avg_heart_rate, " +
		activitySumSQL("total_elevation_m", "o", "elevation_gain_m", elevationThresholdM, "ROUND(%s::numeric, 0)::float8") + " " +
		"FROM outings o"
	return sql, filter.QueryArgs(userID)
}
