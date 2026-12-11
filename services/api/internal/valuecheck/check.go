package valuecheck

import (
	"maps"
	"math"
	"slices"
	"sort"
	"time"
)

// Metric names a checked total.
type Metric string

// Metrics.
const (
	MetricDistance   Metric = "distance"
	MetricElevation  Metric = "elevation"
	MetricMovingTime Metric = "moving_time"
)

// FileValues are the totals the importer wrote; nil when absent.
type FileValues struct {
	DistanceM      *float64
	ElevationGainM *float64
	ElevationLossM *float64
	MovingTimeS    *float64
	// MovingTimeDerived: the file moving time was not counted by the
	// device; a parser derived it from the points or a platform reported
	// it. Equal to the elapsed time (within movingElapsedTolS) it says no
	// moving time was imported and is checked as absent.
	MovingTimeDerived bool
	// ElevationPlatform: the elevation totals came from a platform without
	// the original file. Such totals were found to run well above the
	// device count, so they raise no elevation hint; the hard rules still
	// apply.
	ElevationPlatform bool
}

// Finite returns fv with its non-finite values absent (see FinitePoint).
func (fv FileValues) Finite() FileValues {
	out := fv
	out.DistanceM = finiteOrNil(fv.DistanceM)
	out.ElevationGainM = finiteOrNil(fv.ElevationGainM)
	out.ElevationLossM = finiteOrNil(fv.ElevationLossM)
	out.MovingTimeS = finiteOrNil(fv.MovingTimeS)
	return out
}

// ActivityFlags are the activity facts eligibility needs beyond the stream.
type ActivityFlags struct {
	IsManual, IsVirtual, IsIndoor bool
	WaterSport, OpenWater         bool
	Swim, SwimUntyped, PoolSwim   bool
	MultisportParent              bool
	DistanceFromSensor            bool
}

// Sibling is another member of the same recording group.
type Sibling struct {
	ActivityID   string
	GPSDistanceM float64
	// GPSBridgedM is the part of GPSDistanceM bridged across fix gaps
	// (DistanceResult.BridgedM); see measuredSibling.
	GPSBridgedM float64
	// GPSLooseM is the sibling's loose GPS distance (DistanceResult.
	// LooseM), the upper edge of its distance band; see siblingEvidence.
	GPSLooseM  float64
	GPSQuality Tier
	// GPSCoverage is the sibling's own GPS coverage (GPSQuality.Coverage):
	// the share of its active window near a usable fix; see groupCandidate.
	GPSCoverage float64
	Recording   RecordingFingerprint
	// Span is the sibling's activity window. A sibling is a group
	// candidate or evidence only when its window and this activity's
	// window cover the same time (SameSpan); a zero span never is.
	Span TimeRange
	// Altitude is the elevation band of the sibling's own altitude; nil
	// when it has fewer than two altitude samples.
	Altitude *SiblingAltitude
}

// SiblingAltitude is the elevation band of a sibling's own altitude
// (DeriveElevation): the recording count and the loose count of gain and
// loss, the altitude tier, and whether the altitude is DEM altitude, with
// the elevation the sibling's device reported (nil when absent).
type SiblingAltitude struct {
	GainM, LooseGainM    float64
	LossM, LooseLossM    float64
	Tier                 Tier
	DEM                  bool
	FileGainM, FileLossM *float64
	// SpanM is the sibling's robust altitude span (ElevationResult.SpanM).
	SpanM float64
}

// SummariseSibling summarises a recording-group sibling from its own stored
// stream and window context (sin) for the check of another activity:
// cleaned GPS distance, GPS quality, recording fingerprint, span and
// elevation band with the elevation its device reported (file; the other
// file values are not read). A file total counted from the stored altitude
// (by the parser or a platform) is no second count of it: the caller
// leaves it out. altitudeIsDEM marks the sibling's altitude as rewritten
// from the elevation model.
func SummariseSibling(activityID string, sin Input, deviceID string, altitudeIsDEM bool, file FileValues) Sibling {
	er := DeriveElevation(sin, altitudeIsDEM)
	d := CleanGPSDistance(sin, MotionOptionsFor(er))
	gq := AssessGPS(sin, d)
	s := Sibling{
		ActivityID:   activityID,
		GPSDistanceM: d.TotalM,
		GPSBridgedM:  d.BridgedM,
		GPSLooseM:    d.LooseM,
		GPSQuality:   gq.Tier,
		GPSCoverage:  gq.Coverage,
		Recording:    Fingerprint(sin, deviceID),
		Span:         TimeRange{Start: sin.Start, End: sin.End},
	}
	if er.Available {
		s.Altitude = &SiblingAltitude{
			GainM: er.GainM, LooseGainM: er.LooseGainM, LossM: er.LossM, LooseLossM: er.LooseLossM,
			Tier: er.Quality.Tier, DEM: altitudeIsDEM, SpanM: er.SpanM,
		}
		file = file.Finite()
		s.Altitude.FileGainM, s.Altitude.FileLossM = file.ElevationGainM, file.ElevationLossM
	}
	return s
}

// CheckInput is everything Check reads.
type CheckInput struct {
	Input
	File FileValues
	// ElapsedS is the elapsed time; nil derives it from Start and End.
	ElapsedS *float64
	Flags    ActivityFlags
	// LiftInclusion says whether File.DistanceM includes lift distance.
	LiftInclusion LiftInclusion
	// AltitudeIsDEM marks stored altitude rewritten from the elevation
	// model: the recording elevation candidate is then unavailable and the
	// derived candidate is reported as dem.
	AltitudeIsDEM bool
	// DeviceID is the recording device id of this activity; empty when
	// unknown.
	DeviceID string
	Siblings []Sibling
}

// Candidate is one candidate value for a metric.
type Candidate struct {
	Source Source `json:"source"`
	// SourceActivityID names the sibling for SourceGroup.
	SourceActivityID string  `json:"source_activity_id,omitempty"`
	Value            float64 `json:"value"`
	// LossValue is the elevation loss (elevation candidates only).
	LossValue *float64 `json:"loss_value,omitempty"`
	// Method is the moving-time method (moving-time candidates only).
	Method  MovingMethod `json:"method,omitempty"`
	Quality Quality      `json:"quality"`
}

