package valuecheck

import (
	"math"
	"slices"
	"time"

	"github.com/paulmach/orb"

	"github.com/skadia-app/skadia/services/api/internal/geo"
)

// DistanceResult is the cleaned GPS distance of one activity.
type DistanceResult struct {
	// TotalM is the cleaned GPS distance in metres.
	TotalM float64
	// CumulativeM is aligned to Input.Points and non-decreasing. Points that
	// do not contribute (outside the window, paused, without position,
	// rejected, duplicate) carry the previous value; points before the first
	// contribution are 0. Accepted fixes inside the hysteresis radius are
	// interpolated in time (see accumulate).
	CumulativeM []float64
	// Accepted is aligned to Input.Points: true for fixes that survived the
	// outlier steps and therefore carry a cleaned position.
	Accepted []bool
	// RejectedShare is the share of usable fixes (in window, not paused,
	// with position, not duplicate) rejected as outliers.
	RejectedShare float64
	// StopWindows are the stop-gated windows; distance inside them is zero
	// and per-point speed is 0.
	StopWindows []TimeRange
	// LowerBoundM is the summed length of the 50 m simplified track
	// (rules only, never applied as a value).
	LowerBoundM float64
	// FixCount is the number of usable fixes the result was derived from.
	FixCount int
}

// joinKind says how a piece connects to the piece before it.
type joinKind uint8

const (
	// joinNone: nothing is counted between the pieces (start of the track,
	// backward time jump, timer pause).
	joinNone joinKind = iota
	// joinStraight: the pieces are separated by a gap longer than
	// gapThreshold and are bridged by a straight line.
	joinStraight
)

// fix is one usable GPS sample.
type fix struct {
	idx      int // index into Input.Points
	t        time.Time
	lat, lng float64
	radius   float64 // hysteresis noise radius
	x, y     float64 // local planar metres within the piece (see planarise)
}

func (f fix) dist(g fix) float64 { return geo.DistanceHaversine(f.lat, f.lng, g.lat, g.lng) }

// near reports whether g lies within r metres of f, using the local
// planar coordinates. Only used for short-range tests where the planar error
// is negligible.
func (f fix) near(g fix, r float64) bool {
	dx, dy := g.x-f.x, g.y-f.y
	return dx*dx+dy*dy < r*r
}

// planarise fills the local planar coordinates of a piece: an
// equirectangular projection around the piece's first fix.
func planarise(fs []fix) {
	if len(fs) == 0 {
		return
	}
	lat0, lng0 := fs[0].lat, fs[0].lng
	kx := geo.MetersPerDegreeLat * math.Cos(lat0*math.Pi/180)
	for i := range fs {
		fs[i].x = (fs[i].lng - lng0) * kx
		fs[i].y = (fs[i].lat - lat0) * geo.MetersPerDegreeLat
	}
}

func (f fix) speed(g fix) float64 {
	dt := g.t.Sub(f.t).Seconds()
	if dt < 0 {
		dt = -dt
	}
	if dt == 0 {
		return 0
	}
	return f.dist(g) / dt
}

// piece is a run of fixes that the outlier filters may treat as one
// continuous recording: no backward time jump, no timer pause and no gap
// longer than gapThreshold inside it.
type piece struct {
	join     joinKind
	fixes    []fix
	rejected []bool
	stops    []TimeRange
}

