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

var activityMetrics = map[string]activityMetric{
	"total_distance":  {"COALESCE(SUM(o.distance_m), 0) / 1000.0", "COALESCE(SUM(u.distance_m), 0) / 1000.0"},
	"total_duration":  {"COALESCE(SUM(o.elapsed_time_s), 0) / 3600.0", "COALESCE(SUM(u.elapsed_time_s), 0) / 3600.0"},
	"count":           {"COUNT(*)", "COUNT(DISTINCT u.outing_id)"},
	"total_elevation": {"COALESCE(SUM(o.elevation_gain_m), 0)", "COALESCE(SUM(u.elevation_gain_m), 0)"},
	// In a sport group the sum spans all legs, but only outings with
	// at least one known distance contribute to the denominator.
	"avg_distance": {
		"ROUND((AVG(o.distance_m) / 1000.0)::numeric, 2)::float8",
		"ROUND((SUM(u.distance_m) / NULLIF(COUNT(DISTINCT u.outing_id) FILTER (WHERE u.distance_m IS NOT NULL), 0) / 1000.0)::numeric, 2)::float8",
	},
	"avg_heart_rate": {units: "ROUND(AVG(u.avg_heart_rate)::numeric, 1)::float8"},
	"avg_speed":      {units: "ROUND((AVG(u.avg_speed_ms) * 3.6)::numeric, 2)::float8"},
	"avg_power":      {units: "ROUND(AVG(u.avg_power_w)::numeric, 1)::float8"},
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
		return sql + fmt.Sprintf("SELECT %s, %s AS value, COUNT(DISTINCT u.outing_id) AS activity_count FROM units u WHERE %s GROUP BY %s ORDER BY %s", label, m.units, filter.UnitWithSportSQL(), keys, order)
	}
	from, start, value, count := m.overTime(filter)
	values := fmt.Sprintf("%s AS value, %s AS activity_count FROM %s", value, count, from)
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
		fmt.Sprintf("SELECT id,outing_id, row_number() OVER (ORDER BY %s) AS position FROM units u WHERE %s ORDER BY %s LIMIT %d", order, filter.UnitWithSportSQL(), order, args.limit()) + ") " +
		"SELECT a.id, " + titleColumns(pattern, "ranked.outing_id") + ", a.sport_type, a.sub_type, a.started_at, " +
		"a.distance_m, a.elapsed_time_s, a.avg_heart_rate, a.max_heart_rate, a.elevation_gain_m, " +
		"a.avg_speed_ms, a.avg_power_w, a.is_electric, a.is_indoor, a.is_virtual, a.is_commute, " + excludedFromStatsSQL + ", a.start_city, " +
		recordValueSQL[recordType] + " AS record_value " +
		"FROM ranked JOIN activities a ON a.id = ranked.id ORDER BY ranked.position"
	return sql, filter.QueryArgs(userID), criteria, nil
}

func buildComparePeriodSQL(userID string, period activityDates, criteria activitySelectionCriteria) (string, []any) {
	filter, _ := outingFilterForPeriod(database.CountingTotals, criteria, period.bounds(nil))
	sql := "WITH " + database.CountedOutingsSQL(database.CountingTotals, filter) + " SELECT COUNT(*) AS count, " +
		"ROUND((COALESCE(SUM(o.distance_m), 0) / 1000.0)::numeric, 1)::float8 AS total_distance_km, " +
		"COALESCE(SUM(o.elapsed_time_s), 0)::bigint AS total_duration_s, " +
		"(SELECT ROUND(AVG(u.avg_heart_rate)::numeric, 1)::float8 FROM units u WHERE " + filter.UnitWithSportSQL() + ") AS avg_heart_rate, " +
		"ROUND(COALESCE(SUM(o.elevation_gain_m), 0)::numeric, 0)::float8 AS total_elevation_m " +
		"FROM outings o"
	return sql, filter.QueryArgs(userID)
}