// MetricResult is the check outcome for one metric.
type MetricResult struct {
	Metric      Metric            `json:"metric"`
	Eligibility MetricEligibility `json:"eligibility"`
	FileValue   *float64          `json:"file_value,omitempty"`
	// FileLossValue is the file elevation loss (elevation only).
	FileLossValue *float64    `json:"file_loss_value,omitempty"`
	Candidates    []Candidate `json:"candidates"`
	// Replacement is the source of the good replacement candidate (gps for
	// distance, recording for elevation and moving time); empty when that
	// candidate is missing or not good.
	Replacement Source  `json:"replacement,omitempty"`
	Verdict     Verdict `json:"verdict"`
	// ReasonCode and ReasonParams describe the leading rule (hard rules
	// first, in evaluation order); empty for plausible and unknown.
	ReasonCode   RuleCode           `json:"reason_code,omitempty"`
	ReasonParams map[string]float64 `json:"reason_params,omitempty"`
	// Rules lists every rule that fired.
	Rules []RuleHit `json:"rules,omitempty"`
	// Uncorroborated marks a replacement that rests on this recording
	// alone where the metric needs a second source (counterBacks): the
	// elevation, and the moving time unless the file exceeds the elapsed
	// time. It stays the replacement and the suggestion, but it is never
	// applied without the user: a hard rule gives impossible_unverified
	// (finish), and a strict device rule does not apply it (Select).
	// Always false for the distance and without a replacement.
	Uncorroborated bool `json:"uncorroborated,omitempty"`
}

// GPSSummary carries the GPS figures behind the distance result.
type GPSSummary struct {
	// Quality is the quality of the GPS recording. The gps distance
	// candidate can be rated lower (distanceQuality); the moving-time
	// candidate carries this quality.
	Quality
	Coverage        float64  `json:"coverage"`
	RejectedShare   float64  `json:"rejected_share"`
	StationaryShare float64  `json:"stationary_share"`
	LargestGapS     float64  `json:"largest_gap_s"`
	MeanAccuracyM   *float64 `json:"mean_accuracy_m,omitempty"`
	FixCount        int      `json:"fix_count"`
	TotalM          float64  `json:"total_m"`
	LowerBoundM     float64  `json:"lower_bound_m"`
	// LowerBoundChecked is false when H-dist-lower-bound was skipped: the
	// lower bound holds lift distance and the lift inclusion of the file
	// distance is unknown, there is no GPS, or the distance is not checked.
	LowerBoundChecked bool    `json:"lower_bound_checked"`
	LiftDistanceM     float64 `json:"lift_distance_m"`
	// BridgedM is the part of TotalM bridged by straight lines across fix
	// gaps (DistanceResult.BridgedM).
	BridgedM float64 `json:"bridged_m"`
	// LooseM is the upper edge of the distance band (DistanceResult.
	// LooseM).
	LooseM float64     `json:"loose_m"`
	Frozen FrozenStats `json:"frozen"`
}

// AltitudeSummary carries the altitude figures behind the elevation result.
type AltitudeSummary struct {
	AltitudeQuality
	MaxRiseM float64 `json:"max_rise_m"`
	MaxDropM float64 `json:"max_drop_m"`
	// LooseGainM and LooseLossM are the upper edge of the elevation band
	// (see ElevationResult). They are not used as an edge on DEM altitude.
	LooseGainM float64 `json:"loose_gain_m"`
	LooseLossM float64 `json:"loose_loss_m"`
	// GainBoundM and LossBoundM are the bounds of the elevation hard rules
	// (ElevationResult.GainBoundM).
	GainBoundM float64 `json:"gain_bound_m"`
	LossBoundM float64 `json:"loss_bound_m"`
}

// Result is the outcome of Check. It is JSON-serialisable with stable
// field names.
type Result struct {
	AlgorithmVersion int              `json:"algorithm_version"`
	Distance         MetricResult     `json:"distance"`
	Elevation        MetricResult     `json:"elevation"`
	MovingTime       MetricResult     `json:"moving_time"`
	GPS              *GPSSummary      `json:"gps,omitempty"`
	Altitude         *AltitudeSummary `json:"altitude,omitempty"`
	// Speeds is the speed summary for the maximum speed of a non-file
	// distance; nil in results cached before it existed.
	Speeds *SpeedSummary `json:"speeds,omitempty"`
}

