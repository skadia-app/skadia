package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
)

type queryActivityTerrainSummaryArgs struct {
	ActivityID string  `json:"activity_id,omitempty"`
	TitleQuery string  `json:"title_query,omitempty"`
	DateFrom   string  `json:"date_from,omitempty"`
	DateTo     string  `json:"date_to,omitempty"`
	SportQuery string  `json:"sport_query,omitempty"`
	SportType  string  `json:"sport_type,omitempty"`
	SubType    *string `json:"sub_type,omitempty"`
	Days       *int    `json:"days,omitempty"`
	AllHistory bool    `json:"all_history,omitempty"`
	Limit      *int    `json:"limit,omitempty"`
	IsElectric *bool   `json:"is_electric,omitempty"`
	IsIndoor   *bool   `json:"is_indoor,omitempty"`
	IsVirtual  *bool   `json:"is_virtual,omitempty"`
	IsCommute  *bool   `json:"is_commute,omitempty"`
}

type liveWeatherConfig struct {
	Policy          string
	ProviderEnabled bool
	LimitPerHour    int
}

type liveWeatherQuotaBucket struct {
	Hour  time.Time
	Count int
}

// liveWeatherQuotaLimiter counts live weather lookups per user and UTC hour.
// Buckets of past hours are dropped once a later hour is seen, so the map
// holds at most one bucket per user that was active in the current hour. A
// lookup for an hour before the latest seen hour (clock going backwards)
// is refused.
type liveWeatherQuotaLimiter struct {
	mu         sync.Mutex
	buckets    map[string]liveWeatherQuotaBucket
	prunedHour time.Time
}

func newLiveWeatherQuotaLimiter() *liveWeatherQuotaLimiter {
	return &liveWeatherQuotaLimiter{buckets: map[string]liveWeatherQuotaBucket{}}
}

var liveWeatherQuota = newLiveWeatherQuotaLimiter()

// peek returns the current bucket count for userID in hour without consuming.
func (l *liveWeatherQuotaLimiter) peek(userID string, hour time.Time, limit int) int {
	key := userID + "|" + hour.Format(time.RFC3339)
	l.mu.Lock()
	defer l.mu.Unlock()
	if hour.Before(l.prunedHour) {
		return limit
	}
	bucket := l.buckets[key]
	if !bucket.Hour.Equal(hour) {
		return 0
	}
	return bucket.Count
}

// take records one lookup for userID in hour unless limit is reached. It
// returns the bucket count after the call and whether the lookup was counted.
func (l *liveWeatherQuotaLimiter) take(userID string, hour time.Time, limit int) (int, bool) {
	key := userID + "|" + hour.Format(time.RFC3339)
	l.mu.Lock()
	defer l.mu.Unlock()
	if hour.Before(l.prunedHour) {
		// That hour's bucket may already be pruned; counting it from zero
		// again would grant a fresh quota, so treat it as exhausted.
		return limit, false
	}
	if hour.After(l.prunedHour) {
		for k, b := range l.buckets {
			if b.Hour.Before(hour) {
				delete(l.buckets, k)
			}
		}
		l.prunedHour = hour
	}
	bucket := l.buckets[key]
	if !bucket.Hour.Equal(hour) {
		bucket = liveWeatherQuotaBucket{Hour: hour}
	}
	if bucket.Count >= limit {
		return bucket.Count, false
	}
	bucket.Count++
	l.buckets[key] = bucket
	return bucket.Count, true
}

func (l *liveWeatherQuotaLimiter) len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.buckets)
}

func RegisterActivityContextTools(reg *Registry) {
	for _, tool := range ActivityContextTools() {
		reg.Register(tool)
	}
}

func ActivityContextTools() []*Tool {
	return []*Tool{
		QueryActivityTerrainSummaryTool(),
		QueryWeatherAtPointTimeTool(),
	}
}

