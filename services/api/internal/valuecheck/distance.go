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
	// contribution are 0.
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
	// BridgedM is the part of TotalM that straight lines across gaps
	// longer than gapThreshold contribute (step 5): distance that was not
	// recorded but assumed.
	BridgedM float64
	// LiftM is the cleaned distance inside the lift segments (Input.Lifts):
	// per lift, the cumulative distance at its end minus at its start, with
	// the cumulative distance linear in time between consecutive accepted
	// fixes. A step that crosses a lift edge, including a straight line
	// across a fix gap, counts with the share of its time inside the lift.
	LiftM float64
	// LiftBridgedM is the part of LiftM that straight lines across fix
	// gaps contribute.
	LiftBridgedM float64
	// LowerBoundLiftM is the part of LowerBoundM inside the lift segments:
	// each simplified segment counts with the lift share of the cleaned
	// distance it spans. Gaps add nothing to the lower bound, so a lift
	// without fixes adds nothing here either.
	LowerBoundLiftM float64
	// LooseM is TotalM without the stop gate: every step between
	// consecutive accepted fixes counts, inside stops too, plus the same
	// straight lines across gaps. It is the upper edge of the distance band
	// (a device may count the slow movement at a stop that the gate
	// removes).
	LooseM float64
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
	idx      int       // index into Input.Points
	t        time.Time // sample time; see spreadTimes
	lat, lng float64
	radius   float64 // noise radius (excursion tolerance)
	x, y     float64 // local planar metres within the piece (see planarise)
	alt      float64 // stored altitude; valid when hasAlt
	hasAlt   bool
	gate     float64 // displacement gate inside a stop (stopGate)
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

// speed is the implied speed between two fixes (0 for equal times, which
// spreadTimes rules out within a segment).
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

// MotionOptions selects the evidence of the stationarity classification.
type MotionOptions struct {
	// Vertical adds the altitude test: a stretch whose barometric altitude
	// changes by stopVerticalM or more within stopWindow is movement even
	// when the horizontal displacement is small. Set it only for barometric
	// altitude (see MotionOptionsFor); GPS altitude is too noisy, and DEM
	// altitude follows horizontal jitter on slopes.
	Vertical bool
}

// MotionOptionsFor returns the motion options that match the altitude
// derived by DeriveElevation for the same input.
func MotionOptionsFor(er ElevationResult) MotionOptions {
	return MotionOptions{Vertical: er.Available && verticalEvidence(er.Quality.Source)}
}

// verticalEvidence reports whether altitude of this source tells movement
// from standing still.
func verticalEvidence(source string) bool {
	return source == "barometric" || source == "likely_barometric"
}

// CleanGPSDistance computes the cleaned GPS distance:
//
//  1. spike rejection relative to the local median speed, plus excursion
//     rejection for short runs that leave and return;
//  2. endpoint outlier rejection at the start and end of every piece;
//  3. stop gating: stretches classified as stopped (see stopWindows)
//     contribute zero;
//  4. outside stop windows, every step between consecutive accepted fixes
//     counts;
//  5. gaps longer than gapThreshold contribute their straight-line distance.
//
// Nothing is counted across a backward time jump or a timer pause.
func CleanGPSDistance(in Input, opt MotionOptions) DistanceResult {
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
		pc.stops = stopWindows(pc.fixes, pc.rejected, opt.Vertical)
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
	res.TotalM, res.BridgedM, res.LooseM = accumulate(pieces, res.CumulativeM, set)
	cur := 0.0
	for i := range n {
		if set[i] {
			cur = res.CumulativeM[i]
		}
		res.CumulativeM[i] = cur
	}
	var liftCum []float64
	if len(in.Lifts) > 0 {
		liftCum = make([]float64, n)
		res.LiftM, res.LiftBridgedM = accumulateLifts(pieces, res.CumulativeM, in.Lifts, liftCum)
	}
	res.LowerBoundM, res.LowerBoundLiftM = lowerBound(pieces, res.CumulativeM, liftCum, in.Lifts)
	return res
}

