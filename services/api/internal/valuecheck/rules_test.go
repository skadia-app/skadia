package valuecheck

import (
	"testing"
	"time"
)

func TestHardRuleBoundaries(t *testing.T) {
	tests := []struct {
		name string
		hit  func() bool
		want bool
	}{
		// file < LB − max(3 % of LB, 300 m)
		{"lower bound: margin 300 m fires", func() bool { _, ok := ruleLowerBound(9699, 10000); return ok }, true},
		{"lower bound: margin 300 m at the edge", func() bool { _, ok := ruleLowerBound(9700, 10000); return ok }, false},
		{"lower bound: margin 3 % fires", func() bool { _, ok := ruleLowerBound(19399, 20000); return ok }, true},
		{"lower bound: margin 3 % at the edge", func() bool { _, ok := ruleLowerBound(19400, 20000); return ok }, false},

		// frozen displacement ≥ max(300 m, 5 % of gps)
		{"frozen: 300 m floor reached", func() bool {
			_, ok := ruleFrozen(FrozenStats{Points: 9, DisplacementM: 300}, 3700, []float64{4000})
			return ok
		}, true},
		{"frozen: below the 300 m floor", func() bool {
			_, ok := ruleFrozen(FrozenStats{Points: 9, DisplacementM: 299.9}, 3700, []float64{4000})
			return ok
		}, false},
		{"frozen: 5 % reached", func() bool {
			_, ok := ruleFrozen(FrozenStats{Points: 9, DisplacementM: 500}, 9500, []float64{10000})
			return ok
		}, true},
		{"frozen: file short by less than the threshold", func() bool {
			_, ok := ruleFrozen(FrozenStats{Points: 9, DisplacementM: 900}, 9501, []float64{10000})
			return ok
		}, false},
		{"frozen: file short against every lift reference", func() bool {
			_, ok := ruleFrozen(FrozenStats{Points: 9, DisplacementM: 900}, 9000, []float64{10000, 9400})
			return ok
		}, false},
		{"frozen: below 5 %", func() bool {
			_, ok := ruleFrozen(FrozenStats{Points: 9, DisplacementM: 499}, 9500, []float64{10000})
			return ok
		}, false},

		// file gain < bound (max rise less margin, drift and transients)
		{"elevation gain fires", func() bool { _, ok := ruleElevGain(789, 820, 790, 800); return ok }, true},
		{"elevation gain at the edge", func() bool { _, ok := ruleElevGain(790, 820, 790, 800); return ok }, false},
		{"elevation loss fires", func() bool { _, ok := ruleElevLoss(589, 610, 590, 600); return ok }, true},
		{"elevation loss at the edge", func() bool { _, ok := ruleElevLoss(590, 610, 590, 600); return ok }, false},
		// The recording candidate falls below the same bound: the bound and
		// the recording disagree, so the file is not shown impossible.
		{"elevation gain: recording below the bound", func() bool { _, ok := ruleElevGain(700, 789, 790, 800); return ok }, false},
		{"elevation gain: recording at the bound", func() bool { _, ok := ruleElevGain(700, 790, 790, 800); return ok }, true},
		{"elevation loss: recording below the bound", func() bool { _, ok := ruleElevLoss(500, 589, 590, 600); return ok }, false},

		// file > elapsed (1 s rounding tolerance)
		{"moving above elapsed fires", func() bool { _, ok := ruleMovingElapsed(3602, 3600); return ok }, true},
		{"moving above elapsed within rounding", func() bool { _, ok := ruleMovingElapsed(3601, 3600); return ok }, false},

		// file < recording × 0.5
		{"moving below half the recording fires", func() bool { _, ok := ruleMovingBelow(4999, 10000); return ok }, true},
		{"moving at half the recording", func() bool { _, ok := ruleMovingBelow(5000, 10000); return ok }, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.hit(); got != tc.want {
				t.Fatalf("fired = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSoftRuleBoundaries(t *testing.T) {
	tests := []struct {
		name      string
		file, ref float64
		rel, abs  float64
		want      bool
	}{
		{"distance: relative margin fires", 10801, 10000, softDistRel, softDistAbsM, true},
		{"distance: relative margin edge", 10800, 10000, softDistRel, softDistAbsM, false},
		{"distance: absolute margin fires", 2301, 2000, softDistRel, softDistAbsM, true},
		{"distance: absolute margin edge", 2300, 2000, softDistRel, softDistAbsM, false},
		{"distance: under-reporting fires", 9199, 10000, softDistRel, softDistAbsM, true},
		{"moving: relative margin fires", 12001, 10000, softMovingRel, softMovingAbsS, true},
		{"moving: relative margin edge", 12000, 10000, softMovingRel, softMovingAbsS, false},
		{"moving: absolute margin fires", 2601, 2000, softMovingRel, softMovingAbsS, true},
		{"moving: absolute margin edge", 2600, 2000, softMovingRel, softMovingAbsS, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := softDiffers(tc.file, tc.ref, tc.rel, tc.abs); got != tc.want {
				t.Fatalf("softDiffers(%v, %v) = %v, want %v", tc.file, tc.ref, got, tc.want)
			}
		})
	}
}

func TestElevationSoftDiffers(t *testing.T) {
	// Only a file value below the recording candidate is a hint; the
	// margin is 15 % of the candidate and 50 m.
	tests := []struct {
		name         string
		file, strict float64
		want         bool
	}{
		{"below: relative margin fires", 339, 400, true},
		{"below: relative margin edge", 340, 400, false},
		{"below: absolute margin fires", 149, 200, true},
		{"below: absolute margin edge", 150, 200, false},
		{"near the candidate", 401, 400, false},
		{"far above stays plausible", 10000, 400, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := elevSoftDiffers(tc.file, tc.strict); got != tc.want {
				t.Fatalf("elevSoftDiffers(%v, %v) = %v, want %v", tc.file, tc.strict, got, tc.want)
			}
		})
	}
}

func TestOutsideBand(t *testing.T) {
	// Outside the band [lo, hi] the margin is 15 % of the nearer edge and
	// 50 m.
	tests := []struct {
		name      string
		v, lo, hi float64
		want      bool
	}{
		{"below: relative margin fires", 339, 400, 700, true},
		{"below: relative margin edge", 340, 400, 700, false},
		{"inside the band", 1200, 400, 1300, false},
		{"above: relative margin fires", 576, 400, 500, true},
		{"above: relative margin edge", 575, 400, 500, false},
		{"above: absolute margin fires", 251, 100, 200, true},
		{"above: absolute margin edge", 250, 100, 200, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := outsideBand(tc.v, tc.lo, tc.hi); got != tc.want {
				t.Fatalf("outsideBand(%v, %v, %v) = %v, want %v", tc.v, tc.lo, tc.hi, got, tc.want)
			}
		})
	}
}

func TestIndependentSibling(t *testing.T) {
	ts := func(n, skip int, shift time.Duration) []time.Time {
		out := make([]time.Time, 0, n)
		for i := skip; i < n; i++ {
			out = append(out, genT0.Add(time.Duration(i)*time.Second+shift))
		}
		return out
	}
	own := RecordingFingerprint{DeviceID: "dev-a", Timestamps: ts(1000, 0, 0)}
	tests := []struct {
		name string
		sib  RecordingFingerprint
		want bool
	}{
		{"different device", RecordingFingerprint{DeviceID: "dev-b", Timestamps: ts(1000, 0, 0)}, true},
		{"re-export of the same points", RecordingFingerprint{DeviceID: "dev-a", Timestamps: ts(1000, 0, 0)}, false},
		{"re-export without device ids", RecordingFingerprint{Timestamps: ts(1000, 0, 0)}, false},
		{"10 % of timestamps differ", RecordingFingerprint{DeviceID: "dev-a", Timestamps: ts(1000, 100, 0)}, true},
		{"9.9 % of timestamps differ", RecordingFingerprint{DeviceID: "dev-a", Timestamps: ts(1000, 99, 0)}, false},
		{"shifted timestamps", RecordingFingerprint{DeviceID: "dev-a", Timestamps: ts(1000, 0, 500*time.Millisecond)}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := IndependentSibling(own, tc.sib); got != tc.want {
				t.Fatalf("IndependentSibling = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSameSpan(t *testing.T) {
	at := func(s int) time.Time { return genT0.Add(time.Duration(s) * time.Second) }
	own := TimeRange{Start: at(0), End: at(1000)}
	tests := []struct {
		name string
		sib  TimeRange
		want bool
	}{
		{"identical", own, true},
		{"90 % overlap", TimeRange{Start: at(100), End: at(1000)}, true},
		{"89.9 % overlap", TimeRange{Start: at(101), End: at(1000)}, false},
		{"longer sibling", TimeRange{Start: at(0), End: at(1200)}, false},
		{"disjoint", TimeRange{Start: at(2000), End: at(3000)}, false},
		{"empty sibling", TimeRange{}, false},
		{"zero-length sibling", TimeRange{Start: at(10), End: at(10)}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := SameSpan(own, tc.sib); got != tc.want {
				t.Fatalf("SameSpan = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestSoftDiffersAllSameSide: with unknown lift inclusion the file is
// compared with the GPS distance with and without lifts. A file between
// them is the open lift question (§6.3), no hint; only a file beyond the
// margin on the same side of both references is.
func TestSoftDiffersAllSameSide(t *testing.T) {
	const gross, lift = 30000.0, 8000.0 // net 22 000 m
	refs := distanceRefs(gross, lift, LiftsUnknown)
	tests := []struct {
		name string
		file float64
		want bool
	}{
		{"between net and gross", 26000, false},
		{"near the net distance", 22500, false},
		{"below both", 19500, true},
		{"above both", 33000, true},
		{"above both, within the margin of gross", 31000, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := softDiffersAll(tc.file, refs, softDistRel, softDistAbsM); got != tc.want {
				t.Fatalf("softDiffersAll(%v, %v) = %t, want %t", tc.file, refs, got, tc.want)
			}
		})
	}
	// The own band reads the same: a file between the readings agrees.
	ci := CheckInput{LiftInclusion: LiftsUnknown}
	d := DistanceResult{TotalM: gross, LooseM: gross, LiftM: lift}
	if !distanceInBand(ci, 26000, d) || distanceInBand(ci, 19500, d) {
		t.Fatalf("distanceInBand: between %t, below %t; want true, false", distanceInBand(ci, 26000, d), distanceInBand(ci, 19500, d))
	}
	if softDiffersAll(19500, nil, softDistRel, softDistAbsM) {
		t.Fatal("no reference must never fire")
	}

	// The recording-group evidence reads a partner the same way: a file
	// between the partner's distance without and with the own lift
	// distance is no evidence, a file below both is.
	t0 := time.Date(2026, 1, 10, 9, 0, 0, 0, time.UTC)
	span := TimeRange{Start: t0, End: t0.Add(4 * time.Hour)}
	partner := Sibling{
		ActivityID: "b", GPSDistanceM: gross, GPSLooseM: gross, GPSQuality: TierGood,
		Recording: RecordingFingerprint{DeviceID: "dev-b"}, Span: span,
	}
	ci.Siblings = []Sibling{partner}
	own := RecordingFingerprint{DeviceID: "dev-a"}
	if hits := siblingEvidence(ci, own, span, 26000, TierFair, lift); len(hits) != 0 {
		t.Fatalf("file between the partner's readings: %+v, want no evidence", hits)
	}
	hits := siblingEvidence(ci, own, span, 19500, TierFair, lift)
	if len(hits) != 1 || hits[0].Rule != RuleDistGroupEvidence || hits[0].SourceActivityID != "b" {
		t.Fatalf("file below the partner's readings: %+v, want dist_group_evidence from b", hits)
	}
}
