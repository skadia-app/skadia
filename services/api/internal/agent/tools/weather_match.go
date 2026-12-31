package tools

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/agent"
)

const (
	weatherPointMatched   = "matched"
	weatherPointMissing   = "missing"
	weatherPointAmbiguous = "ambiguous"
)

// weatherPoint is the stored track point closest in time to the target. Only
// a matched point has a position.
type weatherPoint struct {
	Status   string
	Time     time.Time
	Lat, Lng float64
	// ElevationM is nil when the point has no finite altitude.
	ElevationM *float64
}

// activityWeather is what one consistent read says about an activity.
type activityWeather struct {
	Found bool
	// EndKnown is false without a stored end and without a track. Then only
	// the start limits a list, and no single moment can be checked.
	EndKnown bool
	Target   time.Time
	Point    weatherPoint
	// Stored counts every row, also those without a value: they keep the
	// weather service out of a mixed request.
	Stored int
	// Rows are the usable rows within the activity, at most one for a target.
	Rows []map[string]any
	// Total counts the rows Rows was cut from, Undated the usable rows whose
	// time is unknown. Nothing else about those is reported.
	Total, Undated int
}

// matchActivityWeather reads the activity, its stored weather and the point at
// the requested time in one transaction of the read-only role. The window is
// the one ActivityTimesSQL describes, except that an activity without an end
// ends with its track.
func matchActivityWeather(ctx context.Context, deps *Deps, userID string, req weatherRequest) (activityWeather, error) {
	var out activityWeather
	if strings.TrimSpace(userID) == "" {
		return out, fmt.Errorf("RLS context not initialized: userID is required")
	}
	pool, err := readonlyPool(deps)
	if err != nil {
		return out, err
	}
	err = withReadonlyPoolUserRepeatableReadTx(ctx, pool, userID, func(tx pgx.Tx) error {
		out, err = readActivityWeather(ctx, tx, userID, req)
		return err
	})
	return out, err
}

func readActivityWeather(ctx context.Context, tx pgx.Tx, userID string, req weatherRequest) (activityWeather, error) {
	var out activityWeather
	activities, err := statisticsRows(ctx, tx, `SELECT a.started_at, a.ended_at, a.has_gps, `+activityTitleSQL("a")+` AS _activity_title
FROM activities a WHERE a.user_id = $1 AND a.id = $2`, []any{userID, req.ActivityID})
	if err != nil || len(activities) == 0 {
		return out, err
	}
	activity := activities[0]
	start, ok := timeFromAny(activity["started_at"])
	if !ok {
		return out, nil
	}
	out.Found = true
	var end time.Time
	if end, out.EndKnown = timeFromAny(activity["ended_at"]); !out.EndKnown {
		if end, out.EndKnown, err = lastTrackTime(ctx, tx, userID, req.ActivityID, start); err != nil {
			return out, err
		}
	}
	within := func(at time.Time) bool {
		return !at.Before(start) && (!out.EndKnown || !at.After(end))
	}
	if req.targeted() {
		out.Target = req.At
		if req.Offset != nil {
			out.Target = start.Add(*req.Offset).UTC()
		}
		if !within(out.Target) {
			return out, agent.ToolInputError("the requested time is outside the activity")
		}
		if !out.EndKnown {
			return out, nil
		}
		out.Point = weatherPoint{Status: weatherPointMissing}
		if boolValue(activity["has_gps"]) {
			if out.Point, err = nearestTrackPoint(ctx, tx, userID, req.ActivityID, out.Target, start, end); err != nil {
				return out, err
			}
		}
	}
	if req.Mode == weatherModeFetch {
		return out, nil
	}
	rows, err := storedWeatherRows(ctx, tx, userID, req.ActivityID, out.Point)
	if err != nil {
		return out, err
	}
	for _, row := range rows {
		row["activity_title"] = activity["activity_title"]
	}
	out.assign(rows, within, req)
	return out, nil
}