func QueryActivityTerrainSummaryTool() *Tool {
	return &Tool{
		Name:   "query_activity_terrain_summary",
		Group:  GroupGeo,
		Rights: rightsIn(agent.ScopeActivities),
		// Lists the activity's geo tags (summit, pass, water, forest names).
		ForeignText: ForeignTextExternal,
		Description: "Get activity terrain, surfaces and grades (default 30 days). Match either own title. Distance/ascent/descent exclude lifts. Grades, surface shares and lengths include them.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"activity_id":{"type":"string","format":"uuid"},"title_query":{"type":"string"},"date_from":{"type":"string","format":"date"},"date_to":{"type":"string","format":"date"},"sport_query":{"type":"string","description":"Sport, preferably as canonical key (e.g. cycling, running, hiking); the user's wording also works"},"sport_type":{"type":"string"},"sub_type":{"type":"string"},"days":{"type":"integer","minimum":1},"all_history":{"type":"boolean"},"limit":{"type":"integer","minimum":1,"maximum":50},"is_electric":{"type":"boolean"},"is_indoor":{"type":"boolean"},"is_virtual":{"type":"boolean"},"is_commute":{"type":"boolean"}},"additionalProperties":false}`),
		Permission:  PermissionRead,
		IsUserOwned: true,
		ExecuteRead: executeQueryActivityTerrainSummary,
		RequiredCapabilities: []string{
			capabilities.KeyActivityTrackSummaryGeo,
		},
	}
}

func executeQueryActivityTerrainSummary(ctx context.Context, deps *Deps, userID string, raw json.RawMessage) (any, error) {
	var args queryActivityTerrainSummaryArgs
	if len(raw) == 0 {
		raw = json.RawMessage(`{}`)
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, fmt.Errorf("decode query_activity_terrain_summary args: %w", err)
	}
	selection, err := args.selection(accountToday(ctx, deps, userID))
	if err != nil {
		return nil, err
	}
	var rows []map[string]any
	err = withStatistics(ctx, deps, userID, func(tx pgx.Tx, cal database.OutingCalendar) error {
		sql, params := buildActivityTerrainSummarySQL(userID, args, selection, cal)
		rows, err = statisticsRows(ctx, tx, sql, params)
		return err
	})
	if err != nil {
		return nil, err
	}
	if err := overlayTerrainGradeStats(ctx, deps, rows); err != nil {
		return nil, err
	}
	return map[string]any{
		"activities": rows,
		"count":      len(rows),
		"criteria":   selection.criteria,
		"status":     terrainSummaryStatus(rows),
	}, nil
}

// overlayTerrainGradeStats replaces the five session grade statistics of the
// rows whose grade is derived with the values of the effective grade. The ids
// come from the owner-scoped query, so ownership is already checked.
func overlayTerrainGradeStats(ctx context.Context, deps *Deps, rows []map[string]any) error {
	if deps == nil || deps.DB == nil || len(rows) == 0 {
		return nil
	}
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		if id, ok := row["activity_id"].(string); ok {
			ids = append(ids, id)
		}
	}
	srcs, err := database.LoadEffectiveStreamSources(ctx, deps.DB.Pool, ids)
	if err != nil {
		return fmt.Errorf("load stream sources for terrain summary: %w", err)
	}
	for _, row := range rows {
		id, _ := row["activity_id"].(string)
		src, ok := srcs[id]
		if !ok || !src.DerivesGrade() {
			continue
		}
		stats, err := deps.DB.EffectiveSessionGradeStats(ctx, src)
		if err != nil {
			return fmt.Errorf("effective grade statistics for terrain summary: %w", err)
		}
		for col, v := range map[string]*float64{
			"avg_grade_pct":     stats.AvgGradePct,
			"avg_pos_grade_pct": stats.AvgPosGradePct,
			"avg_neg_grade_pct": stats.AvgNegGradePct,
			"max_pos_grade_pct": stats.MaxPosGradePct,
			"max_neg_grade_pct": stats.MaxNegGradePct,
		} {
			if v != nil {
				row[col] = *v
			}
		}
	}
	return nil
}

// selection bounds the local day of each recording, like the list of activities.
func (args queryActivityTerrainSummaryArgs) selection(today func() (time.Time, error)) (activitySelection, error) {
	criteria := activitySelectionCriteria{
		SportQuery:  args.SportQuery,
		SportType:   args.SportType,
		SubType:     args.SubType,
		Days:        args.Days,
		DateFrom:    args.DateFrom,
		DateTo:      args.DateTo,
		TitleSearch: args.TitleQuery,
		IsElectric:  args.IsElectric,
		IsIndoor:    args.IsIndoor,
		IsVirtual:   args.IsVirtual,
		IsCommute:   args.IsCommute,
		AllHistory:  args.AllHistory,
	}
	if args.ActivityID != "" {
		parsed, err := uuid.Parse(args.ActivityID)
		if err != nil {
			return activitySelection{}, agent.ToolInputError("activity_id must be a UUID")
		}
		criteria.ActivityIDs = []string{parsed.String()}
		criteria.AllHistory = true
	}
	w, err := prepareWindow(criteria, defaultActivitySelectionDays, today)
	return activitySelection{activityWindow: w}, err
}

