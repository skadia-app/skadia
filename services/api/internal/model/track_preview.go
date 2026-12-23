package model

import "time"

// TrackPreviewsRequest is the request payload for POST /api/v1/activities/track-previews.
type TrackPreviewsRequest struct {
	ActivityIDs []string `json:"activity_ids"`
	Limit       int      `json:"limit"`
	Offset      int      `json:"offset"`
}

// TrackPreviewTag is a minimal tag summary attached to a track preview item.
type TrackPreviewTag struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Color string `json:"color"`
}

// TrackPreviewPhoto is the primary thumbnail/preview media descriptor for a track preview item.
type TrackPreviewPhoto struct {
	ID         string `json:"id"`
	IsVideo    bool   `json:"is_video"`
	ThumbURL   string `json:"thumb_url"`
	PreviewURL string `json:"preview_url"`
}

// TrackPreviewItem holds activity metadata, tags, lead photo, and privacy-safe bbox for map track inspection.
// TrackIDs are the requested activities the item represents and BBox is the
// extent of their tracks. They differ from ID when the item is the primary
// recording of a group.
type TrackPreviewItem struct {
	ID             string             `json:"id"`
	TrackIDs       []string           `json:"track_ids"`
	Title          *string            `json:"title"`
	DisplayTitle   *string            `json:"display_title,omitempty"`
	TitleAuto      *string            `json:"title_auto,omitempty"`
	TitleIsManual  bool               `json:"title_is_manual"`
	StartedAt      time.Time          `json:"started_at"`
	Timezone       *string            `json:"timezone,omitempty"`
	SportType      string             `json:"sport_type"`
	SubType        *string            `json:"sub_type,omitempty"`
	IsElectric     bool               `json:"is_electric"`
	StartCity      *string            `json:"start_city,omitempty"`
	EndCity        *string            `json:"end_city,omitempty"`
	StartState     *string            `json:"start_state,omitempty"`
	StartCountry   *string            `json:"start_country,omitempty"`
	DistanceM      *float64           `json:"distance_m,omitempty"`
	ElevationGainM *float64           `json:"elevation_gain_m,omitempty"`
	TimerTimeS     *int               `json:"timer_time_s,omitempty"`
	MovingTimeS    *int               `json:"moving_time_s,omitempty"`
	ElapsedTimeS   *int               `json:"elapsed_time_s,omitempty"`
	AvgSpeedMS     *float64           `json:"avg_speed_ms,omitempty"`
	AvgHeartRate   *float64           `json:"avg_heart_rate,omitempty"`
	AvgPowerW      *float64           `json:"avg_power_w,omitempty"`
	Tags           []TrackPreviewTag  `json:"tags"`
	PhotoCount     int                `json:"photo_count"`
	FirstPhoto     *TrackPreviewPhoto `json:"first_photo,omitempty"`
	BBox           *[4]float64        `json:"bbox,omitempty"` // [minLng, minLat, maxLng, maxLat]
}

// TrackPreviewsResponse is the paginated response for POST /api/v1/activities/track-previews.
type TrackPreviewsResponse struct {
	Items []TrackPreviewItem `json:"items"`
	Total int                `json:"total"`
}
