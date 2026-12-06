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
		{"frozen: 300 m floor reached", func() bool { _, ok := ruleFrozen(FrozenStats{Points: 9, DisplacementM: 300}, 4000); return ok }, true},
		{"frozen: below the 300 m floor", func() bool { _, ok := ruleFrozen(FrozenStats{Points: 9, DisplacementM: 299.9}, 4000); return ok }, false},
		{"frozen: 5 % reached", func() bool { _, ok := ruleFrozen(FrozenStats{Points: 9, DisplacementM: 500}, 10000); return ok }, true},
		{"frozen: below 5 %", func() bool { _, ok := ruleFrozen(FrozenStats{Points: 9, DisplacementM: 499}, 10000); return ok }, false},

		// file gain < max rise − 10 m
		{"elevation gain fires", func() bool { _, ok := ruleElevGain(789, 800); return ok }, true},
		{"elevation gain at the edge", func() bool { _, ok := ruleElevGain(790, 800); return ok }, false},
		{"elevation loss fires", func() bool { _, ok := ruleElevLoss(589, 600); return ok }, true},
		{"elevation loss at the edge", func() bool { _, ok := ruleElevLoss(590, 600); return ok }, false},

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
		{"elevation: relative margin fires", 461, 400, softElevRel, softElevAbsM, true},
		{"elevation: relative margin edge", 460, 400, softElevRel, softElevAbsM, false},
		{"elevation: absolute margin fires", 251, 200, softElevRel, softElevAbsM, true},
		{"elevation: absolute margin edge", 250, 200, softElevRel, softElevAbsM, false},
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
