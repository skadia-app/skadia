package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/calendar"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
)

var validActivitySorts = map[string]string{
	"date":      "started_at",
	"distance":  "distance_m",
	"duration":  "elapsed_time_s",
	"hr":        "avg_heart_rate",
	"elevation": "elevation_gain_m",
}

var metricUnits = map[string]string{
	"total_distance":  "km",
	"total_duration":  "h",
	"count":           "activities",
	"avg_heart_rate":  "bpm",
	"total_elevation": "m",
	"avg_distance":    "km",
	"avg_speed":       "km/h",
	"avg_power":       "W",
}

// recordOrderSQL ranks the rows of units in database.CountedOutingsSQL.
var recordOrderSQL = map[string]string{
	"longest_distance":  "distance_m DESC NULLS LAST",
	"longest_duration":  "elapsed_time_s DESC NULLS LAST",
	"most_elevation":    "elevation_gain_m DESC NULLS LAST",
	"highest_avg_speed": "avg_speed_ms DESC NULLS LAST",
	"highest_avg_power": "avg_power_w DESC NULLS LAST",
	"highest_hr":        "max_heart_rate DESC NULLS LAST, avg_heart_rate DESC NULLS LAST",
}

var recordValueSQL = map[string]string{
	"longest_distance":  "ROUND((a.distance_m / 1000.0)::numeric, 2)::float8",
	"longest_duration":  "a.elapsed_time_s",
	"most_elevation":    "a.elevation_gain_m",
	"highest_avg_speed": "ROUND((a.avg_speed_ms * 3.6)::numeric, 2)::float8",
	"highest_avg_power": "a.avg_power_w",
	"highest_hr":        "COALESCE(a.max_heart_rate, a.avg_heart_rate)",
}

var recordUnits = map[string]string{
	"longest_distance":  "km",
	"longest_duration":  "s",
	"most_elevation":    "m",
	"highest_avg_speed": "km/h",
	"highest_avg_power": "W",
	"highest_hr":        "bpm",
}

type activitySportArgs struct {
	SportQuery   string   `json:"sport_query,omitempty"`
	SportType    string   `json:"sport_type,omitempty"`
	SubType      *string  `json:"sub_type,omitempty"`
	IsElectric   *bool    `json:"is_electric,omitempty"`
	IsIndoor     *bool    `json:"is_indoor,omitempty"`
	IsVirtual    *bool    `json:"is_virtual,omitempty"`
	IsCommute    *bool    `json:"is_commute,omitempty"`
	CountryCodes []string `json:"country_codes,omitempty"`
}

type activityTimeArgs struct {
	activitySportArgs
	Days     *int   `json:"days,omitempty"`
	DateFrom string `json:"date_from,omitempty"`
	DateTo   string `json:"date_to,omitempty"`
}

type activitySearchArgs struct {
	activityTimeArgs
	MinDistanceKM *float64 `json:"min_distance_km,omitempty"`
	MaxDistanceKM *float64 `json:"max_distance_km,omitempty"`
	TitleSearch   string   `json:"title_search,omitempty"`
	GearID        string   `json:"gear_id,omitempty"`
	TagName       string   `json:"tag_name,omitempty"`
}

func (a activitySportArgs) criteria() activitySelectionCriteria {
	if a.SubType != nil {
		a.SubType = new(strings.TrimSpace(*a.SubType))
	}
	return activitySelectionCriteria{
		statisticsRead: true,
		SportQuery:     a.SportQuery,
		SportType:      a.SportType,
		SubType:        a.SubType,
		IsElectric:     a.IsElectric,
		IsIndoor:       a.IsIndoor,
		IsVirtual:      a.IsVirtual,
		IsCommute:      a.IsCommute,
		CountryCodes:   a.CountryCodes,
	}
}

func (a activityTimeArgs) criteria() activitySelectionCriteria {
	c := a.activitySportArgs.criteria()
	c.Days, c.DateFrom, c.DateTo = a.Days, a.DateFrom, a.DateTo
	return c
}

func (a activitySearchArgs) criteria(allHistory bool) activitySelectionCriteria {
	c := a.activityTimeArgs.criteria()
	c.AllHistory = allHistory
	c.MinDistanceKM, c.MaxDistanceKM = a.MinDistanceKM, a.MaxDistanceKM
	c.TitleSearch, c.GearID, c.TagName = a.TitleSearch, a.GearID, a.TagName
	return c
}