// Check derives the candidates, rules and verdicts for distance, elevation
// and moving time of one activity. A metric whose eligibility is unknown
// carries no candidates and no replacement, so no value is ever offered for
// a metric that was not checked; the GPS and altitude summaries are still
// reported.
func Check(ci CheckInput) Result {
	if movingTimeIsElapsed(ci) {
		ci.File.MovingTimeS = nil
	}
	in := ci.Input
	er := DeriveElevation(in, ci.AltitudeIsDEM)
	d := CleanGPSDistance(in, MotionOptionsFor(er))
	gq := AssessGPS(in, d)
	// What the recording-group siblings are judged against, once per check;
	// without siblings the fingerprint is never compared.
	var own RecordingFingerprint
	if len(ci.Siblings) > 0 {
		own = ownFingerprint(ci)
	}
	span := ownSpan(ci)
	if er.Quality.Tier == TierGood && altitudeGroupConflict(ci, er, own, span) {
		er.Quality.Tier = TierFair
		er.Quality.Reasons = append(er.Quality.Reasons, ReasonAltitudeGroupConflict)
	}

	hasStreams, hasSpeed := false, false
	for _, seg := range usablePoints(in) {
		for _, i := range seg {
			hasStreams = true
			if in.Points[i].SpeedMS != nil {
				hasSpeed = true
			}
		}
	}
	elig := Eligible(EligibilityInput{
		HasStreams:         hasStreams,
		IsManual:           ci.Flags.IsManual,
		IsVirtual:          ci.Flags.IsVirtual,
		IsIndoor:           ci.Flags.IsIndoor,
		GPSCoverage:        gq.Coverage,
		HasAltitude:        er.Available,
		HasDeviceSpeed:     hasSpeed,
		WaterSport:         ci.Flags.WaterSport,
		OpenWater:          ci.Flags.OpenWater,
		Swim:               ci.Flags.Swim,
		SwimUntyped:        ci.Flags.SwimUntyped,
		PoolSwim:           ci.Flags.PoolSwim,
		MultisportParent:   ci.Flags.MultisportParent,
		DistanceFromSensor: ci.Flags.DistanceFromSensor,
	})

	gps := &GPSSummary{
		Quality:         gq.Quality,
		Coverage:        gq.Coverage,
		RejectedShare:   gq.RejectedShare,
		StationaryShare: gq.StationaryShare,
		LargestGapS:     gq.LargestGap.Seconds(),
		MeanAccuracyM:   gq.MeanAccuracyM,
		FixCount:        d.FixCount,
		TotalM:          d.TotalM,
		LowerBoundM:     d.LowerBoundM,
		LiftDistanceM:   d.LiftM,
		BridgedM:        d.BridgedM,
		LooseM:          d.LooseM,
		Frozen:          DeviceFrozen(in, d),
	}
	res := Result{AlgorithmVersion: AlgorithmVersion, GPS: gps, Speeds: speedSummary(in, d)}
	res.Distance = checkDistance(ci, elig.Distance, d, gps, own, span)

	if er.Available {
		res.Altitude = &AltitudeSummary{
			AltitudeQuality: er.Quality, MaxRiseM: er.MaxRiseM, MaxDropM: er.MaxDropM,
			LooseGainM: er.LooseGainM, LooseLossM: er.LooseLossM,
			GainBoundM: er.GainBoundM, LossBoundM: er.LossBoundM,
		}
	}
	// A standing distance counter is the second source for the elevation
	// and the moving time of the same recording (counterBacks). A sensor
	// distance (hint_only) that stood still points at the sensor, not at
	// the counting of the device: it backs the moving time only.
	frozen := hasHit(res.Distance.Rules, RuleDistFrozen)
	elevFrozen := frozen && elig.Distance.Status == EligibilityChecked
	res.Elevation = checkElevation(ci, elig.Elevation, er, own, span, elevFrozen)

	mt := RecordingMovingTime(in, d, MovingTimeOptions{
		PreferDeviceSpeed: ci.Flags.IsIndoor || ci.Flags.IsVirtual,
	})
	res.MovingTime = checkMovingTime(ci, elig.MovingTime, mt, gq.Quality, frozen)
	return res
}

func checkDistance(ci CheckInput, e MetricEligibility, d DistanceResult, gps *GPSSummary, own RecordingFingerprint, span TimeRange) MetricResult {
	m := MetricResult{Metric: MetricDistance, Eligibility: e, FileValue: ci.File.DistanceM, Candidates: []Candidate{}}
	var repl *Candidate
	q := distanceQuality(gps.Quality, d)
	// A GPS distance below minGPSCandidateM describes a receiver that never
	// moved, not the activity: it is no candidate and no rule compares with
	// it.
	hasGPS := d.FixCount > 0 && d.TotalM >= minGPSCandidateM
	if e.Status != EligibilityUnknown {
		if hasGPS {
			m.Candidates = append(m.Candidates, Candidate{Source: SourceGPS, Value: d.TotalM, Quality: q})
		}
		for _, s := range ci.Siblings {
			if !groupCandidate(span, s) {
				continue
			}
			m.Candidates = append(m.Candidates, Candidate{
				Source: SourceGroup, SourceActivityID: s.ActivityID, Value: s.GPSDistanceM, Quality: Quality{Tier: s.GPSQuality},
			})
		}
		if hasGPS {
			repl = &m.Candidates[0]
		}
	}

	if e.Status != EligibilityUnknown && ci.File.DistanceM != nil {
		file := *ci.File.DistanceM
		var hard, soft []RuleHit
		if hasGPS {
			if gps.Frozen.Checked {
				// Like condition (a), which never counts a step across a
				// gap, condition (b) compares with the measured distance:
				// the straight lines across gaps are left out of the
				// references (and of the threshold).
				measured := distanceRefs(d.TotalM-d.BridgedM, d.LiftM-d.LiftBridgedM, ci.LiftInclusion)
				if h, ok := ruleFrozen(gps.Frozen, file, measured); ok {
					hard = append(hard, h)
				}
			}
			// The inclusion question matters only when the lower bound
			// itself holds lift distance. A lift that is only bridged
			// across a fix gap adds nothing to it (pieces are never
			// joined), so the bound holds for either inclusion.
			lifts := d.LowerBoundLiftM > 0
			if !lifts || ci.LiftInclusion == LiftsIncluded || ci.LiftInclusion == LiftsExcluded {
				gps.LowerBoundChecked = true
				lb := d.LowerBoundM
				if lifts && ci.LiftInclusion == LiftsExcluded {
					lb = max(0, lb-d.LowerBoundLiftM)
				}
				if h, ok := ruleLowerBound(file, lb); ok {
					hard = append(hard, h)
				}
			}
			if q.Tier == TierGood && !distanceInBand(ci, file, d) {
				soft = append(soft, RuleHit{Rule: RuleDistDiffers, Params: map[string]float64{ParamFileValue: file, ParamCandidateValue: d.TotalM}})
			}
		}
		// The own GPS, measured and not poor, that agrees with the file
		// outweighs the group: no evidence then.
		ownAgrees := hasGPS && q.Tier != TierPoor && bridgesWithinMargin(d.TotalM, d.BridgedM) && distanceInBand(ci, file, d)
		if !ownAgrees {
			soft = append(soft, siblingEvidence(ci, own, span, file, q.Tier, gps.LiftDistanceM)...)
		}
		m.Rules = append(hard, soft...)
	}
	contradicted := false
	if repl != nil && ci.File.DistanceM != nil {
		contradicted = distanceContradicted(ci, own, span, *ci.File.DistanceM, repl.Value, d.LiftM)
	}
	// Every distance rule carries its own evidence: no second source.
	finish(&m, repl, ci.File.DistanceM != nil, contradicted, false)
	return m
}

// distanceInBand reports whether the file distance agrees with this
// recording, like for like (distanceRefs): it lies inside the distance band
// [cleaned GPS distance, DistanceResult.LooseM] or outside it by no more
// than the soft margins of the nearer edge. A device may count the slow
// movement at stops that the stop gate leaves out, so an over-count up to
// the ungated step sum is explained by this recording.
func distanceInBand(ci CheckInput, file float64, d DistanceResult) bool {
	edge, inside := bandEdge(file, d.TotalM, d.LooseM)
	return inside || !softDiffersAll(file, distanceRefs(edge, d.LiftM, ci.LiftInclusion), softDistRel, softDistAbsM)
}

