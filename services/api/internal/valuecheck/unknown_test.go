package valuecheck

import (
	"math"
	"testing"
)

// A metric whose eligibility is unknown carries no candidate and no
// replacement, so no value is ever offered for an unchecked metric.
func TestCheckUnknownMetricHasNoCandidates(t *testing.T) {
	withSpeedAlt := func(noGPS bool) Input {
		ps := genLine(0, 1, 1200, 0, 0, 1.0)
		for i := range ps {
			ps[i].noGPS = noGPS
			ps[i].altitudeM, ps[i].hasAltitude = 400+0.05*float64(i), true
		}
		in := genInput(ps)
		for i := range in.Points {
			v := 1.0
			in.Points[i].SpeedMS = &v
		}
		return in
	}
	files := FileValues{DistanceM: new(1200.0), ElevationGainM: new(60.0), ElevationLossM: new(0.0), MovingTimeS: new(1100.0)}
	sib := Sibling{ActivityID: "sib-1", GPSDistanceM: 1200, GPSQuality: TierGood, GPSCoverage: 1,
		Recording: RecordingFingerprint{DeviceID: "dev-b"}}

	tests := []struct {
		name  string
		in    Input
		flags ActivityFlags
	}{
		{"outdoor without GPS", withSpeedAlt(true), ActivityFlags{}},
		{"indoor with positions", withSpeedAlt(false), ActivityFlags{IsIndoor: true}},
		{"manual", withSpeedAlt(false), ActivityFlags{IsManual: true}},
		{"pool swim", withSpeedAlt(true), ActivityFlags{WaterSport: true}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res := Check(CheckInput{Input: tc.in, File: files, Flags: tc.flags, DeviceID: "dev-a", Siblings: []Sibling{sib}})
			for _, m := range []MetricResult{res.Distance, res.Elevation, res.MovingTime} {
				if m.Eligibility.Status != EligibilityUnknown {
					continue
				}
				if len(m.Candidates) != 0 || m.Replacement != "" || m.Verdict != VerdictUnknown {
					t.Fatalf("%s unknown but candidates %+v replacement %q verdict %s", m.Metric, m.Candidates, m.Replacement, m.Verdict)
				}
				if m.Candidates == nil {
					t.Fatalf("%s candidates nil, want empty list", m.Metric)
				}
			}
		})
	}

	// Still offered when checked: indoor moving time from device speed.
	res := Check(CheckInput{Input: withSpeedAlt(false), File: files, Flags: ActivityFlags{IsIndoor: true}})
	if res.MovingTime.Eligibility.Status != EligibilityChecked {
		t.Fatalf("indoor moving eligibility = %+v, want checked", res.MovingTime.Eligibility)
	}
	if c := candidate(res.MovingTime, SourceRecording); c == nil || c.Method != MovingMethodDeviceSpeed || math.Abs(c.Value-1199) > 1 {
		t.Fatalf("indoor moving candidate = %+v, want device speed ≈ 1199 s", c)
	}
	// And the outdoor no-GPS activity keeps its elevation candidate.
	res = Check(CheckInput{Input: withSpeedAlt(true), File: files})
	if res.Elevation.Eligibility.Status != EligibilityChecked || candidate(res.Elevation, SourceRecording) == nil {
		t.Fatalf("no-GPS elevation = %+v, want checked with a recording candidate", res.Elevation)
	}
}
