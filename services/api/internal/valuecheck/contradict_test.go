package valuecheck

import (
	"testing"
	"time"
)

// TestDistanceContradicted: a counting sibling contradicts the replacement
// when its band, read like the file, lies nearer the file than the
// replacement.
func TestDistanceContradicted(t *testing.T) {
	span := TimeRange{Start: genT0, End: genT0.Add(2 * time.Hour)}
	own := RecordingFingerprint{DeviceID: "dev-a"}
	sib := func(gps, loose float64) Sibling {
		return Sibling{
			ActivityID: "b", GPSDistanceM: gps, GPSLooseM: loose, GPSQuality: TierGood, GPSCoverage: 1,
			Span: span, Recording: RecordingFingerprint{DeviceID: "dev-b"},
		}
	}
	tests := []struct {
		name             string
		s                Sibling
		inc              LiftInclusion
		file, repl, lift float64
		want             bool
	}{
		{"file nearer the sibling's distance", sib(10000, 10000), LiftsUnknown, 10100, 9000, 0, true},
		{"replacement nearer the sibling's distance", sib(10000, 10000), LiftsUnknown, 12000, 10100, 0, false},
		// Inside the sibling's band [GPS, loose] the file agrees with it,
		// although it lies farther from its cleaned distance than the
		// replacement below the band.
		{"file inside the sibling's band", sib(10000, 12000), LiftsUnknown, 11800, 9000, 0, true},
		{"both inside the sibling's band", sib(10000, 12000), LiftsUnknown, 11800, 10100, 0, false},
		// The file leaves out 5 km of lifts that the gross GPS distances
		// hold: like for like it matches the sibling.
		{"file without lifts, lifts excluded", sib(20000, 20000), LiftsExcluded, 15000, 17000, 5000, true},
		{"file without lifts, inclusion unknown", sib(20000, 20000), LiftsUnknown, 15000, 17000, 5000, true},
		{"file without lifts, lifts included", sib(20000, 20000), LiftsIncluded, 15000, 17000, 5000, false},
		{"file with lifts, inclusion unknown", sib(20000, 20000), LiftsUnknown, 20000, 20000, 5000, false},
		{"sibling not counting (fair)", func() Sibling { s := sib(10000, 10000); s.GPSQuality = TierFair; return s }(), LiftsUnknown, 10100, 9000, 0, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ci := CheckInput{LiftInclusion: tc.inc, Siblings: []Sibling{tc.s}}
			if got := distanceContradicted(ci, own, span, tc.file, tc.repl, tc.lift); got != tc.want {
				t.Fatalf("contradicted = %t, want %t", got, tc.want)
			}
		})
	}
}
