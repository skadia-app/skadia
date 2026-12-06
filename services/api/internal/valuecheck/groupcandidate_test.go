package valuecheck

import (
	"testing"
	"time"
)

// A group candidate stands for this activity's distance, so the sibling
// must have measured the same span (SameSpan) and must itself have GPS by
// the eligibility rule (coverage ≥ minGPSCoverage). A sibling that covers
// only part of the activity, or whose fixes lie almost all outside its own
// window, measured a different distance; scaling this activity to it would
// give a wrong total.
func TestCheckGroupCandidateGate(t *testing.T) {
	ps := genLine(0, 1, 7200, 0, 0, 1.2)
	gps := CleanGPSDistance(genInput(ps), MotionOptions{}).TotalM
	span := TimeRange{Start: genTime(0), End: genTime(lastPos(ps).sec)}
	half := TimeRange{Start: span.Start, End: span.Start.Add(span.End.Sub(span.Start) / 2)}
	sib := func(value, coverage float64, tier Tier, sp TimeRange) Sibling {
		return Sibling{ActivityID: "sib-1", GPSDistanceM: value, GPSQuality: tier, GPSCoverage: coverage, Span: sp,
			Recording: RecordingFingerprint{DeviceID: "dev-b", Timestamps: []time.Time{span.Start}}}
	}
	tests := []struct {
		name      string
		sib       Sibling
		candidate bool
	}{
		{"same span, measured", sib(0.97*gps, 1, TierGood, span), true},
		{"same span, fair coverage", sib(0.97*gps, 0.6, TierFair, span), true},
		{"partial sibling", sib(0.5*gps, 1, TierGood, half), false},
		{"sibling without a span", sib(gps, 1, TierGood, TimeRange{}), false},
		{"tiny broken sibling", sib(12, 0.01, TierPoor, span), false},
		{"sibling below the GPS coverage of eligibility", sib(0.15*gps, minGPSCoverage-0.01, TierPoor, span), false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res := checkOf(ps, func(ci *CheckInput) {
				ci.File.DistanceM = new(gps)
				ci.DeviceID = "dev-a"
				ci.Siblings = []Sibling{tc.sib}
			})
			if got := candidate(res.Distance, SourceGroup) != nil; got != tc.candidate {
				t.Fatalf("group candidate offered = %v, want %v (%+v)", got, tc.candidate, res.Distance.Candidates)
			}
		})
	}
}