type queryActivitiesArgs struct {
	activitySearchArgs
	Limit  *int   `json:"limit,omitempty"`
	SortBy string `json:"sort_by,omitempty"`
}

type aggregateStatsArgs struct {
	activitySearchArgs
	Metric     string `json:"metric,omitempty"`
	AllHistory bool   `json:"all_history,omitempty"`
	GroupBy    string `json:"group_by,omitempty"`
}

type aggregateTimeSeriesArgs struct {
	activityTimeArgs
	Metric string `json:"metric,omitempty"`
	Bucket string `json:"bucket,omitempty"`
}

type queryRecordsArgs struct {
	activitySearchArgs
	RecordType string `json:"record_type,omitempty"`
	AllHistory bool   `json:"all_history,omitempty"`
	Limit      *int   `json:"limit,omitempty"`
}

type comparePeriodsArgs struct {
	activitySportArgs
	Period1Start string `json:"period1_start"`
	Period1End   string `json:"period1_end"`
	Period2Start string `json:"period2_start"`
	Period2End   string `json:"period2_end"`
}

type getActivityDetailArgs struct {
	ActivityID string `json:"activity_id"`
}

// excludedFromStatsSQL marks listed activities that the sums leave out, also as
// part of an excluded multisport activity.
var excludedFromStatsSQL = "NOT " + database.CountedActivitySQL(database.CountingTotals) + " AS excluded_from_stats"

// A UUID read into a generic row would otherwise encode as 16 numbers.
func activityRowColumns(pattern, outingID string) string {
	return "a.id::text, a.start_city, a.end_city, " + titleColumns(pattern, outingID)
}

func RegisterActivityTools(reg *Registry) {
	for _, tool := range ActivityTools() {
		reg.Register(tool)
	}
}

