package climbs

import (
	"math"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// ride is a recording with a point every 10 m of way.
type ride struct {
	stream   []Point
	assisted []bool
}

func (r *ride) add(lengthM, gradientPct float64, lift bool) (from, to float64) {
	var distance, altitude float64
	if len(r.stream) == 0 {
		r.stream = []Point{{DistanceM: new(0.0), AltitudeM: new(0.0)}}
		r.assisted = []bool{false}
	}
	last := r.stream[len(r.stream)-1]
	distance, altitude = *last.DistanceM, *last.AltitudeM
	from = distance
	for done := 0.0; done < lengthM; done += 10 {
		distance += 10
		altitude += gradientPct / 10
		r.stream = append(r.stream, Point{
			Time:      time.Unix(int64(len(r.stream)*4), 0),
			DistanceM: new(distance), AltitudeM: new(altitude),
		})
		r.assisted = append(r.assisted, lift)
	}
	return from, distance
}

func TestOutsideLifts(t *testing.T) {
	type stretch struct{ from, to float64 }
	for name, tt := range map[string]struct {
		build func(r *ride) []stretch
	}{
		"no lift": {func(r *ride) []stretch {
			r.add(500, 0, false)
			from, to := r.add(1000, 10, false)
			r.add(500, 0, false)
			return []stretch{{from, to}}
		}},
		"lift only": {func(r *ride) []stretch {
			r.add(500, 0, false)
			r.add(1500, 25, true)
			r.add(500, 0, false)
			return nil
		}},
		"climb to the lift": {func(r *ride) []stretch {
			r.add(500, 0, false)
			from, to := r.add(1000, 10, false)
			r.add(1500, 25, true)
			r.add(500, 0, false)
			return []stretch{{from, to}}
		}},
		"climb after the lift": {func(r *ride) []stretch {
			r.add(500, 0, false)
			r.add(1500, 25, true)
			from, to := r.add(1000, 10, false)
			r.add(500, 0, false)
			return []stretch{{from, to}}
		}},
		"climbs before, between and after": {func(r *ride) []stretch {
			r.add(500, 0, false)
			a, b := r.add(800, 10, false)
			r.add(1500, 25, true)
			c, d := r.add(600, 12, false)
			r.add(1500, 25, true)
			e, f := r.add(700, 9, false)
			r.add(500, 0, false)
			return []stretch{{a, b}, {c, d}, {e, f}}
		}},
		"way to the lift too short for a climb": {func(r *ride) []stretch {
			r.add(500, 0, false)
			r.add(100, 10, false)
			r.add(1500, 25, true)
			r.add(500, 0, false)
			return nil
		}},
		"lift down before the climb": {func(r *ride) []stretch {
			r.add(1500, -25, true)
			from, to := r.add(1000, 10, false)
			r.add(500, 0, false)
			return []stretch{{from, to}}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			var r ride
			want := tt.build(&r)
			found := Detect(r.stream, DefaultThresholds(), "bike")
			if len(found) == 0 {
				t.Fatal("nothing detected before the lifts are left out")
			}
			for i := range found {
				found[i].ID = string(rune('a' + i))
			}
			own := OutsideLifts(found, r.stream, r.assisted, DefaultThresholds(), "bike")
			if len(own) != len(want) {
				t.Fatalf("own climbs = %+v, want %+v", own, want)
			}
			ids := make(map[string]bool)
			for i, c := range own {
				if math.Abs(c.StartDistanceM-want[i].from) > 30 || math.Abs(c.EndDistanceM-want[i].to) > 30 {
					t.Errorf("climb %d from %.0f to %.0f m, want %+v", i, c.StartDistanceM, c.EndDistanceM, want[i])
				}
				if c.ClimbNumber != i+1 || c.ID == "" || ids[c.ID] || c.MaxGradientPct > 15 {
					t.Errorf("climb %d = %+v", i, c)
				}
				ids[c.ID] = true
			}
		})
	}
}

// A device can stand still in distance during the lift, so the whole ride is a
// step of the altitude.
func TestOutsideLiftsWithoutDistance(t *testing.T) {
	var r ride
	r.add(500, 0, false)
	from, _ := r.add(100, 0, false)
	last := r.stream[len(r.stream)-1]
	for i := 1; i <= 20; i++ {
		r.stream = append(r.stream, Point{DistanceM: last.DistanceM, AltitudeM: new(*last.AltitudeM + float64(i*20))})
		r.assisted = append(r.assisted, true)
	}
	_, to := r.add(500, 0, false)
	found := []model.Climb{{ID: "a", StartDistanceM: from, EndDistanceM: to}}
	if own := OutsideLifts(found, r.stream, r.assisted, DefaultThresholds(), "ski"); len(own) != 0 {
		t.Errorf("own climbs = %+v, want none", own)
	}
}

// Climbs without a lift keep their stored values, and what is not measured
// around them does not matter.
func TestOutsideLiftsKeepsOtherClimbs(t *testing.T) {
	var r ride
	from, to := r.add(1000, 10, false)
	r.add(1000, -10, false)
	r.add(1500, 25, true)
	r.stream[50].AltitudeM = nil
	stored := []model.Climb{{ID: "a", ClimbNumber: 1, StartDistanceM: from, EndDistanceM: to, ElevationGainM: 97, Category: "4"}}
	own := OutsideLifts(stored, r.stream, r.assisted, DefaultThresholds(), "bike")
	if len(own) != 1 || own[0] != stored[0] {
		t.Errorf("own climbs = %+v, want %+v", own, stored)
	}
	if own := OutsideLifts(stored, nil, nil, DefaultThresholds(), "bike"); len(own) != 1 || own[0] != stored[0] {
		t.Errorf("without a stream: %+v, want %+v", own, stored)
	}
}
