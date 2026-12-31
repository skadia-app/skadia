package model

import "time"

type MapPassageControl struct {
	Center  *MapPosition `json:"center"`
	RadiusM float64      `json:"radius_m"`
}

type MapPassageItem struct {
	PassageRevision string    `json:"passage_revision"`
	ID              string    `json:"id"`
	OutingID        string    `json:"outing_id"`
	Title           *string   `json:"title"`
	DisplayTitle    *string   `json:"display_title,omitempty"`
	StartedAt       time.Time `json:"started_at"`
	EndedAt         time.Time `json:"ended_at"`
	Timezone        *string   `json:"timezone,omitempty"`
	MapSport
	DurationS      int      `json:"duration_s"`
	DistanceM      *float64 `json:"distance_m"`
	ElevationGainM *float64 `json:"elevation_gain_m"`
	Occurrence     int      `json:"occurrence"`
	Direction      string   `json:"direction"`
}

type MapPassageCounts struct {
	Forward int `json:"forward"`
	Reverse int `json:"reverse"`
}

type MapPassagePage struct {
	Total      int              `json:"total"`
	Counts     MapPassageCounts `json:"counts"`
	Items      []MapPassageItem `json:"items"`
	Limit      int              `json:"limit"`
	Offset     int              `json:"offset"`
	NextOffset *int             `json:"next_offset"`
	Revision   string           `json:"revision"`
	Incomplete bool             `json:"incomplete"`
}
