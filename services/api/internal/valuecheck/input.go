// Package valuecheck derives plausibility candidates for activity totals
// (distance, elevation, moving time) from the stored per-point recording.
//
// The package is pure: it reads no database, keeps no state, and gives the
// same output for the same input.
package valuecheck

import (
	"math"
	"slices"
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
	// WindowEdited marks a window set by a trim or split. Those edits keep
	// the stored rows and recompute the totals for the new window, so the
	// samples outside it are left out on purpose (see windowMismatch).
	WindowEdited bool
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
// Points are taken in stored order. Only exact duplicates are dropped: a
// point with the same timestamp, position and altitude as an earlier one
// (the first wins). Distinct points that share a timestamp are kept in
// stored order; recordings faster than one per second can be stored at
// whole-second resolution, so such points are real samples. A backward
// step in time starts a new segment; segments are never joined by a
// straight line. Within a segment the timestamps are therefore
// non-decreasing, which is the "sorted by time" order. The library does not
// reorder across segments: sorting the whole stream would interleave the
// two sides of a clock jump and hide it. Stored streams are time-ordered,
// so for them this is a stable sort.
//
// Consumers must allow a time step of zero between consecutive points of a
// segment.
func normalise(in Input) [][]int {
	// Without a backward step, an exact duplicate can only share the
	// timestamp of the current run of equal timestamps; a set of every seen
	// sample is needed only otherwise.
	var seen map[sampleKey]struct{}
	var last time.Time
	first := true
	for i := range in.Points {
		p := &in.Points[i]
		if !in.inWindow(p.Time) {
			continue
		}
		if !first && p.Time.Before(last) {
			seen = make(map[sampleKey]struct{}, len(in.Points))
			break
		}
		last, first = p.Time, false
	}

	var segs [][]int
	var cur, run []int // run: kept indices sharing the current timestamp
	first = true
	for i := range in.Points {
		p := &in.Points[i]
		if !in.inWindow(p.Time) {
			continue
		}
		key := keyOf(p)
		if seen != nil {
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
		} else if !first && p.Time.Equal(last) {
			if slices.ContainsFunc(run, func(j int) bool { return keyOf(&in.Points[j]) == key }) {
				continue
			}
		}
		if first || !p.Time.Equal(last) {
			run = run[:0]
		}
		first = false
		if len(cur) > 0 && p.Time.Before(last) {
			segs = append(segs, cur)
			cur = nil
		}
		cur = append(cur, i)
		run = append(run, i)
		last = p.Time
	}
	if len(cur) > 0 {
		segs = append(segs, cur)
	}
	return segs
}

// sampleKey identifies a stored sample for exact-duplicate detection:
// timestamp, position and altitude.
type sampleKey struct {
	t                      int64
	lat, lng, alt          float64
	hasLat, hasLng, hasAlt bool
}

func keyOf(p *model.StreamPoint) sampleKey {
	k := sampleKey{t: p.Time.UnixNano()}
	if p.Lat != nil {
		k.lat, k.hasLat = *p.Lat, true
	}
	if p.Lng != nil {
		k.lng, k.hasLng = *p.Lng, true
	}
	if p.AltitudeM != nil {
		k.alt, k.hasAlt = *p.AltitudeM, true
	}
	return k
}

// FinitePoint drops the non-finite position, altitude, speed and distance
// values of p in place, so the check treats them as absent. The derivations
// expect finite values; the stream loaders apply this at the database
// boundary (stored float columns can hold NaN and ±Inf).
func FinitePoint(p *model.StreamPoint) {
	p.Lat = finiteOrNil(p.Lat)
	p.Lng = finiteOrNil(p.Lng)
	p.AltitudeM = finiteOrNil(p.AltitudeM)
	p.SpeedMS = finiteOrNil(p.SpeedMS)
	p.DistanceM = finiteOrNil(p.DistanceM)
}

// finiteOrNil returns v, or nil when v is NaN or ±Inf.
func finiteOrNil(v *float64) *float64 {
	if v == nil || math.IsNaN(*v) || math.IsInf(*v, 0) {
		return nil
	}
	return v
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

// stopGate is the displacement a fix must have from the anchor to count
// inside a stop: stopGateAccuracyFactor × the reported accuracy, at least
// stopGateMinM, or stopGateDefaultM without a reported accuracy.
func stopGate(p *model.StreamPoint) float64 {
	if p.GpsAccuracyM != nil && *p.GpsAccuracyM > 0 {
		return max(stopGateAccuracyFactor*float64(*p.GpsAccuracyM), stopGateMinM)
	}
	return stopGateDefaultM
}

// noiseRadius is the noise radius of a point: the base tolerance of the
// excursion test (see rejectExcursions).
func noiseRadius(p *model.StreamPoint) float64 {
	if p.GpsAccuracyM != nil && *p.GpsAccuracyM > 0 {
		return max(float64(*p.GpsAccuracyM), noiseRadiusMinM)
	}
	return noiseRadiusDefaultM
}
