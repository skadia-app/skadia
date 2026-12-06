package valuecheck

import "maps"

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
}

// ActivityFlags are the activity facts eligibility needs beyond the stream.
type ActivityFlags struct {
	IsManual, IsVirtual, IsIndoor bool
	WaterSport, OpenWater         bool
	MultisportParent              bool
	DistanceFromSensor            bool
}

// Sibling is another member of the same recording group.
type Sibling struct {
	ActivityID   string
	GPSDistanceM float64
	GPSQuality   Tier
	Recording    RecordingFingerprint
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
}

// GPSSummary carries the GPS figures behind the distance result.
type GPSSummary struct {
	Quality
	Coverage        float64  `json:"coverage"`
	RejectedShare   float64  `json:"rejected_share"`
	StationaryShare float64  `json:"stationary_share"`
	LargestGapS     float64  `json:"largest_gap_s"`
	MeanAccuracyM   *float64 `json:"mean_accuracy_m,omitempty"`
	FixCount        int      `json:"fix_count"`
	TotalM          float64  `json:"total_m"`
	LowerBoundM     float64  `json:"lower_bound_m"`
	// LowerBoundChecked is false when H-dist-lower-bound was skipped
	// (lift inclusion of the file distance unknown, or no GPS).
	LowerBoundChecked bool        `json:"lower_bound_checked"`
	LiftDistanceM     float64     `json:"lift_distance_m"`
	Frozen            FrozenStats `json:"frozen"`
}

// AltitudeSummary carries the altitude figures behind the elevation result.
type AltitudeSummary struct {
	AltitudeQuality
	MaxRiseM float64 `json:"max_rise_m"`
	MaxDropM float64 `json:"max_drop_m"`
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
}

// Check derives the candidates, rules and verdicts for distance, elevation
// and moving time of one activity.
func Check(ci CheckInput) Result {
	in := ci.Input
	d := CleanGPSDistance(in)
	gq := AssessGPS(in, d)
	er := DeriveElevation(in, ci.AltitudeIsDEM)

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
		LiftDistanceM:   liftDistance(in, d.CumulativeM),
		Frozen:          DeviceFrozen(in, d),
	}
	res := Result{AlgorithmVersion: AlgorithmVersion, GPS: gps}
	res.Distance = checkDistance(ci, elig.Distance, d, gps)

	if er.Available {
		res.Altitude = &AltitudeSummary{AltitudeQuality: er.Quality, MaxRiseM: er.MaxRiseM, MaxDropM: er.MaxDropM}
	}
	res.Elevation = checkElevation(ci, elig.Elevation, er)

	vertical := er.Available && (er.Quality.Source == "barometric" || er.Quality.Source == "likely_barometric")
	mt := RecordingMovingTime(in, d, MovingTimeOptions{
		Vertical:          vertical,
		PreferDeviceSpeed: ci.Flags.IsIndoor || ci.Flags.IsVirtual,
	})
	res.MovingTime = checkMovingTime(ci, elig.MovingTime, mt, gq.Quality)
	return res
}

func checkDistance(ci CheckInput, e MetricEligibility, d DistanceResult, gps *GPSSummary) MetricResult {
	m := MetricResult{Metric: MetricDistance, Eligibility: e, FileValue: ci.File.DistanceM, Candidates: []Candidate{}}
	if d.FixCount > 0 {
		m.Candidates = append(m.Candidates, Candidate{Source: SourceGPS, Value: d.TotalM, Quality: gps.Quality})
	}
	for _, s := range ci.Siblings {
		m.Candidates = append(m.Candidates, Candidate{
			Source: SourceGroup, SourceActivityID: s.ActivityID, Value: s.GPSDistanceM, Quality: Quality{Tier: s.GPSQuality},
		})
	}
	var repl *Candidate
	if d.FixCount > 0 {
		repl = &m.Candidates[0]
	}

	if e.Status != EligibilityUnknown && ci.File.DistanceM != nil {
		file := *ci.File.DistanceM
		var hard, soft []RuleHit
		if d.FixCount > 0 {
			if gps.Frozen.Checked {
				if h, ok := ruleFrozen(gps.Frozen, d.TotalM); ok {
					hard = append(hard, h)
				}
			}
			lifts := len(ci.Lifts) > 0
			if !lifts || ci.LiftInclusion == LiftsIncluded || ci.LiftInclusion == LiftsExcluded {
				gps.LowerBoundChecked = true
				lb := d.LowerBoundM
				if lifts && ci.LiftInclusion == LiftsExcluded {
					lb = max(0, lb-gps.LiftDistanceM)
				}
				if h, ok := ruleLowerBound(file, lb); ok {
					hard = append(hard, h)
				}
			}
			if gps.Tier == TierGood && softDiffersAll(file, distanceRefs(d.TotalM, gps.LiftDistanceM, ci.LiftInclusion), softDistRel, softDistAbsM) {
				soft = append(soft, RuleHit{Rule: RuleDistDiffers, Params: map[string]float64{ParamFileValue: file, ParamCandidateValue: d.TotalM}})
			}
		}
		own := ownFingerprint(ci)
		for _, s := range ci.Siblings {
			if s.GPSQuality != TierGood || !IndependentSibling(own, s.Recording) {
				continue
			}
			if softDiffersAll(file, distanceRefs(s.GPSDistanceM, gps.LiftDistanceM, ci.LiftInclusion), softDistRel, softDistAbsM) {
				soft = append(soft, RuleHit{
					Rule:             RuleDistGroupEvidence,
					Params:           map[string]float64{ParamFileValue: file, ParamSiblingValue: s.GPSDistanceM},
					SourceActivityID: s.ActivityID,
				})
			}
		}
		m.Rules = append(hard, soft...)
	}
	finish(&m, repl, ci.File.DistanceM != nil)
	return m
}

