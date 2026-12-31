package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/agent"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

type getHealthStatusArgs struct {
	Aspect string `json:"aspect,omitempty"`
	Days   int    `json:"days,omitempty"`
}

type getTrainingLoadArgs struct {
	Days int `json:"days,omitempty"`
}

type getAnalyticsArgs struct {
	Analysis string `json:"analysis"`
}

func RegisterHealthTools(reg *Registry) {
	for _, tool := range HealthTools() {
		reg.Register(tool)
	}
}

func HealthTools() []*Tool {
	tools := []*Tool{
		{
			Name:        "get_health_status",
			Group:       GroupHealthTraining,
			Rights:      rightsIn(agent.ScopeHealth),
			ForeignText: ForeignTextNone,
			Description: "Retrieve health and recovery data: HRV trend, sleep metrics, readiness, body weight, and resting heart rate.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"aspect":{"type":"string","enum":["hrv","sleep","readiness","weight","resting_hr","all"],"default":"all"},"days":{"type":"integer","minimum":1,"default":30}},"additionalProperties":false}`),
			Permission:  PermissionRead,
			IsUserOwned: true,
			ExecuteRead: executeGetHealthStatus,
		},
		{
			Name:        "get_training_load",
			Group:       GroupHealthTraining,
			Rights:      rightsIn(agent.ScopeHealth),
			ForeignText: ForeignTextNone,
			Description: "Fetch Performance Management Chart data: CTL, ATL, TSB, TSS, and current ACWR. A null ACWR means too little training in the 28 days before or none in the last 7 days.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"days":{"type":"integer","minimum":1,"default":30}},"additionalProperties":false}`),
			Permission:  PermissionRead,
			IsUserOwned: true,
			ExecuteRead: executeGetTrainingLoad,
		},
		{
			Name:  "get_analytics",
			Group: GroupHealthTraining,
			Rights: ToolRights{Property: "analysis", ByValue: map[string]agent.ReadScope{
				"readiness":    agent.ScopeHealth,
				"correlations": agent.ScopeHealth,
				"clustering":   agent.ScopeActivities,
			}},
			ForeignText: ForeignTextNone,
			Description: "Read a stored analysis: activity clusters, metric correlations or readiness. Readiness does not say if it expired. Correlations are not causes.",
			InputSchema: json.RawMessage(`{"type":"object","required":["analysis"],"properties":{"analysis":{"type":"string","enum":["clustering","correlations","readiness"]}},"additionalProperties":false}`),
			Permission:  PermissionRead,
			IsUserOwned: true,
			ExecuteRead: executeGetAnalytics,
		},
	}
	return append(tools, RecordHealthMetricTool())
}

func executeGetHealthStatus(ctx context.Context, deps *Deps, userID string, raw json.RawMessage) (any, error) {
	var args getHealthStatusArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, fmt.Errorf("decode get_health_status args: %w", err)
	}
	pool, err := readonlyPool(deps)
	if err != nil {
		return nil, err
	}
	zone, err := healthZone(ctx, deps, userID)
	if err != nil {
		return nil, err
	}
	return getHealthStatus(ctx, pool, userID, zone, args)
}

// healthZone returns the zone of the account, UTC without a main pool.
func healthZone(ctx context.Context, deps *Deps, userID string) (string, error) {
	if deps.DB == nil || deps.DB.Pool == nil {
		return "UTC", nil
	}
	return deps.DB.AccountTimeZone(ctx, userID)
}

func executeGetTrainingLoad(ctx context.Context, deps *Deps, userID string, raw json.RawMessage) (any, error) {
	var args getTrainingLoadArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, fmt.Errorf("decode get_training_load args: %w", err)
	}
	pool, err := readonlyPool(deps)
	if err != nil {
		return nil, err
	}
	zone, err := healthZone(ctx, deps, userID)
	if err != nil {
		return nil, err
	}
	return getTrainingLoad(ctx, pool, userID, zone, args)
}

func executeGetAnalytics(ctx context.Context, deps *Deps, userID string, raw json.RawMessage) (any, error) {
	var args getAnalyticsArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, fmt.Errorf("decode get_analytics args: %w", err)
	}
	pool, err := readonlyPool(deps)
	if err != nil {
		return nil, err
	}
	return getAnalytics(ctx, pool, userID, args)
}