func ActivityTools() []*Tool {
	tools := []*Tool{
		{
			Name:        "query_activities",
			Description: "List recordings (default 30 days). Includes legs/excluded. Totals via aggregate_stats. Search both titles across legs/recordings. Minutes with pauses, longest first. Distance/ascent exclude lifts, filters/sort include them.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"sport_query":{"type":"string","description":"Sport, preferably as canonical key (e.g. cycling, running, hiking, swimming); the user's wording also works"},"sport_type":{"type":"string"},"sub_type":{"type":"string"},"days":{"type":"integer","minimum":1},"date_from":{"type":"string","format":"date"},"date_to":{"type":"string","format":"date"},"limit":{"type":"integer","minimum":1,"maximum":50},"sort_by":{"type":"string","enum":["date","distance","duration","hr","elevation"]},"min_distance_km":{"type":"number","minimum":0},"max_distance_km":{"type":"number","minimum":0},"title_search":{"type":"string"},"gear_id":{"type":"string","format":"uuid"},"tag_name":{"type":"string"},"is_electric":{"type":"boolean"},"is_indoor":{"type":"boolean"},"is_virtual":{"type":"boolean"},"is_commute":{"type":"boolean"},"country_codes":{"type":"array","items":{"type":"string","pattern":"^[A-Za-z]{2}$"}}},"additionalProperties":false}`),
			Permission:  PermissionRead,
			IsUserOwned: true,
			ExecuteRead: executeQueryActivities,
		},
		PreviewActivitySelectionTool(),
		{
			Name:        "aggregate_stats",
			Description: "Stats by local start day, inclusive. days=N through today (default 30) or all_history. Skip excluded. Multisport once/group. Both titles across legs/recordings. Net km/ascent, limits include lifts.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"metric":{"type":"string","enum":["total_distance","total_duration","count","avg_heart_rate","total_elevation","avg_distance","avg_speed","avg_power"]},"sport_query":{"type":"string","description":"Sport key or user wording"},"sport_type":{"type":"string"},"sub_type":{"type":"string"},"days":{"type":"integer","minimum":1},"date_from":{"type":"string","format":"date"},"date_to":{"type":"string","format":"date"},"all_history":{"type":"boolean"},"group_by":{"type":"string","enum":["none","week","month","sport","sport_tuple"]},"min_distance_km":{"type":"number","minimum":0},"max_distance_km":{"type":"number","minimum":0},"title_search":{"type":"string"},"gear_id":{"type":"string","format":"uuid"},"tag_name":{"type":"string"},"is_electric":{"type":"boolean"},"is_indoor":{"type":"boolean"},"is_virtual":{"type":"boolean"},"is_commute":{"type":"boolean"},"country_codes":{"type":"array","items":{"type":"string","pattern":"^[A-Za-z]{2}$"}}},"additionalProperties":false}`),
			Permission:  PermissionRead,
			IsUserOwned: true,
			ExecuteRead: executeAggregateStats,
		},
		{
			Name:        "aggregate_time_series",
			Description: "Trends by local start day, inclusive. days=N through today (default 365). Skip excluded, count multisport once/bucket. Hours with pauses. Distance/ascent exclude lifts.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"metric":{"type":"string","enum":["total_distance","total_duration","count","avg_heart_rate","total_elevation","avg_distance","avg_speed","avg_power"]},"bucket":{"type":"string","enum":["day","week","month","year"]},"sport_query":{"type":"string","description":"Sport key or user wording"},"sport_type":{"type":"string"},"sub_type":{"type":"string"},"days":{"type":"integer","minimum":1},"date_from":{"type":"string","format":"date"},"date_to":{"type":"string","format":"date"},"is_electric":{"type":"boolean"},"is_indoor":{"type":"boolean"},"is_virtual":{"type":"boolean"},"is_commute":{"type":"boolean"},"country_codes":{"type":"array","items":{"type":"string","pattern":"^[A-Za-z]{2}$"}}},"additionalProperties":false}`),
			Permission:  PermissionRead,
			IsUserOwned: true,
			ExecuteRead: executeAggregateTimeSeries,
		},
		{
			Name:        "query_records",
			Description: "Rank activities (default 365 days, or all_history). Skip excluded, rank legs separately. Search both titles across legs/recordings. Time with pauses. count: visible. Distance/ascent exclude lifts, limits/rank/record_value include them.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"record_type":{"type":"string","enum":["longest_distance","longest_duration","most_elevation","highest_avg_speed","highest_avg_power","highest_hr"]},"sport_query":{"type":"string","description":"Sport, preferably as canonical key (e.g. cycling, running, hiking); the user's wording also works"},"sport_type":{"type":"string"},"sub_type":{"type":"string"},"days":{"type":"integer","minimum":1},"date_from":{"type":"string","format":"date"},"date_to":{"type":"string","format":"date"},"all_history":{"type":"boolean"},"limit":{"type":"integer","minimum":1,"maximum":20},"min_distance_km":{"type":"number","minimum":0},"max_distance_km":{"type":"number","minimum":0},"title_search":{"type":"string"},"gear_id":{"type":"string","format":"uuid"},"tag_name":{"type":"string"},"is_electric":{"type":"boolean"},"is_indoor":{"type":"boolean"},"is_virtual":{"type":"boolean"},"is_commute":{"type":"boolean"},"country_codes":{"type":"array","items":{"type":"string","pattern":"^[A-Za-z]{2}$"}}},"additionalProperties":false}`),
			Permission:  PermissionRead,
			IsUserOwned: true,
			ExecuteRead: executeQueryRecords,
		},
		{
			Name:        "compare_periods",
			Description: "Compare activity totals and heart rate for two inclusive ranges of local start days. Skip excluded, count multisport once. Seconds with pauses. Distance/ascent exclude lifts.",
			InputSchema: json.RawMessage(`{"type":"object","required":["period1_start","period1_end","period2_start","period2_end"],"properties":{"period1_start":{"type":"string","format":"date"},"period1_end":{"type":"string","format":"date"},"period2_start":{"type":"string","format":"date"},"period2_end":{"type":"string","format":"date"},"sport_query":{"type":"string","description":"Sport, preferably as canonical key (e.g. cycling, running, hiking); the user's wording also works"},"sport_type":{"type":"string"},"sub_type":{"type":"string"},"is_electric":{"type":"boolean"},"is_indoor":{"type":"boolean"},"is_virtual":{"type":"boolean"},"is_commute":{"type":"boolean"},"country_codes":{"type":"array","items":{"type":"string","pattern":"^[A-Za-z]{2}$"}}},"additionalProperties":false}`),
			Permission:  PermissionRead,
			IsUserOwned: true,
			ExecuteRead: executeComparePeriods,
		},
		{
			Name:        "get_activity_detail",
			Description: "Get activity details by ID. Distance/ascent exclude lifts. *_with_lifts gives recorded values.",
			InputSchema: json.RawMessage(`{"type":"object","required":["activity_id"],"properties":{"activity_id":{"type":"string","format":"uuid"}},"additionalProperties":false}`),
			Permission:  PermissionRead,
			IsUserOwned: true,
			ExecuteRead: executeGetActivityDetail,
		},
	}
	return append(tools, WriteActivityTools()...)
}

