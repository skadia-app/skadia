package valuecheck

import (
	"math"
	"slices"
	"testing"
	"time"
)

func TestLowerBound(t *testing.T) {
	zigzag := func() []genPos {
		// 3 m/s north with a ±40 m east swing every 60 s.
		ps := genLine(0, 1, 3600, 0, 0, 3)
		for i := range ps {
			ps[i].east = 40 * math.Sin(2*math.Pi*ps[i].sec/60)
		}
		return ps
	}
	tests := []struct {
		name   string
		ps     []genPos
		lbWant func(res DistanceResult) (lo, hi float64)
	}{
		{
			name: "straight line equals its length",
			ps:   genLine(0, 1, 3600, 0, 0, 3),
			lbWant: func(res DistanceResult) (float64, float64) {
				return res.TotalM * 0.995, res.TotalM * 1.005
			},
		},
		{
			name: "zig-zag stays below the cleaned distance",
			ps:   zigzag(),
			lbWant: func(res DistanceResult) (float64, float64) {
				return 3599 * 3 * 0.99, res.TotalM * 0.9
			},
		},
		{
			name: "gap is not bridged",
			ps: append(genLine(0, 1, 600, 0, 0, 3),
				genLine(1200, 1, 600, 2000, 1797, 3)...),
			lbWant: func(res DistanceResult) (float64, float64) {
				return 2 * 599 * 3 * 0.995, 2 * 599 * 3 * 1.005
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res := CleanGPSDistance(genInput(tc.ps), MotionOptions{})
			lo, hi := tc.lbWant(res)
			if res.LowerBoundM < lo || res.LowerBoundM > hi {
				t.Fatalf("lower bound = %.1f, want [%.1f, %.1f] (cleaned %.1f)", res.LowerBoundM, lo, hi, res.TotalM)
			}
			if res.LowerBoundM > res.TotalM*1.005 {
				t.Fatalf("lower bound %.1f exceeds cleaned %.1f", res.LowerBoundM, res.TotalM)
			}
		})
	}
}

