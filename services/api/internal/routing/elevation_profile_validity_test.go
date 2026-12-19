package routing

import "testing"

func TestApplyProfileToCoords_ReplacesElevationValidity(t *testing.T) {
	cases := []struct {
		name      string
		profile   []ElevationPoint
		wantEle   [2]float64
		wantValid [2]bool
	}{
		{
			name:    "single missing sample",
			profile: []ElevationPoint{{DistM: 0}},
		},
		{
			name:    "missing start and left interpolation sample",
			profile: []ElevationPoint{{DistM: 0}, {DistM: 200, EleM: new(100.0)}},
		},
		{
			name:      "missing right interpolation sample",
			profile:   []ElevationPoint{{DistM: 0, EleM: new(100.0)}, {DistM: 200}},
			wantEle:   [2]float64{100, 0},
			wantValid: [2]bool{true, false},
		},
		{
			name:      "missing clamped end",
			profile:   []ElevationPoint{{DistM: 0, EleM: new(100.0)}, {DistM: 100}},
			wantEle:   [2]float64{100, 0},
			wantValid: [2]bool{true, false},
		},
		{
			name:      "genuine sea level",
			profile:   []ElevationPoint{{DistM: 0, EleM: new(0.0)}},
			wantValid: [2]bool{true, true},
		},
		{
			name:      "known nonzero elevation",
			profile:   []ElevationPoint{{DistM: 0, EleM: new(12.0)}},
			wantEle:   [2]float64{12, 12},
			wantValid: [2]bool{true, true},
		},
	}
	for _, tc := range cases {
		for _, prior := range []struct {
			name  string
			valid bool
		}{{"previously missing", false}, {"previously valid", true}} {
			t.Run(tc.name+"/"+prior.name, func(t *testing.T) {
				coords := []LatLonEle{
					{Lat: 0, Lon: 0, Ele: 99, EleValid: prior.valid},
					{Lat: 0.001, Lon: 0, Ele: 99, EleValid: prior.valid},
				}
				// The second coordinate is about 111 m from the first: inside
				// the 200 m bracket, but past the 100 m clamped-end case.
				applyProfileToCoords(coords, tc.profile)
				want := []LatLonEle{
					{Lat: 0, Lon: 0, Ele: tc.wantEle[0], EleValid: tc.wantValid[0]},
					{Lat: 0.001, Lon: 0, Ele: tc.wantEle[1], EleValid: tc.wantValid[1]},
				}
				for i := range coords {
					if coords[i] != want[i] {
						t.Errorf("coordinate %d = %+v, want %+v", i, coords[i], want[i])
					}
				}
			})
		}
	}
}

func TestApplyProfileToCoords_EmptyProfilePreservesPriorValidity(t *testing.T) {
	for _, tc := range []struct {
		name    string
		profile []ElevationPoint
	}{{"nil", nil}, {"empty", []ElevationPoint{}}} {
		t.Run(tc.name, func(t *testing.T) {
			want := []LatLonEle{
				{Lat: 0, Lon: 0, Ele: 99, EleValid: true},
				{Lat: 0.001, Lon: 0, Ele: 42, EleValid: false},
			}
			coords := append([]LatLonEle(nil), want...)
			applyProfileToCoords(coords, tc.profile)
			for i := range coords {
				if coords[i] != want[i] {
					t.Errorf("coordinate %d changed: %+v, want %+v", i, coords[i], want[i])
				}
			}
		})
	}
}
