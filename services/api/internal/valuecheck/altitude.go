package valuecheck

import (
	"math"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/elevfilter"
	"github.com/skadia-app/skadia/services/api/internal/geo"
)

// AltitudeSourceDEM marks stored altitude that was rewritten from the
// elevation model. The other source values are those of
// elevfilter.DetectElevationSource.
const AltitudeSourceDEM = "dem"

// AltitudeQuality is the quality of the stored altitude and the figures it
// is derived from.
type AltitudeQuality struct {
	Quality
	// Source is AltitudeSourceDEM or the result of
	// elevfilter.DetectElevationSource.
	Source string `json:"source"`
	// Steps is the number of altitude steps not matched by movement.
	Steps int `json:"steps"`
	// StartDriftM is the altitude trend over the first startDriftWindow;
	// 0 when the recording is too short for the test.
	StartDriftM float64 `json:"start_drift_m"`
}

// ElevationResult is the elevation derived from the stored altitude.
type ElevationResult struct {
	// Available is false when fewer than two samples carry an altitude.
	Available bool
	// GainM and LossM come from elevfilter.FilterElevationGainLoss over the
	// stored altitude with raw haversine cumulative distances, summed over
	// the runs between timer pauses and backward time jumps.
	GainM, LossM float64
	// MaxRiseM and MaxDropM are lower bounds for any gain and loss: per run
	// (additionally split at lift segments, whose samples are left out) the
	// largest rise and drop of the smoothed altitude, summed over the runs.
	MaxRiseM, MaxDropM float64
	Quality            AltitudeQuality
}

// altSample is one usable sample with an altitude.
type altSample struct {
	idx  int
	t    time.Time
	alt  float64
	rawM float64 // raw haversine cumulative distance, continuous across runs
}

// altitudeRuns returns the usable samples with an altitude, split into runs
// at timer pauses and backward time jumps. The raw distance advances by the
// haversine distance between consecutive usable samples with a position
// inside a run; it never advances across a run boundary.
func altitudeRuns(in Input) [][]altSample {
	var runs [][]altSample
	raw := 0.0
	for _, seg := range usablePoints(in) {
		var cur []altSample
		lastPos := -1 // index of the last sample with a position
		var lastT time.Time
		started := false
		for _, i := range seg {
			p := &in.Points[i]
			if started && in.pauseBetween(lastT, p.Time) {
				if len(cur) > 0 {
					runs = append(runs, cur)
				}
				cur, lastPos = nil, -1
			}
			started, lastT = true, p.Time
			if validPosition(p) {
				if lastPos >= 0 {
					q := &in.Points[lastPos]
					raw += geo.DistanceHaversine(*q.Lat, *q.Lng, *p.Lat, *p.Lng)
				}
				lastPos = i
			}
			if p.AltitudeM == nil || math.IsNaN(*p.AltitudeM) {
				continue
			}
			cur = append(cur, altSample{idx: i, t: p.Time, alt: *p.AltitudeM, rawM: raw})
		}
		if len(cur) > 0 {
			runs = append(runs, cur)
		}
	}
	return runs
}

// DeriveElevation derives the elevation candidate and the altitude quality
// from the stored altitude. altitudeIsDEM marks altitude rewritten from the
// elevation model.
func DeriveElevation(in Input, altitudeIsDEM bool) ElevationResult {
	runs := altitudeRuns(in)
	var all []altSample
	for _, r := range runs {
		all = append(all, r...)
	}
	if len(all) < 2 {
		return ElevationResult{}
	}
	res := ElevationResult{Available: true}

	alts := make([]float64, len(all))
	dists := make([]float64, len(all))
	for k, s := range all {
		alts[k], dists[k] = s.alt, s.rawM
	}
	source := elevfilter.DetectElevationSource(alts, dists)
	if altitudeIsDEM {
		source = AltitudeSourceDEM
	}

	for _, r := range runs {
		if len(r) < 2 {
			continue
		}
		ra, rd := runSeries(r)
		avg := 0.0
		if dt := r[len(r)-1].t.Sub(r[0].t).Seconds(); dt > 0 {
			avg = (rd[len(rd)-1] - rd[0]) / dt
		}
		g, l := elevfilter.FilterElevationGainLoss(ra, rd, avg)
		res.GainM += g
		res.LossM += l
	}

	for _, r := range splitAtLifts(in, runs) {
		if len(r) < 2 {
			continue
		}
		ra, rd := runSeries(r)
		rise, drop := MaxRiseDrop(elevfilter.SmoothElevation(ra, rd))
		res.MaxRiseM += rise
		res.MaxDropM += drop
	}

	steps := 0
	for _, r := range runs {
		steps += altitudeSteps(r)
	}
	trend, drift, _ := startDrift(all)
	res.Quality = altitudeQuality(source, steps, drift)
	res.Quality.StartDriftM = trend
	return res
}

func runSeries(r []altSample) (alts, dists []float64) {
	alts = make([]float64, len(r))
	dists = make([]float64, len(r))
	for k, s := range r {
		alts[k], dists[k] = s.alt, s.rawM
	}
	return alts, dists
}

