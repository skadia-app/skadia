package model

import (
	"encoding/json"
	"errors"
	"time"
)

// MapSearch uses the line tile's string parameters without its owner or cache key.
type MapSearch struct {
	PassageRevision string              `json:"passage_revision,omitempty"`
	Mode            string              `json:"mode"`
	Controls        []MapPassageControl `json:"controls,omitempty"`
	Direction       string              `json:"direction,omitempty"`
	Sort            string              `json:"sort,omitempty"`
	Order           string              `json:"order,omitempty"`
	PassageID       string              `json:"passage_id,omitempty"`
	Filters         map[string]string   `json:"filters,omitempty"`
	Area            MapArea             `json:"area,omitzero"`
	Limit           int                 `json:"limit,omitempty"`
	Offset          int                 `json:"offset,omitempty"`
	AnchorID        string              `json:"anchor_id,omitempty"`
	Revision        string              `json:"revision,omitempty"`
	OutingID        string              `json:"outing_id,omitempty"`
}

type MapArea struct {
	Polygon []MapPosition `json:"polygon,omitempty"`
	Center  *MapPosition  `json:"center,omitempty"`
	RadiusM *float64      `json:"radius_m,omitempty"`
}

type MapPosition [2]float64

type MapSport struct {
	SportType  string  `json:"sport_type"`
	SubType    *string `json:"sub_type,omitempty"`
	IsElectric bool    `json:"is_electric"`
}

type MapSearchItem struct {
	TrackPreviewItem
	Sports []MapSport `json:"sports"`
}

// MapSum distinguishes no measured values from measured zero.
type MapSum struct {
	Sum   *float64 `json:"sum"`
	Count int      `json:"count"`
}

type MapTotals struct {
	First         *time.Time `json:"first_started_at"`
	Last          *time.Time `json:"last_started_at"`
	FirstTimezone *string    `json:"first_timezone,omitempty"`
	LastTimezone  *string    `json:"last_timezone,omitempty"`
	Distance      MapSum     `json:"distance_m"`
	Ascent        MapSum     `json:"elevation_gain_m"`
	Duration      MapSum     `json:"duration_s"`
	ElapsedCount  int        `json:"elapsed_fallback_count"`
}

type MapSearchPage struct {
	Total      int             `json:"total"`
	Totals     MapTotals       `json:"totals"`
	Items      []MapSearchItem `json:"items"`
	Limit      int             `json:"limit"`
	Offset     int             `json:"offset"`
	NextOffset *int            `json:"next_offset"`
	Revision   string          `json:"revision"`
	Incomplete bool            `json:"incomplete"`
}

type MapSearchDetail struct {
	ID         string     `json:"id"`
	Lines      []MapLine  `json:"lines"`
	BBox       [4]float64 `json:"bbox"`
	Incomplete bool       `json:"incomplete"`
}

type MapLine struct {
	TrackID  string          `json:"track_id"`
	Geometry json.RawMessage `json:"geometry"`
}

// Arrays decoded directly into [2]float64 would silently truncate extra
// coordinates and substitute zero for a missing ordinate.
func (p *MapPosition) UnmarshalJSON(data []byte) error {
	var coords []*float64
	if err := json.Unmarshal(data, &coords); err != nil {
		return err
	}
	if len(coords) != 2 || coords[0] == nil || coords[1] == nil {
		return errors.New("expected longitude and latitude")
	}
	*p = MapPosition{*coords[0], *coords[1]}
	return nil
}
