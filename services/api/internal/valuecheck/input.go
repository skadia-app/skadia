// Package valuecheck derives plausibility candidates for activity totals
// (distance, elevation, moving time) from the stored per-point recording.
//
// The package is pure: it reads no database, keeps no state, and gives the
// same output for the same input.
package valuecheck

import (
	"math"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// TimeRange is a closed time interval.
type TimeRange struct {
	Start, End time.Time
}

// Input is the stored stream of one activity plus the context the
// derivations need.
type Input struct {
	// Points in stored order. Results that are per point are aligned to
	// this slice.
	Points []model.StreamPoint
	// Start and End delimit the activity window (inclusive). Points outside
	// it are ignored; trimming keeps the stored rows. A zero value leaves
	// that side open.
	Start, End time.Time
	// Paused holds the timer-paused intervals. Points strictly inside one
	// are ignored, and nothing is counted across one.
	Paused []TimeRange
	// Lifts holds lift segments. The distance derivation counts them like
	// any other movement; later rules exclude them via Excluded.
	Lifts []TimeRange
}

func (in Input) inWindow(t time.Time) bool {
	if !in.Start.IsZero() && t.Before(in.Start) {
		return false
	}
	if !in.End.IsZero() && t.After(in.End) {
		return false
	}
	return true
}

// paused reports whether t lies strictly inside a timer pause. The boundary
// samples belong to the recording on either side of the pause.
func (in Input) paused(t time.Time) bool {
	return strictlyInside(in.Paused, t)
}

// pauseBetween reports whether a timer pause overlaps the open interval
// (a, b).
func (in Input) pauseBetween(a, b time.Time) bool {
	for _, p := range in.Paused {
		if p.Start.Before(b) && p.End.After(a) {
			return true
		}
	}
	return false
}

// Excluded reports whether t lies strictly inside a timer pause or a lift
// segment.
func (in Input) Excluded(t time.Time) bool {
	return strictlyInside(in.Paused, t) || strictlyInside(in.Lifts, t)
}

func strictlyInside(rs []TimeRange, t time.Time) bool {
	for _, r := range rs {
		if t.After(r.Start) && t.Before(r.End) {
			return true
		}
	}
	return false
}

// normalise returns the indices of the usable points inside the activity
// window, grouped into segments.
//
// Points are taken in stored order. A timestamp seen before is dropped (the
// first sample for a timestamp wins). A backward step in time starts a new
// segment; segments are never joined by a straight line. Within a segment
// the timestamps are therefore strictly increasing, which is the "sorted by
// time" order. The library does not reorder across segments: sorting the
// whole stream would interleave the two sides of a clock jump and hide it.
// Stored streams are time-ordered, so for them this is a plain sort.
func normalise(in Input) [][]int {
	// Without a backward step, a duplicate can only repeat the previous
	// timestamp; the set of seen timestamps is needed only otherwise.
	var seen map[int64]struct{}
	var last time.Time
	first := true
	for i := range in.Points {
		p := &in.Points[i]
		if !in.inWindow(p.Time) {
			continue
		}
		if !first && p.Time.Before(last) {
			seen = make(map[int64]struct{}, len(in.Points))
			break
		}
		last, first = p.Time, false
	}

	var segs [][]int
	var cur []int
	first = true
	for i := range in.Points {
		p := &in.Points[i]
		if !in.inWindow(p.Time) {
			continue
		}
		if seen != nil {
			key := p.Time.UnixNano()
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
		} else if !first && p.Time.Equal(last) {
			continue
		}
		first = false
		if len(cur) > 0 && p.Time.Before(last) {
			segs = append(segs, cur)
			cur = nil
		}
		cur = append(cur, i)
		last = p.Time
	}
	if len(cur) > 0 {
		segs = append(segs, cur)
	}
	return segs
}

// validPosition reports whether the point carries a usable position.
func validPosition(p *model.StreamPoint) bool {
	if p.Lat == nil || p.Lng == nil {
		return false
	}
	lat, lng := *p.Lat, *p.Lng
	if math.IsNaN(lat) || math.IsNaN(lng) || math.Abs(lat) > 90 || math.Abs(lng) > 180 {
		return false
	}
	return lat != 0 || lng != 0
}

// noiseRadius is the hysteresis radius of a point.
func noiseRadius(p *model.StreamPoint) float64 {
	if p.GpsAccuracyM != nil && *p.GpsAccuracyM > 0 {
		return max(float64(*p.GpsAccuracyM), noiseRadiusMinM)
	}
	return noiseRadiusDefaultM
}
