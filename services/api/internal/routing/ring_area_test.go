package routing

import (
	"errors"
	"math"
	"slices"
	"testing"

	"github.com/paulmach/orb"
)

func TestMeasureAreaMatchesTheSphere(t *testing.T) {
	// A zone of the sphere: width in radians times the difference of the sines
	// of latitude times the squared radius.
	zone := 0.01 * math.Pi / 180 * math.Sin(0.01*math.Pi/180) * orb.EarthRadius * orb.EarthRadius / 1e6
	square := orb.Ring{{0, 0}, {0.01, 0}, {0.01, 0.01}, {0, 0.01}, {0, 0}}
	for range 2 {
		km2, state, err := IsochroneBand{Ring: square}.MeasureArea()
		if err != nil || state != RingMeasured || math.Abs(km2-zone) > 1e-6 || math.Abs(km2-1.239202897) > 1e-6 {
			t.Errorf("area = %v, %v, %v, want %v", km2, state, err, zone)
		}
		slices.Reverse(square)
	}
	// Longitude and latitude are not interchangeable away from the equator.
	north := orb.Ring{{8, 60}, {8.01, 60}, {8.01, 60.01}, {8, 60.01}, {8, 60}}
	if km2, state, err := (IsochroneBand{Ring: north}).MeasureArea(); err != nil || state != RingMeasured || math.Abs(km2/zone-0.5) > 0.001 {
		t.Errorf("area at 60° north = %v, %v, %v, want half of %v", km2, state, err, zone)
	}
}

func TestMeasureAreaStates(t *testing.T) {
	nan, inf := math.NaN(), math.Inf(1)
	broken := errors.New("broken")
	for _, tc := range []struct {
		name  string
		band  IsochroneBand
		state RingState
		err   error
	}{
		{"missing", IsochroneBand{}, RingNoArea, nil},
		{"one place", IsochroneBand{Ring: orb.Ring{{1, 1}, {1, 1}, {1, 1}, {1, 1}}}, RingNoArea, nil},
		{"two places", IsochroneBand{Ring: orb.Ring{{1, 1}, {2, 2}, {1, 1}}}, RingNoArea, nil},
		{"line", IsochroneBand{Ring: orb.Ring{{8.1, 47.1}, {8.2, 47.2}, {8.3, 47.3}, {8.1, 47.1}}}, RingNoArea, nil},
		{"open line", IsochroneBand{Ring: orb.Ring{{8.1, 47.1}, {8.2, 47.2}, {8.3, 47.3}}}, RingNoArea, nil},
		{"line across the date line", IsochroneBand{Ring: orb.Ring{{179.9, 1}, {-179.9, 1}, {0, 1}, {179.9, 1}}}, RingNoArea, nil},
		{"indentation", IsochroneBand{Ring: orb.Ring{{0, 0}, {3, 0}, {3, 3}, {2, 3}, {2, 1}, {1, 1}, {1, 3}, {0, 3}, {0, 0}}}, RingMeasured, nil},
		{"repeated neighbour", IsochroneBand{Ring: orb.Ring{{0, 0}, {1, 0}, {1, 0}, {1, 1}, {0, 0}}}, RingMeasured, nil},
		{"just below half a turn", IsochroneBand{Ring: orb.Ring{{-90, 0}, {89.9999999, 0}, {0, 1}, {-90, 0}}}, RingMeasured, nil},
		{"half a turn", IsochroneBand{Ring: orb.Ring{{-90, 0}, {90, 0}, {0, 1}, {-90, 0}}}, RingNotMeasurable, nil},
		{"date line", IsochroneBand{Ring: orb.Ring{{179.995, 0}, {-179.995, 0}, {-179.995, 0.01}, {179.995, 0.01}, {179.995, 0}}}, RingNotMeasurable, nil},
		{"open", IsochroneBand{Ring: orb.Ring{{0, 0}, {1, 0}, {1, 1}, {0, 1}}}, RingNotMeasurable, nil},
		{"crossing", IsochroneBand{Ring: orb.Ring{{0, 0}, {2, 2}, {2, 0}, {0, 1}, {0, 0}}}, RingNotMeasurable, nil},
		{"corner on an edge", IsochroneBand{Ring: orb.Ring{{0, 0}, {4, 0}, {4, 4}, {2, 0}, {0, 4}, {0, 0}}}, RingNotMeasurable, nil},
		{"shared corner", IsochroneBand{Ring: orb.Ring{{0, 0}, {1, 1}, {0, 2}, {2, 2}, {1, 1}, {2, 0}, {0, 0}}}, RingNotMeasurable, nil},
		{"spike", IsochroneBand{Ring: orb.Ring{{0, 0}, {2, 0}, {2, 2}, {2, 1}, {0, 1}, {0, 0}}}, RingNotMeasurable, nil},
		{"spike at the start", IsochroneBand{Ring: orb.Ring{{2, 2}, {2, 1}, {0, 1}, {0, 0}, {2, 0}, {2, 2}}}, RingNotMeasurable, nil},
		{"shared edge", IsochroneBand{Ring: orb.Ring{{0, 0}, {3, 0}, {3, 1}, {1, 1}, {1, 2}, {2, 2}, {2, 1}, {0, 1}, {0, 0}}}, RingNotMeasurable, nil},
		{"no number on a line", IsochroneBand{Ring: orb.Ring{{1, 1}, {nan, 2}, {1, 1}}}, RingNoArea, ErrInvalidBand},
		{"infinite", IsochroneBand{Ring: orb.Ring{{0, 0}, {1, inf}, {1, 1}, {0, 0}}}, RingNoArea, ErrInvalidBand},
		{"off the globe", IsochroneBand{Ring: orb.Ring{{0, 0}, {181, 0}, {1, 1}, {0, 0}}}, RingNoArea, ErrInvalidBand},
		{"reported before", IsochroneBand{Err: broken}, RingNoArea, broken},
	} {
		km2, state, err := tc.band.MeasureArea()
		if state != tc.state || !errors.Is(err, tc.err) || (km2 > 0) != (tc.state == RingMeasured) {
			t.Errorf("%s: %v, %v, %v, want state %v and error %v", tc.name, km2, state, err, tc.state, tc.err)
		}
	}
}
