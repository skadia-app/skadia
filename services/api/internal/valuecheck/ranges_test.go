package valuecheck

import (
	"math"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// tileRanges splits [first, last] at the given offsets in seconds after
// genT0 into consecutive ranges sharing their boundaries.
func tileRanges(first, last time.Time, cutsS ...float64) []TimeRange {
	var out []TimeRange
	start := first
	for _, c := range cutsS {
		end := genTime(c)
		out = append(out, TimeRange{Start: start, End: end})
		start = end
	}
	return append(out, TimeRange{Start: start, End: last})
}

// genWalkStops walks, stands, walks, pauses the timer, walks, leaves a gap
// longer than gapThreshold and walks again; whole-second timestamps.
func genWalkStops() ([]genPos, []TimeRange) {
	ps := genLine(0, 1, 900, 0, 0, 1.3)
	l := lastPos(ps)
	ps = append(ps, genStationary(l.sec+1, 1, 400, l.east, l.north, 7)...)
	l = lastPos(ps)
	ps = append(ps, genLine(l.sec+1, 1, 900, l.east, l.north, 1.3)...)
	l = lastPos(ps)
	ps = append(ps, genLine(l.sec+600, 1, 600, l.east, l.north+700, 1.3)...)
	paused := []TimeRange{{Start: genTime(1700), End: genTime(1900)}}
	return ps, paused
}

func sumPtr(ts []RangeTotal, f func(RangeTotal) *float64) float64 {
	s := 0.0
	for _, t := range ts {
		if v := f(t); v != nil {
			s += *v
		}
	}
	return s
}

func TestRangeTotalsDistanceTiling(t *testing.T) {
	ps, paused := genWalkStops()
	in := genInput(ps)
	in.Paused = paused
	first, last := in.Points[0].Time, in.Points[len(in.Points)-1].Time
	// Cuts inside a walk, inside the stop, inside the pause, inside the
	// gap, on a sample and between samples.
	ranges := tileRanges(first, last, 333.5, 1000, 1150, 1800, 2400, 2550.25, 3000)

	for _, src := range []Source{SourceGPS, SourceGroup} {
		t.Run(string(src), func(t *testing.T) {
			ep := DeriveEffective(in, EffectiveOptions{Distance: src, GroupTargetM: 4321.5})
			if !ep.OK {
				t.Fatal("effective distance not derived")
			}
			got := RangeTotals(in, RangeOptions{CumulativeM: ep.CumulativeM}, ranges)
			sum := sumPtr(got, func(r RangeTotal) *float64 { return r.DistanceM })
			dev := math.Abs(sum - ep.TotalM)
			t.Logf("%s: sum %.12f total %.12f deviation %.3g m", src, sum, ep.TotalM, dev)
			if sum != ep.TotalM {
				t.Fatalf("sum of range distances = %.12f, want %.12f", sum, ep.TotalM)
			}
			for i, r := range got {
				if r.DistanceM == nil || *r.DistanceM < 0 {
					t.Fatalf("range %d distance = %v", i, r.DistanceM)
				}
				if r.MaxSpeedMS != nil || r.MovingS != nil || r.GainM != nil || r.LossM != nil {
					t.Fatalf("range %d derived unrequested values: %+v", i, r)
				}
			}
		})
	}
}

func TestRangeTotalsDistanceDefinition(t *testing.T) {
	at := func(sec float64) time.Time { return genTime(sec) }
	pts := []model.StreamPoint{{Time: at(0)}, {Time: at(1)}, {Time: at(1)}, {Time: at(1)}, {Time: at(2)}}
	cum := []float64{0, 1, 2, 3, 4}
	in := Input{Points: pts, Start: at(0), End: at(2)}
	ranges := []TimeRange{
		{Start: at(0), End: at(1)},    // same-second rows all belong here
		{Start: at(1), End: at(2)},    // starts after the last row of second 1
		{Start: at(-10), End: at(-5)}, // before the first point
		{Start: at(10), End: at(20)},  // after the last point
		{Start: at(-5), End: at(1)},   // starts before the first point
		{Start: at(0.5), End: at(1.5)},
		{Start: at(2), End: at(1)}, // inverted
	}
	want := []float64{3, 1, 0, 0, 3, 3}
	got := RangeTotals(in, RangeOptions{CumulativeM: cum}, ranges)
	for i, w := range want {
		if got[i].DistanceM == nil || *got[i].DistanceM != w {
			t.Fatalf("range %d distance = %v, want %v", i, got[i].DistanceM, w)
		}
	}
	if got[6] != (RangeTotal{}) {
		t.Fatalf("inverted range = %+v, want nothing derived", got[6])
	}
	if got[0].DistanceM != nil && got[1].DistanceM != nil && *got[0].DistanceM+*got[1].DistanceM != 4 {
		t.Fatal("same-second rows counted twice")
	}

	t.Run("rows of the first second add distance", func(t *testing.T) {
		pts := []model.StreamPoint{{Time: at(0)}, {Time: at(0)}, {Time: at(1)}, {Time: at(2)}}
		cum := []float64{0, 0.5, 1.5, 2.5}
		in := Input{Points: pts, Start: at(0), End: at(2)}
		got := RangeTotals(in, RangeOptions{CumulativeM: cum}, []TimeRange{
			{Start: at(0), End: at(1)}, {Start: at(1), End: at(2)}, {Start: at(0), End: at(0)},
		})
		// A range starting at the first point starts at 0, so the tiling
		// ranges sum to the total.
		if *got[0].DistanceM != 1.5 || *got[1].DistanceM != 1 || *got[2].DistanceM != 0.5 {
			t.Fatalf("distances %v %v %v, want 1.5 1 0.5", *got[0].DistanceM, *got[1].DistanceM, *got[2].DistanceM)
		}
	})

	t.Run("misaligned cumulative is not derived", func(t *testing.T) {
		got := RangeTotals(in, RangeOptions{CumulativeM: cum[:3]}, ranges[:1])
		if got[0].DistanceM != nil {
			t.Fatalf("distance = %v, want nil", *got[0].DistanceM)
		}
	})

	t.Run("backward time jump", func(t *testing.T) {
		pts := []model.StreamPoint{{Time: at(0)}, {Time: at(10)}, {Time: at(20)}, {Time: at(5)}, {Time: at(30)}}
		cum := []float64{0, 1, 2, 2.5, 3}
		in := Input{Points: pts}
		got := RangeTotals(in, RangeOptions{CumulativeM: cum}, []TimeRange{
			{Start: at(0), End: at(7)},   // D(7) = 2.5 (row at 5 s)
			{Start: at(7), End: at(15)},  // D(15) = 2.5
			{Start: at(15), End: at(30)}, // D(30) = 3
		})
		for i, w := range []float64{2.5, 0, 0.5} {
			if *got[i].DistanceM != w {
				t.Fatalf("range %d distance = %v, want %v", i, *got[i].DistanceM, w)
			}
		}
	})

	t.Run("no ranges", func(t *testing.T) {
		if got := RangeTotals(in, RangeOptions{CumulativeM: cum}, nil); len(got) != 0 {
			t.Fatalf("got %v, want empty", got)
		}
	})
}

func TestRangeTotalsMaxSpeed(t *testing.T) {
	at := func(sec float64) time.Time { return genTime(sec) }
	f := func(v float64) *float64 { return &v }
	pts := []model.StreamPoint{{Time: at(0)}, {Time: at(1)}, {Time: at(2)}, {Time: at(3)}, {Time: at(4)}, {Time: at(4)}}
	speeds := []*float64{f(9), f(2), nil, f(5), f(1), f(3)}
	got := RangeTotals(Input{Points: pts}, RangeOptions{SpeedMS: speeds}, []TimeRange{
		{Start: at(1), End: at(2)},     // 2 (nil skipped; 9 at 0 s outside)
		{Start: at(2), End: at(4)},     // 5, boundaries inclusive
		{Start: at(4), End: at(4)},     // both rows of second 4
		{Start: at(2), End: at(2)},     // only a nil speed
		{Start: at(10), End: at(20)},   // no point
		{Start: at(0.5), End: at(3.5)}, // 5
	})
	want := []*float64{f(2), f(5), f(3), nil, nil, f(5)}
	for i, w := range want {
		switch {
		case w == nil && got[i].MaxSpeedMS != nil:
			t.Fatalf("range %d max speed = %v, want nil", i, *got[i].MaxSpeedMS)
		case w != nil && (got[i].MaxSpeedMS == nil || *got[i].MaxSpeedMS != *w):
			t.Fatalf("range %d max speed = %v, want %v", i, got[i].MaxSpeedMS, *w)
		}
	}
}

func TestRangeTotalsMovingTimePartition(t *testing.T) {
	ps, paused := genWalkStops()
	cuts := []float64{333.5, 1000, 1150, 1800, 2400, 2550.25, 3000}

	check := func(t *testing.T, in Input, opt RangeOptions, method MovingMethod) {
		t.Helper()
		d := CleanGPSDistance(in, MotionOptionsForInput(in, opt.AltitudeIsDEM))
		mt := RecordingMovingTime(in, d, MovingTimeOptions{PreferDeviceSpeed: opt.PreferDeviceSpeed})
		if !mt.Available || mt.Method != method {
			t.Fatalf("recording moving time = %+v, want method %s", mt, method)
		}
		ranges := tileRanges(in.Start, in.End, cuts...)
		for _, withD := range []bool{false, true} {
			o := opt
			o.MovingTime = true
			if withD {
				o.Distance = &d
			}
			got := RangeTotals(in, o, ranges)
			sum := sumPtr(got, func(r RangeTotal) *float64 { return r.MovingS })
			if sum != mt.Seconds {
				t.Fatalf("sum of range moving times = %v, want %v (distance given: %v)", sum, mt.Seconds, withD)
			}
			for i, r := range got {
				if r.MovingS == nil || *r.MovingS < 0 {
					t.Fatalf("range %d moving = %v", i, r.MovingS)
				}
			}
		}
		// The pause [1700, 1900] and the gap never count.
		got := RangeTotals(in, RangeOptions{MovingTime: true, PreferDeviceSpeed: opt.PreferDeviceSpeed},
			[]TimeRange{{Start: genTime(1701), End: genTime(1899)}, {Start: genTime(2201), End: genTime(2799)}})
		if *got[0].MovingS != 0 || *got[1].MovingS != 0 {
			t.Fatalf("pause/gap moving = %v/%v, want 0/0", *got[0].MovingS, *got[1].MovingS)
		}
	}

	t.Run("displacement", func(t *testing.T) {
		in := genInput(ps)
		in.Paused = paused
		check(t, in, RangeOptions{}, MovingMethodDisplacement)
		// The stop lowers the moving time of its range.
		got := RangeTotals(in, RangeOptions{MovingTime: true}, []TimeRange{{Start: genTime(950), End: genTime(1250)}})
		if *got[0].MovingS > 100 {
			t.Fatalf("moving time across the stop = %v s, want the stop excluded", *got[0].MovingS)
		}
	})

	speedIn := func(noGPS bool) Input {
		q := make([]genPos, len(ps))
		copy(q, ps)
		for i := range q {
			q[i].noGPS = noGPS
		}
		in := genInput(q)
		in.Paused = paused
		for i := range in.Points {
			v := 1.3
			if s := in.Points[i].Time.Sub(genT0).Seconds(); s > 900 && s < 1300 {
				v = deviceSpeedMovingMS - 0.01
			}
			in.Points[i].SpeedMS = &v
		}
		return in
	}
	t.Run("device speed without GPS", func(t *testing.T) {
		check(t, speedIn(true), RangeOptions{}, MovingMethodDeviceSpeed)
	})
	t.Run("device speed preferred", func(t *testing.T) {
		check(t, speedIn(false), RangeOptions{PreferDeviceSpeed: true}, MovingMethodDeviceSpeed)
	})

	t.Run("unavailable", func(t *testing.T) {
		q := genLine(0, 1, 300, 0, 0, 1)
		for i := range q {
			q[i].noGPS = true
		}
		in := genInput(q)
		got := RangeTotals(in, RangeOptions{MovingTime: true}, []TimeRange{{Start: in.Start, End: in.End}})
		if got[0].MovingS != nil {
			t.Fatalf("moving = %v, want nil", *got[0].MovingS)
		}
	})
}

func TestRangeTotalsElevation(t *testing.T) {
	// 300 m up at 10 %, then 200 m down; the timer is paused on the top.
	ps := genUpDown(500, 300, 200)
	in := genInput(ps)
	top := 2500.0 // last climbing sample is at 2499 s
	in.Paused = []TimeRange{{Start: genTime(top - 60), End: genTime(top + 60)}}
	whole := DeriveElevation(in, false)
	// Cuts in the climb, inside the pause, in the descent and between
	// samples.
	ranges := tileRanges(in.Start, in.End, 900.5, 1700, top-30, 3100, 3500)
	got := RangeTotals(in, RangeOptions{Elevation: true}, ranges)

	if g := *got[0].GainM; g <= 0 || *got[0].LossM > 5 {
		t.Fatalf("climb range gain/loss = %.1f/%.1f", g, *got[0].LossM)
	}
	// One filter run over the whole activity: tiling ranges telescope to
	// the activity's gain and loss.
	gain := sumPtr(got, func(r RangeTotal) *float64 { return r.GainM })
	loss := sumPtr(got, func(r RangeTotal) *float64 { return r.LossM })
	t.Logf("gain %.6f vs %.6f, loss %.6f vs %.6f", gain, whole.GainM, loss, whole.LossM)
	if math.Abs(gain-whole.GainM) > 1e-9 || math.Abs(loss-whole.LossM) > 1e-9 {
		t.Fatalf("range sums %v/%v, want %v/%v", gain, loss, whole.GainM, whole.LossM)
	}
	for i, r := range got {
		if *r.GainM < 0 || *r.LossM < 0 {
			t.Fatalf("range %d gain/loss = %v/%v", i, *r.GainM, *r.LossM)
		}
	}

	t.Run("ranges without samples get 0", func(t *testing.T) {
		got := RangeTotals(in, RangeOptions{Elevation: true}, []TimeRange{
			{Start: genTime(100), End: genTime(100)},
			{Start: genTime(top - 59), End: genTime(top + 59)}, // inside the pause
		})
		for i, r := range got {
			if r.GainM == nil || r.LossM == nil || *r.GainM != 0 || *r.LossM != 0 {
				t.Fatalf("range %d gain/loss = %v/%v, want 0/0", i, r.GainM, r.LossM)
			}
		}
	})

	t.Run("fewer than two altitude samples", func(t *testing.T) {
		one := genInput(ps[:1])
		got := RangeTotals(one, RangeOptions{Elevation: true}, []TimeRange{{Start: one.Start, End: one.End}})
		if got[0].GainM != nil || got[0].LossM != nil {
			t.Fatalf("gain/loss = %v/%v, want nil", got[0].GainM, got[0].LossM)
		}
	})
}

func TestElevationCumulativeMatchesDeriveElevation(t *testing.T) {
	ps := genUpDown(500, 300, 200)
	for _, tc := range []struct {
		name   string
		paused bool
	}{{"plain", false}, {"paused", true}} {
		t.Run(tc.name, func(t *testing.T) {
			in := genInput(ps)
			if tc.paused {
				in.Paused = []TimeRange{{Start: genTime(2440), End: genTime(2560)}}
			}
			whole := DeriveElevation(in, false)
			g, l, ok := ElevationCumulative(in)
			if !ok || !whole.Available {
				t.Fatal("not available")
			}
			// The totals are the existing ones, bit for bit.
			if g[len(g)-1] != whole.GainM || l[len(l)-1] != whole.LossM {
				t.Fatalf("last %v/%v, DeriveElevation %v/%v", g[len(g)-1], l[len(l)-1], whole.GainM, whole.LossM)
			}
			for i := 1; i < len(g); i++ {
				if g[i] < g[i-1] || l[i] < l[i-1] {
					t.Fatalf("running totals decrease at %d", i)
				}
			}
		})
	}
	if _, _, ok := ElevationCumulative(genInput(ps[:1])); ok {
		t.Fatal("one sample: available")
	}
}

func BenchmarkRangeTotals50k(b *testing.B) {
	in := genInput(genWalk50k())
	ep := DeriveEffective(in, EffectiveOptions{Distance: SourceGPS})
	d := CleanGPSDistance(in, MotionOptionsForInput(in, false))
	span := in.End.Sub(in.Start)
	ranges := make([]TimeRange, 20)
	for i := range ranges {
		ranges[i] = TimeRange{Start: in.Start.Add(span * time.Duration(i) / 20), End: in.Start.Add(span * time.Duration(i+1) / 20)}
	}
	opt := RangeOptions{CumulativeM: ep.CumulativeM, SpeedMS: ep.SpeedMS, MovingTime: true, Elevation: true, Distance: &d}
	b.ResetTimer()
	for b.Loop() {
		RangeTotals(in, opt, ranges)
	}
}