// gpsMissesMovement reports whether the device counted movement where the
// GPS derivation counts none: inside timer pauses or GPS stops (see the
// gpsMiss constants). The steps run between consecutive samples inside the
// window (exact duplicates dropped, paused samples kept); a step longer than
// gapThreshold or backward in time is skipped. Step times and the stop test
// use the spread sample times (spreadTimes), the time basis of
// d.StopWindows; timer pauses use the stored times like the derivation. Its
// device distance is the counter increase (decreases, missing or non-finite
// values and jumps above gpsMissMaxStepM count as nothing); its moving time
// is its duration when the end sample's device speed exceeds
// deviceSpeedMovingMS. The counter decides when the stream has one; the
// speed only without it.
func gpsMissesMovement(in Input, d DistanceResult) bool {
	stops := mergeRanges(d.StopWindows)
	var totD, missD, totT, missT float64
	for _, seg := range normalise(in) {
		ts := spreadTimes(in, seg)
		for k := 1; k < len(seg); k++ {
			p, q := &in.Points[seg[k-1]], &in.Points[seg[k]]
			dt := ts[k].Sub(ts[k-1])
			if dt <= 0 || dt > gapThreshold {
				continue
			}
			missed := in.pauseBetween(p.Time, q.Time) || in.paused(q.Time) || insideOneRange(stops, ts[k-1], ts[k])
			if p.DistanceM != nil && q.DistanceM != nil {
				if inc := *q.DistanceM - *p.DistanceM; inc > 0 && inc <= gpsMissMaxStepM {
					totD += inc
					if missed {
						missD += inc
					}
				}
			}
			if q.SpeedMS != nil && *q.SpeedMS > deviceSpeedMovingMS {
				totT += dt.Seconds()
				if missed {
					missT += dt.Seconds()
				}
			}
		}
	}
	switch {
	case totD > 0:
		return missD >= max(gpsMissMinM, gpsMissShare*totD)
	case totT > 0:
		return missT >= max(gpsMissMinTime.Seconds(), gpsMissShare*totT)
	}
	return false
}

// insideOneRange reports whether [a, b] lies inside a single range of the
// sorted, disjoint ranges rs.
func insideOneRange(rs []TimeRange, a, b time.Time) bool {
	k := sort.Search(len(rs), func(k int) bool { return !rs[k].End.Before(b) })
	return k < len(rs) && !a.Before(rs[k].Start)
}

// countingDistanceSibling reports whether a sibling's GPS distance counts
// as evidence about this activity's distance (span is ownSpan, own its
// fingerprint): good GPS, measured (measuredSibling), independent
// (IndependentSibling) and over the same time (SameSpan).
func countingDistanceSibling(own RecordingFingerprint, span TimeRange, s Sibling) bool {
	return s.GPSQuality == TierGood && measuredSibling(s) && IndependentSibling(own, s.Recording) && SameSpan(span, s.Span)
}

// distanceContradicted reports whether a counting sibling
// (countingDistanceSibling) lies nearer the file distance than the
// replacement: the group does not confirm the replacement, so it is no
// automatic correction (finish). Nearness is the distance from the
// sibling's band [GPSDistanceM, GPSLooseM] (bandDistance), like the
// sibling evidence. The replacement is a gross GPS distance; the file is
// compared like for like (distanceRefs with the own GPS lift distance
// liftM): with unknown lift inclusion either reading that puts the sibling
// nearer the file contradicts, so the inclusion question alone never makes
// an automatic correction.
func distanceContradicted(ci CheckInput, own RecordingFingerprint, span TimeRange, file, repl, liftM float64) bool {
	for _, s := range ci.Siblings {
		if !countingDistanceSibling(own, span, s) {
			continue
		}
		toRepl := bandDistance(repl, s.GPSDistanceM, s.GPSLooseM)
		los := distanceRefs(s.GPSDistanceM, liftM, ci.LiftInclusion)
		his := distanceRefs(s.GPSLooseM, liftM, ci.LiftInclusion)
		for k := range los {
			if bandDistance(file, los[k], his[k]) < toRepl {
				return true
			}
		}
	}
	return false
}

// siblingEvidence returns the dist_group_evidence hits. Siblings count
// when they are good, measured (measuredSibling), independent
// (IndependentSibling) and cover the same time (SameSpan). They are
// evidence only while the own gps candidate is not good (ownTier; a good
// own gps candidate is judged by dist_differs) and only by consensus:
// every counting sibling's band [GPSDistanceM, GPSLooseM] differs from the
// file by the soft margins, all on the same side of it. liftM is the own GPS
// lift distance.
func siblingEvidence(ci CheckInput, own RecordingFingerprint, span TimeRange, file float64, ownTier Tier, liftM float64) []RuleHit {
	if ownTier == TierGood {
		return nil
	}
	var hits []RuleHit
	below, above := 0, 0
	for _, s := range ci.Siblings {
		if !countingDistanceSibling(own, span, s) {
			continue
		}
		// The sibling's band, like the own one (distanceInBand): its cleaned
		// distance leaves out the same slow movement at stops, so only a
		// file beyond its loose distance shows an over-count.
		ref, agrees := bandEdge(file, s.GPSDistanceM, s.GPSLooseM)
		if agrees || !softDiffersAll(file, distanceRefs(ref, liftM, ci.LiftInclusion), softDistRel, softDistAbsM) {
			return nil
		}
		if ref < file {
			below++
		} else {
			above++
		}
		hits = append(hits, RuleHit{
			Rule:             RuleDistGroupEvidence,
			Params:           map[string]float64{ParamFileValue: file, ParamSiblingValue: s.GPSDistanceM},
			SourceActivityID: s.ActivityID,
		})
	}
	if below > 0 && above > 0 {
		return nil
	}
	return hits
}

// bandEdge places v against the band [lo, hi] (a hi below lo is raised to
// lo): inside reports whether v lies in it; otherwise edge is the nearer
// edge.
func bandEdge(v, lo, hi float64) (edge float64, inside bool) {
	hi = max(hi, lo)
	switch {
	case v < lo:
		return lo, false
	case v > hi:
		return hi, false
	}
	return lo, true
}