// CleanGPSDistance computes the cleaned GPS distance:
//
//  1. spike rejection relative to the local median speed, plus excursion
//     rejection for short runs that leave and return;
//  2. endpoint outlier rejection at the start and end of every piece;
//  3. stop gating: windows where displacement over stopWindow stays below
//     stopDisplacement contribute zero;
//  4. distance hysteresis from the last counted point with the point's
//     noise radius;
//  5. gaps longer than gapThreshold contribute their straight-line distance.
//
// Nothing is counted across a backward time jump or a timer pause.
func CleanGPSDistance(in Input) DistanceResult {
	n := len(in.Points)
	res := DistanceResult{
		CumulativeM: make([]float64, n),
		Accepted:    make([]bool, n),
	}
	pieces := buildPieces(in)

	rejected := 0
	for i := range pieces {
		pc := &pieces[i]
		pc.rejected = make([]bool, len(pc.fixes))
		planarise(pc.fixes)
		med := localMedianSpeeds(pc.fixes)
		rejectSpikes(pc.fixes, med, pc.rejected)
		rejectExcursions(pc.fixes, med, pc.rejected)
		rejectEndpoints(pc.fixes, pc.rejected)
		pc.stops = stopWindows(pc.fixes, pc.rejected)
		res.StopWindows = append(res.StopWindows, pc.stops...)
		res.FixCount += len(pc.fixes)
		for k, f := range pc.fixes {
			if pc.rejected[k] {
				rejected++
			} else {
				res.Accepted[f.idx] = true
			}
		}
	}
	if res.FixCount > 0 {
		res.RejectedShare = float64(rejected) / float64(res.FixCount)
	}

	set := make([]bool, n)
	res.TotalM = accumulate(pieces, res.CumulativeM, set)
	cur := 0.0
	for i := range n {
		if set[i] {
			cur = res.CumulativeM[i]
		}
		res.CumulativeM[i] = cur
	}
	res.LowerBoundM = lowerBound(pieces)
	return res
}

// buildPieces collects the usable fixes in stored order and splits them
// into pieces.
func buildPieces(in Input) []piece {
	var pieces []piece
	for _, seg := range normalise(in) {
		var cur piece // join defaults to joinNone at a segment start
		for _, idx := range seg {
			p := &in.Points[idx]
			if in.paused(p.Time) || !validPosition(p) {
				continue
			}
			f := fix{idx: idx, t: p.Time, lat: *p.Lat, lng: *p.Lng, radius: noiseRadius(p)}
			if len(cur.fixes) > 0 {
				prev := cur.fixes[len(cur.fixes)-1].t
				switch {
				case in.pauseBetween(prev, f.t):
					pieces = append(pieces, cur)
					cur = piece{join: joinNone}
				case f.t.Sub(prev) > gapThreshold:
					pieces = append(pieces, cur)
					cur = piece{join: joinStraight}
				}
			}
			cur.fixes = append(cur.fixes, f)
		}
		if len(cur.fixes) > 0 {
			pieces = append(pieces, cur)
		}
	}
	return pieces
}

// localMedianSpeeds returns, per fix, the median implied speed of the steps
// that overlap [t − spikeMedianWindow, t + spikeMedianWindow]. Overlap (not
// containment) keeps the adjacent steps in the window for sparse
// recordings. The window slides forward only, so it is kept as a sorted
// slice with single inserts and removals.
func localMedianSpeeds(fs []fix) []float64 {
	n := len(fs)
	med := make([]float64, n)
	if n < 2 {
		return med
	}
	steps := make([]float64, n-1)
	for k := range n - 1 {
		steps[k] = fs[k].speed(fs[k+1])
	}
	win := make([]float64, 0, 128) // sorted steps[lo:hi]
	lo, hi := 0, 0
	for i := range n {
		from := fs[i].t.Add(-spikeMedianWindow)
		to := fs[i].t.Add(spikeMedianWindow)
		for hi < n-1 && !fs[hi].t.After(to) {
			pos, _ := slices.BinarySearch(win, steps[hi])
			win = slices.Insert(win, pos, steps[hi])
			hi++
		}
		for lo < hi && fs[lo+1].t.Before(from) {
			pos, _ := slices.BinarySearch(win, steps[lo])
			win = slices.Delete(win, pos, pos+1)
			lo++
		}
		med[i] = sortedMedian(win)
	}
	return med
}

func sortedMedian(vals []float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	m := len(vals) / 2
	if len(vals)%2 == 1 {
		return vals[m]
	}
	return (vals[m-1] + vals[m]) / 2
}

// median returns the median of vals, sorting vals in place.
func median(vals []float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	slices.Sort(vals)
	return sortedMedian(vals)
}

