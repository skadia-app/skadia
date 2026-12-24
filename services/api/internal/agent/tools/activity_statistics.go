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
	"avg_distance": {
		"ROUND((COALESCE(AVG(o.distance_m), 0) / 1000.0)::numeric, 2)::float8",
		"ROUND((COALESCE(SUM(u.distance_m) / NULLIF(COUNT(DISTINCT u.outing_id) FILTER (WHERE u.distance_m IS NOT NULL), 0), 0) / 1000.0)::numeric, 2)::float8",
	},
	"avg_heart_rate": {units: "ROUND(AVG(u.avg_heart_rate)::numeric, 1)::float8"},
	"avg_speed":      {units: "ROUND((COALESCE(AVG(u.avg_speed_ms), 0) * 3.6)::numeric, 2)::float8"},
	"avg_power":      {units: "ROUND(COALESCE(AVG(u.avg_power_w), 0)::numeric, 1)::float8"},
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

// activityOutingFilter translates the criteria for the statistics. They mean the
// same as in the filter of the app: sport, modifiers and gear select the legs of
// a multisport activity, date, title, tag, commute and countries the activity as
// a whole. The distance limits a result, so for records that of each ranked leg,
// and otherwise that of the selected legs together. It also returns the criteria
// for the response.
func activityOutingFilter(area database.CountingArea, criteria activitySelectionCriteria, now time.Time) (database.OutingFilter, map[string]any, error) {
	var filter database.OutingFilter
	criteria, err := normalizeActivitySelectionCriteria(criteria)
	if err != nil {
		return filter, nil, err
	}
	period, defaultDaysApplied, err := resolveActivityPeriod(&criteria, now)
	if err != nil {
		return filter, nil, err
	}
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
	if criteria.TitleSearch != "" {
		filter.Any("a.title ILIKE " + filter.Arg("%"+criteria.TitleSearch+"%"))
	}
	if criteria.GearID != "" {
		gearID, err := uuid.Parse(criteria.GearID)
		if err != nil {
			return filter, nil, fmt.Errorf("invalid gear_id: %w", err)
		}
		filter.Gear([]uuid.UUID{gearID})
	}
	if criteria.TagName != "" {
		filter.Any("a.id IN (SELECT at.activity_id FROM activity_tags at JOIN tags t ON t.id = at.tag_id WHERE t.user_id = $1 AND lower(t.name) = lower(" + filter.Arg(criteria.TagName) + "))")
	}
	return filter, activitySelectionCriteriaResponse(criteria, defaultDaysApplied), nil
}

func buildAggregateStatsSQL(userID string, args aggregateStatsArgs, now time.Time) (string, []any, error) {
	filter, _, err := activityOutingFilter(database.CountingTotals, activitySelectionCriteria{
		SportQuery:    args.SportQuery,
		SportType:     args.SportType,
		SubType:       args.SubType,
		Days:          args.Days,
		DateFrom:      args.DateFrom,
		DateTo:        args.DateTo,
		AllHistory:    args.AllHistory,
		MinDistanceKM: args.MinDistanceKM,
		MaxDistanceKM: args.MaxDistanceKM,
		TitleSearch:   args.TitleSearch,
		GearID:        args.GearID,
		TagName:       args.TagName,
		IsElectric:    args.IsElectric,
		IsIndoor:      args.IsIndoor,
		IsVirtual:     args.IsVirtual,
		IsCommute:     args.IsCommute,
		CountryCodes:  args.CountryCodes,
	}, now)
	if err != nil {
		return "", nil, err
	}
	metric := activityMetrics[args.metric()]
	from, start, value, count := metric.overTime(filter)
	sql := "WITH " + database.CountedOutingsSQL(database.CountingTotals, filter) + " "
	switch groupBy := args.groupBy(); groupBy {
	case "week", "month":
		sql += fmt.Sprintf("SELECT date_trunc('%s', %s)::date AS period, %s AS value FROM %s GROUP BY period ORDER BY period", groupBy, start, value, from)
	case "sport":
		sql += fmt.Sprintf("SELECT u.sport_type AS period, %s AS value FROM units u WHERE %s GROUP BY u.sport_type ORDER BY value DESC", metric.units, filter.UnitWithSportSQL())
	case "sport_tuple":
		sql += fmt.Sprintf("SELECT CASE WHEN u.sub_type IS NULL OR u.sub_type = '' THEN u.sport_type ELSE u.sport_type || '/' || u.sub_type END AS period, u.sport_type, u.sub_type, %s AS value FROM units u WHERE %s GROUP BY u.sport_type, u.sub_type ORDER BY value DESC", metric.units, filter.UnitWithSportSQL())
	default:
		sql += fmt.Sprintf("SELECT %s AS value, %s AS activity_count FROM %s", value, count, from)
	}
	return sql, filter.QueryArgs(userID), nil
}