// bridgesWithinMargin reports whether a GPS distance was measured rather
// than assumed: the straight lines across its fix gaps (bridged) stay
// within the soft distance margin of its total (softDistRel or
// softDistAbsM, whichever is larger). Across a gap the true path lies
// anywhere between the straight line and nothing: a file exported without
// its timer pauses shows the movement during them (a ride home with the
// timer stopped) as gaps that the straight lines then count, while signal
// loss under way makes the line too short. Beyond the margin that
// uncertainty alone could make a notable difference.
func bridgesWithinMargin(total, bridged float64) bool {
	return bridged <= max(softDistRel*total, softDistAbsM)
}

// measuredSibling reports whether the sibling's GPS distance was measured
// (bridgesWithinMargin). Otherwise it is neither a group candidate nor
// evidence.
func measuredSibling(s Sibling) bool {
	return bridgesWithinMargin(s.GPSDistanceM, s.GPSBridgedM)
}

// groupCandidate reports whether a sibling's GPS distance can stand for
// this activity's distance (span is ownSpan). The sibling must have
// measured it (measuredSibling), over the same time (SameSpan): a sibling
// that recorded only part of the activity measured a different distance,
// and scaling this activity to it gives a wrong total. And the sibling
// must itself have GPS by the eligibility rule (coverage ≥
// minGPSCoverage): below it its own distance is not checked, and a
// sibling whose fixes lie almost all outside its window carries a total of
// a few metres that describes nothing of the activity.
func groupCandidate(span TimeRange, s Sibling) bool {
	return measuredSibling(s) && SameSpan(span, s.Span) && s.GPSCoverage >= minGPSCoverage
}

// distanceQuality is the quality of the gps distance candidate: the GPS
// recording quality, at best fair with ReasonGPSBridged when the straight
// lines across fix gaps exceed the soft margin of the total
// (bridgesWithinMargin, the same test as measuredSibling). Such a total is
// not a measurement of the activity, so it is never an automatic
// replacement (only a good candidate is taken) and no soft rule compares
// with it. The moving-time candidate keeps the recording quality: moving
// time never counts a gap.
func distanceQuality(gq Quality, d DistanceResult) Quality {
	if bridgesWithinMargin(d.TotalM, d.BridgedM) {
		return gq
	}
	q := Quality{Tier: gq.Tier}
	if q.Tier == TierGood {
		q.Tier = TierFair
	}
	// Reported before the informational stationary_heavy.
	heavy := false
	for _, r := range gq.Reasons {
		if r == ReasonStationaryHeavy {
			heavy = true
			continue
		}
		q.Reasons = append(q.Reasons, r)
	}
	q.Reasons = append(q.Reasons, ReasonGPSBridged)
	if heavy {
		q.Reasons = append(q.Reasons, ReasonStationaryHeavy)
	}
	return q
}

// ownSpan is the activity window of the checked activity; an open side
// takes the first or last point inside the window.
func ownSpan(ci CheckInput) TimeRange {
	sp := TimeRange{Start: ci.Start, End: ci.End}
	if sp.Start.IsZero() || sp.End.IsZero() {
		lo, hi, ok := windowBounds(ci.Input)
		if !ok {
			return TimeRange{}
		}
		if sp.Start.IsZero() {
			sp.Start = lo
		}
		if sp.End.IsZero() {
			sp.End = hi
		}
	}
	return sp
}

func ownFingerprint(ci CheckInput) RecordingFingerprint {
	return Fingerprint(ci.Input, ci.DeviceID)
}

// Fingerprint returns the recording fingerprint of in for
// IndependentSibling: the device id and the timestamps of the normalised
// samples inside the activity window (exact duplicate rows dropped, distinct
// samples sharing a stored second kept). Raw rows would make an activity
// with duplicated rows, or with rows outside its window, look independent
// of its own clean re-export. The checked activity and its siblings must be
// fingerprinted the same way.
func Fingerprint(in Input, deviceID string) RecordingFingerprint {
	fp := RecordingFingerprint{DeviceID: deviceID}
	for _, seg := range normalise(in) {
		for _, i := range seg {
			fp.Timestamps = append(fp.Timestamps, in.Points[i].Time)
		}
	}
	return fp
}

func checkElevation(ci CheckInput, e MetricEligibility, er ElevationResult, own RecordingFingerprint, span TimeRange, frozen bool) MetricResult {
	m := MetricResult{
		Metric: MetricElevation, Eligibility: e, Candidates: []Candidate{},
		FileValue: ci.File.ElevationGainM, FileLossValue: ci.File.ElevationLossM,
	}
	natural := false
	if e.Status != EligibilityUnknown {
		if er.Available {
			src := SourceRecording
			if ci.AltitudeIsDEM {
				src = SourceDEM
			}
			m.Candidates = append(m.Candidates, Candidate{Source: src, Value: er.GainM, LossValue: new(er.LossM), Quality: er.Quality.Quality})
			natural = src == SourceRecording
		}
		// A sibling's elevation stands for this activity only over recorded
		// altitude: on DEM altitude the stored stream disagrees with any
		// other total until the recorded altitude is restored.
		if !ci.AltitudeIsDEM {
			for _, s := range ci.Siblings {
				if c, ok := elevationGroupCandidate(er, own, span, s); ok {
					m.Candidates = append(m.Candidates, c)
				}
			}
		}
	}
	var repl *Candidate
	if natural {
		repl = &m.Candidates[0]
	}
	hasFile := ci.File.ElevationGainM != nil || ci.File.ElevationLossM != nil
	if e.Status != EligibilityUnknown && hasFile && er.Available {
		good := er.Quality.Tier == TierGood
		// On DEM altitude the band has no upper edge in the hit parameters:
		// the altitude was rewritten after recording, so a device total
		// need not relate to it.
		looseGain, looseLoss := er.LooseGainM, er.LooseLossM
		if ci.AltitudeIsDEM {
			looseGain, looseLoss = math.Inf(1), math.Inf(1)
		}
		var hard, soft []RuleHit
		if g := ci.File.ElevationGainM; g != nil {
			if good {
				if h, ok := ruleElevGain(*g, er.GainM, er.GainBoundM, er.MaxRiseM); ok {
					hard = append(hard, h)
				}
				if !ci.File.ElevationPlatform && elevSoftDiffers(*g, er.GainM) {
					soft = append(soft, RuleHit{Rule: RuleElevGainDiffers, Params: elevBandParams(*g, er.GainM, looseGain)})
				}
			}
		}
		if l := ci.File.ElevationLossM; l != nil {
			if good {
				if h, ok := ruleElevLoss(*l, er.LossM, er.LossBoundM, er.MaxDropM); ok {
					hard = append(hard, h)
				}
				if !ci.File.ElevationPlatform && elevSoftDiffers(*l, er.LossM) {
					soft = append(soft, RuleHit{Rule: RuleElevLossDiffers, Params: elevBandParams(*l, er.LossM, looseLoss)})
				}
			}
		}
		if !ci.File.ElevationPlatform {
			soft = append(soft, elevGroupEvidence(ci, er, own, span)...)
		}
		m.Rules = append(hard, soft...)
	}
	contradicted, uncorroborated := false, false
	if repl != nil {
		contradicted = elevationContradicted(ci, repl, own, span)
		uncorroborated = !counterBacks(frozen, fileBelowElevation(ci, repl)) && !elevationCorroborated(ci, er, repl, own, span)
	}
	finish(&m, repl, hasFile, contradicted, uncorroborated)
	return m
}

