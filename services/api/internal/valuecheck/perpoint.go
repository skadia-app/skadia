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
// The filter is activityutil.SmoothSpeed's: a point-to-point speed, then a
// centred median over up to window steps on each side. Points sharing one
// timestamp (sub-second records at whole-second resolution) form one step:
// its speed is the change of cumulative distance since the previous
// timestamp divided by the time between them (the first timestamp of a run
// uses the next one), and every point of it gets the same value. A step
// across Δt >= 5 min, a timer pause or a backward time jump has no speed,
// and the median window stops there. Before the median, an isolated peak
// (a step faster than the spike threshold of the median of its neighbours)
// counts with that neighbour median (rejectSpeedPeaks), so the maximum
// speed does not sit on a few noisy fixes. The median removes a single position
// jump that the cleaned distance still counts as one long step; a mean over
// the window would spread it over every point of the window. Points inside
// a stop window get 0. Points outside the activity window, paused, or
// without any neighbour get nil. window <= 0 selects
// activityutil.DefaultSpeedSmoothingWindow. The speed is linear in the
// scale of cumM, so a scaled distance scales every speed.
func PointSpeeds(in Input, cumM []float64, stops []TimeRange, window int) []*float64 {
	out := make([]*float64, len(in.Points))
	vals := make([]float64, len(in.Points)) // one backing array, not one allocation per point
	eachPointSpeed(in, cumM, stops, window, func(i int, v float64) {
		vals[i] = v
		out[i] = &vals[i]
	})
	return out
}

// maxPointSpeed returns the maximum of PointSpeeds without building the
// per-point slice; nil when no point has a speed.
func maxPointSpeed(in Input, cumM []float64, stops []TimeRange, window int) *float64 {
	best, ok := 0.0, false
	eachPointSpeed(in, cumM, stops, window, func(_ int, v float64) {
		if !ok || v > best {
			best, ok = v, true
		}
	})
	if !ok {
		return nil
	}
	return &best
}

// eachPointSpeed calls emit with the speed of every point that has one
// (see PointSpeeds), in segment order.
func eachPointSpeed(in Input, cumM []float64, stops []TimeRange, window int, emit func(i int, v float64)) {
	if window <= 0 {
		window = activityutil.DefaultSpeedSmoothingWindow
	}
	groups := make([]speedStep, 0, len(in.Points)) // reused per segment
	buf := make([]float64, 0, 2*window+1)
	for _, seg := range usablePoints(in) {
		// Steps: runs of consecutive points with one timestamp.
		groups = groups[:0]
		for k := 0; k < len(seg); {
			e := k + 1
			for e < len(seg) && in.Points[seg[e]].Time.Equal(in.Points[seg[k]].Time) {
				e++
			}
			groups = append(groups, speedStep{from: k, to: e, t: in.Points[seg[k]].Time, cumM: cumM[seg[e-1]]})
			k = e
		}
		// linked(g): steps g-1 and g are contiguous.
		for g := 1; g < len(groups); g++ {
			a, b := groups[g-1].t, groups[g].t
			dt := b.Sub(a)
			groups[g].linked = dt > 0 && dt < gapThreshold && !in.pauseBetween(a, b)
		}
		linked := func(g int) bool { return groups[g].linked }
		rate := func(a, b int) float64 {
			return max(0, groups[b].cumM-groups[a].cumM) / groups[b].t.Sub(groups[a].t).Seconds()
		}
		for g := range groups {
			switch {
			case g > 0 && linked(g):
				groups[g].v, groups[g].ok = rate(g-1, g), true
			case g+1 < len(groups) && linked(g+1):
				groups[g].v, groups[g].ok = rate(g, g+1), true
			}
		}
		rejectSpeedPeaks(groups, &buf)
		for g := range groups {
			v, ok := 0.0, false
			if groups[g].ok {
				buf = append(buf[:0], groups[g].v)
				for j := 1; j <= window && g-j >= 0 && linked(g-j+1); j++ {
					if groups[g-j].ok {
						buf = append(buf, groups[g-j].v)
					}
				}
				for j := 1; j <= window && g+j < len(groups) && linked(g+j); j++ {
					if groups[g+j].ok {
						buf = append(buf, groups[g+j].v)
					}
				}
				v, ok = activityutil.Median(buf), true
			}
			for _, i := range seg[groups[g].from:groups[g].to] {
				switch {
				case inAny(stops, in.Points[i].Time):
					emit(i, 0)
				case ok:
					emit(i, v)
				}
			}
		}
	}
}

// rejectSpeedPeaks replaces the point-to-point speed of every isolated peak
// in groups by the median of its neighbours: a step whose speed exceeds
// spikeThreshold of the median of the speeds of up to peakNeighbourSteps
// contiguous steps on each side (itself excluded; at least
// peakMinNeighbours of them). The medians are taken over the original
// speeds, so the order of the steps does not matter.
//
// The centred median of eachPointSpeed removes one peak in its window, but
// not a peak that enters the window twice (the first timestamp of a run
// carries the speed of the next step) or a second noisy step close by.
// Distances are not touched: the step keeps its share of the cumulative
// distance, only its speed counts as the surrounding speed.
func rejectSpeedPeaks(groups []speedStep, buf *[]float64) {
	for g := range groups {
		groups[g].peak = false
		if !groups[g].ok {
			continue
		}
		nb := (*buf)[:0]
		for j := 1; j <= peakNeighbourSteps && g-j >= 0 && groups[g-j+1].linked; j++ {
			if groups[g-j].ok {
				nb = append(nb, groups[g-j].v)
			}
		}
		for j := 1; j <= peakNeighbourSteps && g+j < len(groups) && groups[g+j].linked; j++ {
			if groups[g+j].ok {
				nb = append(nb, groups[g+j].v)
			}
		}
		*buf = nb
		if len(nb) < peakMinNeighbours {
			continue
		}
		ref := activityutil.Median(nb)
		if groups[g].v > spikeThreshold(ref) {
			groups[g].peak, groups[g].ref = true, ref
		}
	}
	for g := range groups {
		if groups[g].peak {
			groups[g].v = groups[g].ref
		}
	}
}

// speedStep is one timestamp of a segment for PointSpeeds: the points
// seg[from:to], their time, the cumulative distance at the last of them,
// the point-to-point speed (ok false: none), and whether the step before
// it is contiguous (linked). peak marks an isolated peak whose speed
// counts as ref, the median of its neighbours (rejectSpeedPeaks).
type speedStep struct {
	from, to   int
	t          time.Time
	cumM       float64
	v, ref     float64
	ok, linked bool
	peak       bool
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
	vals := make([]float64, len(in.Points)) // one backing array, not one allocation per point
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
			i := idx[k]
			vals[i] = max(-gradeClampPct, min(gradeClampPct, g))
			out[i] = &vals[i]
		}
	}
	return out
}
