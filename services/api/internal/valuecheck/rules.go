package valuecheck

import (
	"math"
	"time"
)

// Verdict is the outcome of the check for one metric.
type Verdict string

// Verdicts.
const (
	// VerdictImpossible: a hard rule fires and the replacement candidate is
	// good and, where the metric needs one, backed by a second source
	// (MetricResult.Uncorroborated). Eligible for automatic correction.
	VerdictImpossible Verdict = "impossible"
	// VerdictImpossibleUnverified: a hard rule fires but the replacement
	// is not good, has no second source, or the metric is hint-only. Hint.
	VerdictImpossibleUnverified Verdict = "impossible_unverified"
	// VerdictNotable: a soft rule fires. Hint.
	VerdictNotable Verdict = "notable"
	// VerdictPlausible: nothing to show.
	VerdictPlausible Verdict = "plausible"
	// VerdictUnknown: the metric is not eligible or has no file value.
	VerdictUnknown Verdict = "unknown"
)

// RuleCode identifies a rule; it doubles as the reason code of a verdict.
type RuleCode string

// Hard rules.
const (
	RuleDistLowerBound       RuleCode = "dist_lower_bound"
	RuleDistFrozen           RuleCode = "dist_frozen"
	RuleElevGain             RuleCode = "elev_gain"
	RuleElevLoss             RuleCode = "elev_loss"
	RuleMovingExceedsElapsed RuleCode = "moving_exceeds_elapsed"
	RuleMovingBelowRecording RuleCode = "moving_below_recording"
)

// Soft rules.
const (
	RuleDistDiffers       RuleCode = "dist_differs"
	RuleDistGroupEvidence RuleCode = "dist_group_evidence"
	RuleElevGainDiffers   RuleCode = "elev_gain_differs"
	RuleElevLossDiffers   RuleCode = "elev_loss_differs"
	RuleElevGroupEvidence RuleCode = "elev_group_evidence"
	RuleMovingDiffers     RuleCode = "moving_differs"
)

// Reason parameter keys (the values the notice text needs).
const (
	ParamFileValue      = "file_value"
	ParamCandidateValue = "candidate_value"
	ParamLowerBound     = "lower_bound_m"
	ParamFrozenPoints   = "frozen_points"
	ParamFrozenDistance = "frozen_distance_m"
	ParamMaxRise        = "max_rise_m"
	ParamMaxDrop        = "max_drop_m"
	// ParamElevBound is the bound an elevation hard rule compared with
	// (ElevationResult.GainBoundM or LossBoundM).
	ParamElevBound    = "elev_bound_m"
	ParamElapsed      = "elapsed_s"
	ParamSiblingValue = "sibling_value"
	// ParamBandUpper is the upper edge of the elevation band (the loose
	// count); absent when the band has no upper edge.
	ParamBandUpper = "band_upper_value"
)

// RuleHit is a rule that fired, with its parameters.
type RuleHit struct {
	Rule   RuleCode           `json:"rule"`
	Hard   bool               `json:"hard"`
	Params map[string]float64 `json:"params,omitempty"`
	// SourceActivityID names the recording-group sibling for
	// RuleDistGroupEvidence and RuleElevGroupEvidence.
	SourceActivityID string `json:"source_activity_id,omitempty"`
}

func hardHit(r RuleCode, params map[string]float64) RuleHit {
	return RuleHit{Rule: r, Hard: true, Params: params}
}

// ruleLowerBound is H-dist-lower-bound: file < LB − max(lbRel × LB, lbAbsM).
func ruleLowerBound(file, lb float64) (RuleHit, bool) {
	if file >= lb-max(lbRel*lb, lbAbsM) {
		return RuleHit{}, false
	}
	return hardHit(RuleDistLowerBound, map[string]float64{ParamFileValue: file, ParamLowerBound: lb}), true
}