func executeQueryActivities(ctx context.Context, deps *Deps, userID string, raw json.RawMessage) (any, error) {
	var args queryActivitiesArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, fmt.Errorf("decode query_activities args: %w", err)
	}
	sql, params, criteria, err := buildQueryActivitiesSQL(userID, args, time.Now().UTC())
	if err != nil {
		return nil, err
	}
	rows, err := queryRowsForUser(ctx, deps, userID, sql, params...)
	if err != nil {
		return nil, err
	}
	activities := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		activities = append(activities, formatActivityCompact(row))
	}
	return map[string]any{"activities": activities, "criteria": criteria}, nil
}

func decodeAggregate(raw json.RawMessage, args any) error {
	err := json.Unmarshal(raw, args)
	if invalid, ok := errors.AsType[*json.UnmarshalTypeError](err); ok && invalid.Field == "days" {
		return agent.ToolInputError("days outside representable calendar range")
	}
	return err
}

func executeAggregateStats(ctx context.Context, deps *Deps, userID string, raw json.RawMessage) (any, error) {
	var args aggregateStatsArgs
	if err := decodeAggregate(raw, &args); err != nil {
		return nil, fmt.Errorf("decode aggregate_stats args: %w", err)
	}
	return args.aggregate().read(ctx, deps, userID)
}

func executeAggregateTimeSeries(ctx context.Context, deps *Deps, userID string, raw json.RawMessage) (any, error) {
	var args aggregateTimeSeriesArgs
	if err := decodeAggregate(raw, &args); err != nil {
		return nil, fmt.Errorf("decode aggregate_time_series args: %w", err)
	}
	return args.aggregate().read(ctx, deps, userID)
}

func (a activityAggregate) read(ctx context.Context, deps *Deps, userID string) (any, error) {
	selection, err := a.prepare(func() (time.Time, error) { return statisticsToday(ctx, deps, userID) })
	if err != nil {
		return nil, err
	}
	var rows []map[string]any
	err = withStatistics(ctx, deps, userID, func(tx pgx.Tx, cal database.OutingCalendar) error {
		sql, params := a.query(userID, selection, cal)
		var err error
		rows, err = statisticsRows(ctx, tx, sql, params)
		return err
	})
	if err != nil {
		return nil, err
	}
	result := map[string]any{
		"metric": a.metric, "unit": metricUnits[a.metric], "criteria": selection.criteria,
		a.groupKey: a.group, "data": rows,
	}
	if selection.criteria["days"] != nil {
		result["effective_range"] = nil
		if !selection.dates.Empty() {
			result["effective_range"] = selection.dates
		}
	}
	return result, nil
}

func executeQueryRecords(ctx context.Context, deps *Deps, userID string, raw json.RawMessage) (any, error) {
	var args queryRecordsArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, fmt.Errorf("decode query_records args: %w", err)
	}
	sql, params, criteria, err := buildQueryRecordsSQL(userID, args, time.Now().UTC())
	if err != nil {
		return nil, err
	}
	rows, err := queryRowsForUser(ctx, deps, userID, sql, params...)
	if err != nil {
		return nil, err
	}
	records := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		record := formatActivityCompact(row)
		record["record_value"] = row["record_value"]
		record["record_unit"] = recordUnits[args.recordType()]
		if args.recordType() == "longest_duration" {
			record["record_formatted"] = formatDuration(row["record_value"])
		}
		records = append(records, record)
	}
	return map[string]any{
		"record_type": args.recordType(),
		"unit":        recordUnits[args.recordType()],
		"criteria":    criteria,
		"records":     records,
		"count":       len(records),
	}, nil
}