func spikeThreshold(med float64) float64 {
	return max(spikeMedianFactor*med, med+spikeMedianOffsetMS)
}

// rejectSpikes marks single-point spikes: the implied speed to both
// neighbours exceeds the spike threshold of the local median.
func rejectSpikes(fs []fix, med []float64, rejected []bool) {
	for i := 1; i < len(fs)-1; i++ {
		thr := spikeThreshold(med[i])
		if fs[i-1].speed(fs[i]) > thr && fs[i].speed(fs[i+1]) > thr {
			rejected[i] = true
		}
	}
}

// rejectExcursions marks runs of up to excursionMaxPoints fixes that leave
// the track and return to it.
//
// A run leaves the track and returns "to within the noise
// radius". Read literally that only applies to a stationary receiver; for a
// moving one the anchor has moved on by the time the run returns. The
// tolerance is therefore the noise radius plus the distance the local median
// speed covers in the elapsed time: r + median × Δt. For a stationary track
// (median ≈ 0) this is exactly the noise radius. A run starts when the first
// point after the anchor lies beyond that tolerance, and ends at the first
// later point back within it. Uniform motion can never satisfy both, so a
// track at steady speed is never touched.
func rejectExcursions(fs []fix, med []float64, rejected []bool) {
	live := make([]int, 0, len(fs))
	for k := range fs {
		if !rejected[k] {
			live = append(live, k)
		}
	}
	tol := func(a, b int) float64 {
		return fs[a].radius + med[a]*fs[b].t.Sub(fs[a].t).Seconds()
	}
	for a := 0; a < len(live)-2; a++ {
		anchor := live[a]
		if fs[anchor].dist(fs[live[a+1]]) <= tol(anchor, live[a+1]) {
			continue
		}
		last := min(a+1+excursionMaxPoints, len(live)-1)
		for j := a + 2; j <= last; j++ {
			if fs[anchor].dist(fs[live[j]]) <= tol(anchor, live[j]) {
				for _, k := range live[a+1 : j] {
					rejected[k] = true
				}
				a = j - 1 // the loop increment makes live[j] the next anchor
				break
			}
		}
	}
}

// rejectEndpoints tests the first and last endpointTestPoints accepted
// fixes of a piece against the endpointTestPoints accepted fixes next to
// them. A tested fix is rejected when its implied speed to at least
// endpointMinVotes reference fixes exceeds the spike threshold of the
// reference fixes' median step speed. Pieces with fewer than
// 2 × endpointTestPoints accepted fixes are not tested.
func rejectEndpoints(fs []fix, rejected []bool) {
	live := make([]int, 0, len(fs))
	for k := range fs {
		if !rejected[k] {
			live = append(live, k)
		}
	}
	const m = endpointTestPoints
	if len(live) < 2*m {
		return
	}
	test := func(tested, ref []int) {
		steps := make([]float64, 0, m-1)
		for k := 1; k < len(ref); k++ {
			steps = append(steps, fs[ref[k-1]].speed(fs[ref[k]]))
		}
		thr := spikeThreshold(median(steps))
		for _, p := range tested {
			votes := 0
			for _, q := range ref {
				if fs[p].speed(fs[q]) > thr {
					votes++
				}
			}
			if votes >= endpointMinVotes {
				rejected[p] = true
			}
		}
	}
	n := len(live)
	test(live[:m], live[m:2*m])
	test(live[n-m:], live[n-2*m:n-m])
}

// stopWindows returns the merged windows in which the accepted fixes stay
// within stopDisplacement of the window's first fix for at least
// stopWindow.
func stopWindows(fs []fix, rejected []bool) []TimeRange {
	live := make([]int, 0, len(fs))
	for k := range fs {
		if !rejected[k] {
			live = append(live, k)
		}
	}
	var out []TimeRange
	j := 0
	for i := range live {
		j = max(j, i+1)
		for j < len(live) && fs[live[j]].t.Sub(fs[live[i]].t) < stopWindow {
			j++
		}
		if j >= len(live) {
			break
		}
		still := true
		for k := i + 1; k <= j; k++ {
			if !fs[live[i]].near(fs[live[k]], stopDisplacement) {
				still = false
				break
			}
		}
		if !still {
			continue
		}
		w := TimeRange{Start: fs[live[i]].t, End: fs[live[j]].t}
		if len(out) > 0 && !w.Start.After(out[len(out)-1].End) {
			out[len(out)-1].End = w.End
		} else {
			out = append(out, w)
		}
	}
	return out
}