func getHealthStatus(ctx context.Context, pool *pgxpool.Pool, userID, zone string, args getHealthStatusArgs) (map[string]any, error) {
	aspect := args.aspect()
	since := sinceDate(time.Now().UTC(), args.days())
	result := make(map[string]any)

	if aspect == "hrv" || aspect == "all" {
		hrv, err := getHealthHRV(ctx, pool, userID, zone, since)
		if err != nil {
			return nil, err
		}
		result["hrv"] = hrv
	}
	if aspect == "sleep" || aspect == "all" {
		sleep, err := getHealthSleep(ctx, pool, userID, since)
		if err != nil {
			return nil, err
		}
		result["sleep"] = sleep
	}
	if aspect == "readiness" || aspect == "all" {
		readiness, err := getLatestAnalyticsData(ctx, pool, userID, "readiness")
		if err != nil {
			return nil, err
		}
		result["readiness"] = readiness
	}
	if aspect == "weight" || aspect == "all" {
		weight, err := queryRowsFromPoolForUser(ctx, pool, userID, `
			SELECT day AS date,
			       ROUND((weight_g / 1000.0)::numeric, 1)::float8 AS weight_kg,
			       body_fat_pct
			FROM health_weight_entries
			CROSS JOIN LATERAL health_local_day(measured_at_utc, metric_meta, source_type, $3) AS day
			WHERE user_id = $1::uuid AND measured_at_utc >= $2::timestamptz - interval '1 day' AND day >= $2::timestamptz::date
			ORDER BY measured_at_utc`, userID, since, zone)
		if err != nil {
			return nil, err
		}
		normalizeDateFields(weight, "date")
		result["weight"] = weight
	}
	if aspect == "resting_hr" || aspect == "all" {
		restingHR, err := queryRowsFromPoolForUser(ctx, pool, userID, `
			SELECT calendar_date AS date, resting_heart_rate AS resting_hr_bpm,
			       CASE WHEN resting_heart_rate IS NOT NULL THEN health_value_origin(metric_meta, 'resting_heart_rate') END AS resting_hr_origin,
			       resting_heart_rate_7d_avg AS platform_7d_avg_bpm
			FROM health_daily_summary
			WHERE user_id = $1::uuid AND calendar_date >= $2
			  AND (resting_heart_rate IS NOT NULL OR resting_heart_rate_7d_avg IS NOT NULL)
			ORDER BY calendar_date`, userID, since)
		if err != nil {
			return nil, err
		}
		normalizeDateFields(restingHR, "date")
		result["resting_hr"] = restingHR
	}
	return result, nil
}

// getHealthHRV returns every single reading and night mean, the platform's
// weekly means as a series of their own, and the mean over the days with a value.
func getHealthHRV(ctx context.Context, pool *pgxpool.Pool, userID, zone string, since time.Time) (map[string]any, error) {
	var entries []model.HealthHRVEntry
	err := withReadonlyPoolUserTx(ctx, pool, userID, func(tx pgx.Tx) (err error) {
		// The account can already be one day ahead of UTC.
		until := time.Now().UTC().AddDate(0, 0, 1)
		entries, err = database.ReadHealthHRV(ctx, tx, userID, zone, since.Format(time.DateOnly), until.Format(time.DateOnly))
		return err
	})
	if err != nil {
		return nil, err
	}
	data, weekly := []map[string]any{}, []map[string]any{}
	var latest, average any
	var total float64
	var days int
	for _, e := range entries {
		if e.SeriesKind == model.HRVWeeklyAvg {
			weekly = append(weekly, map[string]any{"date": e.CalendarDate, "weekly_avg_ms": *e.WeeklyAvgMS})
			continue
		}
		entry := map[string]any{
			"date":         e.CalendarDate,
			"kind":         e.SeriesKind,
			"is_day_value": e.IsDayValue,
			"rmssd_ms":     e.RmssdMS,
			"sdrr_ms":      e.SdrrMS,
		}
		if e.ExtraData != nil {
			if extra, ok := decodeJSONMap(*e.ExtraData); ok {
				for _, key := range []string{"baseline_low_upper_ms", "baseline_balanced_lower_ms", "baseline_balanced_upper_ms", "hrv_status"} {
					if value, exists := extra[key]; exists {
						entry[key] = value
					}
				}
			}
		}
		data = append(data, entry)
		if e.IsDayValue {
			latest = entry
			total += *e.RmssdMS
			days++
		}
	}
	if days > 0 {
		average = math.Round(total/float64(days)*10) / 10
	}
	return map[string]any{
		"data":                 data,
		"latest":               latest,
		"avg_rmssd":            average,
		"platform_weekly_avgs": weekly,
	}, nil
}

func getHealthSleep(ctx context.Context, pool *pgxpool.Pool, userID string, since time.Time) (map[string]any, error) {
	data, err := queryRowsFromPoolForUser(ctx, pool, userID, `
		SELECT calendar_date AS date,
		       `+database.SleepSecondsSQL+` AS total_sleep_s,
		       deep_seconds, light_seconds, rem_seconds, awake_seconds, score_overall AS score
		FROM health_sleep
		WHERE user_id = $1::uuid AND calendar_date >= $2
		ORDER BY calendar_date`, userID, since)
	if err != nil {
		return nil, err
	}
	normalizeDateFields(data, "date")
	return map[string]any{
		"data":        data,
		"avg_score":   averageOf(data, "score", 1),
		"avg_total_h": averageOf(data, "total_sleep_s", 3600),
	}, nil
}

// averageOf returns the mean of one column in the given unit, rounded to one
// decimal. Rows without a value do not count; nil if none has one.
func averageOf(rows []map[string]any, column string, unit float64) any {
	var total, count float64
	for _, row := range rows {
		if row[column] != nil {
			total += numberValue(row[column])
			count++
		}
	}
	if count == 0 {
		return nil
	}
	return math.Round(total/unit/count*10) / 10
}

