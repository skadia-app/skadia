package valuecheck

import (
	"math"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/elevfilter"
)

// usablePoints returns, per normalised segment, the indices that are not
// strictly inside a timer pause.
func usablePoints(in Input) [][]int {
	segs := normalise(in)
	for s, seg := range segs {
		segs[s] = slices.DeleteFunc(seg, func(i int) bool { return in.paused(in.Points[i].Time) })
	}
	return segs
}

// PointSpeeds derives per-point speed in m/s from a cumulative distance
// aligned to in.Points (cleaned GPS, device or scaled; see
// ScaleCumulative).
//
// The window mirrors activityutil.SmoothSpeed: up to window points on each
// side, stopping at a step with Δt < 0 or Δt >= 5 min, and widened while
// all its points share one timestamp; it additionally
// stops at a timer pause and a backward time jump. The speed is the change
// of cumulative distance across the window divided by its duration, so it
// smooths without a separate median pass. Points inside a stop window get
// 0. Points outside the activity window, paused, duplicate, or without any
// neighbour get nil. window <= 0 selects
// activityutil.DefaultSpeedSmoothingWindow.
func PointSpeeds(in Input, cumM []float64, stops []TimeRange, window int) []*float64 {
	if window <= 0 {
		window = activityutil.DefaultSpeedSmoothingWindow
	}
	out := make([]*float64, len(in.Points))
	// Consecutive points of a segment may share a timestamp (sub-second
	// records at whole-second resolution); they stay in the window, and the
	// speed is taken over the window's whole time span.
	contiguous := func(a, b int) bool {
		ta, tb := in.Points[a].Time, in.Points[b].Time
		dt := tb.Sub(ta)
		return dt >= 0 && dt < gapThreshold && !in.pauseBetween(ta, tb)
	}
	for _, seg := range usablePoints(in) {
		for k, i := range seg {
			if inAny(stops, in.Points[i].Time) {
				out[i] = new(0.0)
				continue
			}
			lo, hi := k, k
			for lo > 0 && k-lo < window && contiguous(seg[lo-1], seg[lo]) {
				lo--
			}
			for hi < len(seg)-1 && hi-k < window && contiguous(seg[hi], seg[hi+1]) {
				hi++
			}
			span := func() float64 { return in.Points[seg[hi]].Time.Sub(in.Points[seg[lo]].Time).Seconds() }
			// A window whose points all share one timestamp is widened
			// until it spans time.
			for span() <= 0 {
				grew := false
				if hi < len(seg)-1 && contiguous(seg[hi], seg[hi+1]) {
					hi++
					grew = true
				}
				if span() <= 0 && lo > 0 && contiguous(seg[lo-1], seg[lo]) {
					lo--
					grew = true
				}
				if !grew {
					break
				}
			}
			dt := span()
			if dt <= 0 {
				continue
			}
			a, b := seg[lo], seg[hi]
			out[i] = new(max(0, cumM[b]-cumM[a]) / dt)
		}
	}
	return out
}

// inAny reports whether t lies inside one of the (closed) ranges.
func inAny(rs []TimeRange, t time.Time) bool {
	for _, r := range rs {
		if !t.Before(r.Start) && !t.After(r.End) {
			return true
		}
	}
	return false
}

// PointGrades derives per-point grade in percent from the stored altitude
// and an effective cumulative distance aligned to in.Points.
//
// Altitude is smoothed with elevfilter.SmoothElevation per segment. The
// grade at a point is Δ smoothed altitude / Δ distance across the narrowest
// window centred on it that spans at least gradeMinWindowM (shifted inwards
// at the segment ends), clamped to ±gradeClampPct. A decreasing input
// distance (counter reset) is treated as flat. Points without altitude,
// outside the window, paused, or in a segment shorter than gradeMinWindowM
// get nil; a NaN altitude counts as none, like in DeriveElevation.
func PointGrades(in Input, cumM []float64) []*float64 {
	out := make([]*float64, len(in.Points))
	for _, seg := range usablePoints(in) {
		var idx []int
		var alts, dists []float64
		run := 0.0
		for _, i := range seg {
			p := &in.Points[i]
			if p.AltitudeM == nil || math.IsNaN(*p.AltitudeM) {
				continue
			}
			run = max(run, cumM[i])
			idx = append(idx, i)
			alts = append(alts, *p.AltitudeM)
			dists = append(dists, run)
		}
		n := len(idx)
		if n < 2 || dists[n-1]-dists[0] < gradeMinWindowM {
			continue
		}
		smoothed := elevfilter.SmoothElevation(alts, dists)
		half := gradeMinWindowM / 2
		lo, hi := 0, 0
		for k := range n {
			// lo: last point at or before d−half; hi: first at or after d+half.
			for lo < k && dists[lo+1] <= dists[k]-half {
				lo++
			}
			hi = max(hi, k)
			for hi < n-1 && dists[hi] < dists[k]+half {
				hi++
			}
			a, b := lo, hi
			if dists[b]-dists[a] < gradeMinWindowM {
				// Segment end: widen towards the other side.
				for a > 0 && dists[b]-dists[a] < gradeMinWindowM {
					a--
				}
				for b < n-1 && dists[b]-dists[a] < gradeMinWindowM {
					b++
				}
			}
			g := (smoothed[b] - smoothed[a]) / (dists[b] - dists[a]) * 100
			out[idx[k]] = new(max(-gradeClampPct, min(gradeClampPct, g)))
		}
	}
	return out
}
