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
	// LooseGainM and LooseLossM are the upper edge of the elevation band:
	// the unsmoothed stored altitude (one mean value per timestamp) counted
	// with the looseDeadbandM deadband, summed over the same runs. They are
	// the loosest count of this altitude that still treats every change as
	// terrain and not as noise.
	LooseGainM, LooseLossM float64
	// MaxRiseM and MaxDropM are lower bounds for any gain and loss: per run
	// (additionally split at lift segments, whose samples are left out) the
	// largest rise and drop of the smoothed altitude, summed over the runs.
	MaxRiseM, MaxDropM float64
	// GainBoundM and LossBoundM are the bounds of the elevation hard rules:
	// what no counting convention, weather drift or pressure transient can
	// explain (provableRiseDrop), summed over the same runs as MaxRiseM.
	GainBoundM, LossBoundM float64
	// SpanM is the robust altitude range of the samples: the
	// altitudeSpanHighQ quantile minus the altitudeSpanLowQ quantile. The
	// same terrain recorded at the same time gives about the same span,
	// whatever the counting convention (see sameTerrain).
	SpanM   float64
	Quality AltitudeQuality
}

// altSample is one usable sample with an altitude.
type altSample struct {
	idx  int
	t    time.Time
	alt  float64
	rawM float64 // raw haversine cumulative distance, continuous across runs
	// hasPos, lat and lng: the sample's own position, when valid.
	hasPos   bool
	lat, lng float64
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
			s := altSample{idx: i, t: p.Time, alt: *p.AltitudeM, rawM: raw}
			if validPosition(p) {
				s.hasPos, s.lat, s.lng = true, *p.Lat, *p.Lng
			}
			cur = append(cur, s)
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
	res.SpanM = quantileSpan(alts, altitudeSpanLowQ, altitudeSpanHighQ)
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
		lg, ll := elevfilter.HysteresisGainLoss(perTimestampMean(r), looseDeadbandM)
		res.LooseGainM += lg
		res.LooseLossM += ll
	}

	for _, r := range splitAtLifts(in, runs) {
		if len(r) < 2 {
			continue
		}
		ra, rd := runSeries(r)
		smoothed := elevfilter.SmoothElevation(ra, rd)
		rise, drop := MaxRiseDrop(smoothed)
		res.MaxRiseM += rise
		res.MaxDropM += drop
		gb, lb := provableRiseDrop(r, smoothed)
		res.GainBoundM += gb
		res.LossBoundM += lb
	}

	steps, conflicts := 0, 0
	for _, r := range runs {
		steps += altitudeSteps(r)
		conflicts += altitudeConflicts(r)
	}
	ambiguous := float64(conflicts) >= altitudeConflictShare*float64(len(all))
	trend, drift, _ := startDrift(all)
	res.Quality = altitudeQuality(source, steps, drift, ambiguous, altitudeCoverageLow(in, all), windowMismatch(in))
	res.Quality.StartDriftM = trend
	return res
}

// ElevationCumulative returns the running gain and loss of DeriveElevation
// per point, aligned to in.Points: the same runs and the same filter per
// run, summed in the same order, so the largest values equal GainM and
// LossM of DeriveElevation exactly. A point without an altitude sample
// (no altitude, paused, outside the window) carries the value of the
// previous point in in.Points (0 before the first sample). ok is false
// when DeriveElevation is unavailable (fewer than two altitude samples).
// altitudeIsDEM does not change gain or loss (it only sets the quality).
func ElevationCumulative(in Input) (gainM, lossM []float64, ok bool) {
	runs := altitudeRuns(in)
	samples := 0
	for _, r := range runs {
		samples += len(r)
	}
	if samples < 2 {
		return nil, nil, false
	}
	gainM, lossM = make([]float64, len(in.Points)), make([]float64, len(in.Points))
	set := make([]bool, len(in.Points))
	var offG, offL float64
	for _, r := range runs {
		if len(r) < 2 {
			for _, s := range r {
				gainM[s.idx], lossM[s.idx], set[s.idx] = offG, offL, true
			}
			continue
		}
		ra, rd := runSeries(r)
		avg := 0.0
		if dt := r[len(r)-1].t.Sub(r[0].t).Seconds(); dt > 0 {
			avg = (rd[len(rd)-1] - rd[0]) / dt
		}
		g, l := elevfilter.FilterElevationGainLossCumulative(ra, rd, avg)
		for k, s := range r {
			gainM[s.idx], lossM[s.idx], set[s.idx] = offG+g[k], offL+l[k], true
		}
		// DeriveElevation adds the run totals: res.GainM += g.
		offG += g[len(g)-1]
		offL += l[len(l)-1]
	}
	for i := range gainM {
		if !set[i] && i > 0 {
			gainM[i], lossM[i] = gainM[i-1], lossM[i-1]
		}
	}
	return gainM, lossM, true
}

func runSeries(r []altSample) (alts, dists []float64) {
	alts = make([]float64, len(r))
	dists = make([]float64, len(r))
	for k, s := range r {
		alts[k], dists[k] = s.alt, s.rawM
	}
	return alts, dists
}

// perTimestampMean returns the altitudes of a run with the samples that
// share a timestamp replaced by one sample carrying their mean.
func perTimestampMean(r []altSample) []float64 {
	out := make([]float64, 0, len(r))
	for i := 0; i < len(r); {
		j, sum := i, 0.0
		for ; j < len(r) && r[j].t.Equal(r[i].t); j++ {
			sum += r[j].alt
		}
		out = append(out, sum/float64(j-i))
		i = j
	}
	return out
}