// ruleFrozen is H-dist-frozen: the device counter stood still over
// segments whose uncounted cleaned GPS displacement totals at least
// frozenThreshold(gps), and the file total falls short of the GPS distance
// by at least the same threshold against every reference in refs (gross
// and/or net of lifts, see distanceRefs; refs[0] sets the displacement
// threshold).
// The second condition keeps a frozen per-point counter whose session total
// is still complete from making that total impossible.
func ruleFrozen(fs FrozenStats, file float64, refs []float64) (RuleHit, bool) {
	if len(refs) == 0 || fs.DisplacementM < frozenThreshold(refs[0]) {
		return RuleHit{}, false
	}
	for _, r := range refs {
		if r-file < frozenThreshold(r) {
			return RuleHit{}, false
		}
	}
	return hardHit(RuleDistFrozen, map[string]float64{
		ParamFrozenPoints:   float64(fs.Points),
		ParamFrozenDistance: fs.DisplacementM,
	}), true
}

// frozenThreshold is max(frozenAbsM, frozenRel × gps).
func frozenThreshold(gpsM float64) float64 { return max(frozenAbsM, frozenRel*gpsM) }

// ruleElevGain is H-elev-gain: file gain < bound (ElevationResult.
// GainBoundM, margin, drift and transients already taken off), while the
// recording gain reaches the bound. A recording gain below the bound means
// the bound and the recording disagree (smoothing, an altitude artefact);
// the file is then not shown to be impossible. maxRise is reported only.
func ruleElevGain(file, recording, bound, maxRise float64) (RuleHit, bool) {
	if bound <= 0 || file >= bound || recording < bound {
		return RuleHit{}, false
	}
	return hardHit(RuleElevGain, map[string]float64{ParamFileValue: file, ParamElevBound: bound, ParamMaxRise: maxRise}), true
}

// ruleElevLoss is H-elev-loss, the mirror of ruleElevGain for the loss.
func ruleElevLoss(file, recording, bound, maxDrop float64) (RuleHit, bool) {
	if bound <= 0 || file >= bound || recording < bound {
		return RuleHit{}, false
	}
	return hardHit(RuleElevLoss, map[string]float64{ParamFileValue: file, ParamElevBound: bound, ParamMaxDrop: maxDrop}), true
}

// ruleMovingElapsed is the first H-moving condition: file > elapsed (with
// movingElapsedTolS for whole-second rounding).
func ruleMovingElapsed(file, elapsed float64) (RuleHit, bool) {
	if file <= elapsed+movingElapsedTolS {
		return RuleHit{}, false
	}
	return hardHit(RuleMovingExceedsElapsed, map[string]float64{ParamFileValue: file, ParamElapsed: elapsed}), true
}

// ruleMovingBelow is the second H-moving condition: file < recording ×
// movingMinRatio. The caller checks that the recording is good.
func ruleMovingBelow(file, recording float64) (RuleHit, bool) {
	if file >= recording*movingMinRatio {
		return RuleHit{}, false
	}
	return hardHit(RuleMovingBelowRecording, map[string]float64{ParamFileValue: file, ParamCandidateValue: recording}), true
}

// elevSoftDiffers is the elevation soft-rule test: the file value lies
// below the band [strict, loose] by more than softElevRel × strict and
// softElevAbsM. strict is the recording candidate (the strictest noise
// convention in use), loose the unsmoothed count of the same altitude with
// the looseDeadbandM deadband (the loosest convention that still counts
// terrain). A file value inside the band is explained by a noise convention
// applied to this recording.
//
// A file value above the band is no hint on this recording alone: a device
// may count small real climbs that every smoothing of a noisy or coarse
// altitude record leaves out, so only a second source can show an
// over-count (elev_group_evidence).
func elevSoftDiffers(file, strict float64) bool {
	return file < strict && softDiffers(file, strict, softElevRel, softElevAbsM)
}

// softDiffers is the soft-rule test: |file − ref| exceeds both rel × ref
// and abs.
func softDiffers(file, ref, rel, abs float64) bool {
	diff := math.Abs(file - ref)
	return diff > rel*ref && diff > abs
}