func TestPointSpeeds(t *testing.T) {
	t.Run("constant speed", func(t *testing.T) {
		for _, v := range []float64{0.6, 1.4, 8} {
			ps := genLine(0, 1, 600, 0, 0, v)
			in := genInput(ps)
			res := CleanGPSDistance(in, MotionOptions{})
			sp := PointSpeeds(in, res.CumulativeM, res.StopWindows, 0)
			for i := 20; i < len(ps)-20; i++ {
				if sp[i] == nil || math.Abs(*sp[i]-v) > 0.05*v {
					t.Fatalf("v=%.1f: speed[%d] = %v, want %.2f", v, i, deref(sp[i]), v)
				}
			}
		}
	})

	t.Run("stop windows give zero", func(t *testing.T) {
		ps := genLine(0, 1, 300, 0, 0, 2)
		p := lastPos(ps)
		ps = append(ps, genStationary(p.sec+1, 1, 600, p.east, p.north, 3)...)
		ps = append(ps, genLine(lastPos(ps).sec+1, 1, 300, p.east, p.north, 2)...)
		in := genInput(ps)
		res := CleanGPSDistance(in, MotionOptions{})
		sp := PointSpeeds(in, res.CumulativeM, res.StopWindows, 2)
		for i := 400; i < 800; i++ {
			if sp[i] == nil || *sp[i] != 0 {
				t.Fatalf("speed[%d] = %v, want 0 inside the stop", i, deref(sp[i]))
			}
		}
	})

	// A position jump: the receiver relocates by 1.5 km between two
	// samples and continues from there. The cleaned distance keeps the jump
	// as one long step; the per-point speed and its maximum must not show
	// it.
	jumpCases := []struct {
		name string
		ps   func() []genPos
	}{
		{"jump that stays", func() []genPos {
			ps := genLine(0, 1, 600, 0, 0, 1.4)
			for i := 300; i < len(ps); i++ {
				ps[i].east += 1500
			}
			return ps
		}},
		{"jump that stays while standing", func() []genPos {
			ps := genStationary(0, 1, 600, 0, 0, 7)
			for i := 300; i < len(ps); i++ {
				ps[i].east += 1500
			}
			return ps
		}},
		{"single spike", func() []genPos {
			ps := genLine(0, 1, 600, 0, 0, 1.4)
			ps[300].east += 250
			return ps
		}},
		{"jump that stays, sub-second records", func() []genPos {
			ps := genSubSecond(600, 4, 1.4)
			for i := 4 * 300; i < len(ps); i++ {
				ps[i].east += 1500
			}
			return ps
		}},
	}
	for _, tc := range jumpCases {
		t.Run(tc.name, func(t *testing.T) {
			in := genInput(tc.ps())
			res := CleanGPSDistance(in, MotionOptionsForInput(in, false))
			sp := PointSpeeds(in, res.CumulativeM, res.StopWindows, 0)
			got := maxOf(sp)
			if got == nil || *got > 3 {
				t.Fatalf("max point speed %v, want at most 3 m/s (no jump artefact; cleaned total %.0f m)", deref(got), res.TotalM)
			}
			// The summary of the check is the maximum of the same speeds.
			sum := Check(CheckInput{Input: in}).Speeds
			if sum == nil || sum.GPSMaxMS == nil || *sum.GPSMaxMS != *got {
				t.Fatalf("summary max %v, want %v", sum, *got)
			}
			ep := DeriveEffective(in, EffectiveOptions{Distance: SourceGPS})
			if em := maxOf(ep.SpeedMS); em == nil || *em != *got {
				t.Fatalf("derived max %v, want %v", deref(em), *got)
			}
		})
	}

	t.Run("a real speed change is kept", func(t *testing.T) {
		ps := genLine(0, 1, 300, 0, 0, 1.4)
		p := lastPos(ps)
		ps = append(ps, genLine(p.sec+1, 1, 60, p.east, p.north+1.4, 9)...)
		in := genInput(ps)
		res := CleanGPSDistance(in, MotionOptions{})
		sp := PointSpeeds(in, res.CumulativeM, res.StopWindows, 0)
		for i := 310; i < 350; i++ {
			if sp[i] == nil || math.Abs(*sp[i]-9) > 0.05*9 {
				t.Fatalf("speed[%d] = %v, want 9", i, deref(sp[i]))
			}
		}
	})

	t.Run("outside window, paused and gaps", func(t *testing.T) {
		ps := append(genLine(0, 1, 300, 0, 0, 2), genLine(1000, 1, 300, 0, 2000, 2)...)
		ps = append(ps, genLine(1400, 1, 100, 0, 3000, 2)...)
		in := Input{
			Points: genPoints(ps),
			Start:  genTime(10),
			End:    genTime(1499),
			Paused: []TimeRange{{Start: genTime(1350), End: genTime(1400)}},
		}
		res := CleanGPSDistance(in, MotionOptions{})
		sp := PointSpeeds(in, res.CumulativeM, res.StopWindows, 2)
		if sp[5] != nil {
			t.Fatalf("point before window has speed %v", *sp[5])
		}
		// Last point before the 700 s gap: its window must not reach across.
		if sp[299] == nil || math.Abs(*sp[299]-2) > 0.1 {
			t.Fatalf("speed before gap = %v, want 2", deref(sp[299]))
		}
		if sp[300] == nil || math.Abs(*sp[300]-2) > 0.1 {
			t.Fatalf("speed after gap = %v, want 2", deref(sp[300]))
		}
		if sp[600] == nil || math.Abs(*sp[600]-2) > 0.1 {
			t.Fatalf("speed after pause = %v, want 2", deref(sp[600]))
		}
	})
}

