package valuecheck

import (
	"testing"
	"time"
)

// fairOwnTrack is a walk whose own GPS is only fair (a 12 min gap), so
// sibling evidence is considered.
func fairOwnTrack() []genPos {
	a := genLine(0, 1, 3600, 0, 0, 1.2)
	la := lastPos(a)
	return append(a, genLine(la.sec+720, 1, 3600, 0, la.north+864, 1.2)...)
}

func timestampsOf(ps []genPos) []time.Time {
	ts := make([]time.Time, len(ps))
	for i, p := range ps {
		ts[i] = genTime(p.sec)
	}
	return ts
}

// A clean re-export of this activity is no evidence, also when the
// activity itself stores every row twice or carries rows outside its
// window: the fingerprint is built from the normalised samples inside the
// window, the same way for the activity and its siblings.
func TestCheckSiblingFingerprintNormalised(t *testing.T) {
	clean := fairOwnTrack()
	gps := CleanGPSDistance(genInput(clean), MotionOptions{}).TotalM
	span := TimeRange{Start: genTime(0), End: genTime(lastPos(clean).sec)}
	reexport := Sibling{ActivityID: "sib-1", GPSDistanceM: gps, GPSQuality: TierGood, GPSCoverage: 1, Span: span,
		Recording: RecordingFingerprint{DeviceID: "dev-a", Timestamps: timestampsOf(clean)}}

	doubled := make([]genPos, 0, 2*len(clean))
	for _, p := range clean {
		doubled = append(doubled, p, p)
	}
	// Fewer rows outside than windowMismatch tolerates, so the own
	// candidate keeps its tier.
	var outside []genPos
	for k := range 500 {
		outside = append(outside, genPos{sec: -500 + float64(k), north: -500 + float64(k)})
	}
	outside = append(outside, clean...)

	tests := []struct {
		name string
		ps   []genPos
	}{
		{"exact duplicate rows", doubled},
		{"rows outside the window", outside},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res := checkOf(tc.ps, func(ci *CheckInput) {
				ci.Start, ci.End = span.Start, span.End
				ci.File.DistanceM = new(1.12 * gps)
				ci.DeviceID = "dev-a"
				ci.Siblings = []Sibling{reexport}
			})
			if own := candidate(res.Distance, SourceGPS); own == nil || own.Quality.Tier != TierFair {
				t.Fatalf("own gps candidate = %+v, want fair", own)
			}
			if res.Distance.Verdict != VerdictPlausible || hasRule(res.Distance, RuleDistGroupEvidence) {
				t.Fatalf("verdict %s rules %+v, want plausible (re-export is no evidence)", res.Distance.Verdict, res.Distance.Rules)
			}
		})
	}
}

func TestFingerprintUsesNormalisedSamples(t *testing.T) {
	clean := genLine(0, 1, 600, 0, 0, 1.2)
	want := Fingerprint(genInput(clean), "dev-a")
	if want.DeviceID != "dev-a" || len(want.Timestamps) != len(clean) {
		t.Fatalf("clean fingerprint = %s / %d timestamps, want dev-a / %d", want.DeviceID, len(want.Timestamps), len(clean))
	}

	var ps []genPos
	ps = append(ps, genLine(-100, 1, 100, 0, -120, 1.2)...) // before the window
	for _, p := range clean {
		ps = append(ps, p, p) // every row stored twice
	}
	ps = append(ps, genLine(600, 1, 100, 0, 720, 1.2)...) // after the window
	in := Input{Points: genPoints(ps), Start: genTime(0), End: genTime(599)}
	got := Fingerprint(in, "dev-a")
	if len(got.Timestamps) != len(want.Timestamps) {
		t.Fatalf("fingerprint has %d timestamps, want %d", len(got.Timestamps), len(want.Timestamps))
	}
	for i := range got.Timestamps {
		if !got.Timestamps[i].Equal(want.Timestamps[i]) {
			t.Fatalf("timestamp %d = %s, want %s", i, got.Timestamps[i], want.Timestamps[i])
		}
	}

	// Distinct samples sharing a stored second are real samples and stay.
	sub := []genPos{{sec: 0}, {sec: 0, north: 0.5}, {sec: 1, north: 1}}
	if fp := Fingerprint(genInput(sub), ""); len(fp.Timestamps) != 3 {
		t.Fatalf("sub-second fingerprint has %d timestamps, want 3", len(fp.Timestamps))
	}
}
