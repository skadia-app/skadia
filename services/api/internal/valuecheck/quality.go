package valuecheck

import (
	"slices"
	"time"
)

// Tier is the quality of a candidate value.
type Tier string

// Quality tiers.
const (
	TierGood Tier = "good"
	TierFair Tier = "fair"
	TierPoor Tier = "poor"
)

// Reason explains a quality tier (or carries an informational note).
type Reason string

// GPS reason codes, in the order they are reported.
const (
	// ReasonNoGPS: no usable fix inside the activity window.
	ReasonNoGPS Reason = "no_gps"
	// ReasonGPSCoverageLow: less than 90 % of the window has a fix nearby.
	ReasonGPSCoverageLow Reason = "gps_coverage_low"
	// ReasonLargeGaps: a gap without fixes longer than 10 min.
	ReasonLargeGaps Reason = "large_gaps"
	// ReasonGPSRejectedHigh: 2 % or more of the fixes were rejected as
	// outliers.
	ReasonGPSRejectedHigh Reason = "gps_rejected_high"
	// ReasonGPSBridged: the straight lines across fix gaps exceed the soft
	// distance margin of the cleaned GPS distance (bridgesWithinMargin).
	// Set on the gps distance candidate only, which is then at best fair.
	ReasonGPSBridged Reason = "gps_bridged"
	// ReasonGPSMissesMovement: the device counted movement the GPS
	// derivation leaves out, inside timer pauses or GPS stops
	// (gpsMissesMovement); the tier is poor.
	ReasonGPSMissesMovement Reason = "gps_misses_movement"
	// ReasonStationaryHeavy: half or more of the window is stop-gated.
	// Informational; it does not lower the tier.
	ReasonStationaryHeavy Reason = "stationary_heavy"
)

// Altitude reason codes.
const (
	// ReasonAltitudeGPSOnly: the altitude has the noise signature of GPS
	// altitude; the quality is at best fair.
	ReasonAltitudeGPSOnly Reason = "altitude_gps_only"
	// ReasonAltitudeSourceUnknown: the altitude source cannot be told apart
	// (flat terrain or too few moving samples).
	ReasonAltitudeSourceUnknown Reason = "altitude_source_unknown"
	// ReasonAltitudeSteps: an altitude step not matched by movement.
	ReasonAltitudeSteps Reason = "altitude_steps"
	// ReasonAltitudeStartDrift: the altitude drifts during the first
	// minutes compared with the rest of the recording.
	ReasonAltitudeStartDrift Reason = "altitude_start_drift"
	// ReasonAltitudeAmbiguous: two altitude series are stored under the
	// same timestamps, so the stored altitude has no defined gain.
	ReasonAltitudeAmbiguous Reason = "altitude_ambiguous"
	// ReasonAltitudeCoverageLow: the altitude samples cover less than 90 %
	// of the active window, or leave a gap longer than 10 min (the
	// thresholds of the GPS quality); the quality is at best fair.
	ReasonAltitudeCoverageLow Reason = "altitude_coverage_low"
	// ReasonAltitudeGroupConflict: every counting recording-group sibling
	// counts an elevation band apart from this recording's by the soft
	// elevation margin (altitudeGroupConflict); the quality is at best fair.
	ReasonAltitudeGroupConflict Reason = "altitude_group_conflict"
)

// Window reason code, set on the GPS recording, the altitude and every
// candidate derived from them.
const (
	// ReasonWindowMismatch: more than siblingDiffShare of the usable samples
	// of the stored stream lie outside the activity window
	// (windowMismatch). Every candidate is derived inside the window, so
	// none of them describes the recording; the tier is poor.
	ReasonWindowMismatch Reason = "window_mismatch"
)

// Moving-time reason codes.
const (
	// ReasonMovingDeviceSpeed: moving time derived from the device speed
	// (no usable GPS); the device value under test is its own reference,
	// so the quality is at best fair.
	ReasonMovingDeviceSpeed Reason = "moving_time_device_speed"
)

// Quality is a tier plus the reasons behind it.
type Quality struct {
	Tier    Tier     `json:"tier"`
	Reasons []Reason `json:"reasons,omitempty"`
}

// GPSQuality is the quality of the GPS recording and the figures it is
// derived from.
type GPSQuality struct {
	Quality
	// Coverage is the share of the activity window (minus timer pauses)
	// that lies within coverageFixRadius of a usable fix.
	Coverage float64
	// LargestGap is the longest stretch between usable fixes (window
	// boundaries included), not counting paused time.
	LargestGap time.Duration
	// RejectedShare is DistanceResult.RejectedShare.
	RejectedShare float64
	// StationaryShare is the share of the window inside stop windows.
	StationaryShare float64
	// MeanAccuracyM is the mean reported accuracy of the usable fixes that
	// carry one; nil when none does.
	MeanAccuracyM *float64
}