// stepCumulative returns the cumulative distance of n samples one second
// apart whose step k (from sample k-1 to k) covers steps(k) metres.
func stepCumulative(n int, steps func(k int) float64) []float64 {
	cum := make([]float64, n)
	for k := 1; k < n; k++ {
		cum[k] = cum[k-1] + steps(k)
	}
	return cum
}

func TestPointSpeedsIsolatedPeaks(t *testing.T) {
	const n = 300
	in := genInput(genLine(0, 1, n, 0, 0, 1.3)) // times only; the speeds come from cum
	walk := func(extra map[int]float64) []float64 {
		return stepCumulative(n, func(k int) float64 {
			if v, ok := extra[k]; ok {
				return v
			}
			return 1.3
		})
	}
	// Peaks: each case's maximum stays at the walking speed.
	peaks := []struct {
		name  string
		steps map[int]float64
	}{
		{"single spike mid-track", map[int]float64{150: 60}},
		// The first timestamp carries the speed of the first step, so the
		// peak enters the centred median twice.
		{"spike at the start", map[int]float64{1: 60}},
		{"spike at the end", map[int]float64{n - 1: 60}},
		{"two adjacent spikes", map[int]float64{150: 60, 151: 60}},
		// Two jumps around a short noisy step and a frozen fix: the
		// centred median sees two of the three raised steps at once.
		{"two jumps around noisy fixes", map[int]float64{150: 64, 151: 9.9, 152: 0, 153: 64}},
		{"three adjacent spikes", map[int]float64{150: 14, 151: 40, 152: 14}},
	}
	for _, tc := range peaks {
		t.Run(tc.name, func(t *testing.T) {
			cum := walk(tc.steps)
			got := maxOf(PointSpeeds(in, cum, nil, 0))
			if got == nil || *got > 1.3+1e-9 {
				t.Fatalf("max point speed %v, want 1.3 (peak kept)", deref(got))
			}
			if mx := maxPointSpeed(in, cum, nil, 0); mx == nil || *mx != *got {
				t.Fatalf("maxPointSpeed %v, PointSpeeds max %v", deref(mx), *got)
			}
		})
	}

	// Genuine speed changes sustained over several fixes stay.
	sustained := []struct {
		name       string
		base, fast float64
		from, to   int // fast steps [from, to)
	}{
		{"running sprint", 3, 9, 150, 158},
		{"cycling sprint", 8, 20, 150, 156},
		{"start from standing", 0, 11, 150, n},
		{"fast from the first fix", 25, 25, 1, n},
	}
	for _, tc := range sustained {
		t.Run(tc.name, func(t *testing.T) {
			cum := stepCumulative(n, func(k int) float64 {
				if k >= tc.from && k < tc.to {
					return tc.fast
				}
				return tc.base
			})
			sp := PointSpeeds(in, cum, nil, 0)
			got := maxOf(sp)
			if got == nil || math.Abs(*got-tc.fast) > 1e-9 {
				t.Fatalf("max point speed %v, want %v", deref(got), tc.fast)
			}
			mid := (tc.from + min(tc.to, n)) / 2
			if sp[mid] == nil || math.Abs(*sp[mid]-tc.fast) > 1e-9 {
				t.Fatalf("speed[%d] = %v, want %v", mid, deref(sp[mid]), tc.fast)
			}
		})
	}

	t.Run("too few neighbours keep the step", func(t *testing.T) {
		short := genInput(genLine(0, 1, 3, 0, 0, 1.3))
		cum := []float64{0, 60, 61.3}
		sp := PointSpeeds(short, cum, nil, 0)
		// Steps 60 (carried by the first two timestamps) and 1.3: no step
		// has peakMinNeighbours neighbours, so the start spike stays.
		if got := maxOf(sp); got == nil || math.Abs(*got-60) > 1e-9 {
			t.Fatalf("max point speed %v, want 60", deref(got))
		}
	})
}