// counterBacks reports whether a standing distance counter (frozen:
// dist_frozen fired in the same activity) backs a replacement above the
// file value (below). A counter that stood still while the activity went
// on missed counts in every total of the recording, so it explains a file
// value too low, never one too high.
//
// The replacement of the elevation and of the moving time is the own
// recording: a clean-looking but wrong altitude or speed record makes a
// wrong replacement, and nothing in the recording shows it. Such a
// replacement is applied without the user (automatically or by a strict
// device rule) only with a second, independent source: this counter, or
// for the elevation a counting sibling nearer the replacement
// (elevationCorroborated). A moving time above the elapsed time
// (moving_exceeds_elapsed) is impossible in itself and needs none.
func counterBacks(frozen, below bool) bool {
	return frozen && below
}

// fileBelowElevation reports whether every file value present lies below
// the replacement: the gain, and the loss when the replacement has one
// (the replacement takes over both, and a standing counter explains no
// value too high).
func fileBelowElevation(ci CheckInput, repl *Candidate) bool {
	g, l := ci.File.ElevationGainM, ci.File.ElevationLossM
	if repl.LossValue == nil {
		l = nil
	}
	if g == nil && l == nil {
		return false
	}
	return (g == nil || *g < repl.Value) && (l == nil || *l < *repl.LossValue)
}

// elevationCorroborated reports whether a counting sibling
// (countingAltitudeSibling) that spans the terrain of the own altitude
// (sameTerrain) backs the replacement: for every file value present
// (gain, and loss when the replacement has one) the replacement lies no
// farther from the sibling's band [recording, loose count] than the file
// (bandDistance), and on at least one nearer. It is the mirror of
// elevationContradicted. A sibling inside whose band both values lie, or
// one whose altitude barely moves while the own one climbs, backs
// nothing; a group evidence hit (elev_group_evidence) backs the
// replacement only when its sibling does.
func elevationCorroborated(ci CheckInput, er ElevationResult, repl *Candidate, own RecordingFingerprint, span TimeRange) bool {
	g, l := ci.File.ElevationGainM, ci.File.ElevationLossM
	if repl.LossValue == nil {
		l = nil
	}
	if g == nil && l == nil {
		return false
	}
	for _, s := range ci.Siblings {
		if !countingAltitudeSibling(own, span, s) || !sameTerrain(er, s.Altitude) {
			continue
		}
		a := s.Altitude
		nearer, farther := false, false
		compare := func(file, r, lo, hi float64) {
			switch df, dr := bandDistance(file, lo, hi), bandDistance(r, lo, hi); {
			case dr < df:
				nearer = true
			case dr > df:
				farther = true
			}
		}
		if g != nil {
			compare(*g, repl.Value, a.GainM, a.LooseGainM)
		}
		if l != nil {
			compare(*l, *repl.LossValue, a.LossM, a.LooseLossM)
		}
		if nearer && !farther {
			return true
		}
	}
	return false
}

// confirmedGainBand returns the gain band [recording, file] of a sibling
// whose own file confirms its recording: the sibling counts
// (countingAltitudeSibling), its file reports a gain, and file and
// recording gain differ by no more than the soft elevation margin
// (softElevRel × the recording and softElevAbsM). Two counts of one
// altitude record that agree fix the sibling's elevation; a sibling whose
// file disagrees with its own recording fixes nothing. fileGain is the
// file gain; ok is false when the sibling does not confirm.
func confirmedGainBand(own RecordingFingerprint, span TimeRange, s Sibling) (lo, hi, fileGain float64, ok bool) {
	if !countingAltitudeSibling(own, span, s) {
		return 0, 0, 0, false
	}
	a := s.Altitude
	if a.FileGainM == nil || softDiffers(*a.FileGainM, a.GainM, softElevRel, softElevAbsM) {
		return 0, 0, 0, false
	}
	f := *a.FileGainM
	return min(a.GainM, f), max(a.GainM, f), f, true
}

// elevationGroupCandidate returns the group candidate of a sibling whose
// file confirms its recording gain (confirmedGainBand) and whose altitude
// spans the terrain of the own altitude (sameTerrain): the sibling's file
// gain, with its file loss, or its recording loss when the file reports
// none.
func elevationGroupCandidate(er ElevationResult, own RecordingFingerprint, span TimeRange, s Sibling) (Candidate, bool) {
	_, _, gain, ok := confirmedGainBand(own, span, s)
	if !ok || !sameTerrain(er, s.Altitude) {
		return Candidate{}, false
	}
	a := s.Altitude
	loss := a.LossM
	if a.FileLossM != nil {
		loss = *a.FileLossM
	}
	return Candidate{
		Source: SourceGroup, SourceActivityID: s.ActivityID, Value: gain, LossValue: new(loss),
		Quality: Quality{Tier: a.Tier},
	}, true
}