func buildAggregateTimeSeriesSQL(userID string, args aggregateTimeSeriesArgs, now time.Time) (string, []any, map[string]any, error) {
	days := args.Days
	if days == nil && args.DateFrom == "" && args.DateTo == "" {
		defaultDays := 365
		days = &defaultDays
	}
	filter, criteria, err := activityOutingFilter(database.CountingTotals, activitySelectionCriteria{
		SportQuery:   args.SportQuery,
		SportType:    args.SportType,
		SubType:      args.SubType,
		Days:         days,
		DateFrom:     args.DateFrom,
		DateTo:       args.DateTo,
		IsElectric:   args.IsElectric,
		IsIndoor:     args.IsIndoor,
		IsVirtual:    args.IsVirtual,
		IsCommute:    args.IsCommute,
		CountryCodes: args.CountryCodes,
	}, now)
	if err != nil {
		return "", nil, nil, err
	}
	from, start, value, count := activityMetrics[args.metric()].overTime(filter)
	sql := "WITH " + database.CountedOutingsSQL(database.CountingTotals, filter) +
		fmt.Sprintf(" SELECT date_trunc('%s', %s)::date AS period, %s AS value, %s AS activity_count FROM %s GROUP BY period ORDER BY period", args.bucket(), start, value, count, from)
	return sql, filter.QueryArgs(userID), criteria, nil
}

func buildQueryRecordsSQL(userID string, args queryRecordsArgs, now time.Time) (string, []any, map[string]any, error) {
	days := args.Days
	if days == nil && args.DateFrom == "" && args.DateTo == "" && !args.AllHistory {
		defaultDays := 365
		days = &defaultDays
	}
	filter, criteria, err := activityOutingFilter(database.CountingRecords, activitySelectionCriteria{
		SportQuery:    args.SportQuery,
		SportType:     args.SportType,
		SubType:       args.SubType,
		Days:          days,
		DateFrom:      args.DateFrom,
		DateTo:        args.DateTo,
		AllHistory:    args.AllHistory,
		MinDistanceKM: args.MinDistanceKM,
		MaxDistanceKM: args.MaxDistanceKM,
		TitleSearch:   args.TitleSearch,
		GearID:        args.GearID,
		TagName:       args.TagName,
		IsElectric:    args.IsElectric,
		IsIndoor:      args.IsIndoor,
		IsVirtual:     args.IsVirtual,
		IsCommute:     args.IsCommute,
		CountryCodes:  args.CountryCodes,
	}, now)
	if err != nil {
		return "", nil, nil, err
	}
	recordType := args.recordType()
	order := recordOrderSQL[recordType] + ", started_at DESC NULLS LAST, id"
	// Ranked before the activities are read, so only the listed ones are.
	sql := "WITH " + database.CountedOutingsSQL(database.CountingRecords, filter) + ", ranked AS (" +
		fmt.Sprintf("SELECT id, row_number() OVER (ORDER BY %s) AS position FROM units u WHERE %s ORDER BY %s LIMIT %d", order, filter.UnitWithSportSQL(), order, args.limit()) + ") " +
		"SELECT a.id, a.title, a.sport_type, a.sub_type, a.started_at, " +
		"a.distance_m, a.elapsed_time_s, a.avg_heart_rate, a.max_heart_rate, a.elevation_gain_m, " +
		"a.avg_speed_ms, a.avg_power_w, a.is_electric, a.is_indoor, a.is_virtual, a.is_commute, " + excludedFromStatsSQL + ", a.start_city, " +
		recordValueSQL[recordType] + " AS record_value " +
		"FROM ranked JOIN activities a ON a.id = ranked.id ORDER BY ranked.position"
	return sql, filter.QueryArgs(userID), criteria, nil
}

func buildComparePeriodSQL(userID, start, end string, args comparePeriodsArgs) (string, []any, error) {
	startDate, err := parseDateOnly(start)
	if err != nil {
		return "", nil, fmt.Errorf("invalid period start %q: %w", start, err)
	}
	endDate, err := parseDateOnly(end)
	if err != nil {
		return "", nil, fmt.Errorf("invalid period end %q: %w", end, err)
	}
	filter, _, err := activityOutingFilter(database.CountingTotals, activitySelectionCriteria{
		SportQuery:   args.SportQuery,
		SportType:    args.SportType,
		SubType:      args.SubType,
		IsElectric:   args.IsElectric,
		IsIndoor:     args.IsIndoor,
		IsVirtual:    args.IsVirtual,
		IsCommute:    args.IsCommute,
		CountryCodes: args.CountryCodes,
		AllHistory:   true, // the period follows
	}, time.Time{})
	if err != nil {
		return "", nil, err
	}
	filter.Whole("a.started_at::date BETWEEN " + filter.Arg(startDate) + " AND " + filter.Arg(endDate))
	sql := "WITH " + database.CountedOutingsSQL(database.CountingTotals, filter) + " SELECT COUNT(*) AS count, " +
		"ROUND((COALESCE(SUM(o.distance_m), 0) / 1000.0)::numeric, 1)::float8 AS total_distance_km, " +
		"COALESCE(SUM(o.elapsed_time_s), 0)::bigint AS total_duration_s, " +
		"(SELECT ROUND(COALESCE(AVG(u.avg_heart_rate), 0)::numeric, 1)::float8 FROM units u WHERE " + filter.UnitWithSportSQL() + ") AS avg_heart_rate, " +
		"ROUND(COALESCE(SUM(o.elevation_gain_m), 0)::numeric, 0)::float8 AS total_elevation_m " +
		"FROM outings o"
	return sql, filter.QueryArgs(userID), nil
}