func executeComparePeriods(ctx context.Context, deps *Deps, userID string, raw json.RawMessage) (any, error) {
	var args comparePeriodsArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, fmt.Errorf("decode compare_periods args: %w", err)
	}
	first, err := comparisonDates(args.Period1Start, args.Period1End, "period1")
	if err != nil {
		return nil, err
	}
	second, err := comparisonDates(args.Period2Start, args.Period2End, "period2")
	if err != nil {
		return nil, err
	}
	criteria, err := normalizeActivityFilters(args.criteria())
	if err != nil {
		return nil, err
	}
	result := map[string]any{"criteria": activitySelectionCriteriaResponse(criteria, false)}
	err = withStatistics(ctx, deps, userID, func(tx pgx.Tx, cal database.OutingCalendar) error {
		for i, period := range []calendar.Range{first, second} {
			sql, params := buildComparePeriodSQL(userID, period, criteria, cal)
			rows, err := statisticsRows(ctx, tx, sql, params)
			if err != nil {
				return err
			}
			if len(rows) != 1 {
				return fmt.Errorf("expected one comparison row")
			}
			rows[0]["range"] = period.From + " - " + period.To
			result[fmt.Sprintf("period%d", i+1)] = rows[0]
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func comparisonDates(from, to, name string) (calendar.Range, error) {
	period, err := calendar.ParseFields(from, to, name+"_start", name+"_end", true)
	if err != nil {
		return calendar.Range{}, agent.ToolInputError(err.Error())
	}
	return period, nil
}

func executeGetActivityDetail(ctx context.Context, deps *Deps, userID string, raw json.RawMessage) (any, error) {
	var args getActivityDetailArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, fmt.Errorf("decode get_activity_detail args: %w", err)
	}
	sql, params, err := buildActivityDetailSQL(userID, args)
	if err != nil {
		return nil, err
	}
	rows, err := queryRowsForUser(ctx, deps, userID, sql, params...)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return map[string]any{"error": "Activity not found"}, nil
	}
	activity := rows[0]
	formatLiftValues(activity, activity, "distance_km", "distance_m", func(m float64) float64 { return math.Round((m/1000)*100) / 100 })
	delete(activity, "distance_m_with_lifts")
	delete(activity, "distance_m")
	activity["duration"] = formatDuration(activity["elapsed_time_s"])
	delete(activity, "elapsed_time_s")
	// Moving time and the device timer are unknown for some recordings.
	if activity["moving_time_s"] != nil {
		activity["moving_time"] = formatDuration(activity["moving_time_s"])
	}
	delete(activity, "moving_time_s")
	if activity["timer_time_s"] != nil {
		// Keep seconds so a short running timer cannot look like known zero.
		activity["device_timer"] = fmt.Sprintf("%gs", numberValue(activity["timer_time_s"]))
	}
	delete(activity, "timer_time_s")
	return map[string]any{"activity": activity}, nil
}

func buildQueryActivitiesSQL(userID string, args queryActivitiesArgs, now time.Time) (string, []any, map[string]any, error) {
	sortCol := validActivitySorts[args.SortBy]
	if sortCol == "" {
		sortCol = "started_at"
	}
	plan, err := buildActivitySelectionPlan(userID, args.criteria(false), now, wholeOuting)
	if err != nil {
		return "", nil, nil, err
	}
	otherTag := ""
	if plan.OwnTag != "" {
		// The write tools change only the tags of the activity itself. The rows say
		// so and not the description of the tool, which has to stay short for models
		// with a small context.
		otherTag = "NOT (" + plan.OwnTag + ") AS tag_only_at_other_recording, "
	}
	prefix := ""
	if plan.TitlePattern != "" {
		prefix = "WITH " + outingTitleMatches(plan.TitlePattern, false) + " "
	}
	sql := prefix + "SELECT " + activityRowColumns(plan.TitlePattern, "a.id") + ", a.sport_type, a.sub_type, a.started_at, " + otherTag +
		activityMeasures + ", a.elapsed_time_s, a.avg_heart_rate, " +
		"a.avg_speed_ms, a.is_electric, a.is_indoor, a.is_virtual, a.is_commute, " + excludedFromStatsSQL + " " +
		"FROM activities a " + activityNetJoin + " WHERE " + strings.Join(plan.Conditions, " AND ") + " " +
		fmt.Sprintf("ORDER BY a.%s DESC NULLS LAST LIMIT %d", sortCol, args.limit())
	return sql, plan.Params, plan.CriteriaForResponse, nil
}

func buildActivityDetailSQL(userID string, args getActivityDetailArgs) (string, []any, error) {
	activityID, err := uuid.Parse(args.ActivityID)
	if err != nil {
		return "", nil, fmt.Errorf("invalid activity_id: %w", err)
	}
	sql := "SELECT " + activityRowColumns("", "") + ", a.sport_type, a.sub_type, a.is_electric, a.is_indoor, a.is_virtual, a.is_commute, a.started_at, a.elapsed_time_s, a.moving_time_s, a.timer_time_s, " +
		activityMeasures + ", " +
		"a.avg_heart_rate, a.max_heart_rate, a.avg_speed_ms, a.avg_power_w, " +
		"a.start_state, a.start_country, a.start_country_code, a.end_country, a.end_country_code, a.visited_country_codes, " +
		"a.tss, a.description, w.temp_c AS weather_temp_c, " +
		"CASE WHEN w.condition = ANY($3::text[]) THEN w.condition END AS weather_condition, " +
		"g.name AS gear_name, " +
		"(SELECT COUNT(*) FROM activity_photos ap WHERE ap.activity_id = a.id AND ap.user_id = a.user_id) AS photo_count, " +
		"(SELECT COUNT(*) FROM activity_geo_tags gt WHERE gt.activity_id = a.id) AS geo_tag_count " +
		"FROM activities a " + activityNetJoin +
		"LEFT JOIN activity_gear_assignments aga ON aga.activity_id = a.id AND aga.user_id = a.user_id AND aga.role_key = 'primary' " +
		"LEFT JOIN gear g ON g.id = aga.gear_id AND g.user_id = a.user_id " +
		"LEFT JOIN LATERAL (SELECT aw.temp_c, aw.condition FROM activity_weather aw WHERE aw.activity_id = a.id " +
		"ORDER BY CASE aw.reading_type WHEN 'single' THEN 0 WHEN 'start' THEN 1 ELSE 2 END, aw.created_at LIMIT 1) w ON true " +
		"WHERE a.user_id = $1 AND a.id = $2"
	return sql, []any{userID, activityID, enrichment.WeatherConditionLabels()}, nil
}

func collectToolRows(rows pgx.Rows) ([]map[string]any, error) {
	fields := rows.FieldDescriptions()
	result := make([]map[string]any, 0)
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			return nil, err
		}
		row := make(map[string]any, len(fields))
		for i, field := range fields {
			if values[i] == nil && strings.HasSuffix(field.Name, "_with_lifts") {
				continue
			}
			row[field.Name] = values[i]
		}
		sanitizeActivityPlaceNames(row)
		decodeActivityTitles(row)
		result = append(result, row)
	}
	return result, rows.Err()
}