// splitAtLifts drops the samples strictly inside a lift segment and splits
// the runs where a lift lies between two samples.
func splitAtLifts(in Input, runs [][]altSample) [][]altSample {
	if len(in.Lifts) == 0 {
		return runs
	}
	overlaps := func(a, b time.Time) bool {
		for _, l := range in.Lifts {
			if l.Start.Before(b) && l.End.After(a) {
				return true
			}
		}
		return false
	}
	var out [][]altSample
	for _, r := range runs {
		var cur []altSample
		for _, s := range r {
			if strictlyInside(in.Lifts, s.t) {
				continue
			}
			if n := len(cur); n > 0 && overlaps(cur[n-1].t, s.t) {
				out = append(out, cur)
				cur = nil
			}
			cur = append(cur, s)
		}
		if len(cur) > 0 {
			out = append(out, cur)
		}
	}
	return out
}

// MaxRiseDrop returns the largest rise (max over i<j of alts[j] − alts[i])
// and the largest drop (max over i<j of alts[i] − alts[j]) in one pass.
// Both are 0 for fewer than two values.
func MaxRiseDrop(alts []float64) (rise, drop float64) {
	if len(alts) < 2 {
		return 0, 0
	}
	lo, hi := alts[0], alts[0]
	for _, a := range alts[1:] {
		rise = max(rise, a-lo)
		drop = max(drop, hi-a)
		lo, hi = min(lo, a), max(hi, a)
	}
	return rise, drop
}

// altitudeSteps counts the samples whose altitude differs by more than
// altitudeStepMinM from an earlier sample at most altitudeStepWindow before
// it, while the raw horizontal distance between them is smaller than the
// altitude change (an implied grade above 100 %). Samples within
// altitudeStepWindow after a counted step belong to that step.
func altitudeSteps(r []altSample) int {
	steps := 0
	var last time.Time // sample at which the last step was counted
	for k := 1; k < len(r); k++ {
		if steps > 0 && r[k].t.Sub(last) <= altitudeStepWindow {
			continue // the same step seen from a later sample
		}
		for j := k - 1; j >= 0 && r[k].t.Sub(r[j].t) <= altitudeStepWindow; j-- {
			dAlt := math.Abs(r[k].alt - r[j].alt)
			if dAlt > altitudeStepMinM && r[k].rawM-r[j].rawM < dAlt {
				steps++
				last = r[k].t
				break
			}
		}
	}
	return steps
}

// startDrift returns the altitude trend over the first startDriftWindow,
// whether it counts as drift, and whether the test applies (the start
// stretch and at least one later block are long enough). The later blocks
// are consecutive startDriftWindow stretches; drift needs a start trend of
// at least startDriftMinM and more than startDriftFactor times the median
// absolute trend of the later blocks.
//
// The blocks are measured from the earliest sample: a backward time jump
// starts a run before the first stored sample, and a time gap of years
// (a stray timestamp) must not allocate a block per window, so only
// non-empty blocks are kept.
func startDrift(all []altSample) (trend float64, drift, ok bool) {
	t0 := all[0].t
	for _, s := range all {
		if s.t.Before(t0) {
			t0 = s.t
		}
	}
	blocks := map[int][]altSample{}
	for _, s := range all {
		b := int(s.t.Sub(t0) / startDriftWindow)
		blocks[b] = append(blocks[b], s)
	}
	trend, ok = blockTrend(blocks[0])
	if !ok {
		return 0, false, false
	}
	var rest []float64
	for b, bl := range blocks {
		if b == 0 {
			continue
		}
		if tr, ok := blockTrend(bl); ok {
			rest = append(rest, math.Abs(tr))
		}
	}
	if len(rest) == 0 {
		return 0, false, false
	}
	slices.Sort(rest)
	ref := max(rest[len(rest)/2], startDriftRestFloorM)
	drift = math.Abs(trend) >= startDriftMinM && math.Abs(trend) > startDriftFactor*ref
	return trend, drift, true
}

// blockTrend is the least-squares altitude slope of the samples times
// startDriftWindow; ok is false when they span less than startDriftMinBlock.
func blockTrend(ss []altSample) (trend float64, ok bool) {
	if len(ss) < 2 || ss[len(ss)-1].t.Sub(ss[0].t) < startDriftMinBlock {
		return 0, false
	}
	t0 := ss[0].t
	var st, sa, stt, sta float64
	for _, s := range ss {
		x := s.t.Sub(t0).Seconds()
		st += x
		sa += s.alt
		stt += x * x
		sta += x * s.alt
	}
	n := float64(len(ss))
	den := n*stt - st*st
	if den == 0 {
		return 0, false
	}
	slope := (n*sta - st*sa) / den
	return slope * startDriftWindow.Seconds(), true
}

// altitudeQuality rates the altitude: barometric or DEM altitude starts at
// good, GPS-only or flat altitude at fair, an undetectable source at poor.
// A detected step and a detected start drift each lower the tier by one.
func altitudeQuality(source string, steps int, drift bool) AltitudeQuality {
	q := AltitudeQuality{Source: source, Steps: steps}
	level := 0 // 0 good, 1 fair, 2 poor
	switch source {
	case AltitudeSourceDEM, "barometric", "likely_barometric":
	case "gps_only":
		level = 1
		q.Reasons = append(q.Reasons, ReasonAltitudeGPSOnly)
	case "flat":
		level = 1
		q.Reasons = append(q.Reasons, ReasonAltitudeSourceUnknown)
	default:
		level = 2
		q.Reasons = append(q.Reasons, ReasonAltitudeSourceUnknown)
	}
	if steps > 0 {
		level++
		q.Reasons = append(q.Reasons, ReasonAltitudeSteps)
	}
	if drift {
		level++
		q.Reasons = append(q.Reasons, ReasonAltitudeStartDrift)
	}
	q.Tier = [...]Tier{TierGood, TierFair, TierPoor}[min(level, 2)]
	return q
}