// elevGroupEvidence returns the elev_group_evidence hits: the file gain
// lies outside the gain band [recording, file] of every sibling that
// confirms its own recording (confirmedGainBand) by more than the soft
// elevation margin of the nearer edge, all on the same side. At least one
// sibling must confirm. Such a group is the second source an over-count
// needs (elevSoftDiffers); it says the file is wrong, not that the own
// recording is right, so it never makes a replacement. The gain decides:
// a device counts gain and loss alike, and a file without a gain has no
// over-count to show.
//
// A file gain within the soft margin of the own recorded gain (er) is
// confirmed the same way: two recordings that each agree with their own
// file disagree in their altitude, which the altitude quality judges
// (altitudeGroupConflict), and show no file wrong. Only the recorded gain
// confirms, not the own loose count (LooseGainM): a device that counts
// small noise steps as climbing reports about the loose count of its own
// altitude record, so the own band explains every such over-count, and the
// group is the source that shows it.
func elevGroupEvidence(ci CheckInput, er ElevationResult, own RecordingFingerprint, span TimeRange) []RuleHit {
	file := ci.File.ElevationGainM
	if file == nil {
		return nil
	}
	if er.Available && !ci.AltitudeIsDEM && !softDiffers(*file, er.GainM, softElevRel, softElevAbsM) {
		return nil
	}
	var hits []RuleHit
	below, above := 0, 0
	for _, s := range ci.Siblings {
		lo, hi, sv, ok := confirmedGainBand(own, span, s)
		if !ok || !sameTerrain(er, s.Altitude) {
			continue
		}
		if !outsideBand(*file, lo, hi) {
			return nil
		}
		if *file < lo {
			below++
		} else {
			above++
		}
		hits = append(hits, RuleHit{
			Rule:             RuleElevGroupEvidence,
			Params:           map[string]float64{ParamFileValue: *file, ParamSiblingValue: sv},
			SourceActivityID: s.ActivityID,
		})
	}
	if below > 0 && above > 0 {
		return nil
	}
	return hits
}

// sameTerrain reports whether a sibling's altitude spans the terrain this
// activity's altitude shows: its robust span (ElevationResult.SpanM)
// reaches siblingAltitudeSpanShare of the own span. Only then do its
// confirmed totals tell what this activity's file should be. A sibling
// whose altitude stays almost flat while this one climbs recorded no
// terrain, however well its totals agree with each other. The test is
// one-sided and applies to the group evidence and the group candidate
// only, not to the counting siblings of altitudeGroupConflict and
// elevationContradicted: when the own altitude spans far more than
// siblings that agree with each other, the own altitude is the one in
// doubt.
func sameTerrain(er ElevationResult, a *SiblingAltitude) bool {
	return a.SpanM >= siblingAltitudeSpanShare*er.SpanM
}

// outsideBand reports whether v lies outside the band [lo, hi] (bandEdge)
// by more than the soft elevation margin of the nearer edge.
func outsideBand(v, lo, hi float64) bool {
	edge, inside := bandEdge(v, lo, hi)
	return !inside && softDiffers(v, edge, softElevRel, softElevAbsM)
}

// countingAltitudeSibling reports whether a sibling's own altitude counts as
// evidence about this activity's elevation (span is ownSpan, own its
// fingerprint): good recorded (not DEM) altitude, independent
// (IndependentSibling) and over the same time (SameSpan).
func countingAltitudeSibling(own RecordingFingerprint, span TimeRange, s Sibling) bool {
	a := s.Altitude
	return a != nil && !a.DEM && a.Tier == TierGood && IndependentSibling(own, s.Recording) && SameSpan(span, s.Span)
}

// altitudeGroupConflict reports whether this activity's recorded altitude
// disagrees with every counting sibling (countingAltitudeSibling): the own
// band [recording, loose count] of the gain or of the loss lies apart from
// that sibling's band by the soft elevation margin (bandsApart). At least
// one sibling must count. DEM altitude is not judged. Several independent
// recordings of the same time that agree with each other and not with this
// one show that this altitude record is wrong, however clean it looks on
// its own (a sensor drifting over minutes shows neither steps nor a start
// drift).
//
// Known limit: with a single counting sibling the test is symmetric. Two
// devices whose bands lie apart both lose their good altitude, each against
// the other, so neither gets the hard elevation rules nor the under-count
// hint. That is deliberate (contested altitude never gives impossible), but
// a device that counts wrong only now and then is not detected in such a
// pair.
func altitudeGroupConflict(ci CheckInput, er ElevationResult, own RecordingFingerprint, span TimeRange) bool {
	if !er.Available || ci.AltitudeIsDEM {
		return false
	}
	counting := 0
	for _, s := range ci.Siblings {
		if !countingAltitudeSibling(own, span, s) {
			continue
		}
		counting++
		a := s.Altitude
		if !bandsApart(er.GainM, er.LooseGainM, a.GainM, a.LooseGainM) && !bandsApart(er.LossM, er.LooseLossM, a.LossM, a.LooseLossM) {
			return false
		}
	}
	return counting > 0
}

// bandsApart reports whether two elevation bands [lo, hi] (a hi below lo
// is raised to lo) lie apart by the soft elevation margin: the lower band's
// upper edge and the upper band's lower edge differ by more than
// softElevRel × that upper edge and softElevAbsM.
func bandsApart(loA, hiA, loB, hiB float64) bool {
	hiA, hiB = max(hiA, loA), max(hiB, loB)
	switch {
	case loA > hiB:
		return softDiffers(loA, hiB, softElevRel, softElevAbsM)
	case loB > hiA:
		return softDiffers(loB, hiA, softElevRel, softElevAbsM)
	}
	return false
}

// elevationContradicted reports whether a counting sibling
// (countingAltitudeSibling) lies nearer the file than the replacement for
// every file value present (gain, and loss when both have one): the
// distance from the sibling's band to the file value is smaller than to the
// replacement. The group then does not confirm the replacement, so it is no
// automatic correction (finish). A sibling nearer the file on one value
// only, and on the other nearer the replacement, confirms neither.
func elevationContradicted(ci CheckInput, repl *Candidate, own RecordingFingerprint, span TimeRange) bool {
	g, l := ci.File.ElevationGainM, ci.File.ElevationLossM
	if repl.LossValue == nil {
		l = nil
	}
	if g == nil && l == nil {
		return false
	}
	for _, s := range ci.Siblings {
		if !countingAltitudeSibling(own, span, s) {
			continue
		}
		a := s.Altitude
		if g != nil && bandDistance(*g, a.GainM, a.LooseGainM) >= bandDistance(repl.Value, a.GainM, a.LooseGainM) {
			continue
		}
		if l != nil && bandDistance(*l, a.LossM, a.LooseLossM) >= bandDistance(*repl.LossValue, a.LossM, a.LooseLossM) {
			continue
		}
		return true
	}
	return false
}

