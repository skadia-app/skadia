package valuecheck

import (
	"math"
	"testing"
	"time"
)

// The straight lines across fix gaps are reported apart from the total;
// nothing is bridged across a timer pause.
func TestCleanGPSDistanceBridged(t *testing.T) {
	ps, _, _ := gapLiftTrack() // one gap of 360 s across 3000 m
	in := genInput(ps)
	d := CleanGPSDistance(in, MotionOptions{})
	if math.Abs(d.BridgedM-3000) > 1 {
		t.Fatalf("bridged = %.1f, want 3000 (total %.1f)", d.BridgedM, d.TotalM)
	}
	in.Paused = []TimeRange{{Start: genTime(2999), End: genTime(3359)}}
	if d := CleanGPSDistance(in, MotionOptions{}); d.BridgedM != 0 {
		t.Fatalf("bridged across a pause = %.1f, want 0", d.BridgedM)
	}
}

// A sibling whose GPS total rests on straight lines across fix gaps did
// not measure that part. A recording exported without its timer pauses
// shows the movement during them as gaps, and the straight lines count
// distance the activity never recorded. Such a sibling is neither a group
// candidate nor evidence.
func TestCheckBridgedSiblingIsNoCandidate(t *testing.T) {
	a := genLine(0, 1, 3600, 0, 0, 1.2)
	la := lastPos(a)
	b := genLine(la.sec+720, 1, 3600, 0, la.north+864, 1.2)
	ps := append(a, b...)
	gps := CleanGPSDistance(genInput(ps), MotionOptions{}).TotalM
	ownTS := make([]time.Time, len(ps))
	for i, p := range ps {
		ownTS[i] = genTime(p.sec)
	}
	span := TimeRange{Start: ownTS[0], End: ownTS[len(ownTS)-1]}
	sib := func(bridged float64) Sibling {
		return Sibling{ActivityID: "sib-1", GPSDistanceM: gps, GPSBridgedM: bridged, GPSQuality: TierGood, GPSCoverage: 1, Span: span,
			Recording: RecordingFingerprint{DeviceID: "dev-b", Timestamps: ownTS}}
	}
	tests := []struct {
		name      string
		bridged   float64
		candidate bool
		verdict   Verdict
	}{
		{"bridges within the soft margin", 0.05 * gps, true, VerdictNotable},
		{"bridges within the absolute margin", 290, true, VerdictNotable},
		{"bridges beyond both margins", 0.5 * gps, false, VerdictPlausible},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res := checkOf(ps, func(ci *CheckInput) {
				ci.File.DistanceM = new(1.12 * gps)
				ci.DeviceID = "dev-a"
				ci.Siblings = []Sibling{sib(tc.bridged)}
			})
			d := res.Distance
			if got := candidate(d, SourceGroup) != nil; got != tc.candidate {
				t.Fatalf("group candidate offered = %v, want %v", got, tc.candidate)
			}
			if d.Verdict != tc.verdict {
				t.Fatalf("verdict %s rules %+v, want %s", d.Verdict, d.Rules, tc.verdict)
			}
		})
	}
}