// getTrainingLoad returns the load up to today, the latest day as the current
// one. The ratio is the stored one of the last 7 against the 28 days before. It
// is stored as 0 when there is too little training in the 28 days or none in
// the last 7, and reported as no value.
func getTrainingLoad(ctx context.Context, pool *pgxpool.Pool, userID, zone string, args getTrainingLoadArgs) (map[string]any, error) {
	rows, err := queryRowsFromPoolForUser(ctx, pool, userID, `
		SELECT date, tss, ctl, atl, tsb, NULLIF(acwr_ra, 0) AS acwr`+database.CombinedLoadSQL+`
		ORDER BY date`, userID, args.days()+1, zone)
	if err != nil {
		return nil, err
	}
	normalizeDateFields(rows, "date")
	if len(rows) == 0 {
		return map[string]any{"pmc_data": []map[string]any{}, "current": nil}, nil
	}
	latest := copyMap(rows[len(rows)-1])
	for _, row := range rows {
		delete(row, "acwr")
	}
	return map[string]any{"pmc_data": rows, "current": latest}, nil
}

func getAnalytics(ctx context.Context, pool *pgxpool.Pool, userID string, args getAnalyticsArgs) (map[string]any, error) {
	switch args.Analysis {
	case "clustering":
		return getStoredAnalysis(ctx, pool, userID, args.Analysis, "clusters")
	case "correlations":
		return getStoredAnalysis(ctx, pool, userID, args.Analysis, "correlations")
	case "readiness":
		return getReadinessAnalysis(ctx, pool, userID)
	}
	return nil, fmt.Errorf("unknown analysis")
}

func getReadinessAnalysis(ctx context.Context, pool *pgxpool.Pool, userID string) (map[string]any, error) {
	row, err := querySingleRowFromPoolForUser(ctx, pool, userID, `
		SELECT data, computed_at
		FROM analytics_cache
		WHERE user_id = $1::uuid AND cache_key = 'readiness'
		ORDER BY computed_at DESC
		LIMIT 1`, userID)
	if err != nil {
		return nil, err
	}
	result := map[string]any{"analysis": "readiness"}
	if row == nil {
		result["data"] = nil
		result["note"] = "No cached result available"
		return result, nil
	}
	result["computed_at"] = timestampString(row["computed_at"])
	result["data"] = decodeJSONValue(row["data"])
	return result, nil
}

func getLatestAnalyticsData(ctx context.Context, pool *pgxpool.Pool, userID, key string) (any, error) {
	row, err := querySingleRowFromPoolForUser(ctx, pool, userID, `
		SELECT data
		FROM analytics_cache
		WHERE user_id = $1::uuid AND cache_key = $2
		ORDER BY computed_at DESC
		LIMIT 1`, userID, key)
	if err != nil || row == nil {
		return nil, err
	}
	return decodeJSONValue(row["data"]), nil
}

func querySingleRowFromPoolForUser(ctx context.Context, pool *pgxpool.Pool, userID, sql string, args ...any) (map[string]any, error) {
	rows, err := queryRowsFromPoolForUser(ctx, pool, userID, sql, args...)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return rows[0], nil
}

func decodeJSONValue(value any) any {
	switch v := value.(type) {
	case nil:
		return nil
	case []byte:
		var out any
		if err := json.Unmarshal(v, &out); err == nil {
			return out
		}
	case string:
		var out any
		if err := json.Unmarshal([]byte(v), &out); err == nil {
			return out
		}
	}
	return value
}

func decodeJSONMap(value any) (map[string]any, bool) {
	decoded := decodeJSONValue(value)
	out, ok := decoded.(map[string]any)
	return out, ok
}

func normalizeDateFields(rows []map[string]any, field string) {
	for _, row := range rows {
		row[field] = dateString(row[field])
	}
}

func dateString(value any) string {
	switch v := value.(type) {
	case time.Time:
		return v.Format("2006-01-02")
	case *time.Time:
		if v == nil {
			return ""
		}
		return v.Format("2006-01-02")
	default:
		return stringValue(value)
	}
}

func timestampString(value any) string {
	switch v := value.(type) {
	case time.Time:
		return v.Format("2006-01-02 15:04:05")
	case *time.Time:
		if v == nil {
			return ""
		}
		return v.Format("2006-01-02 15:04:05")
	default:
		return stringValue(value)
	}
}

func copyMap(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	maps.Copy(out, in)
	return out
}

func (a getHealthStatusArgs) aspect() string {
	switch a.Aspect {
	case "hrv", "sleep", "readiness", "weight", "resting_hr":
		return a.Aspect
	default:
		return "all"
	}
}

func (a getHealthStatusArgs) days() int {
	if a.Days <= 0 {
		return 30
	}
	return a.Days
}

func (a getTrainingLoadArgs) days() int {
	if a.Days <= 0 {
		return 30
	}
	return a.Days
}