func buildActivityTerrainSummarySQL(userID string, args queryActivityTerrainSummaryArgs, selection activitySelection, cal database.OutingCalendar) (string, []any) {
	plan := selection.plan(userID)
	limit := clampIntPtr(args.Limit, 10, 1, 50)
	sql := `WITH selected AS (
	SELECT a.id, ` + titleColumns(plan.TitlePattern, "") + `, a.sport_type, a.sub_type, a.started_at, local_day,
	       ` + activityMeasures + ", " + activityDescent + `, a.min_elevation_m, a.max_elevation_m,
	       a.avg_grade_pct, a.avg_pos_grade_pct, a.avg_neg_grade_pct, a.max_pos_grade_pct, a.max_neg_grade_pct
	FROM activities a ` + activityNetJoin + cal.RecordingDayJoinSQL(&plan.Params) + `
	WHERE ` + strings.Join(plan.Conditions, " AND ") + fmt.Sprintf(`
	ORDER BY a.started_at DESC NULLS LAST, a.id
	LIMIT %d
)
SELECT s.id::text AS activity_id, s._title, s._matched_title, s.sport_type, s.sub_type, s.started_at, to_char(s.local_day, 'YYYY-MM-DD') AS local_date,
       s.distance_m, s.distance_m_with_lifts, s.elevation_gain_m, s.elevation_gain_m_with_lifts,
       s.elevation_loss_m, s.elevation_loss_m_with_lifts, s.min_elevation_m, s.max_elevation_m,
       s.avg_grade_pct, s.avg_pos_grade_pct, s.avg_neg_grade_pct, s.max_pos_grade_pct, s.max_neg_grade_pct,
       COALESCE((SELECT jsonb_agg(jsonb_build_object('type', e.type, 'percentage', e.percentage, 'length_m', e.length_m, 'ranges', e.ranges) ORDER BY e.percentage DESC, e.type)
                 FROM activity_enrichments e WHERE e.activity_id = s.id AND e.category = 'surface'), '[]'::jsonb) AS surfaces,
       COALESCE((SELECT jsonb_agg(jsonb_build_object('type', e.type, 'percentage', e.percentage, 'length_m', e.length_m, 'ranges', e.ranges) ORDER BY e.percentage DESC, e.type)
                 FROM activity_enrichments e WHERE e.activity_id = s.id AND e.category = 'highway'), '[]'::jsonb) AS highways,
       COALESCE((SELECT jsonb_agg(jsonb_build_object('category', e.category, 'type', e.type, 'percentage', e.percentage, 'ranges', e.ranges) ORDER BY e.category, e.percentage DESC, e.type)
                 FROM activity_enrichments e WHERE e.activity_id = s.id AND e.category IN ('sac_scale','mtb_scale','vf_scale','vf_unknown')), '[]'::jsonb) AS difficulty,
       (SELECT e.percentage FROM activity_enrichments e WHERE e.activity_id = s.id AND e.category = 'forest_pct' AND e.type = '') AS forest_pct,
       (SELECT e.percentage FROM activity_enrichments e WHERE e.activity_id = s.id AND e.category = 'protected_pct' AND e.type = '') AS protected_pct,
       (SELECT COUNT(*) FROM activity_geo_tags gt WHERE gt.activity_id = s.id AND gt.category IN ('still_water','flowing_water')) AS water_feature_count,
       (SELECT jsonb_build_object('path', m.path, 'resample_spacing_m', m.resample_spacing_m, 'computed_at', m.computed_at)
          FROM activity_enrichment_meta m WHERE m.activity_id = s.id) AS enrichment_meta,
       COALESCE((SELECT jsonb_object_agg(category, count ORDER BY category)
                 FROM (
                   SELECT e.category, COUNT(*) AS count
                   FROM activity_enrichments e
                   WHERE e.activity_id = s.id
                   GROUP BY e.category
                 ) counts), '{}'::jsonb) AS enrichment_categories,
       COALESCE((SELECT jsonb_agg(jsonb_build_object('category', gt.category, 'name', gt.name, 'source', gt.source, 'distance_m', gt.dist_m, 'length_m', gt.length_m) ORDER BY gt.category, gt.dist_m NULLS LAST, gt.name)
                 FROM activity_geo_tags gt
                 WHERE gt.activity_id = s.id AND gt.category IN ('summit','pass','still_water','flowing_water','forest')), '[]'::jsonb) AS geo_context,
       jsonb_build_object(
         'surfaces', EXISTS (SELECT 1 FROM activity_enrichments e WHERE e.activity_id = s.id AND e.category = 'surface'),
         'highways', EXISTS (SELECT 1 FROM activity_enrichments e WHERE e.activity_id = s.id AND e.category = 'highway'),
         'forest', EXISTS (SELECT 1 FROM activity_enrichments e WHERE e.activity_id = s.id AND e.category = 'forest_pct'),
         'protected', EXISTS (SELECT 1 FROM activity_enrichments e WHERE e.activity_id = s.id AND e.category = 'protected_pct'),
         'water', EXISTS (SELECT 1 FROM activity_geo_tags gt WHERE gt.activity_id = s.id AND gt.category IN ('still_water','flowing_water')),
         'noise', false,
         'traffic', false,
         'note', 'noise and traffic are not stored per activity in activity_enrichments'
       ) AS data_status
FROM selected s`, limit)
	return sql, plan.Params
}

