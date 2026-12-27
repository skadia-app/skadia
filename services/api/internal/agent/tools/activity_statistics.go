package tools

import (
	"fmt"
	"time"

	"github.com/google/uuid"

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
// sport: the source of the rows with its condition, their start, the value and
// the number of activities.
func (m activityMetric) overTime(filter database.OutingFilter) (from, start, value, count string) {
	if m.outings != "" {
		return "outings o", "o.started_at", m.outings, "COUNT(*)"
	}
	return "units u WHERE " + filter.UnitWithSportSQL(), "u.outing_started_at", m.units, "COUNT(DISTINCT u.outing_id)"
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
	from, start, value, count := m.overTime(filter)
	values := fmt.Sprintf("%s, %s AS activity_count FROM %s", value, count, from)
	if group == "none" {
		return sql + "SELECT " + values
	}
	return sql + fmt.Sprintf("SELECT to_char(date_trunc('%s', %s), 'YYYY-MM-DD') AS period, %s GROUP BY period ORDER BY period", group, start, values)
}

// activityOutingFilter translates the criteria for the statistics. They mean the
// same as in the filter of the app: sport, modifiers and gear select the legs of
// a multisport activity, date, title, tag, commute and countries the activity as
// a whole. The distance limits a result, so for records that of each ranked leg,
// and otherwise that of the selected legs together. It also returns the criteria
// for the response.
func activityOutingFilter(area database.CountingArea, criteria activitySelectionCriteria, now time.Time, defaultDays int) (database.OutingFilter, map[string]any, string, error) {
	criteria, err := normalizeActivitySelectionCriteria(criteria)
	if err != nil {
		return database.OutingFilter{}, nil, "", err
	}
	period, defaultDaysApplied := resolveActivityPeriod(&criteria, now, defaultDays)
	filter, pattern := outingFilterForPeriod(area, criteria, period)
	return filter, activitySelectionCriteriaResponse(criteria, defaultDaysApplied), pattern, nil
}

func outingFilterForPeriod(area database.CountingArea, criteria activitySelectionCriteria, period []periodBound) (database.OutingFilter, string) {
	var filter database.OutingFilter
	for _, bound := range period {
		filter.Whole("a.started_at " + bound.operator + " " + filter.Arg(bound.at))
	}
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
	criteria                activitySelectionCriteria
	defaultDays             int
	metric, groupKey, group string
}

func (a aggregateStatsArgs) aggregate() activityAggregate {
	return activityAggregate{a.criteria(a.AllHistory), defaultActivitySelectionDays, activityMetricName(a.Metric), "group_by", a.groupBy()}
}

func (a aggregateTimeSeriesArgs) aggregate() activityAggregate {
	return activityAggregate{a.criteria(), defaultActivityTrendDays, activityMetricName(a.Metric), "bucket", a.bucket()}
}

func activityMetricName(name string) string {
	if metricUnits[name] == "" {
		return "count"
	}
	return name
}

func (a activityAggregate) query(userID string, now time.Time) (string, []any, map[string]any, error) {
	filter, criteria, _, err := activityOutingFilter(database.CountingTotals, a.criteria, now, a.defaultDays)
	if err != nil {
		return "", nil, nil, err
	}
	sql := activityMetrics[a.metric].aggregateSQL(filter, a.group)
	return sql, filter.QueryArgs(userID), criteria, nil
}

func buildQueryRecordsSQL(userID string, args queryRecordsArgs, now time.Time) (string, []any, map[string]any, error) {
	filter, criteria, pattern, err := activityOutingFilter(database.CountingRecords, args.criteria(args.AllHistory), now, defaultActivityTrendDays)
	if err != nil {
		return "", nil, nil, err
	}
	recordType := args.recordType()
	order := recordOrderSQL[recordType] + ", started_at DESC NULLS LAST, id"
	// Ranked before the activities are read, so only the listed ones are.
	prefix := ""
	if pattern != "" {
		prefix = outingTitleMatches(pattern, true) + ", "
	}
	sql := "WITH " + prefix + database.CountedOutingsSQL(database.CountingRecords, filter) + ", ranked AS (" +
		fmt.Sprintf("SELECT id, outing_id, net_distance_m, net_elevation_gain_m, row_number() OVER (ORDER BY %s) AS position FROM units u WHERE %s ORDER BY %s LIMIT %d", order, filter.UnitWithSportSQL(), order, args.limit()) + ") " +
		"SELECT " + activityRowColumns(pattern, "net.outing_id") + ", a.sport_type, a.sub_type, a.started_at, " +
		activityMeasures + ", a.elapsed_time_s, a.avg_heart_rate, a.max_heart_rate, " +
		"a.avg_speed_ms, a.avg_power_w, a.is_electric, a.is_indoor, a.is_virtual, a.is_commute, " + excludedFromStatsSQL + ", " +
		recordValueSQL[recordType] + " AS record_value " +
		"FROM ranked net JOIN activities a ON a.id = net.id ORDER BY net.position"
	return sql, filter.QueryArgs(userID), criteria, nil
}

func buildComparePeriodSQL(userID string, period activityDates, criteria activitySelectionCriteria) (string, []any) {
	filter, _ := outingFilterForPeriod(database.CountingTotals, criteria, period.bounds(nil))
	sql := "WITH " + database.CountedOutingsSQL(database.CountingTotals, filter) + " SELECT COUNT(*) AS count, " +
		activitySumSQL("total_distance_km", "o", "distance_m", distanceThresholdM, "ROUND((%s / 1000.0)::numeric, 1)::float8") + ", " +
		"COALESCE(SUM(o.elapsed_time_s), 0)::bigint AS total_duration_s, " +
		"(SELECT ROUND(AVG(u.avg_heart_rate)::numeric, 1)::float8 FROM units u WHERE " + filter.UnitWithSportSQL() + ") AS avg_heart_rate, " +
		activitySumSQL("total_elevation_m", "o", "elevation_gain_m", elevationThresholdM, "ROUND(%s::numeric, 0)::float8") + " " +
		"FROM outings o"
	return sql, filter.QueryArgs(userID)
}
