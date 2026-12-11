package valuecheck

import "testing"

func TestCheckPlatformElevationTotalsRaiseNoHint(t *testing.T) {
	ps := genUpDown(711, 790, 790)
	ref := checkOf(ps, nil).Elevation.Candidates[0]
	tests := []struct {
		name     string
		gain     float64
		platform bool
		want     Verdict
	}{
		{"platform total far from a confirmed sibling", 1.6 * ref.Value, true, VerdictPlausible},
		{"device total far from a confirmed sibling", 1.6 * ref.Value, false, VerdictNotable},
		{"platform total below the hard bound", 0.3 * ref.Value, true, VerdictImpossible},
	}
	span := spanOf(ps)
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res := checkOf(ps, func(ci *CheckInput) {
				ci.File = FileValues{ElevationGainM: new(tc.gain), ElevationLossM: new(*ref.LossValue), ElevationPlatform: tc.platform}
				ci.DeviceID = "dev-a"
				ci.Siblings = []Sibling{confirmedSibling("b", span, ref.Value, 1.05*ref.Value, ref.Value)}
			})
			if res.Elevation.Verdict != tc.want {
				t.Fatalf("gain %.0f against %.0f: %s rules %+v, want %s", tc.gain, ref.Value, res.Elevation.Verdict, res.Elevation.Rules, tc.want)
			}
		})
	}
}
