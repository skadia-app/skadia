package activityutil

import (
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// FillPower replaces the stored power of a recording by the values it stands
// for, so that every reader sees the same:
//
//   - A recording that never rises above 0 W had no working power measurement
//     and gets no power at all.
//   - Earlier FIT imports dropped zeros. In a recording with power but without a
//     single zero, a missing sample therefore becomes 0 W. Next to recorded zeros
//     it is a dropout and stays empty.
//   - Rows of one time are one sample: all of them get its value (Samples).
//
// merged marks an activity merged from several recordings. Its stream holds the
// points of all of them, so a point without power usually belongs to a device
// without a power meter and never becomes 0 W.
//
// The effective stream loads of package database return filled power. Whoever
// reads stored or parsed points calls FillPower first, on the whole recording
// and not on a part of it. The rule cannot tell an earlier import from another
// source that never reached 0 W, nor from a trimmed recording whose only zeros
// were cut off; there it reads dropouts as 0 W.
//
// The ML service reads stored streams itself and has the same rule in
// services/ml/analytics/feature_store.py (fill_power): change both together.
//
// power returns the time and the power field of a point. The values that fields
// point to stay unchanged.
func FillPower[T any, N sampleValue](points []T, power func(*T) (time.Time, **N), merged bool) {
	read := func(p *T) (time.Time, *N) {
		at, watts := power(p)
		return at, *watts
	}
	var measured, zero bool
	for s := range Samples(points, read) {
		measured = measured || s.Value > 0
		zero = zero || !s.Missing && s.Value == 0
	}
	missingIsZero := measured && !zero && !merged
	for s := range Samples(points, read) {
		empty := !measured || s.Missing && !missingIsZero
		var filled *N
		for i := s.First; i < s.End; i++ {
			_, watts := power(&points[i])
			switch {
			case empty:
				*watts = nil
			case *watts == nil || float64(**watts) != s.Value:
				if filled == nil {
					filled = new(N(s.Value))
				}
				*watts = filled
			}
		}
	}
}

// FillStreamPower is FillPower for stream points.
func FillStreamPower(points []model.StreamPoint, merged bool) {
	FillPower(points, func(p *model.StreamPoint) (time.Time, **int16) { return p.Time, &p.PowerW }, merged)
}

// MeanPower averages filled power (FillPower) over a window of a recording.
// Zeros count: freewheeling is part of the average. ok is false when the window
// has no power.
func MeanPower[T any, N sampleValue](window []T, power func(*T) (time.Time, *N)) (mean float64, ok bool) {
	var sum float64
	var count int
	for s := range Samples(window, power) {
		if !s.Missing {
			sum += s.Value
			count++
		}
	}
	if count == 0 {
		return 0, false
	}
	return sum / float64(count), true
}

// StreamPointPower returns time and power of a stream point.
func StreamPointPower(p *model.StreamPoint) (time.Time, *int16) { return p.Time, p.PowerW }

// cleanParsedZeros prepares a channel of a parsed file, power or cadence, for the
// consolidation of its rows. A recording that contains nothing but zeros had no
// working sensor and loses them, so it is not taken for a recording with that
// channel. Where rows share a timestamp, a zero gives way to a positive sample:
// some devices fill the additional row with 0.
func cleanParsedZeros(points []model.StreamPoint, channel func(*model.StreamPoint) **int16) {
	positiveAt := make(map[time.Time]struct{})
	for i := range points {
		if v := *channel(&points[i]); v != nil && *v > 0 {
			positiveAt[canonicalTimeKey(points[i].Time)] = struct{}{}
		}
	}
	for i := range points {
		v := channel(&points[i])
		if *v == nil || **v > 0 {
			continue
		}
		if _, superseded := positiveAt[canonicalTimeKey(points[i].Time)]; superseded || len(positiveAt) == 0 {
			*v = nil
		}
	}
}