func ownFingerprint(ci CheckInput) RecordingFingerprint {
	fp := RecordingFingerprint{DeviceID: ci.DeviceID}
	for i := range ci.Points {
		fp.Timestamps = append(fp.Timestamps, ci.Points[i].Time)
	}
	return fp
}

func checkElevation(ci CheckInput, e MetricEligibility, er ElevationResult) MetricResult {
	m := MetricResult{
		Metric: MetricElevation, Eligibility: e, Candidates: []Candidate{},
		FileValue: ci.File.ElevationGainM, FileLossValue: ci.File.ElevationLossM,
	}
	var repl *Candidate
	if er.Available {
		src := SourceRecording
		if ci.AltitudeIsDEM {
			src = SourceDEM
		}
		m.Candidates = append(m.Candidates, Candidate{Source: src, Value: er.GainM, LossValue: new(er.LossM), Quality: er.Quality.Quality})
		if src == SourceRecording {
			repl = &m.Candidates[0]
		}
	}
	hasFile := ci.File.ElevationGainM != nil || ci.File.ElevationLossM != nil
	if e.Status != EligibilityUnknown && hasFile && er.Available {
		good := er.Quality.Tier == TierGood
		var hard, soft []RuleHit
		if g := ci.File.ElevationGainM; g != nil {
			if good {
				if h, ok := ruleElevGain(*g, er.MaxRiseM); ok {
					hard = append(hard, h)
				}
				if softDiffers(*g, er.GainM, softElevRel, softElevAbsM) {
					soft = append(soft, RuleHit{Rule: RuleElevGainDiffers, Params: map[string]float64{ParamFileValue: *g, ParamCandidateValue: er.GainM}})
				}
			}
		}
		if l := ci.File.ElevationLossM; l != nil {
			if good {
				if h, ok := ruleElevLoss(*l, er.MaxDropM); ok {
					hard = append(hard, h)
				}
				if softDiffers(*l, er.LossM, softElevRel, softElevAbsM) {
					soft = append(soft, RuleHit{Rule: RuleElevLossDiffers, Params: map[string]float64{ParamFileValue: *l, ParamCandidateValue: er.LossM}})
				}
			}
		}
		m.Rules = append(hard, soft...)
	}
	finish(&m, repl, hasFile)
	return m
}

func checkMovingTime(ci CheckInput, e MetricEligibility, mt MovingTimeResult, gq Quality) MetricResult {
	m := MetricResult{Metric: MetricMovingTime, Eligibility: e, FileValue: ci.File.MovingTimeS, Candidates: []Candidate{}}
	var repl *Candidate
	if mt.Available {
		q := gq
		if mt.Method == MovingMethodDeviceSpeed {
			q = Quality{Tier: TierFair, Reasons: []Reason{ReasonMovingDeviceSpeed}}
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
			if softDiffers(file, repl.Value, softMovingRel, softMovingAbsS) {
				soft = append(soft, RuleHit{Rule: RuleMovingDiffers, Params: map[string]float64{ParamFileValue: file, ParamCandidateValue: repl.Value}})
			}
		}
		m.Rules = append(hard, soft...)
	}
	finish(&m, repl, ci.File.MovingTimeS != nil)
	return m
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

// finish sets the replacement, the verdict and the leading reason.
func finish(m *MetricResult, repl *Candidate, hasFile bool) {
	good := repl != nil && repl.Quality.Tier == TierGood
	if good {
		m.Replacement = repl.Source
	}
	m.Verdict = verdictFor(m.Eligibility, hasFile, m.Rules, good)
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