func lastTrackTime(ctx context.Context, tx pgx.Tx, userID, activityID string, start time.Time) (time.Time, bool, error) {
	rows, err := statisticsRows(ctx, tx, `SELECT s.time FROM activities a JOIN activity_streams s ON s.activity_id = a.id
WHERE a.user_id = $1 AND a.id = $2 AND s.time >= $3 ORDER BY s.time DESC LIMIT 1`, []any{userID, activityID, start})
	if err != nil || len(rows) == 0 {
		return time.Time{}, false, err
	}
	at, ok := timeFromAny(rows[0]["time"])
	return at, ok, nil
}

// nearestTrackPoint returns the stored point closest to target, the earlier
// of two equally close ones. It never interpolates.
func nearestTrackPoint(ctx context.Context, tx pgx.Tx, userID, activityID string, target, start, end time.Time) (weatherPoint, error) {
	missing := weatherPoint{Status: weatherPointMissing}
	const from = ` FROM activities a JOIN activity_streams s ON s.activity_id = a.id
WHERE a.user_id = $1 AND a.id = $2 AND a.has_gps
  AND s.lat BETWEEN -90 AND 90 AND s.lng BETWEEN -180 AND 180 AND s.time BETWEEN `
	neighbours, err := statisticsRows(ctx, tx, `(SELECT s.time`+from+`$3 AND $4 ORDER BY s.time DESC LIMIT 1)
UNION ALL (SELECT s.time`+from+`$4 AND $5 ORDER BY s.time LIMIT 1)`,
		[]any{userID, activityID, start, target, end})
	if err != nil {
		return missing, err
	}
	var at time.Time
	found := false
	for _, row := range neighbours {
		candidate, ok := timeFromAny(row["time"])
		if !ok {
			continue
		}
		closer := candidate.Sub(target).Abs() - at.Sub(target).Abs()
		if !found || closer < 0 || (closer == 0 && candidate.Before(at)) {
			at, found = candidate, true
		}
	}
	if !found {
		return missing, nil
	}
	rows, err := statisticsRows(ctx, tx, `SELECT DISTINCT s.lat, s.lng, s.altitude_m`+from+`$3 AND $3`, []any{userID, activityID, at})
	if err != nil {
		return missing, err
	}
	return mergeTrackPoints(at.UTC(), rows), nil
}

// mergeTrackPoints combines the rows of one time. Different positions or
// altitudes leave the point open, an unknown altitude yields to a known one.
func mergeTrackPoints(at time.Time, rows []map[string]any) weatherPoint {
	point := weatherPoint{Status: weatherPointMissing, Time: at}
	for _, row := range rows {
		lat, latOK := finiteFloat(row["lat"])
		lng, lngOK := finiteFloat(row["lng"])
		if !latOK || !lngOK {
			continue
		}
		if point.Status == weatherPointMatched && (lat != point.Lat || lng != point.Lng) {
			return weatherPoint{Status: weatherPointAmbiguous, Time: at}
		}
		point.Status, point.Lat, point.Lng = weatherPointMatched, lat, lng
		if altitude, ok := finiteFloat(row["altitude_m"]); ok {
			if point.ElevationM != nil && *point.ElevationM != altitude {
				return weatherPoint{Status: weatherPointAmbiguous, Time: at}
			}
			point.ElevationM = &altitude
		}
	}
	return point
}