// bandDistance is the distance of v from the band [lo, hi] (bandEdge); 0
// inside it.
func bandDistance(v, lo, hi float64) float64 {
	edge, inside := bandEdge(v, lo, hi)
	if inside {
		return 0
	}
	return math.Abs(v - edge)
}

// elevBandParams are the parameters of an elevation soft-rule hit: the file
// value, the recording candidate (the band's lower edge) and, when the band
// has one, its upper edge.
func elevBandParams(file, strict, loose float64) map[string]float64 {
	p := map[string]float64{ParamFileValue: file, ParamCandidateValue: strict}
	if !math.IsInf(loose, 1) {
		p[ParamBandUpper] = max(loose, strict)
	}
	return p
}

func checkMovingTime(ci CheckInput, e MetricEligibility, mt MovingTimeResult, gq Quality, frozen bool) MetricResult {
	m := MetricResult{Metric: MetricMovingTime, Eligibility: e, FileValue: ci.File.MovingTimeS, Candidates: []Candidate{}}
	var repl *Candidate
	// A moving time of zero (a device speed that never exceeds
	// deviceSpeedMovingMS, a receiver that never moved) describes no
	// activity: it is no candidate.
	if mt.Available && mt.Seconds > 0 && e.Status != EligibilityUnknown {
		q := gq
		if mt.Method == MovingMethodDeviceSpeed {
			// Derived inside the window like every candidate: a window
			// mismatch (carried by the GPS quality, which does not
			// otherwise apply here) makes it poor.
			q = Quality{Tier: TierFair, Reasons: []Reason{ReasonMovingDeviceSpeed}}
			if slices.Contains(gq.Reasons, ReasonWindowMismatch) {
				q = Quality{Tier: TierPoor, Reasons: []Reason{ReasonMovingDeviceSpeed, ReasonWindowMismatch}}
			}
		}
		m.Candidates = append(m.Candidates, Candidate{Source: SourceRecording, Value: mt.Seconds, Method: mt.Method, Quality: q})
		repl = &m.Candidates[0]
	}
	if e.Status != EligibilityUnknown && ci.File.MovingTimeS != nil {
		file := *ci.File.MovingTimeS
		var hard, soft []RuleHit
		if elapsed, ok := elapsedOf(ci); ok {
			if h, ok := ruleMovingElapsed(file, elapsed); ok {
				hard = append(hard, h)
			}
		}
		if repl != nil && repl.Quality.Tier == TierGood {
			if h, ok := ruleMovingBelow(file, repl.Value); ok {
				hard = append(hard, h)
			}
			// Only a device that counts less raises the hint: the
			// recording's stop gate leaves out slow movement that a device
			// counts as moving, so a higher device count is no evidence
			// (counting more than the elapsed time is the hard rule).
			if file < repl.Value && softDiffers(file, repl.Value, softMovingRel, softMovingAbsS) {
				soft = append(soft, RuleHit{Rule: RuleMovingDiffers, Params: map[string]float64{ParamFileValue: file, ParamCandidateValue: repl.Value}})
			}
		}
		m.Rules = append(hard, soft...)
	}
	// The recording moving time has no sibling to back it: only a standing
	// counter (counterBacks) or a file above the elapsed time.
	uncorroborated := false
	if repl != nil && ci.File.MovingTimeS != nil {
		uncorroborated = !hasHit(m.Rules, RuleMovingExceedsElapsed) && !counterBacks(frozen, *ci.File.MovingTimeS < repl.Value)
	}
	finish(&m, repl, ci.File.MovingTimeS != nil, false, uncorroborated)
	return m
}

func hasHit(hits []RuleHit, r RuleCode) bool {
	return slices.ContainsFunc(hits, func(h RuleHit) bool { return h.Rule == r })
}

// movingTimeIsElapsed reports whether the file moving time only repeats the
// elapsed time (FileValues.MovingTimeDerived): no moving time was imported.
func movingTimeIsElapsed(ci CheckInput) bool {
	if !ci.File.MovingTimeDerived || ci.File.MovingTimeS == nil {
		return false
	}
	elapsed, ok := elapsedOf(ci)
	return ok && math.Abs(*ci.File.MovingTimeS-elapsed) <= movingElapsedTolS
}

func elapsedOf(ci CheckInput) (float64, bool) {
	if ci.ElapsedS != nil {
		return *ci.ElapsedS, true
	}
	if ci.Start.IsZero() || ci.End.IsZero() {
		return 0, false
	}
	return ci.End.Sub(ci.Start).Seconds(), true
}

// finish sets the replacement, the verdict and the leading reason. A
// replacement the recording group contradicts (a counting sibling lies
// nearer the file value) is no replacement: it is not taken automatically,
// and a hard rule then gives impossible_unverified. An uncorroborated
// replacement (MetricResult.Uncorroborated) stays the replacement, but a
// hard rule gives impossible_unverified as well.
func finish(m *MetricResult, repl *Candidate, hasFile, contradicted, uncorroborated bool) {
	good := repl != nil && repl.Quality.Tier == TierGood && !contradicted
	if good {
		m.Replacement = repl.Source
		m.Uncorroborated = uncorroborated
	}
	m.Verdict = verdictFor(m.Eligibility, hasFile, m.Rules, good && !m.Uncorroborated)
	if m.Verdict == VerdictUnknown || m.Verdict == VerdictPlausible || len(m.Rules) == 0 {
		return
	}
	lead := m.Rules[0]
	m.ReasonCode = lead.Rule
	m.ReasonParams = maps.Clone(lead.Params)
	if m.ReasonParams == nil {
		m.ReasonParams = map[string]float64{}
	}
	if m.FileValue != nil {
		if _, ok := m.ReasonParams[ParamFileValue]; !ok {
			m.ReasonParams[ParamFileValue] = *m.FileValue
		}
	}
	if repl != nil {
		if _, ok := m.ReasonParams[ParamCandidateValue]; !ok {
			m.ReasonParams[ParamCandidateValue] = repl.Value
		}
	}
}