func (a queryActivitiesArgs) limit() int {
	if a.Limit == nil {
		return 10
	}
	return min(max(*a.Limit, 1), 50)
}

func (a aggregateStatsArgs) groupBy() string {
	switch a.GroupBy {
	case "week", "month", "sport", "sport_tuple":
		return a.GroupBy
	default:
		return "none"
	}
}

func (a aggregateTimeSeriesArgs) bucket() string {
	switch a.Bucket {
	case "day", "week", "year":
		return a.Bucket
	default:
		return "month"
	}
}

func (a queryRecordsArgs) recordType() string {
	if recordOrderSQL[a.RecordType] == "" {
		return "longest_distance"
	}
	return a.RecordType
}

func (a queryRecordsArgs) limit() int {
	if a.Limit == nil {
		return 5
	}
	return min(max(*a.Limit, 1), 20)
}

func sinceDate(now time.Time, days int) time.Time {
	return dateOnly(now.Year(), now.Month(), now.Day()).AddDate(0, 0, -days)
}

func dateOnly(year int, month time.Month, day int) time.Time {
	return time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
}

func parseDateOnly(value string) (time.Time, error) {
	t, err := time.Parse("2006-01-02", value)
	if err != nil {
		return time.Time{}, err
	}
	return dateOnly(t.Year(), t.Month(), t.Day()), nil
}
