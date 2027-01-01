package model

import (
	"encoding/json"
	"strconv"
)

// LatestTour is the newest activity with a track that was covered outside, as
// the dashboard shows it.
type LatestTour struct {
	ActivitySummary
	WithoutLifts WithoutLifts `json:"without_lifts"`
	// Lines has the track, for a multisport activity one line per leg. The
	// distance goes on from one line to the next. They are not cut at privacy
	// zones, so they are only for the owner.
	Lines [][]TourPoint `json:"lines"`
}

// LatestActivity is the newest activity of an account whose newest one has no
// track outside, as the dashboard shows it.
type LatestActivity struct {
	ActivitySummary
	WithoutLifts WithoutLifts `json:"without_lifts"`
	MaxHeartRate *int         `json:"max_heart_rate,omitempty"`
	// Pulse has the heart rate over the time, one line per stretch without a
	// gap. It is empty if there are too few values for a curve.
	Pulse [][]PulsePoint `json:"pulse"`
}

// PulsePoint is a heart rate. Its JSON form is an array of the seconds since the
// start and the beats per minute.
type PulsePoint struct {
	Second    int
	HeartRate int
}

// MarshalJSON implements json.Marshaler.
func (p PulsePoint) MarshalJSON() ([]byte, error) {
	return json.Marshal([2]int{p.Second, p.HeartRate})
}

// TourPoint is a point of a track. Its JSON form is an array of longitude,
// latitude, distance from the start and elevation, both in meters. The elevation
// is null if it is unknown.
type TourPoint struct {
	Lng, Lat   float64
	DistanceM  float64
	ElevationM *float64
}

// MarshalJSON rounds to about a meter: the points are for a picture.
func (p TourPoint) MarshalJSON() ([]byte, error) {
	b := make([]byte, 0, 48)
	b = append(b, '[')
	b = strconv.AppendFloat(b, p.Lng, 'f', 5, 64)
	b = append(b, ',')
	b = strconv.AppendFloat(b, p.Lat, 'f', 5, 64)
	b = append(b, ',')
	b = strconv.AppendFloat(b, p.DistanceM, 'f', 0, 64)
	b = append(b, ',')
	if p.ElevationM == nil {
		b = append(b, "null"...)
	} else {
		b = strconv.AppendFloat(b, *p.ElevationM, 'f', 1, 64)
	}
	return append(b, ']'), nil
}

var _ json.Marshaler = TourPoint{}
