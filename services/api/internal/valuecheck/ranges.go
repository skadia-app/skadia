package valuecheck

import (
	"slices"
	"sort"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// RangeOptions selects the per-range values RangeTotals derives.
type RangeOptions struct {
	// CumulativeM is the effective cumulative distance aligned to
	// in.Points (EffectivePoints.CumulativeM); nil: no distance.
	CumulativeM []float64
	// SpeedMS is the effective per-point speed aligned to in.Points; nil:
	// no max speed.
	SpeedMS []*float64
	// MovingTime derives the recording moving time per range with the
	// method of RecordingMovingTime (displacement outside the stop windows,
	// or device speed when PreferDeviceSpeed or without GPS).
	MovingTime        bool
	PreferDeviceSpeed bool
	// Elevation derives gain and loss per range from the stored altitude
	// with the filter of DeriveElevation.
	Elevation     bool
	AltitudeIsDEM bool
	// Distance is CleanGPSDistance for the same input when the caller has
	// it (stop windows for MovingTime); nil: computed when needed.
	Distance *DistanceResult
}

// RangeTotal holds the derived values of one range; nil = not derived.
type RangeTotal struct {
	DistanceM, MaxSpeedMS, MovingS, GainM, LossM *float64
}

// RangeTotals derives distance, max speed, moving time and elevation for
// time ranges of one activity (device laps, splits, segment laps) from the
// effective per-point values. The result is aligned to ranges.
//
//   - Distance: D(t) is CumulativeM of the last point with time ≤ t (for
//     rows sharing a second, the last row in loader order, i.e. the
//     largest cumulative value), 0 before the first point. The range
//     distance is D(End) − D(Start). For ranges that tile [first point,
//     last point] the distances telescope to max(CumulativeM) minus D at
//     the first point (0 unless rows of the first second already add
//     distance), up to the rounding of the float64 differences. Ranges are
//     used as given, without clipping to the activity window (the loader
//     already windows). Not derived when CumulativeM is not aligned to
//     in.Points.
//   - Max speed: the maximum of SpeedMS over the points with
//     Start ≤ time ≤ End; nil when none of them has a speed.
//   - Moving time: the counted intervals of RecordingMovingTime clipped to
//     the range. With the displacement method the overlap of the clipped
//     interval with the stop windows is subtracted; with the device-speed
//     method an interval counts whole (clipped) when it counts there.
//     Ranges that partition the activity window sum to the recording
//     moving time (exactly for whole-second timestamps). Nil for every
//     range when RecordingMovingTime is unavailable.
//   - Elevation: GainM and LossM of DeriveElevation on the input restricted
//     to the range (Start/End = range, same Paused and Lifts). The filter
//     runs per range and nothing is scaled, so the range sums are close to
//     the activity's gain and loss but not equal. Nil when the range has
//     fewer than two altitude samples.
//
// A range whose End is before its Start derives nothing. The result is
// deterministic; in.Points is not modified.
func RangeTotals(in Input, opt RangeOptions, ranges []TimeRange) []RangeTotal {
	out := make([]RangeTotal, len(ranges))
	if len(ranges) == 0 {
		return out
	}
	ord := newTimeOrder(in.Points)

	var prefixMax []float64
	if opt.CumulativeM != nil && len(opt.CumulativeM) == len(in.Points) {
		prefixMax = make([]float64, len(in.Points))
		m := 0.0
		for k := range prefixMax {
			m = max(m, opt.CumulativeM[ord.at(k)])
			prefixMax[k] = m
		}
	}
	speeds := opt.SpeedMS
	if len(speeds) != len(in.Points) {
		speeds = nil
	}
	var mov *rangeMoving
	if opt.MovingTime {
		mov = newRangeMoving(in, opt)
	}

	for r, rg := range ranges {
		if rg.End.Before(rg.Start) {
			continue
		}
		lo, hi := ord.lower(in.Points, rg.Start), ord.upper(in.Points, rg.End)
		t := &out[r]
		if prefixMax != nil {
			d := ord.cumulativeAt(in.Points, prefixMax, rg.End) - ord.cumulativeAt(in.Points, prefixMax, rg.Start)
			t.DistanceM = &d
		}
		if speeds != nil {
			found, best := false, 0.0
			for k := lo; k < hi; k++ {
				if v := speeds[ord.at(k)]; v != nil && (!found || *v > best) {
					found, best = true, *v
				}
			}
			if found {
				t.MaxSpeedMS = &best
			}
		}
		if mov != nil {
			t.MovingS = mov.seconds(rg)
		}
		if opt.Elevation {
			sub := in
			sub.Start, sub.End = rg.Start, rg.End
			if ord.idx == nil {
				// Time-ordered points: the range is the contiguous run
				// [lo, hi), which holds every row of its boundary seconds,
				// so normalise and the altitude runs see the same samples.
				sub.Points = in.Points[lo:hi]
			}
			if er := DeriveElevation(sub, opt.AltitudeIsDEM); er.Available {
				g, l := er.GainM, er.LossM
				t.GainM, t.LossM = &g, &l
			}
		}
	}
	return out
}

// timeOrder is a stable time order of the points: nil idx when the points
// are already in non-decreasing time order (stored streams without a
// backward time jump), else the indices sorted by time.
type timeOrder struct {
	idx []int
}

func newTimeOrder(pts []model.StreamPoint) timeOrder {
	sorted := true
	for i := 1; i < len(pts); i++ {
		if pts[i].Time.Before(pts[i-1].Time) {
			sorted = false
			break
		}
	}
	if sorted {
		return timeOrder{}
	}
	idx := make([]int, len(pts))
	for i := range idx {
		idx[i] = i
	}
	slices.SortStableFunc(idx, func(a, b int) int { return pts[a].Time.Compare(pts[b].Time) })
	return timeOrder{idx: idx}
}

func (o timeOrder) at(k int) int {
	if o.idx == nil {
		return k
	}
	return o.idx[k]
}

// lower returns the first position whose time is not before t.
func (o timeOrder) lower(pts []model.StreamPoint, t time.Time) int {
	return sort.Search(len(pts), func(k int) bool { return !pts[o.at(k)].Time.Before(t) })
}

// upper returns the first position whose time is after t.
func (o timeOrder) upper(pts []model.StreamPoint, t time.Time) int {
	return sort.Search(len(pts), func(k int) bool { return pts[o.at(k)].Time.After(t) })
}

// cumulativeAt is D(t): the largest cumulative value of the points with
// time ≤ t, 0 before the first point.
func (o timeOrder) cumulativeAt(pts []model.StreamPoint, prefixMax []float64, t time.Time) float64 {
	k := o.upper(pts, t)
	if k == 0 {
		return 0
	}
	return prefixMax[k-1]
}

// rangeMoving holds the counted intervals of RecordingMovingTime for
// clipping to ranges.
type rangeMoving struct {
	// intervals are the counted intervals; with the device-speed method
	// only the moving ones.
	intervals []TimeRange
	// sorted: intervals are disjoint and in time order (no backward time
	// jump), so a range can binary-search its first interval.
	sorted bool
	// stops are the merged stop windows (displacement method), else nil.
	stops []TimeRange
}

// newRangeMoving selects the method exactly as RecordingMovingTime does and
// collects its counted intervals; nil when the moving time is unavailable.
func newRangeMoving(in Input, opt RangeOptions) *rangeMoving {
	var d DistanceResult
	if opt.Distance != nil {
		d = *opt.Distance
	} else {
		d = CleanGPSDistance(in, MotionOptionsForInput(in, opt.AltitudeIsDEM))
	}
	mt := RecordingMovingTime(in, d, MovingTimeOptions{PreferDeviceSpeed: opt.PreferDeviceSpeed})
	if !mt.Available {
		return nil
	}
	m := &rangeMoving{}
	for _, seg := range usablePoints(in) {
		countedIntervals(in, seg, func(a, b int) {
			if mt.Method == MovingMethodDeviceSpeed {
				v := in.Points[b].SpeedMS
				if v == nil || *v < 0 {
					v = in.Points[a].SpeedMS
				}
				if v == nil || *v <= deviceSpeedMovingMS {
					return
				}
			}
			m.intervals = append(m.intervals, TimeRange{Start: in.Points[a].Time, End: in.Points[b].Time})
		})
	}
	if mt.Method == MovingMethodDisplacement {
		m.stops = mergeRanges(d.StopWindows)
	}
	m.sorted = slices.IsSortedFunc(m.intervals, func(a, b TimeRange) int { return a.Start.Compare(b.Start) })
	return m
}

// seconds returns the moving time inside rg.
func (m *rangeMoving) seconds(rg TimeRange) *float64 {
	k := 0
	if m.sorted {
		// Sorted counted intervals are disjoint, so their ends are sorted
		// too: skip those that end at or before the range start.
		k = sort.Search(len(m.intervals), func(k int) bool { return m.intervals[k].End.After(rg.Start) })
	}
	var total time.Duration
	for ; k < len(m.intervals); k++ {
		iv := m.intervals[k]
		if m.sorted && !iv.Start.Before(rg.End) {
			break
		}
		lo, hi := maxTime(iv.Start, rg.Start), minTime(iv.End, rg.End)
		if !hi.After(lo) {
			continue
		}
		total += hi.Sub(lo)
		if m.stops != nil {
			total -= overlap(m.stops, lo, hi)
		}
	}
	s := total.Seconds()
	return &s
}
