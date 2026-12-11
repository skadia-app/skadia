package valuecheck

import (
	"sort"
	"time"
)

// MovingMethod says how a recording moving time was derived.
type MovingMethod string

// Moving-time methods.
const (
	MovingMethodDisplacement MovingMethod = "displacement"
	MovingMethodDeviceSpeed  MovingMethod = "device_speed"
)

// MovingTimeOptions selects the moving-time inputs. The vertical evidence
// comes with the stop windows of the DistanceResult (MotionOptions).
type MovingTimeOptions struct {
	// PreferDeviceSpeed uses the device speed even when GPS fixes exist
	// (indoor and virtual activities, whose positions are not displacement).
	PreferDeviceSpeed bool
}

// MovingTimeResult is the moving time derived from the recording.
type MovingTimeResult struct {
	// Available is false without usable GPS and without device speed.
	Available bool
	Seconds   float64
	Method    MovingMethod
}

// RecordingMovingTime derives the moving time from the recording. d must be
// CleanGPSDistance(in, opt) for the same input.
//
// With GPS (and without opt.PreferDeviceSpeed) the moving time is the
// counted time outside d.StopWindows: distance and moving time share one
// stationarity classification (stopWindows), so a stretch that adds
// distance is moving time and a stretch that adds none is not. Without GPS, or with opt.PreferDeviceSpeed, an interval is
// moving when the device speed (of its end sample, else of its start
// sample) exceeds deviceSpeedMovingMS. Without either input the result is
// unavailable.
//
// Only intervals between consecutive usable samples count: timer-paused
// intervals, gaps longer than gapThreshold and backward time jumps never
// count.
//
// Lift segments are counted like any other movement. This keeps the
// semantics of the importer's stream moving time
// (activityutil.CalcMovingTimeForTuple), which receives no lift ranges and
// counts every interval whose speed reaches the sport threshold, so a moving
// lift is moving time there too.
func RecordingMovingTime(in Input, d DistanceResult, opt MovingTimeOptions) MovingTimeResult {
	hasGPS := false
	for _, a := range d.Accepted {
		if a {
			hasGPS = true
			break
		}
	}
	hasSpeed := false
	for _, seg := range usablePoints(in) {
		for _, i := range seg {
			if in.Points[i].SpeedMS != nil {
				hasSpeed = true
			}
		}
	}
	switch {
	case hasSpeed && (opt.PreferDeviceSpeed || !hasGPS):
		return MovingTimeResult{Available: true, Method: MovingMethodDeviceSpeed, Seconds: movingBySpeed(in)}
	case hasGPS && !opt.PreferDeviceSpeed:
		return MovingTimeResult{Available: true, Method: MovingMethodDisplacement, Seconds: movingOutsideStops(in, d.StopWindows)}
	default:
		return MovingTimeResult{}
	}
}

// countedIntervals calls f for every interval between consecutive usable
// samples of a segment that may count as moving time.
func countedIntervals(in Input, seg []int, f func(a, b int)) {
	for k := 1; k < len(seg); k++ {
		a, b := seg[k-1], seg[k]
		ta, tb := in.Points[a].Time, in.Points[b].Time
		dt := tb.Sub(ta)
		if dt <= 0 || dt > gapThreshold || in.pauseBetween(ta, tb) {
			continue
		}
		f(a, b)
	}
}

func movingBySpeed(in Input) float64 {
	total := 0.0
	for _, seg := range usablePoints(in) {
		countedIntervals(in, seg, func(a, b int) {
			v := in.Points[b].SpeedMS
			if v == nil || *v < 0 {
				v = in.Points[a].SpeedMS
			}
			if v != nil && *v > deviceSpeedMovingMS {
				total += in.Points[b].Time.Sub(in.Points[a].Time).Seconds()
			}
		})
	}
	return total
}

// movingOutsideStops sums the counted intervals minus their overlap with
// the stop windows.
func movingOutsideStops(in Input, stops []TimeRange) float64 {
	stops = mergeRanges(stops)
	total := 0.0
	for _, seg := range usablePoints(in) {
		countedIntervals(in, seg, func(a, b int) {
			ta, tb := in.Points[a].Time, in.Points[b].Time
			total += tb.Sub(ta).Seconds() - overlap(stops, ta, tb).Seconds()
		})
	}
	return total
}

// overlap returns the time of [a, b] covered by the sorted, disjoint
// ranges rs.
func overlap(rs []TimeRange, a, b time.Time) time.Duration {
	// First range that ends after a.
	k := sort.Search(len(rs), func(k int) bool { return rs[k].End.After(a) })
	var d time.Duration
	for ; k < len(rs) && rs[k].Start.Before(b); k++ {
		lo, hi := rs[k].Start, rs[k].End
		if lo.Before(a) {
			lo = a
		}
		if hi.After(b) {
			hi = b
		}
		d += hi.Sub(lo)
	}
	return d
}
