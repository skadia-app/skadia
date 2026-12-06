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
	// good. Eligible for automatic correction.
	VerdictImpossible Verdict = "impossible"
	// VerdictImpossibleUnverified: a hard rule fires but the replacement
	// is not good (or the metric is hint-only). Hint.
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
	ParamElapsed        = "elapsed_s"
	ParamSiblingValue   = "sibling_value"
)

// RuleHit is a rule that fired, with its parameters.
type RuleHit struct {
	Rule   RuleCode           `json:"rule"`
	Hard   bool               `json:"hard"`
	Params map[string]float64 `json:"params,omitempty"`
	// SourceActivityID names the recording-group sibling for
	// RuleDistGroupEvidence.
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
// segments whose cleaned GPS displacement totals at least
// max(frozenAbsM, frozenRel × gps).
func ruleFrozen(fs FrozenStats, gpsM float64) (RuleHit, bool) {
	if fs.DisplacementM < max(frozenAbsM, frozenRel*gpsM) {
		return RuleHit{}, false
	}
	return hardHit(RuleDistFrozen, map[string]float64{
		ParamFrozenPoints:   float64(fs.Points),
		ParamFrozenDistance: fs.DisplacementM,
	}), true
}

// ruleElevGain is H-elev-gain: file gain < max rise − elevMarginM.
func ruleElevGain(file, maxRise float64) (RuleHit, bool) {
	if file >= maxRise-elevMarginM {
		return RuleHit{}, false
	}
	return hardHit(RuleElevGain, map[string]float64{ParamFileValue: file, ParamMaxRise: maxRise}), true
}

// ruleElevLoss is H-elev-loss: file loss < max drop − elevMarginM.
func ruleElevLoss(file, maxDrop float64) (RuleHit, bool) {
	if file >= maxDrop-elevMarginM {
		return RuleHit{}, false
	}
	return hardHit(RuleElevLoss, map[string]float64{ParamFileValue: file, ParamMaxDrop: maxDrop}), true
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

// softDiffers is the soft-rule test: |file − ref| exceeds both rel × ref
// and abs.
func softDiffers(file, ref, rel, abs float64) bool {
	diff := math.Abs(file - ref)
	return diff > rel*ref && diff > abs
}

// FrozenStats describes where the device distance counter stood still
// while the cleaned GPS position moved.
type FrozenStats struct {
	// Checked is false without a device distance stream.
	Checked bool `json:"checked"`
	// Points is the number of samples whose device distance equals the
	// previous sample's while the cleaned GPS distance grew.
	Points int `json:"points"`
	// DisplacementM is the cleaned GPS distance over those steps.
	DisplacementM float64 `json:"displacement_m"`
}

// DeviceFrozen finds the steps where the device cumulative distance stays
// constant while the cleaned GPS distance grows. d must be
// CleanGPSDistance(in).
//
// Steps are taken between consecutive usable samples that carry a device
// distance. A step is skipped when it crosses a timer pause, overlaps a lift
// segment, spans more than gapThreshold or runs backward in time. A device
// value that decreases is a counter restart, not a frozen counter.
func DeviceFrozen(in Input, d DistanceResult) FrozenStats {
	var fs FrozenStats
	for _, seg := range usablePoints(in) {
		prev := -1
		for _, i := range seg {
			if in.Points[i].DistanceM == nil {
				continue
			}
			fs.Checked = true
			if prev >= 0 && frozenStep(in, d, prev, i) {
				fs.Points++
				fs.DisplacementM += d.CumulativeM[i] - d.CumulativeM[prev]
			}
			prev = i
		}
	}
	return fs
}

func frozenStep(in Input, d DistanceResult, a, b int) bool {
	pa, pb := &in.Points[a], &in.Points[b]
	dt := pb.Time.Sub(pa.Time)
	if dt <= 0 || dt > gapThreshold || in.pauseBetween(pa.Time, pb.Time) {
		return false
	}
	for _, l := range in.Lifts {
		if l.Start.Before(pb.Time) && l.End.After(pa.Time) {
			return false
		}
	}
	return *pb.DistanceM == *pa.DistanceM && d.CumulativeM[b] > d.CumulativeM[a]
}

// liftDistance is the cleaned GPS distance inside the lift segments.
func liftDistance(in Input, cum []float64) float64 {
	at := func(t time.Time) float64 {
		v := 0.0
		for i := range in.Points {
			if !in.Points[i].Time.After(t) {
				v = max(v, cum[i])
			}
		}
		return v
	}
	total := 0.0
	for _, l := range in.Lifts {
		total += max(0, at(l.End)-at(l.Start))
	}
	return total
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
// against both, so the inclusion question alone can never raise it.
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

func softDiffersAll(file float64, refs []float64, rel, abs float64) bool {
	for _, r := range refs {
		if !softDiffers(file, r, rel, abs) {
			return false
		}
	}
	return len(refs) > 0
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