// AssessGPS rates the GPS recording:
//
//   - good: coverage ≥ 90 %, no gap > 10 min, rejected share < 2 %;
//   - poor: no usable fix, coverage < 50 %, rejected share ≥ 10 %, a
//     window that leaves much of the recording outside (windowMismatch), or
//     GPS that misses movement the device counted (gpsMissesMovement);
//   - fair: everything else.
//
// d must be CleanGPSDistance(in). The own check and the sibling summary
// both rate the GPS here, so a sibling is never better than its own check.
func AssessGPS(in Input, d DistanceResult) GPSQuality {
	var times []time.Time
	accSum, accN := 0.0, 0
	for _, seg := range usablePoints(in) {
		for _, i := range seg {
			p := &in.Points[i]
			if !validPosition(p) {
				continue
			}
			times = append(times, p.Time)
			if p.GpsAccuracyM != nil && *p.GpsAccuracyM > 0 {
				accSum += float64(*p.GpsAccuracyM)
				accN++
			}
		}
	}
	slices.SortFunc(times, time.Time.Compare)

	q := GPSQuality{RejectedShare: d.RejectedShare}
	if accN > 0 {
		q.MeanAccuracyM = new(accSum / float64(accN))
	}
	mismatch := windowMismatch(in)
	if len(times) == 0 {
		q.Quality = Quality{Tier: TierPoor, Reasons: []Reason{ReasonNoGPS}}
		if mismatch {
			q.Reasons = append(q.Reasons, ReasonWindowMismatch)
		}
		return q
	}

	wc := windowCoverage(in, times)
	q.Coverage, q.LargestGap = wc.Coverage, wc.LargestGap
	if wc.ActiveDur > 0 {
		q.StationaryShare = float64(totalDuration(d.StopWindows)) / float64(wc.ActiveDur)
	}
	// A window of zero length covers no recording time: coverage stays 0,
	// so the activity is rated poor and is not checked (no usable GPS).

	var reasons []Reason
	if q.Coverage < goodMinCoverage {
		reasons = append(reasons, ReasonGPSCoverageLow)
	}
	if q.LargestGap > goodMaxGap {
		reasons = append(reasons, ReasonLargeGaps)
	}
	if q.RejectedShare >= goodMaxRejectedRate {
		reasons = append(reasons, ReasonGPSRejectedHigh)
	}
	if mismatch {
		reasons = append(reasons, ReasonWindowMismatch)
	}
	switch {
	case q.Coverage < poorMinCoverage || q.RejectedShare >= poorMaxRejectedRate || mismatch:
		q.Tier = TierPoor
	case len(reasons) > 0:
		q.Tier = TierFair
	default:
		q.Tier = TierGood
	}
	if q.Tier != TierPoor && gpsMissesMovement(in, d) {
		q.Tier = TierPoor
		reasons = append(reasons, ReasonGPSMissesMovement)
	}
	if q.StationaryShare >= stationaryHeavyShare {
		reasons = append(reasons, ReasonStationaryHeavy)
	}
	q.Reasons = reasons
	return q
}

// coverageOfWindow is the coverage of the active window by a set of
// sample times (windowCoverage).
type coverageOfWindow struct {
	// Coverage is the share of the active window (activity window minus
	// timer pauses) that lies within coverageFixRadius of a sample.
	Coverage float64
	// LargestGap is the longest stretch between samples (window boundaries
	// included), not counting paused time.
	LargestGap time.Duration
	// ActiveDur is the length of the active window.
	ActiveDur time.Duration
}