func liveWeatherConfigFromEnv() liveWeatherConfig {
	limit, _ := strconv.Atoi(strings.TrimSpace(os.Getenv("SKADIA_AGENT_LIVE_WEATHER_LIMIT_PER_HOUR")))
	return liveWeatherConfig{
		Policy:          normalizeLiveWeatherPolicy(os.Getenv("SKADIA_AGENT_LIVE_WEATHER_POLICY")),
		ProviderEnabled: parseLiveWeatherBool(os.Getenv("SKADIA_AGENT_LIVE_WEATHER_PROVIDER_ENABLED")),
		LimitPerHour:    limit,
	}
}

func normalizeLiveWeatherPolicy(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "allowed":
		return "allowed"
	case "manual_confirm":
		return "manual_confirm"
	case "blocked", "privacy_blocked":
		return "blocked"
	default:
		return "disabled"
	}
}

func parseLiveWeatherBool(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on", "enabled":
		return true
	default:
		return false
	}
}

func liveWeatherQuotaNotConsumed() map[string]any {
	return map[string]any{
		"status":         "not_consumed",
		"limit_per_hour": nil,
		"remaining":      nil,
		"reset_at":       nil,
		"consumed":       false,
	}
}

func peekLiveWeatherQuota(ctx context.Context, deps *Deps, userID string, cfg liveWeatherConfig, now time.Time) map[string]any {
	if deps != nil && deps.services != nil {
		return deps.services.peekWeather()
	}
	resetAt := now.UTC().Truncate(time.Hour).Add(time.Hour)
	if cfg.LimitPerHour <= 0 {
		return map[string]any{
			"status":         "unlimited",
			"limit_per_hour": nil,
			"remaining":      nil,
			"reset_at":       resetAt,
			"consumed":       false,
		}
	}
	if deps != nil && deps.DB != nil && deps.DB.Pool != nil {
		if _, err := uuid.Parse(userID); err == nil {
			res, err := deps.DB.PeekAgentRateLimitAt(ctx, userID, "weather:live", time.Hour, cfg.LimitPerHour, now)
			if err == nil {
				out := map[string]any{
					"status":         "available",
					"limit_per_hour": res.Limit,
					"remaining":      res.Remaining,
					"reset_at":       res.ResetAt,
					"consumed":       false,
				}
				if !res.Allowed {
					out["status"] = "rate_limited"
					out["blocking_reason"] = "rate_limited"
				}
				return out
			}
			slog.Warn("live weather quota peek DB failed; falling back to in-memory limiter", "error", err)
		}
	}

	hour := now.UTC().Truncate(time.Hour)
	used := liveWeatherQuota.peek(userID, hour, cfg.LimitPerHour)
	remaining := cfg.LimitPerHour - used
	if remaining <= 0 {
		return map[string]any{
			"status":          "rate_limited",
			"limit_per_hour":  cfg.LimitPerHour,
			"remaining":       0,
			"reset_at":        resetAt,
			"consumed":        false,
			"blocking_reason": "rate_limited",
		}
	}
	return map[string]any{
		"status":         "available",
		"limit_per_hour": cfg.LimitPerHour,
		"remaining":      remaining,
		"reset_at":       resetAt,
		"consumed":       false,
	}
}

