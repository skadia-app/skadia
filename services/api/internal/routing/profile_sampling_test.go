package routing

import (
	"math"
	"testing"
)

func TestProfileSampleBoundariesAndGaps(t *testing.T) {
	p := func(dist, ele float64) ElevationPoint { return ElevationPoint{DistM: dist, EleM: new(ele)} }
	cases := []struct {
		name       string
		profile    []ElevationPoint
		dist, want float64
		valid      bool
	}{
		{"empty", nil, 5, 0, false},
		{"single before", []ElevationPoint{p(10, -5)}, 0, -5, true},
		{"single after", []ElevationPoint{p(10, -5)}, 20, -5, true},
		{"single missing", []ElevationPoint{{DistM: 10}}, 10, 0, false},
		{"sea level", []ElevationPoint{p(0, 0), p(10, 10)}, 0, 0, true},
		{"interpolated", []ElevationPoint{p(0, -10), p(20, 30)}, 5, 0, true},
		{"left gap", []ElevationPoint{{DistM: 0}, p(20, 30)}, 5, 0, false},
		{"right gap", []ElevationPoint{p(0, 10), {DistM: 20}}, 5, 0, false},
		{"sea level before gap", []ElevationPoint{p(0, 10), p(10, 0), {DistM: 20}}, 10, 0, true},
		{"between known and missing", []ElevationPoint{p(0, 10), p(10, 20), {DistM: 20}}, 15, 0, false},
		{"first duplicate", []ElevationPoint{p(0, 10), p(0, 20), p(10, 30)}, 0, 10, true},
		{"interior duplicate", []ElevationPoint{p(0, 10), p(10, 20), p(10, 30), p(20, 40)}, 10, 30, true},
		{"last duplicate", []ElevationPoint{p(0, 10), p(10, 20), p(10, 30)}, 10, 30, true},
		{"infinite start", []ElevationPoint{p(0, 10), p(10, 30)}, math.Inf(-1), 10, true},
		{"infinite end", []ElevationPoint{p(0, 10), p(10, 30)}, math.Inf(1), 30, true},
		{"nan distance", []ElevationPoint{p(0, 10), p(10, 30)}, math.NaN(), math.NaN(), true},
		{"nan elevation", []ElevationPoint{p(0, math.NaN()), p(10, 30)}, 5, math.NaN(), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := InterpolateProfileEleAt(tc.profile, tc.dist)
			if math.IsNaN(tc.want) {
				if !math.IsNaN(got) {
					t.Fatalf("elevation = %v, want NaN", got)
				}
			} else if math.Float64bits(got) != math.Float64bits(tc.want) {
				t.Fatalf("elevation = %v, want %v", got, tc.want)
			}
			if _, valid := SampleProfileAt(tc.profile, tc.dist); valid != tc.valid {
				t.Fatalf("valid = %v, want %v", valid, tc.valid)
			}
		})
	}
}

func TestProfileApplicationDistinguishesMissingFromSeaLevel(t *testing.T) {
	coords := []LatLonEle{{Ele: 99, EleValid: false}}
	applyProfileToCoords(coords, []ElevationPoint{{DistM: 0}})
	if coords[0].Ele != 0 || coords[0].EleValid {
		t.Fatalf("missing elevation: %+v", coords[0])
	}
	coords = []LatLonEle{{Ele: 99, EleValid: false}}
	applyProfileToCoords(coords, []ElevationPoint{{DistM: 0, EleM: new(0.0)}})
	if coords[0].Ele != 0 || !coords[0].EleValid {
		t.Fatalf("valid sea-level sample: %+v", coords[0])
	}
}

type profileDistanceReader struct {
	distanceReads int
}

func (r *profileDistanceReader) EdgeElevProfile(handle uint64) ([]int32, []uint16) {
	switch handle {
	case 1:
		return []int32{1000, 1100}, []uint16{10000}
	case 2:
		return nil, nil
	case 3:
		return []int32{1100}, nil
	default:
		return []int32{1100, 1200}, nil
	}
}

func (r *profileDistanceReader) EdgeDistanceCm(handle uint64) uint32 {
	r.distanceReads++
	return [...]uint32{0, 99999, 5000, 2500, 4000}[handle]
}

func TestProfileReadsEdgeDistanceOnlyForIncompleteSamples(t *testing.T) {
	reader := &profileDistanceReader{}
	profile, starts, ends := buildElevationProfile(reader, []uint64{1, 2, 3, 4})
	if reader.distanceReads != 3 {
		t.Fatalf("distance reads = %d, want 3 incomplete edges", reader.distanceReads)
	}
	wantStarts := [...]float64{0, 100, 150, 175}
	wantEnds := [...]float64{100, 150, 175, 215}
	for i := range wantStarts {
		if starts[i] != wantStarts[i] || ends[i] != wantEnds[i] {
			t.Fatalf("edge %d anchors = %v..%v, want %v..%v", i, starts[i], ends[i], wantStarts[i], wantEnds[i])
		}
	}
	if len(profile) != 2 || profile[0].DistM != 0 || profile[1].DistM != 100 || *profile[0].EleM != 100 || *profile[1].EleM != 110 {
		t.Fatalf("complete edge profile changed: %+v", profile)
	}
}