func TestPointGrades(t *testing.T) {
	tests := []struct {
		name  string
		slope float64 // altitude per metre of distance
		want  float64
	}{
		{"flat", 0, 0},
		{"10 % climb", 0.10, 10},
		{"8 % descent", -0.08, -8},
		{"clamped", 2.5, 100},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ps := genLine(0, 1, 900, 0, 0, 1.5)
			cum := make([]float64, len(ps))
			for i := range ps {
				cum[i] = 1.5 * ps[i].sec
				ps[i].altitudeM = 500 + tc.slope*cum[i]
				ps[i].hasAltitude = true
			}
			in := genInput(ps)
			g := PointGrades(in, cum)
			for i := 50; i < len(ps)-50; i++ {
				if g[i] == nil || math.Abs(*g[i]-tc.want) > 0.2 {
					t.Fatalf("grade[%d] = %v, want %.1f", i, deref(g[i]), tc.want)
				}
			}
		})
	}

	t.Run("no altitude and short track", func(t *testing.T) {
		ps := genLine(0, 1, 10, 0, 0, 1)
		for i := range ps {
			ps[i].altitudeM, ps[i].hasAltitude = float64(i), i != 3
		}
		cum := make([]float64, len(ps))
		for i := range cum {
			cum[i] = float64(i)
		}
		g := PointGrades(genInput(ps), cum)
		for i, v := range g {
			if v != nil {
				t.Fatalf("grade[%d] = %v on a 9 m track, want nil", i, *v)
			}
		}
	})
}

func TestScaleCumulative(t *testing.T) {
	got, ok := ScaleCumulative([]float64{0, 0, 10, 25, 25, 50}, 100)
	if !ok || !slices.Equal(got, []float64{0, 0, 20, 50, 50, 100}) {
		t.Fatalf("ScaleCumulative = %v, %v", got, ok)
	}
	if _, ok := ScaleCumulative([]float64{0, 0, 0}, 100); ok {
		t.Fatal("zero-length cumulative must not scale")
	}
	if _, ok := ScaleCumulative(nil, 100); ok {
		t.Fatal("empty cumulative must not scale")
	}
}

func TestDeviceCumulative(t *testing.T) {
	ps := make([]genPos, 8)
	dev := []float64{100, 110, 120, 0, 130, 5, 15, 25} // index 3 has no value
	for i := range ps {
		ps[i] = genPos{sec: float64(i), deviceDistM: dev[i], hasDeviceDst: i != 3}
	}
	// Index 5 restarts the counter (5 < 130): no negative step, it counts
	// on from there.
	in := Input{Points: genPoints(ps), Start: genTime(1), End: genTime(7)}
	got := DeviceCumulative(in)
	want := []float64{0, 0, 10, 10, 20, 20, 30, 40}
	if !slices.Equal(got, want) {
		t.Fatalf("DeviceCumulative = %v, want %v", got, want)
	}
}