func consumeLiveWeatherQuota(ctx context.Context, deps *Deps, userID string, cfg liveWeatherConfig, now time.Time) map[string]any {
	if deps != nil && deps.services != nil {
		return deps.services.consumeWeather()
	}
	resetAt := now.UTC().Truncate(time.Hour).Add(time.Hour)
	if cfg.LimitPerHour <= 0 {
		return map[string]any{
			"status":         "available",
			"limit_per_hour": nil,
			"remaining":      nil,
			"reset_at":       resetAt,
			"consumed":       true,
		}
	}
	if deps != nil && deps.DB != nil && deps.DB.Pool != nil {
		if _, err := uuid.Parse(userID); err == nil {
			res, err := deps.DB.AllowAgentRateLimitAt(ctx, userID, "weather:live", time.Hour, cfg.LimitPerHour, now)
			if err == nil {
				if !res.Allowed {
					return map[string]any{
						"status":          "rate_limited",
						"limit_per_hour":  res.Limit,
						"remaining":       0,
						"reset_at":        res.ResetAt,
						"consumed":        false,
						"blocking_reason": "rate_limited",
					}
				}
				return map[string]any{
					"status":         "available",
					"limit_per_hour": res.Limit,
					"remaining":      res.Remaining,
					"reset_at":       res.ResetAt,
					"consumed":       true,
				}
			}
			slog.Warn("live weather quota allow DB failed; falling back to in-memory limiter", "error", err)
		}
	}

	hour := now.UTC().Truncate(time.Hour)
	count, ok := liveWeatherQuota.take(userID, hour, cfg.LimitPerHour)
	if !ok {
		return map[string]any{
			"status":          "rate_limited",
			"limit_per_hour":  cfg.LimitPerHour,
			"remaining":       0,
			"reset_at":        resetAt,
			"consumed":        false,
			"blocking_reason": "rate_limited",
		}
	}
	return map[string]any{
		"status":         "available",
		"limit_per_hour": cfg.LimitPerHour,
		"remaining":      cfg.LimitPerHour - count,
		"reset_at":       resetAt,
		"consumed":       true,
	}
}

func floatFromAny(value any) (float64, bool) {
	switch v := value.(type) {
	case float64:
		return v, true
	case float32:
		return float64(v), true
	case int:
		return float64(v), true
	case int32:
		return float64(v), true
	case int64:
		return float64(v), true
	default:
		return 0, false
	}
}

func timeFromAny(value any) (time.Time, bool) {
	switch v := value.(type) {
	case time.Time:
		return v, true
	default:
		return time.Time{}, false
	}
}

func terrainSummaryStatus(rows []map[string]any) string {
	if len(rows) == 0 {
		return "no_matching_activity"
	}
	for _, row := range rows {
		if row["elevation_gain_m"] != nil ||
			hasJSONContent(row["surfaces"]) ||
			hasJSONContent(row["highways"]) ||
			hasJSONContent(row["difficulty"]) ||
			row["forest_pct"] != nil ||
			row["protected_pct"] != nil ||
			isPositiveNumber(row["water_feature_count"]) {
			return "ok"
		}
	}
	return "missing_terrain_data"
}

func hasJSONContent(v any) bool {
	switch raw := v.(type) {
	case []byte:
		return len(strings.TrimSpace(string(raw))) > 2
	case string:
		return len(strings.TrimSpace(raw)) > 2
	case json.RawMessage:
		return len(strings.TrimSpace(string(raw))) > 2
	default:
		return v != nil
	}
}

func isPositiveNumber(v any) bool {
	switch n := v.(type) {
	case int:
		return n > 0
	case int32:
		return n > 0
	case int64:
		return n > 0
	case float32:
		return n > 0
	case float64:
		return n > 0
	default:
		return false
	}
}