// windowCoverage measures how well the sorted, non-empty sample times
// cover the active window. An open side of the activity window takes the
// first or last point inside it, else the first or last sample time.
func windowCoverage(in Input, times []time.Time) coverageOfWindow {
	var c coverageOfWindow
	start, end := in.Start, in.End
	if start.IsZero() || end.IsZero() {
		lo, hi, ok := windowBounds(in)
		if !ok {
			lo, hi = times[0], times[len(times)-1]
		}
		if start.IsZero() {
			start = lo
		}
		if end.IsZero() {
			end = hi
		}
	}
	pauses := mergeRanges(clipRanges(in.Paused, start, end))
	active := subtractRanges(TimeRange{Start: start, End: end}, pauses)
	c.ActiveDur = totalDuration(active)

	cover := make([]TimeRange, len(times))
	for i, t := range times {
		cover[i] = TimeRange{Start: t.Add(-coverageFixRadius), End: t.Add(coverageFixRadius)}
	}
	if c.ActiveDur > 0 {
		c.Coverage = float64(intersectDuration(active, mergeRanges(cover))) / float64(c.ActiveDur)
	}
	bounds := append(append([]time.Time{start}, times...), end)
	for k := 1; k < len(bounds); k++ {
		a, b := bounds[k-1], bounds[k]
		if !b.After(a) {
			continue
		}
		gap := b.Sub(a) - intersectDuration([]TimeRange{{Start: a, End: b}}, pauses)
		c.LargestGap = max(c.LargestGap, gap)
	}
	return c
}

// windowMismatch reports whether the activity window leaves more than
// siblingDiffShare of the usable samples of the stored stream outside
// (usable: exact duplicates dropped, not strictly inside a timer pause).
//
// Every candidate is derived inside the window, and its coverage is
// measured there too. A window that excludes much of the recording (an end
// a few seconds after the start of a recording of hours) yields candidates
// that describe the window, not the recording the file totals come from;
// such a candidate must not replace a file value. The tolerance is the one
// SameSpan allows between two windows that cover the same time: a window
// and the recording it delimits must agree as closely as two recordings of
// the same activity. A window set by a trim or split (WindowEdited) leaves
// samples out on purpose.
func windowMismatch(in Input) bool {
	if in.WindowEdited || (in.Start.IsZero() && in.End.IsZero()) {
		return false
	}
	count := func(in Input) int {
		n := 0
		for _, seg := range usablePoints(in) {
			n += len(seg)
		}
		return n
	}
	inside := count(in)
	whole := in
	whole.Start, whole.End = time.Time{}, time.Time{}
	total := count(whole)
	return total > 0 && float64(total-inside) > siblingDiffShare*float64(total)
}

// windowBounds returns the first and last timestamps of the points inside
// the activity window.
func windowBounds(in Input) (lo, hi time.Time, ok bool) {
	for i := range in.Points {
		p := &in.Points[i]
		if !in.inWindow(p.Time) {
			continue
		}
		if !ok || p.Time.Before(lo) {
			lo = p.Time
		}
		if !ok || p.Time.After(hi) {
			hi = p.Time
		}
		ok = true
	}
	return lo, hi, ok
}

func clipRanges(rs []TimeRange, start, end time.Time) []TimeRange {
	var out []TimeRange
	for _, r := range rs {
		s, e := maxTime(r.Start, start), minTime(r.End, end)
		if e.After(s) {
			out = append(out, TimeRange{Start: s, End: e})
		}
	}
	return out
}

// mergeRanges sorts the ranges and merges overlapping ones.
func mergeRanges(rs []TimeRange) []TimeRange {
	rs = slices.Clone(rs)
	slices.SortFunc(rs, func(a, b TimeRange) int { return a.Start.Compare(b.Start) })
	var out []TimeRange
	for _, r := range rs {
		if n := len(out); n > 0 && !r.Start.After(out[n-1].End) {
			out[n-1].End = maxTime(out[n-1].End, r.End)
			continue
		}
		out = append(out, r)
	}
	return out
}

// subtractRanges returns w minus the sorted, disjoint ranges rs.
func subtractRanges(w TimeRange, rs []TimeRange) []TimeRange {
	var out []TimeRange
	cur := w.Start
	for _, r := range rs {
		if r.Start.After(cur) {
			out = append(out, TimeRange{Start: cur, End: minTime(r.Start, w.End)})
		}
		cur = maxTime(cur, r.End)
	}
	if w.End.After(cur) {
		out = append(out, TimeRange{Start: cur, End: w.End})
	}
	return out
}

// intersectDuration is the total overlap of two sorted, disjoint range lists.
func intersectDuration(a, b []TimeRange) time.Duration {
	var total time.Duration
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		s, e := maxTime(a[i].Start, b[j].Start), minTime(a[i].End, b[j].End)
		if e.After(s) {
			total += e.Sub(s)
		}
		if a[i].End.Before(b[j].End) {
			i++
		} else {
			j++
		}
	}
	return total
}

func totalDuration(rs []TimeRange) time.Duration {
	var total time.Duration
	for _, r := range rs {
		total += r.End.Sub(r.Start)
	}
	return total
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}
