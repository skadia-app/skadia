package database

import (
	"math"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Synthetic hike generator for the ApplyActivityTotals tests. Positions are
// offsets in metres from an arbitrary synthetic origin.

const (
	vtLat0 = -47.2
	vtLng0 = -128.4
)

var vtStart = time.Date(2032, 6, 1, 7, 0, 0, 0, time.UTC)

// vtHike describes a synthetic hike: 1 Hz for DurationS seconds, walking
// north at SpeedMS with a gentle east-west wiggle, one stop, and a smooth
// climb of ClimbM up and down again.
type vtHike struct {
	DurationS int
	SpeedMS   float64
	ClimbM    float64
	// StopFrom and StopS place one stop (no movement).
	StopFrom, StopS int
	// NoGPS drops positions.
	NoGPS bool
	// Offset shifts the timestamps (seconds).
	Offset int
}

func vtDefaultHike() vtHike {
	return vtHike{DurationS: 3600, SpeedMS: 1.3, ClimbM: 300, StopFrom: 1500, StopS: 300}
}

// points returns the stream and the true path length in metres.
func (h vtHike) points() ([]model.StreamPoint, float64) {
	out := make([]model.StreamPoint, 0, h.DurationS+1)
	north, total := 0.0, 0.0
	var prevE, prevN float64
	for s := 0; s <= h.DurationS; s++ {
		moving := s < h.StopFrom || s >= h.StopFrom+h.StopS
		if s > 0 && moving {
			north += h.SpeedMS
		}
		east := 40 * math.Sin(north/300)
		if s > 0 {
			total += math.Hypot(east-prevE, north-prevN)
		}
		prevE, prevN = east, north
		// Small deterministic jitter, like a receiver's noise.
		je := 0.3 * math.Sin(float64(s)*1.7)
		jn := 0.3 * math.Cos(float64(s)*1.3)
		lat := vtLat0 + (north+jn)/geo.MetersPerDegreeLat
		lng := vtLng0 + (east+je)/(geo.MetersPerDegreeLat*math.Cos(vtLat0*math.Pi/180))
		alt := 800 + h.ClimbM/2*(1-math.Cos(2*math.Pi*float64(s)/float64(h.DurationS)))
		speed := 0.0
		if moving {
			speed = h.SpeedMS
		}
		p := model.StreamPoint{
			Time:      vtStart.Add(time.Duration(s+h.Offset) * time.Second),
			AltitudeM: new(alt),
			SpeedMS:   new(speed),
			DistanceM: new(total),
		}
		if !h.NoGPS {
			p.Lat, p.Lng = new(lat), new(lng)
			p.GpsAccuracyM = new(int16(4))
		}
		out = append(out, p)
	}
	return out, total
}