// gated reports whether the step a→b lies inside a single stop window.
// stops must be sorted and non-overlapping (as stopWindows returns them).
func gated(stops []TimeRange, a, b time.Time) bool {
	// First window starting after a; the candidate is the one before it.
	i, _ := slices.BinarySearchFunc(stops, a, func(w TimeRange, t time.Time) int {
		if w.Start.After(t) {
			return 1
		}
		return -1
	})
	return i > 0 && !b.After(stops[i-1].End)
}

// accumulate runs the hysteresis (step 4) and gap bridging (step 5) over the
// accepted fixes. It writes the cumulative distance at every accepted fix
// into cum (marking set) and returns the total.
//
// Accepted fixes that stay inside the noise radius of the anchor do not add
// distance themselves; when the anchor next moves, they receive a value
// interpolated in time along that step, so the cumulative distance has no
// staircase. Inside stop windows the value is carried flat. At the end of a
// piece the step from the anchor to the last accepted fix is counted even
// when it is shorter than the noise radius, so a following gap is bridged
// from the last fix and per-point speed does not drop at piece ends.
func accumulate(pieces []piece, cum []float64, set []bool) float64 {
	total := 0.0
	var anchor *fix
	var pending []*fix
	mark := func(f *fix, v float64) {
		cum[f.idx] = v
		set[f.idx] = true
	}
	flush := func() {
		for _, p := range pending {
			mark(p, total)
		}
		pending = pending[:0]
	}
	// advance counts the step anchor→f, interpolating the pending fixes.
	advance := func(f *fix, d float64) {
		span := f.t.Sub(anchor.t).Seconds()
		for _, p := range pending {
			mark(p, total+d*p.t.Sub(anchor.t).Seconds()/span)
		}
		pending = pending[:0]
		total += d
		anchor = f
		mark(f, total)
	}
	for _, pc := range pieces {
		if pc.join == joinNone {
			anchor = nil
		}
		bridge := pc.join == joinStraight
		var prev *fix
		for k := range pc.fixes {
			if pc.rejected[k] {
				continue
			}
			f := &pc.fixes[k]
			switch {
			case anchor == nil:
				anchor = f
				mark(f, total)
			case bridge:
				total += anchor.dist(*f)
				anchor = f
				mark(f, total)
			case prev != nil && gated(pc.stops, prev.t, f.t):
				// Inside a stop window: no distance, the anchor stays.
				flush()
				mark(f, total)
			default:
				if d := anchor.dist(*f); d >= f.radius {
					advance(f, d)
				} else {
					pending = append(pending, f)
				}
			}
			bridge = false
			prev = f
		}
		if n := len(pending); n > 0 {
			last := pending[n-1]
			pending = pending[:n-1]
			advance(last, anchor.dist(*last))
		}
	}
	return total
}

// lowerBound sums, per piece, the length of the accepted track simplified at
// lowerBoundSimplifyM. Stop windows collapse to their first fix. Pieces are
// never joined, so gaps, pauses and time jumps add nothing.
func lowerBound(pieces []piece) float64 {
	total := 0.0
	for _, pc := range pieces {
		var ls orb.LineString
		var prev *fix
		for k := range pc.fixes {
			if pc.rejected[k] {
				continue
			}
			f := &pc.fixes[k]
			if prev == nil || !gated(pc.stops, prev.t, f.t) {
				ls = append(ls, orb.Point{f.lng, f.lat})
			}
			prev = f
		}
		if len(ls) >= 2 {
			total += geo.Length(geo.SimplifyDouglasPeucker(ls, lowerBoundSimplifyM))
		}
	}
	return total
}
