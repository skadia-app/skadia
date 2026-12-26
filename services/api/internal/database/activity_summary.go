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
