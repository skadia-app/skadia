package model

import "time"

// ActivitySummary identifies an activity in lists and previews outside the
// activity list: title, time, sport, places and key figures.
type ActivitySummary struct {
	ID             string    `json:"id"`
	Title          *string   `json:"title"`
	DisplayTitle   *string   `json:"display_title,omitempty"`
	TitleAuto      *string   `json:"title_auto,omitempty"`
	TitleIsManual  bool      `json:"title_is_manual"`
	StartedAt      time.Time `json:"started_at"`
	Timezone       *string   `json:"timezone,omitempty"`
	SportType      string    `json:"sport_type"`
	SubType        *string   `json:"sub_type,omitempty"`
	IsElectric     bool      `json:"is_electric"`
	IsIndoor       bool      `json:"is_indoor"`
	IsVirtual      bool      `json:"is_virtual"`
	HasGPS         bool      `json:"has_gps"`
	StartCity      *string   `json:"start_city,omitempty"`
	EndCity        *string   `json:"end_city,omitempty"`
	StartState     *string   `json:"start_state,omitempty"`
	StartCountry   *string   `json:"start_country,omitempty"`
	DistanceM      *float64  `json:"distance_m,omitempty"`
	ElevationGainM *float64  `json:"elevation_gain_m,omitempty"`
	TimerTimeS     *int      `json:"timer_time_s,omitempty"`
	MovingTimeS    *int      `json:"moving_time_s,omitempty"`
	ElapsedTimeS   *int      `json:"elapsed_time_s,omitempty"`
	AvgSpeedMS     *float64  `json:"avg_speed_ms,omitempty"`
	AvgHeartRate   *float64  `json:"avg_heart_rate,omitempty"`
	AvgPowerW      *float64  `json:"avg_power_w,omitempty"`
}

// ActivityPreview is a summary with the track for a small picture.
type ActivityPreview struct {
	ActivitySummary
	TrackGeoJSON *string `json:"track_geojson,omitempty"`
}

// WithoutLifts has the values of an activity without its confirmed lift rides.
// They stay in if the user has switched the deduction off for the activity.
type WithoutLifts struct {
	DistanceM      *float64 `json:"distance_m,omitempty"`
	ElevationGainM *float64 `json:"elevation_gain_m,omitempty"`
	ElevationLossM *float64 `json:"elevation_loss_m,omitempty"`

	LiftsDeducted LiftsDeducted `json:"lifts_deducted"`
	// Deducted tells whether any of the values is smaller than the recorded one.
	// A page of an older version that is still open reads only this.
	Deducted bool `json:"deducted"`
}

// LiftsDeducted tells for each value whether lift rides made it smaller than
// the recorded one.
type LiftsDeducted struct {
	Distance bool `json:"distance"`
	Ascent   bool `json:"ascent"`
	Descent  bool `json:"descent"`
}
