package database

import (
	"strconv"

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

// trackPreviewSQL returns the GeoJSON line of a track for drawing it as a
// picture of about the given size in pixels. It leaves out points that move the
// line by less than one of them.
func trackPreviewSQL(track string, pixels int) string {
	return `ST_AsGeoJSON(ST_Simplify(` + track + `,
			GREATEST(ST_XMax(` + track + `) - ST_XMin(` + track + `), ST_YMax(` + track + `) - ST_YMin(` + track + `)) / ` + strconv.Itoa(pixels) + `, true), 5)`
}