// buildPieces collects the usable fixes in stored order and splits them
// into pieces.
func buildPieces(in Input) []piece {
	var pieces []piece
	for _, seg := range normalise(in) {
		ts := spreadTimes(in, seg)
		var cur piece // join defaults to joinNone at a segment start
		for k, idx := range seg {
			p := &in.Points[idx]
			if in.paused(p.Time) || !validPosition(p) {
				continue
			}
			f := fix{idx: idx, t: ts[k], lat: *p.Lat, lng: *p.Lng, radius: noiseRadius(p), gate: stopGate(p)}
			if p.AltitudeM != nil {
				f.alt, f.hasAlt = *p.AltitudeM, true
			}
			if len(cur.fixes) > 0 {
				prev := cur.fixes[len(cur.fixes)-1]
				switch {
				case in.pauseBetween(in.Points[prev.idx].Time, p.Time):
					pieces = append(pieces, cur)
					cur = piece{join: joinNone}
				case f.t.Sub(prev.t) > gapThreshold:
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

// spreadTimes returns the sample times of a normalised segment for the
// speed-based filters. Points sharing a stored timestamp are records of a
// recording faster than the timestamp resolution; they are spread evenly
// in stored order over the time up to the next distinct timestamp, at most
// timestampResolution: the k-th of n records at t gets
// t + k/n × min(timestampResolution, next − t). Without this, implied
// speeds between such records would be zero or infinite. All other times
// are the stored ones.
func spreadTimes(in Input, seg []int) []time.Time {
	ts := make([]time.Time, len(seg))
	for a := 0; a < len(seg); {
		t := in.Points[seg[a]].Time
		b := a + 1
		for b < len(seg) && in.Points[seg[b]].Time.Equal(t) {
			b++
		}
		span := timestampResolution
		if b < len(seg) {
			span = min(span, in.Points[seg[b]].Time.Sub(t))
		}
		n := b - a
		for k := range n {
			ts[a+k] = t.Add(span * time.Duration(k) / time.Duration(n))
		}
		a = b
	}
	return ts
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

// stopWindows returns the stops of a piece: stretches in which the person
// stays at one place.
//
// A stop starts at a fix when every accepted fix of the following
// stopWindow stays within stopDisplacement of it and, with vertical set,
// the altitude trend of those fixes (altitudeTrend) stays below
// stopVerticalM. Its centre is the mean position of those fixes. The stop
// lasts while the following fixes stay within stopDisplacement of that
// fixed centre and, with vertical set, the altitude trend over the last
// stopWindow stays below stopVerticalM; it ends at the last fix inside.
// Because the centre does not move with the person, slow walking leaves
// the circle and does not chain into one long stop. The trend, unlike the
// altitude range, is not moved by single noisy samples or by streams that
// interleave two altitude series. Fixes without altitude do not take part
// in the vertical test.
//
// This is the one stationarity classification of the package: the cleaned
// distance counts only gated displacement inside a stop (see accumulate),
// and the recording moving time is the counted time outside the stops.
func stopWindows(fs []fix, rejected []bool, vertical bool) []TimeRange {
	live := make([]int, 0, len(fs))
	for k := range fs {
		if !rejected[k] {
			live = append(live, k)
		}
	}
	var out []TimeRange
	j := 0
	for i := 0; i < len(live); i++ {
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
		if !still || vertical && math.Abs(altitudeTrend(fs, live[i:j+1])) >= stopVerticalM {
			continue
		}
		var centre fix
		for _, k := range live[i : j+1] {
			centre.x += fs[k].x
			centre.y += fs[k].y
		}
		n := float64(j + 1 - i)
		centre.x, centre.y = centre.x/n, centre.y/n
		end := j
		lo := i // first fix of the trailing stopWindow
		for end+1 < len(live) {
			next := &fs[live[end+1]]
			if !centre.near(*next, stopDisplacement) {
				break
			}
			if vertical {
				for fs[live[lo]].t.Before(next.t.Add(-stopWindow)) {
					lo++
				}
				if math.Abs(altitudeTrend(fs, live[lo:end+2])) >= stopVerticalM {
					break
				}
			}
			end++
		}
		out = append(out, TimeRange{Start: fs[live[i]].t, End: fs[live[end]].t})
		// The next stop can start at the first fix outside this one.
		i = end
	}
	return out
}

// altitudeTrend is the least-squares altitude slope of the fixes ks
// (indices into fs) times their time span: the altitude change the window
// shows as a trend. Fixes without altitude are left out; fewer than two
// give 0.
func altitudeTrend(fs []fix, ks []int) float64 {
	var n, st, sa, stt, sta float64
	var t0 time.Time
	for _, k := range ks {
		f := &fs[k]
		if !f.hasAlt {
			continue
		}
		if n == 0 {
			t0 = f.t
		}
		x := f.t.Sub(t0).Seconds()
		n++
		st += x
		sa += f.alt
		stt += x * x
		sta += x * f.alt
	}
	if n < 2 {
		return 0
	}
	den := n*stt - st*st
	if den <= 0 {
		return 0
	}
	slope := (n*sta - st*sa) / den
	return slope * fs[ks[len(ks)-1]].t.Sub(fs[ks[0]].t).Seconds()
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

// accumulate counts the distance of the accepted fixes (step 4) and bridges
// gaps (step 5). It writes the cumulative distance at every accepted fix
// into cum (marking set) and returns the total.
//
// Outside stops every step between consecutive accepted fixes counts in
// full: no hysteresis is applied there, which would cut the corners of
// slow, winding movement. Inside a stop the anchor (the last counted fix)
// advances only when a fix lies at least its stop gate away (stopGate):
// a receiver standing still scatters within about its reported accuracy,
// while walking around at the stop moves further. The first step out of a
// stop counts the straight line from the anchor, so the net displacement
// across a stop is kept. The first fix of a piece that follows a gap is
// joined to the anchor by a straight line; those lines are also returned
// as bridged. loose is the total without the stop gate (DistanceResult.
// LooseM).
func accumulate(pieces []piece, cum []float64, set []bool) (total, bridged, loose float64) {
	var anchor, prev *fix
	for _, pc := range pieces {
		if pc.join == joinNone {
			anchor = nil
		}
		prev = nil
		for k := range pc.fixes {
			if pc.rejected[k] {
				continue
			}
			f := &pc.fixes[k]
			switch {
			case prev != nil:
				loose += prev.dist(*f)
			case anchor != nil: // first fix of a piece joined across a gap
				loose += anchor.dist(*f)
			}
			switch {
			case anchor == nil:
				anchor = f
			case prev != nil && gated(pc.stops, prev.t, f.t):
				if d := anchor.dist(*f); d >= f.gate {
					total += d
					anchor = f
				}
			default:
				d := anchor.dist(*f)
				total += d
				if prev == nil { // first fix of a piece joined across a gap
					bridged += d
				}
				anchor = f
			}
			cum[f.idx] = total
			set[f.idx] = true
			prev = f
		}
	}
	return total, bridged, loose
}

// accumulateLifts walks the same steps as accumulate, between consecutive
// accepted fixes, and counts each step's cleaned distance (from cum) with
// the share of its time that lies inside a lift segment (timeShare). The
// straight line across a fix gap is such a step, so a lift without a fix
// inside still gets the part of the bridge that falls into its time; that
// part is also returned as bridged. It writes the lift distance
// accumulated up to every accepted fix into liftCum and returns the total.
func accumulateLifts(pieces []piece, cum []float64, lifts []TimeRange, liftCum []float64) (total, bridged float64) {
	var prev *fix
	for _, pc := range pieces {
		if pc.join == joinNone {
			prev = nil // nothing is counted across the join
		}
		first := true
		for k := range pc.fixes {
			if pc.rejected[k] {
				continue
			}
			f := &pc.fixes[k]
			if prev != nil {
				d := (cum[f.idx] - cum[prev.idx]) * timeShare(lifts, prev.t, f.t)
				total += d
				if first { // the straight line across a gap
					bridged += d
				}
			}
			liftCum[f.idx] = total
			prev = f
			first = false
		}
	}
	return total, bridged
}

// timeShare returns the share of the interval [a, b] that lies inside rs.
// An empty interval counts in full when a lies strictly inside a range.
func timeShare(rs []TimeRange, a, b time.Time) float64 {
	if !b.After(a) {
		if strictlyInside(rs, a) {
			return 1
		}
		return 0
	}
	var in time.Duration
	for _, r := range rs {
		lo, hi := maxTime(a, r.Start), minTime(b, r.End)
		if hi.After(lo) {
			in += hi.Sub(lo)
		}
	}
	return min(1, float64(in)/float64(b.Sub(a)))
}

// lowerBound sums, per piece, the length of the accepted track simplified at
// lowerBoundSimplifyM. Stop windows collapse to their first fix. Pieces are
// never joined, so gaps, pauses and time jumps add nothing.
//
// With liftCum (see accumulateLifts) it also returns the part of the bound
// inside the lifts: each simplified segment counts with the lift share of
// the cleaned distance between its end fixes, or, when that distance is
// zero, with the lift share of its time.
func lowerBound(pieces []piece, cum, liftCum []float64, lifts []TimeRange) (total, lift float64) {
	for _, pc := range pieces {
		var ls orb.LineString
		var vs []*fix // fix of every vertex of ls
		var prev *fix
		for k := range pc.fixes {
			if pc.rejected[k] {
				continue
			}
			f := &pc.fixes[k]
			if prev == nil || !gated(pc.stops, prev.t, f.t) {
				ls = append(ls, orb.Point{f.lng, f.lat})
				vs = append(vs, f)
			}
			prev = f
		}
		if len(ls) < 2 {
			continue
		}
		// The simplifier works in place; ls is kept to find the fix of
		// every kept vertex (they are a subsequence of ls).
		simple := geo.SimplifyDouglasPeucker(slices.Clone(ls), lowerBoundSimplifyM)
		total += geo.Length(simple)
		if liftCum == nil {
			continue
		}
		j := 0
		var a *fix
		for _, v := range simple {
			for ls[j] != v {
				j++
			}
			b := vs[j]
			j++
			if a != nil {
				share := timeShare(lifts, a.t, b.t)
				if c := cum[b.idx] - cum[a.idx]; c > 0 {
					share = (liftCum[b.idx] - liftCum[a.idx]) / c
				}
				lift += a.dist(*b) * share
			}
			a = b
		}
	}
	return total, min(lift, total)
}
