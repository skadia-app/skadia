package valuecheck

import "testing"

func TestSuggestedSource(t *testing.T) {
	good, fair, poor := Quality{Tier: TierGood}, Quality{Tier: TierFair}, Quality{Tier: TierPoor}
	const sibA, sibB = "00000000-0000-4000-8000-00000000000a", "00000000-0000-4000-8000-00000000000b"
	cases := []struct {
		name    string
		mr      MetricResult
		wantSrc Source
		wantID  string
		wantOK  bool
	}{
		{
			name: "replacement wins",
			mr: MetricResult{
				Metric: MetricDistance, Replacement: SourceGPS, ReasonCode: RuleDistLowerBound,
				Candidates: []Candidate{{Source: SourceGroup, SourceActivityID: sibA, Value: 9000, Quality: good}, {Source: SourceGPS, Value: 9100, Quality: good}},
			},
			wantSrc: SourceGPS, wantOK: true,
		},
		{
			name: "group evidence picks the sibling of the rule hit",
			mr: MetricResult{
				Metric: MetricDistance, ReasonCode: RuleDistGroupEvidence,
				Candidates: []Candidate{
					{Source: SourceGPS, Value: 7000, Quality: poor},
					{Source: SourceGroup, SourceActivityID: sibA, Value: 9000, Quality: good},
					{Source: SourceGroup, SourceActivityID: sibB, Value: 9000, Quality: good},
				},
				Rules: []RuleHit{
					{Rule: RuleDistGroupEvidence, SourceActivityID: sibB, Params: map[string]float64{ParamSiblingValue: 9000}},
					{Rule: RuleDistGroupEvidence, SourceActivityID: sibA, Params: map[string]float64{ParamSiblingValue: 9000}},
				},
			},
			wantSrc: SourceGroup, wantID: sibB, wantOK: true,
		},
		{
			name: "group evidence without the sibling's candidate suggests nothing",
			mr: MetricResult{
				Metric: MetricDistance, ReasonCode: RuleDistGroupEvidence,
				Candidates: []Candidate{{Source: SourceGPS, Value: 7000, Quality: fair}, {Source: SourceGroup, SourceActivityID: sibA, Value: 9000, Quality: good}},
				Rules:      []RuleHit{{Rule: RuleDistGroupEvidence, SourceActivityID: sibB}},
			},
		},
		{
			name: "fair gps without replacement",
			mr: MetricResult{
				Metric: MetricDistance, ReasonCode: RuleDistLowerBound,
				Candidates: []Candidate{{Source: SourceGroup, SourceActivityID: sibA, Value: 9000, Quality: good}, {Source: SourceGPS, Value: 9100, Quality: fair}},
			},
			wantSrc: SourceGPS, wantOK: true,
		},
		{
			name: "poor natural candidate is not suggested",
			mr: MetricResult{
				Metric: MetricMovingTime, ReasonCode: RuleMovingExceedsElapsed,
				Candidates: []Candidate{{Source: SourceRecording, Value: 3000, Quality: poor}},
			},
		},
		{
			name: "natural candidate of zero is not suggested",
			mr: MetricResult{
				Metric: MetricDistance, ReasonCode: RuleDistLowerBound,
				Candidates: []Candidate{{Source: SourceGPS, Value: 0, Quality: fair}},
			},
		},
		{
			name: "group candidate of poor quality is not suggested",
			mr: MetricResult{
				Metric: MetricDistance, ReasonCode: RuleDistGroupEvidence,
				Candidates: []Candidate{{Source: SourceGroup, SourceActivityID: sibA, Value: 9000, Quality: poor}},
				Rules:      []RuleHit{{Rule: RuleDistGroupEvidence, SourceActivityID: sibA}},
			},
		},
		{
			name: "no candidate",
			mr:   MetricResult{Metric: MetricDistance, ReasonCode: RuleDistFrozen, Candidates: []Candidate{}},
		},
		{
			name: "elevation never dem",
			mr: MetricResult{
				Metric: MetricElevation, ReasonCode: RuleElevGainDiffers,
				Candidates: []Candidate{{Source: SourceDEM, Value: 500, LossValue: new(480.0), Quality: good}},
			},
		},
		{
			name: "elevation recording",
			mr: MetricResult{
				Metric: MetricElevation, Replacement: SourceRecording, ReasonCode: RuleElevGain,
				Candidates: []Candidate{{Source: SourceRecording, Value: 500, LossValue: new(480.0), Quality: good}},
			},
			wantSrc: SourceRecording, wantOK: true,
		},
		{
			name: "moving time recording",
			mr: MetricResult{
				Metric: MetricMovingTime, Replacement: SourceRecording, ReasonCode: RuleMovingDiffers,
				Candidates: []Candidate{{Source: SourceRecording, Value: 3000, Method: MovingMethodDeviceSpeed, Quality: good}},
			},
			wantSrc: SourceRecording, wantOK: true,
		},
	}
	for _, c := range cases {
		src, id, ok := SuggestedSource(c.mr)
		if src != c.wantSrc || id != c.wantID || ok != c.wantOK {
			t.Errorf("%s: got (%q, %q, %t), want (%q, %q, %t)", c.name, src, id, ok, c.wantSrc, c.wantID, c.wantOK)
		}
		if src == SourceDEM {
			t.Errorf("%s: suggested dem", c.name)
		}
	}
}
