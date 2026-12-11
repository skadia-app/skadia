package valuecheck

import (
	"math"
	"testing"
)

// genFlatAlt walks north at speedMS for n seconds at a constant altitude;
// alt(sec) may shape it.
func genFlatAlt(n int, speedMS float64, alt func(sec float64) float64) []genPos {
	ps := genLine(0, 1, n, 0, 0, speedMS)
	for i := range ps {
		ps[i].altitudeM = alt(ps[i].sec)
		ps[i].hasAltitude = true
	}
	return ps
}

// The bounds of the elevation hard rules are what no counting convention,
// weather drift or pressure transient can explain: per run the largest
// rise (drop) of the smoothed altitude, averaged over
// elevTransientWindow, beyond what weather drift at elevDriftMPerH adds
// over the climb, less elevMarginM; summed over the runs.
func TestElevationBounds(t *testing.T) {
	t.Run("one climb", func(t *testing.T) {
		// 100 m at 10 % in 833 s: drift allows 2.3 m. The minute's average
		// rounds off the ends of the run by up to half a minute's climb
		// (3.6 m).
		er := DeriveElevation(genInput(genClimb(0, 834, 0, 1.2, 500, 0.10)), false)
		want := er.MaxRiseM - elevMarginM - elevDriftMPerH*833.0/3600
		if er.MaxRiseM < 95 || er.GainBoundM > want || er.GainBoundM < want-3.6 || er.LossBoundM != 0 {
			t.Fatalf("bounds = %.1f/%.1f, want ≈ %.1f/0 (max rise %.1f)", er.GainBoundM, er.LossBoundM, want, er.MaxRiseM)
		}
	})

	t.Run("the margin applies per run", func(t *testing.T) {
		// Two climbs of 15 m, split by a timer pause. A device counting
		// with a deadband loses up to the deadband on each climb.
		a := genClimb(0, 125, 0, 1.2, 500, 0.10)
		la := lastPos(a)
		b := genClimb(la.sec+600, 125, la.north+10, 1.2, la.altitudeM, 0.10)
		in := genInput(append(a, b...))
		in.Paused = []TimeRange{{Start: genTime(la.sec), End: genTime(la.sec + 600)}}
		er := DeriveElevation(in, false)
		if er.MaxRiseM < 25 {
			t.Fatalf("max rise = %.1f, want ≈ 30", er.MaxRiseM)
		}
		if er.GainBoundM > 2*(15-elevMarginM)+0.5 {
			t.Fatalf("gain bound = %.1f, want ≤ %.1f (margin per run)", er.GainBoundM, 2*(15-elevMarginM))
		}
	})

	t.Run("a pressure transient is no climb", func(t *testing.T) {
		// Flat ride at 8 m/s with a dip of 25 m that returns within 40 s:
		// the distance smoothing keeps it, a minute's average does not.
		ps := genFlatAlt(1800, 8, func(sec float64) float64 {
			if d := math.Abs(sec - 900); d < 20 {
				return 100 - 25*(1-d/20)
			}
			return 100
		})
		er := DeriveElevation(genInput(ps), false)
		if er.MaxRiseM < 15 {
			t.Fatalf("max rise = %.1f, want the dip kept by the distance smoothing", er.MaxRiseM)
		}
		if er.GainBoundM != 0 || er.LossBoundM != 0 {
			t.Fatalf("bounds = %.1f/%.1f, want 0/0", er.GainBoundM, er.LossBoundM)
		}
	})

	t.Run("weather drift is no climb", func(t *testing.T) {
		// Six flat hours while the barometer falls: 40 m of apparent rise.
		ps := genFlatAlt(6*3600, 1.2, func(sec float64) float64 { return 300 + 40*sec/(6*3600) })
		er := DeriveElevation(genInput(ps), false)
		if er.MaxRiseM < 35 {
			t.Fatalf("max rise = %.1f, want ≈ 40", er.MaxRiseM)
		}
		if er.GainBoundM != 0 {
			t.Fatalf("gain bound = %.1f, want 0", er.GainBoundM)
		}
	})
}

// A file gain that falls short of the climb by less than the margin plus
// the drift the climb's duration allows is not impossible.
func TestCheckElevationWithinDrift(t *testing.T) {
	// 800 m up in about 6 700 s: drift allows about 18 m on top of the
	// margin.
	ps := genUpDown(700, 800, 600)
	for _, tc := range []struct {
		file   float64
		hard   bool
		reason string
	}{
		{775, false, "within margin and drift"},
		{760, true, "beyond margin and drift"},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			res := checkOf(ps, func(ci *CheckInput) {
				ci.File = FileValues{ElevationGainM: new(tc.file)}
			})
			e := res.Elevation
			if got := hasRule(e, RuleElevGain); got != tc.hard {
				t.Fatalf("elev_gain = %v, want %v (bound %.1f, rules %+v)", got, tc.hard, res.Altitude.GainBoundM, e.Rules)
			}
			// Without a second source the hard rule gives a hint.
			if tc.hard && (e.Verdict != VerdictImpossibleUnverified || e.ReasonParams[ParamElevBound] != res.Altitude.GainBoundM) {
				t.Fatalf("elevation = %s params %v, want impossible_unverified with the bound", e.Verdict, e.ReasonParams)
			}
		})
	}
}