func TestAssessGPS(t *testing.T) {
	line := func(n int) []genPos { return genLine(0, 1, n, 0, 0, 2) }
	withoutGPS := func(ps []genPos, from, to int) []genPos {
		for i := from; i < to; i++ {
			ps[i].noGPS = true
		}
		return ps
	}
	tests := []struct {
		name    string
		in      func() Input
		tier    Tier
		reasons []Reason
	}{
		{"clean track", func() Input { return genInput(line(3600)) }, TierGood, nil},
		{
			"gap over 10 min",
			func() Input { return genInput(withoutGPS(line(3600), 1000, 1700)) },
			TierFair, []Reason{ReasonGPSCoverageLow, ReasonLargeGaps},
		},
		{
			"coverage below half",
			func() Input { return genInput(withoutGPS(line(3600), 100, 2500)) },
			TierPoor, []Reason{ReasonGPSCoverageLow, ReasonLargeGaps},
		},
		{
			"paused time is not missing coverage",
			func() Input {
				in := genInput(withoutGPS(line(3600), 1000, 2500))
				in.Paused = []TimeRange{{Start: genTime(999), End: genTime(2500)}}
				return in
			},
			TierGood, nil,
		},
		{
			"many rejected fixes",
			func() Input {
				ps := line(3600)
				for i := 10; i < len(ps)-10; i += 25 {
					ps[i].east += 300
				}
				return genInput(ps)
			},
			TierFair, []Reason{ReasonGPSRejectedHigh},
		},
		{
			"mostly stationary",
			func() Input {
				ps := line(600)
				p := lastPos(ps)
				return genInput(append(ps, genStationary(p.sec+1, 1, 3000, p.east, p.north, 5)...))
			},
			TierGood, []Reason{ReasonStationaryHeavy},
		},
		{
			"no GPS",
			func() Input { return genInput(withoutGPS(line(600), 0, 600)) },
			TierPoor, []Reason{ReasonNoGPS},
		}, {
			// An activity window of zero length (end equal to start) holds
			// at most one fix: there is no recording to rate, and the
			// window leaves the recording outside.
			"zero-length window",
			func() Input {
				in := genInput(line(600))
				in.End = in.Start
				return in
			},
			TierPoor, []Reason{ReasonGPSCoverageLow, ReasonWindowMismatch},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := tc.in()
			q := AssessGPS(in, CleanGPSDistance(in, MotionOptions{}))
			if q.Tier != tc.tier || !slices.Equal(q.Reasons, tc.reasons) {
				t.Fatalf("quality = %s %v, want %s %v (coverage %.3f gap %v rejected %.3f stationary %.3f)",
					q.Tier, q.Reasons, tc.tier, tc.reasons, q.Coverage, q.LargestGap, q.RejectedShare, q.StationaryShare)
			}
		})
	}

	t.Run("accuracy mean and coverage values", func(t *testing.T) {
		ps := line(1200)
		for i := range ps {
			ps[i].accuracyM, ps[i].hasAccuracy = int16(2+i%3*2), i%2 == 0 // 2, 4, 6 on even points
		}
		in := genInput(withoutGPS(ps, 600, 900))
		q := AssessGPS(in, CleanGPSDistance(in, MotionOptions{}))
		if q.MeanAccuracyM == nil || math.Abs(*q.MeanAccuracyM-4) > 0.05 {
			t.Fatalf("mean accuracy = %v, want 4", deref(q.MeanAccuracyM))
		}
		// 301 s without a fix, minus 10 s on either side covered by the
		// neighbouring fixes.
		wantCov := 1 - (301.0-20)/1199
		if math.Abs(q.Coverage-wantCov) > 0.002 {
			t.Fatalf("coverage = %.4f, want %.4f", q.Coverage, wantCov)
		}
		if q.LargestGap != 301*time.Second {
			t.Fatalf("largest gap = %v, want 301s", q.LargestGap)
		}
	})
}

func deref(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}

// genWalk50k returns 50 000 points of walking with regular stops and a
// gently rising altitude.
func genWalk50k() []genPos {
	var ps []genPos
	for len(ps) < 50000 {
		sec := 0.0
		if len(ps) > 0 {
			sec = lastPos(ps).sec + 1
		}
		p := genPos{}
		if len(ps) > 0 {
			p = lastPos(ps)
		}
		ps = append(ps, genLine(sec, 1, 1800, p.east, p.north, 1.4)...)
		q := lastPos(ps)
		ps = append(ps, genStationary(q.sec+1, 1, 600, q.east, q.north, uint64(len(ps)))...)
	}
	for i := range ps {
		ps[i].altitudeM, ps[i].hasAltitude = 400+ps[i].north*0.05, true
	}
	return ps
}

func BenchmarkDerive50k(b *testing.B) {
	in := genInput(genWalk50k())
	b.ResetTimer()
	for b.Loop() {
		res := CleanGPSDistance(in, MotionOptions{})
		PointSpeeds(in, res.CumulativeM, res.StopWindows, 0)
		PointGrades(in, res.CumulativeM)
		AssessGPS(in, res)
	}
}