// altitudeConflicts counts the samples of a run that share their timestamp
// with another sample whose altitude is more than altitudeConflictMinM away
// at the same place: both positions within altitudeConflictMaxSepM of each
// other, or both samples without a position.
func altitudeConflicts(r []altSample) int {
	n := 0
	for i := 0; i < len(r); {
		j := i + 1
		for j < len(r) && r[j].t.Equal(r[i].t) {
			j++
		}
		for k := i; j-i > 1 && k < j; k++ {
			for m := i; m < j; m++ {
				if m != k && altitudeConflict(&r[k], &r[m]) {
					n++
					break
				}
			}
		}
		i = j
	}
	return n
}

// altitudeConflict reports whether two samples under one timestamp carry
// different altitudes for the same place.
func altitudeConflict(a, b *altSample) bool {
	if math.Abs(a.alt-b.alt) <= altitudeConflictMinM || a.hasPos != b.hasPos {
		return false
	}
	return !a.hasPos || geo.DistanceHaversine(a.lat, a.lng, b.lat, b.lng) <= altitudeConflictMaxSepM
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

// provableRiseDrop returns the parts of a run's rise and drop that no
// counting convention, weather drift or pressure transient explains.
// smoothed is the run's altitude after the distance smoothing.
//
//   - Transients: the smoothed altitude is averaged over
//     elevTransientWindow (centred, by time).
//   - Drift: the rise is the largest a(j) − a(i) − elevDriftMPerH × (t(j) −
//     t(i)) over i < j, the largest climb beyond what weather drift adds
//     over its duration (the drop likewise). This is MaxRiseDrop of the
//     averaged altitude minus (plus) the drift line.
//   - Counting: elevMarginM is taken off, floored at zero. A device that
//     counts with a deadband can miss up to that much of every climb, so
//     the margin applies per run, not once to the sum of the runs.
func provableRiseDrop(r []altSample, smoothed []float64) (rise, drop float64) {
	avg := timeAverage(r, smoothed, elevTransientWindow)
	perS := elevDriftMPerH / 3600
	up := make([]float64, len(avg))
	down := make([]float64, len(avg))
	for k, a := range avg {
		dt := r[k].t.Sub(r[0].t).Seconds()
		up[k] = a - perS*dt
		down[k] = a + perS*dt
	}
	rise, _ = MaxRiseDrop(up)
	_, drop = MaxRiseDrop(down)
	return max(0, rise-elevMarginM), max(0, drop-elevMarginM)
}

// timeAverage returns, per sample of the run, the mean of vals over the
// samples within window/2 of it (the run's times are non-decreasing).
func timeAverage(r []altSample, vals []float64, window time.Duration) []float64 {
	half := window / 2
	out := make([]float64, len(vals))
	lo, hi, sum := 0, 0, 0.0
	for k := range r {
		for hi < len(r) && r[hi].t.Sub(r[k].t) <= half {
			sum += vals[hi]
			hi++
		}
		for r[k].t.Sub(r[lo].t) > half {
			sum -= vals[lo]
			lo++
		}
		out[k] = sum / float64(hi-lo)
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

// altitudeCoverageLow reports whether the altitude samples cover the active
// window worse than a good GPS recording must (windowCoverage): less than
// goodMinCoverage of it, or a gap longer than goodMaxGap. Totals counted
// over the whole recording can then differ from the recording's altitude
// by whatever happened in the uncovered time.
func altitudeCoverageLow(in Input, all []altSample) bool {
	times := make([]time.Time, len(all))
	for i, s := range all {
		times[i] = s.t
	}
	slices.SortFunc(times, time.Time.Compare)
	c := windowCoverage(in, times)
	return c.Coverage < goodMinCoverage || c.LargestGap > goodMaxGap
}

// altitudeQuality rates the altitude: barometric or DEM altitude starts at
// good, GPS-only or flat altitude at fair, an undetectable source at poor.
// A detected step and a detected start drift each lower the tier by one;
// altitude that covers the window poorly (coverageLow) is at best fair.
// Interleaved altitude series (ambiguous) make the tier poor outright: the
// altitude is then no reference for any elevation rule. So does a window
// that leaves much of the recording outside (windowMismatch): the altitude
// inside it does not describe the recording.
func altitudeQuality(source string, steps int, drift, ambiguous, coverageLow, windowMismatch bool) AltitudeQuality {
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
	if coverageLow {
		level = max(level, 1)
		q.Reasons = append(q.Reasons, ReasonAltitudeCoverageLow)
	}
	if ambiguous {
		level = 2
		q.Reasons = append(q.Reasons, ReasonAltitudeAmbiguous)
	}
	if windowMismatch {
		level = 2
		q.Reasons = append(q.Reasons, ReasonWindowMismatch)
	}
	q.Tier = [...]Tier{TierGood, TierFair, TierPoor}[min(level, 2)]
	return q
}

// quantileSpan returns the q-high quantile minus the q-low quantile of vs
// (nearest rank on a sorted copy); 0 for fewer than two values.
func quantileSpan(vs []float64, low, high float64) float64 {
	if len(vs) < 2 {
		return 0
	}
	s := slices.Clone(vs)
	slices.Sort(s)
	at := func(q float64) float64 { return s[int(math.Round(q*float64(len(s)-1)))] }
	return at(high) - at(low)
}