func storedWeatherRows(ctx context.Context, tx pgx.Tx, userID, activityID string, point weatherPoint) ([]map[string]any, error) {
	var lat, lng any
	if point.Status == weatherPointMatched {
		lat, lng = point.Lat, point.Lng
	}
	return statisticsRows(ctx, tx, `SELECT aw.id::text AS weather_id, aw.reading_type, aw.label, aw.recorded_at, aw.lat, aw.lng, aw.elevation_m,
  aw.temp_c, aw.apparent_temp_c, aw.precipitation_mm, aw.wind_speed_ms, aw.wind_gusts_ms,
  aw.humidity, aw.uv_index, aw.freezing_level_m, aw.condition, aw.tags, aw.model,
  CASE WHEN $3::double precision IS NOT NULL AND aw.lat BETWEEN -90 AND 90 AND aw.lng BETWEEN -180 AND 180
    THEN ST_Distance(ST_SetSRID(ST_Point(aw.lng, aw.lat), 4326)::geography, ST_SetSRID(ST_Point($4::double precision, $3), 4326)::geography)
  END AS distance_from_point_m
FROM activity_weather aw JOIN activities a ON a.id = aw.activity_id
WHERE a.user_id = $1 AND a.id = $2
ORDER BY aw.recorded_at NULLS LAST, aw.reading_type, aw.id`, []any{userID, activityID, lat, lng})
}

// assign keeps the usable rows of the shown part of the activity. rows are in
// the order of a list: time, type, ID.
func (w *activityWeather) assign(rows []map[string]any, within func(time.Time) bool, req weatherRequest) {
	w.Stored = len(rows)
	w.Rows = make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		if !cleanWeatherRow(row) {
			continue
		}
		at, dated := timeFromAny(row["recorded_at"])
		delete(row, "recorded_at")
		if !dated {
			w.Undated++
			continue
		}
		if !within(at) {
			continue
		}
		row["source"] = weatherKindStored
		row["record_time"] = at.UTC()
		if req.targeted() {
			row["seconds_from_target"] = at.Sub(w.Target).Abs().Seconds()
		} else {
			delete(row, "distance_from_point_m")
		}
		w.Rows = append(w.Rows, row)
	}
	w.Total = len(w.Rows)
	limit := req.Limit
	if req.targeted() {
		if len(w.Rows) > 1 {
			w.Rows[0] = slices.MinFunc(w.Rows, func(a, b map[string]any) int {
				return cmp.Or(
					cmp.Compare(a["seconds_from_target"].(float64), b["seconds_from_target"].(float64)),
					cmp.Compare(distanceOrLast(a), distanceOrLast(b)),
				)
			})
		}
		w.Total, limit = min(w.Total, 1), 1
	}
	w.Rows = w.Rows[:min(limit, len(w.Rows))]
}

func distanceOrLast(row map[string]any) float64 {
	if distance, ok := finiteFloat(row["distance_from_point_m"]); ok {
		return distance
	}
	return math.Inf(1)
}

// weatherValueFields are the measurements of a reading.
var weatherValueFields = []string{
	"temp_c", "apparent_temp_c", "precipitation_mm", "wind_speed_ms", "wind_gusts_ms", "humidity", "uv_index", "freezing_level_m",
}

// cleanWeatherRow turns values that are no number into unknown ones and
// reports whether the row says anything about the weather.
func cleanWeatherRow(row map[string]any) bool {
	condition := strings.TrimSpace(stringValue(row["condition"]))
	usable := condition != ""
	if !usable {
		row["condition"] = nil
	}
	for _, field := range weatherValueFields {
		if _, ok := finiteFloat(row[field]); ok {
			usable = true
		} else {
			row[field] = nil
		}
	}
	for _, field := range []string{"elevation_m", "distance_from_point_m"} {
		if _, ok := finiteFloat(row[field]); !ok {
			row[field] = nil
		}
	}
	lat, latOK := finiteFloat(row["lat"])
	lng, lngOK := finiteFloat(row["lng"])
	if !latOK || !lngOK || math.Abs(lat) > 90 || math.Abs(lng) > 180 {
		row["lat"], row["lng"] = nil, nil
	}
	return usable
}

func finiteFloat(value any) (float64, bool) {
	number, ok := floatFromAny(value)
	return number, ok && !math.IsNaN(number) && !math.IsInf(number, 0)
}