// FrozenStats describes where the device distance counter stood still
// while the cleaned GPS position moved, and how much of that movement the
// device never counted.
type FrozenStats struct {
	// Checked is false without a device distance stream.
	Checked bool `json:"checked"`
	// Points is the number of samples whose device distance equals the
	// previous sample's while the cleaned GPS distance grew.
	Points int `json:"points"`
	// DisplacementM is the cleaned GPS distance of the frozen runs that the
	// device did not make up when its counter moved again.
	DisplacementM float64 `json:"displacement_m"`
}

// DeviceFrozen finds the steps where the device cumulative distance stays
// constant while the cleaned GPS distance grows, and the distance the
// device lost over them. d must be CleanGPSDistance(in, opt).
//
// Steps are taken between consecutive usable samples that carry a device
// distance. A step is skipped when it crosses a timer pause, overlaps a lift
// segment, spans more than gapThreshold or runs backward in time; a zero
// time step (records sharing a stored timestamp) counts like any other. A
// device value that decreases is a counter restart, not a frozen counter.
//
// Consecutive frozen steps form a run. Many devices write their counter
// only every few samples and then add the whole distance at once, so a run
// is closed by the step that advances the counter again, and the run's
// shortfall is the GPS distance over the run and the closing step minus
// the device increase of the closing step. The shortfalls are summed with
// their sign, because the device measures each catch-up a little
// differently from the cleaned track and the differences cancel; only a
// positive total is reported. A run that ends without such a step (skipped
// step, end of segment) falls short by its whole GPS distance.
func DeviceFrozen(in Input, d DistanceResult) FrozenStats {
	var fs FrozenStats
	shortfall := 0.0
	for _, seg := range usablePoints(in) {
		prev := -1
		runGPS, inRun := 0.0, false
		closeRun := func(lost float64) {
			if inRun {
				shortfall += lost
			}
			runGPS, inRun = 0, false
		}
		for _, i := range seg {
			if in.Points[i].DistanceM == nil {
				continue
			}
			fs.Checked = true
			if prev >= 0 {
				gps := d.CumulativeM[i] - d.CumulativeM[prev]
				dev := *in.Points[i].DistanceM - *in.Points[prev].DistanceM
				switch {
				case !countedStep(in, prev, i):
					closeRun(runGPS)
				case frozenStep(in, d, prev, i):
					fs.Points++
					runGPS += gps
					inRun = true
				case dev > 0:
					closeRun(runGPS + gps - dev)
				default:
					// Counter restart or both standing still.
					closeRun(runGPS)
				}
			}
			prev = i
		}
		closeRun(runGPS)
	}
	fs.DisplacementM = max(0, shortfall)
	return fs
}

// countedStep reports whether the step a→b takes part in the frozen test:
// not backward in time, within gapThreshold, not across a timer pause and
// not overlapping a lift segment.
func countedStep(in Input, a, b int) bool {
	pa, pb := &in.Points[a], &in.Points[b]
	// A zero time step (records sharing a stored timestamp) is a step like
	// any other; only a backward step is skipped.
	dt := pb.Time.Sub(pa.Time)
	if dt < 0 || dt > gapThreshold || in.pauseBetween(pa.Time, pb.Time) {
		return false
	}
	for _, l := range in.Lifts {
		if l.Start.Before(pb.Time) && l.End.After(pa.Time) {
			return false
		}
	}
	return true
}

func frozenStep(in Input, d DistanceResult, a, b int) bool {
	return countedStep(in, a, b) &&
		*in.Points[b].DistanceM == *in.Points[a].DistanceM && d.CumulativeM[b] > d.CumulativeM[a]
}

// SameSpan reports whether two activity windows cover the same time: their
// intersection is at least 1 − siblingDiffShare of their union. A sibling
// that recorded only part of the activity measured a different distance.
// Empty windows never match.
func SameSpan(a, b TimeRange) bool {
	if !a.End.After(a.Start) || !b.End.After(b.Start) {
		return false
	}
	lo, hi := maxTime(a.Start, b.Start), minTime(a.End, b.End)
	if !hi.After(lo) {
		return false
	}
	union := maxTime(a.End, b.End).Sub(minTime(a.Start, b.Start))
	return float64(hi.Sub(lo)) >= (1-siblingDiffShare)*float64(union)
}

