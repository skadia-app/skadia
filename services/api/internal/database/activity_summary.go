package database

import (
	"context"
	"fmt"
	"strconv"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// activitySummarySQL lists the columns of a model.ActivitySummary for the
// activities row alias, in the order of activitySummaryDest.
func activitySummarySQL(alias string) string {
	a := alias + "."
	return a + `id::text, ` + a + `title, NULLIF(` + ActivityDisplayTitleSQL(alias) + `, ''), ` + a + `title_auto,
			COALESCE(` + a + `title_is_manual, false), ` + a + `started_at, ` + a + `timezone,
			` + a + `sport_type, ` + a + `sub_type, COALESCE(` + a + `is_electric, false),
			COALESCE(` + a + `is_indoor, false), COALESCE(` + a + `is_virtual, false), COALESCE(` + a + `has_gps, false),
			` + a + `start_city, ` + a + `end_city, ` + a + `start_state, ` + a + `start_country,
			` + a + `distance_m, ` + a + `elevation_gain_m, ` + a + `moving_time_s, ` + a + `timer_time_s, ` + a + `elapsed_time_s,
			` + a + `avg_speed_ms, ` + a + `avg_heart_rate, ` + a + `avg_power_w`
}

func activitySummaryDest(s *model.ActivitySummary) []any {
	return []any{
		&s.ID, &s.Title, &s.DisplayTitle, &s.TitleAuto,
		&s.TitleIsManual, &s.StartedAt, &s.Timezone,
		&s.SportType, &s.SubType, &s.IsElectric,
		&s.IsIndoor, &s.IsVirtual, &s.HasGPS,
		&s.StartCity, &s.EndCity, &s.StartState, &s.StartCountry,
		&s.DistanceM, &s.ElevationGainM, &s.MovingTimeS, &s.TimerTimeS, &s.ElapsedTimeS,
		&s.AvgSpeedMS, &s.AvgHeartRate, &s.AvgPowerW,
	}
}

// trackPixelSQL gives the length of one pixel at the requested size.
func trackPixelSQL(track string, pixels int) string {
	return `GREATEST(ST_XMax(` + track + `) - ST_XMin(` + track + `), ST_YMax(` + track + `) - ST_YMin(` + track + `)) / ` + strconv.Itoa(pixels)
}

// trackPreviewSQL leaves out points moving the line by less than a pixel.
func trackPreviewSQL(track string, pixels, decimals int) string {
	return `ST_AsGeoJSON(ST_Simplify(` + track + `, ` + trackPixelSQL(track, pixels) + `, true), ` + strconv.Itoa(decimals) + `)`
}

// trackPartsSQL is the FROM clause for the recordings with a stored track of
// activity a: the activity itself, or the legs of a multisport activity. The
// condition selects among them by their activity row source. The track is t.
func trackPartsSQL(condition string) string {
	return `public.skadia_activity_recording_sources r
			JOIN activities source ON source.id = r.source_id AND source.user_id = r.user_id AND source.has_gps
			JOIN activity_tracks t ON t.activity_id = source.id
			WHERE r.root_id = a.id AND r.user_id = a.user_id AND (` + condition + `)`
}

// trackWithLegsSQL joins tracks.line, the track of activity a for a picture of
// this size, or the tracks of its legs in the order of time. There is no line
// drawn between two legs. A single track keeps the usual shape.
//
// The stored simplified line has a tolerance of 0.0001 degrees. On short tracks
// that can span many pixels, so they come from the full geometry.
func trackWithLegsSQL(pixels int, condition string) string {
	return `CROSS JOIN LATERAL (
		SELECT CASE WHEN ST_NumGeometries(lines) = 1 THEN ST_GeometryN(lines, 1) ELSE lines END AS line
		FROM (
			SELECT ST_Collect(COALESCE(
				CASE WHEN ` + trackPixelSQL("t.bbox", pixels) + ` >= 0.0001 THEN t.track_simplified END,
				t.track_full, t.track_simplified) ORDER BY r.source_started_at, r.source_id) AS lines
			FROM ` + trackPartsSQL(condition) + `
		) parts
	) tracks`
}

// outdoorTrackSQL is the condition on a recording source that its track was
// covered outside, which trackPartsSQL takes.
const outdoorTrackSQL = `NOT COALESCE(source.is_virtual, false) AND NOT COALESCE(source.is_indoor, false)`

func activityPreviewSQL(track string, pixels, decimals int) string {
	return activitySummarySQL("a") + ", " + trackPreviewSQL(track, pixels, decimals)
}

func activityPreviewDest(p *model.ActivityPreview) []any {
	return append(activitySummaryDest(&p.ActivitySummary), &p.TrackGeoJSON)
}

// ActivityPreviews returns the user's activities among activityIDs, keyed by
// the ID as given. The IDs may come from untrusted text: what is no UUID or
// not an activity of the user is left out.
func (db *DB) ActivityPreviews(ctx context.Context, userID string, activityIDs []string) (map[string]*model.ActivityPreview, error) {
	given := make(map[string][]string, len(activityIDs))
	for _, id := range activityIDs {
		if parsed, err := uuid.Parse(id); err == nil {
			given[parsed.String()] = append(given[parsed.String()], id)
		}
	}
	previews := make(map[string]*model.ActivityPreview, len(given))
	if len(given) == 0 {
		return previews, nil
	}
	ids := make([]string, 0, len(given))
	for id := range given {
		ids = append(ids, id)
	}
	rows, err := db.Pool.Query(ctx, `
		SELECT `+activityPreviewSQL("t.track_simplified", 150, 5)+`
		FROM activities a
		LEFT JOIN activity_tracks t ON t.activity_id = a.id AND a.has_gps
		WHERE a.user_id = $1 AND a.id = ANY($2::uuid[])`, userID, ids)
	if err != nil {
		return nil, fmt.Errorf("query activity previews: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		preview := &model.ActivityPreview{}
		if err := rows.Scan(activityPreviewDest(preview)...); err != nil {
			return nil, fmt.Errorf("scan activity preview: %w", err)
		}
		for _, id := range given[preview.ID] {
			previews[id] = preview
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate activity previews: %w", err)
	}
	return previews, nil
}