// LiftInclusion says whether the file distance includes lift distance.
type LiftInclusion string

// Lift inclusion values. The zero value means unknown.
const (
	LiftsIncluded LiftInclusion = "included"
	LiftsExcluded LiftInclusion = "excluded"
	LiftsUnknown  LiftInclusion = "unknown"
)

// distanceRefs returns the GPS-based reference distances to compare the
// file distance with, like for like. Without lift distance it is the gross
// distance. With known inclusion it is the gross or the net distance. With
// unknown inclusion it is both: a soft rule then fires only when it fires
// against both on the same side (softDiffersAll), so the inclusion
// question alone can never raise it.
func distanceRefs(gross, liftM float64, inc LiftInclusion) []float64 {
	if liftM <= 0 {
		return []float64{gross}
	}
	net := max(0, gross-liftM)
	switch inc {
	case LiftsIncluded:
		return []float64{gross}
	case LiftsExcluded:
		return []float64{net}
	default:
		return []float64{gross, net}
	}
}

// softDiffersAll reports whether file differs from every reference
// (distanceRefs) by the soft margins, all on the same side: above all of
// them or below all of them. A file between the references (with unknown
// lift inclusion: between the distance without and with lifts) is the open
// inclusion question itself, never a hint. No reference never fires.
func softDiffersAll(file float64, refs []float64, rel, abs float64) bool {
	below, above := 0, 0
	for _, r := range refs {
		if !softDiffers(file, r, rel, abs) {
			return false
		}
		if file < r {
			below++
		} else {
			above++
		}
	}
	return len(refs) > 0 && (below == 0 || above == 0)
}

// RecordingFingerprint identifies a recording for the sibling-independence
// test: the recording device and the sample timestamps.
type RecordingFingerprint struct {
	// DeviceID is the recording device id; empty when unknown.
	DeviceID   string
	Timestamps []time.Time
}

// IndependentSibling reports whether a recording-group sibling counts as
// independent evidence: its device differs (both known), or its point set
// is not a re-export of own's: at least siblingDiffShare of the timestamps
// differ (symmetric difference over union) or the point counts differ by at
// least siblingDiffShare of the larger count.
func IndependentSibling(own, sib RecordingFingerprint) bool {
	if own.DeviceID != "" && sib.DeviceID != "" && own.DeviceID != sib.DeviceID {
		return true
	}
	na, nb := len(own.Timestamps), len(sib.Timestamps)
	if na == 0 && nb == 0 {
		return false
	}
	if float64(abs(na-nb)) >= siblingDiffShare*float64(max(na, nb)) {
		return true
	}
	a := make(map[int64]struct{}, na)
	for _, t := range own.Timestamps {
		a[t.UnixNano()] = struct{}{}
	}
	b := make(map[int64]struct{}, nb)
	common := 0
	for _, t := range sib.Timestamps {
		k := t.UnixNano()
		if _, dup := b[k]; dup {
			continue
		}
		b[k] = struct{}{}
		if _, ok := a[k]; ok {
			common++
		}
	}
	union := len(a) + len(b) - common
	diff := union - common
	return float64(diff) >= siblingDiffShare*float64(union)
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// verdictFor derives the verdict from the rules that fired.
// replacementGood: the replacement is good, not contradicted and, where
// the metric needs one, backed by a second source (finish).
func verdictFor(e MetricEligibility, hasFile bool, hits []RuleHit, replacementGood bool) Verdict {
	if e.Status == EligibilityUnknown || !hasFile {
		return VerdictUnknown
	}
	for _, h := range hits {
		if h.Hard {
			if replacementGood && e.Status == EligibilityChecked {
				return VerdictImpossible
			}
			return VerdictImpossibleUnverified
		}
	}
	if len(hits) > 0 {
		return VerdictNotable
	}
	return VerdictPlausible
}
