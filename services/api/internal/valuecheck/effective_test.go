package valuecheck

import (
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"testing"
)

// effectiveCase is one synthetic stream for the effective derivation.
type effectiveCase struct {
	name string
	in   Input
}

// effectiveCases covers the generators the distance derivation is tested
// on, each with barometric-smooth altitude on top unless stated, so the
// vertical stop evidence takes part.
func effectiveCases() []effectiveCase {
	withAlt := func(ps []genPos) []genPos {
		for i := range ps {
			ps[i].altitudeM, ps[i].hasAltitude = 500+0.08*ps[i].north, true
		}
		return ps
	}
	var cases []effectiveCase
	add := func(name string, in Input) { cases = append(cases, effectiveCase{name, in}) }

	add("line", genInput(withAlt(genLine(0, 1, 1800, 0, 0, 1.4))))
	add("line without altitude", genInput(genLine(0, 1, 1800, 0, 0, 1.4)))
	add("stationary", genInput(withAlt(genStationary(0, 1, 1800, 0, 0, 5))))
	{
		ps := genLine(0, 1, 900, 0, 0, 1.4)
		q := lastPos(ps)
		ps = append(ps, genStationary(q.sec+1, 1, 600, q.east, q.north, 9)...)
		q = lastPos(ps)
		ps = append(ps, genLine(q.sec+1, 1, 900, q.east, q.north, 1.4)...)
		add("walk, stop, walk", genInput(withAlt(ps)))
	}
	{
		ps := withAlt(genLine(0, 1, 1800, 0, 0, 1.4))
		in := genInput(ps)
		in.Paused = []TimeRange{{Start: genTime(600), End: genTime(900)}}
		add("timer pause", in)
	}
	add("same-second records", genInput(genSubSecond(600, 4, 8)))
	{
		ps := genLine(0, 1, 600, 0, 0, 1.4)
		ps = append(ps, genLine(300, 1, 600, 0, 2000, 1.4)...)
		add("backward time jump", genInput(withAlt(ps)))
	}
	{
		ps := genLine(0, 1, 600, 0, 0, 1.4)
		q := lastPos(ps)
		ps = append(ps, genLine(q.sec+400, 1, 600, 0, q.north+500, 1.4)...)
		add("gap over 5 min", genInput(withAlt(ps)))
	}
	{
		ps := genLine(0, 1, 1800, 0, 0, 1.4)
		for i := 50; i < len(ps); i += 97 {
			ps[i].east += 300
		}
		add("spikes", genInput(withAlt(ps)))
	}
	add("barometric climb and descent", genInput(genUpDown(700, 400, 400)))
	{
		ps := genUpDown(700, 300, 300)
		r := rand.New(rand.NewPCG(7, 11))
		for i := range ps {
			ps[i].altitudeM += r.NormFloat64() * 3
		}
		add("gps-only altitude", genInput(ps))
	}
	{
		ps := genLine(0, 1, 1800, 0, 0, 1.4)
		for i := range ps {
			ps[i].altitudeM, ps[i].hasAltitude = 300, true
		}
		add("flat altitude", genInput(ps))
	}
	{
		// Hike-A shape: two hours at 1.2 m/s with a wiggle, a device
		// counter that loses distance (see TestCheckHikeAShape).
		ps := genLine(0, 1, 7200, 0, 0, 1.2)
		for i := range ps {
			ps[i].east = 20 * math.Sin(ps[i].north/300)
		}
		ps = withDevice(ps, 0.745, func(k int) bool { return k%1200 >= 500 && k%1200 < 572 })
		add("hike-a shape", genInput(withAlt(ps)))
	}
	return cases
}

func maxOf(vs []*float64) *float64 {
	var best *float64
	for _, v := range vs {
		if v != nil && (best == nil || *v > *best) {
			best = new(*v)
		}
	}
	return best
}

func TestDeriveEffectiveGPSMatchesCheck(t *testing.T) {
	for _, tc := range effectiveCases() {
		for _, dem := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/dem=%t", tc.name, dem), func(t *testing.T) {
				res := Check(CheckInput{Input: tc.in, AltitudeIsDEM: dem, File: FileValues{DistanceM: new(1000.0)}})
				ep := DeriveEffective(tc.in, EffectiveOptions{Distance: SourceGPS, AltitudeIsDEM: dem})
				if !ep.OK || ep.TotalM != res.GPS.TotalM {
					t.Fatalf("dem %t: total %v ok %t, check gps total %v", dem, ep.TotalM, ep.OK, res.GPS.TotalM)
				}
				if c := candidate(res.Distance, SourceGPS); c != nil && c.Value != ep.TotalM {
					t.Fatalf("dem %t: total %v, gps candidate %v", dem, ep.TotalM, c.Value)
				}
				d := CleanGPSDistance(tc.in, MotionOptionsFor(DeriveElevation(tc.in, dem)))
				if !slices.Equal(ep.CumulativeM, d.CumulativeM) {
					t.Fatalf("dem %t: cumulative differs from the check's", dem)
				}
				// The speed summary is the maximum of the effective speeds.
				mx := maxOf(ep.SpeedMS)
				if res.Speeds == nil || mx == nil || res.Speeds.GPSMaxMS == nil || *mx != *res.Speeds.GPSMaxMS {
					t.Fatalf("dem %t: max speed %v, summary %+v", dem, deref(mx), res.Speeds)
				}
				if got := res.Speeds.MaxSpeedMS(SourceGPS, 0); got == nil || *got != *mx {
					t.Fatalf("dem %t: summary gps max %v, want %v", dem, deref(got), *mx)
				}
				if res.Speeds.GPSCumMaxM != ep.TotalM || res.Speeds.DeviceMaxMS != nil || res.Speeds.DeviceCumMaxM != 0 {
					t.Fatalf("dem %t: summary %+v", dem, res.Speeds)
				}
				if ep.GradePct != nil {
					t.Fatalf("dem %t: grade without DeriveGrade", dem)
				}
			})
		}
	}
}

func TestMotionOptionsForInput(t *testing.T) {
	vertical := 0
	for _, tc := range effectiveCases() {
		for _, dem := range []bool{false, true} {
			want := MotionOptionsFor(DeriveElevation(tc.in, dem))
			if got := MotionOptionsForInput(tc.in, dem); got != want {
				t.Fatalf("%s dem %t: %+v, want %+v", tc.name, dem, got, want)
			}
			if want.Vertical {
				vertical++
			}
		}
	}
	if vertical == 0 {
		t.Fatal("no case with vertical evidence: the comparison does not cover barometric altitude")
	}
	if got := MotionOptionsForInput(genInput(genUpDown(700, 400, 400)), false); !got.Vertical {
		t.Fatal("barometric climb without vertical evidence")
	}
}

func TestDeriveEffectiveGroup(t *testing.T) {
	const window = 0
	for _, tc := range effectiveCases() {
		t.Run(tc.name, func(t *testing.T) {
			d := CleanGPSDistance(tc.in, MotionOptionsForInput(tc.in, false))
			if d.TotalM <= 0 {
				t.Skip("no own length")
			}
			target := 1.37 * d.TotalM
			ep := DeriveEffective(tc.in, EffectiveOptions{Distance: SourceGroup, GroupTargetM: target, DeriveGrade: true})
			if !ep.OK || relErr(ep.TotalM, target) > 1e-12 || relErr(ep.CumulativeM[len(ep.CumulativeM)-1], target) > 1e-12 {
				t.Fatalf("total %v last %v, want %v", ep.TotalM, ep.CumulativeM[len(ep.CumulativeM)-1], target)
			}
			f := target / d.TotalM
			unscaled := PointSpeeds(tc.in, d.CumulativeM, d.StopWindows, window)
			for i, v := range ep.SpeedMS {
				u := unscaled[i]
				if (v == nil) != (u == nil) {
					t.Fatalf("speed[%d] = %v, unscaled %v", i, deref(v), deref(u))
				}
				// Each speed is the difference of two scaled cumulative
				// values over one step, so rounding is relative to the step.
				if v != nil && math.Abs(*v-*u*f) > 1e-9*max(1, *u*f) {
					t.Fatalf("speed[%d] = %v, want %v", i, *v, *u*f)
				}
			}
			g := PointGrades(tc.in, ep.CumulativeM)
			for i := range g {
				if (g[i] == nil) != (ep.GradePct[i] == nil) || g[i] != nil && *g[i] != *ep.GradePct[i] {
					t.Fatalf("grade[%d] = %v, want %v", i, deref(ep.GradePct[i]), deref(g[i]))
				}
			}
			// The summary scales linearly.
			res := Check(CheckInput{Input: tc.in})
			got, want := res.Speeds.MaxSpeedMS(SourceGroup, target), maxOf(ep.SpeedMS)
			if got == nil || want == nil || relErr(*got, *want) > 1e-12 {
				t.Fatalf("summary group max %v, want %v", deref(got), deref(want))
			}
		})
	}
}

func TestDeriveEffectiveGroupWithoutFixes(t *testing.T) {
	ps := genLine(0, 1, 1800, 0, 0, 1.4)
	ps = withDevice(ps, 0.9, func(k int) bool { return false })
	for i := range ps {
		ps[i].noGPS = true
	}
	in := genInput(ps)
	const target = 3000.0
	ep := DeriveEffective(in, EffectiveOptions{Distance: SourceGroup, GroupTargetM: target})
	want, _ := ScaleCumulative(DeviceCumulative(in), target)
	if !ep.OK || !slices.Equal(ep.CumulativeM, want) || relErr(ep.TotalM, target) > 1e-12 {
		t.Fatalf("ok %t total %v: cumulative is not the scaled device distance", ep.OK, ep.TotalM)
	}
	res := Check(CheckInput{Input: in})
	s := res.Speeds
	if s == nil || s.GPSMaxMS != nil || s.GPSCumMaxM != 0 || s.DeviceMaxMS == nil || relErr(s.DeviceCumMaxM, deviceTotal(ps)) > 1e-12 {
		t.Fatalf("summary %+v", s)
	}
	got, mx := s.MaxSpeedMS(SourceGroup, target), maxOf(ep.SpeedMS)
	if got == nil || mx == nil || relErr(*got, *mx) > 1e-12 || math.Abs(*mx-0.9*1.4*target/deviceTotal(ps)) > 1e-9 {
		t.Fatalf("group max %v, derived %v", deref(got), deref(mx))
	}
	// gps is not derivable without fixes.
	if ep := DeriveEffective(in, EffectiveOptions{Distance: SourceGPS}); ep.OK || ep.CumulativeM != nil || ep.SpeedMS != nil {
		t.Fatalf("gps without fixes: %+v", ep)
	}
	if s.MaxSpeedMS(SourceGPS, 0) != nil {
		t.Fatal("summary gps max without fixes")
	}
}

// TestDeriveEffectiveGroupPeakScale: the peak test has an absolute offset,
// so the group speed is taken over the unscaled distance and scaled. A
// step at the start that is no peak at the own scale must stay one after
// scaling, or the derived maximum would leave the summary's linear one.
func TestDeriveEffectiveGroupPeakScale(t *testing.T) {
	ps := genLine(0, 1, 600, 0, 0, 1.3)
	d := 0.0
	for k := range ps {
		if k == 1 {
			d += 11
		} else if k > 1 {
			d += 1.3
		}
		ps[k].noGPS = true
		ps[k].deviceDistM, ps[k].hasDeviceDst = d, true
	}
	in := genInput(ps)
	s := Check(CheckInput{Input: in}).Speeds
	if s == nil || s.DeviceMaxMS == nil || math.Abs(*s.DeviceMaxMS-11) > 1e-9 {
		t.Fatalf("summary %+v, want a device max of 11", s)
	}
	for _, f := range []float64{0.5, 1, 2, 4} {
		target := f * d
		ep := DeriveEffective(in, EffectiveOptions{Distance: SourceGroup, GroupTargetM: target})
		got, want := maxOf(ep.SpeedMS), s.MaxSpeedMS(SourceGroup, target)
		if got == nil || want == nil || relErr(*got, *want) > 1e-12 || relErr(*got, 11*f) > 1e-9 {
			t.Fatalf("scale %v: derived max %v, summary %v, want %v", f, deref(got), deref(want), 11*f)
		}
	}
}

func TestDeriveEffectiveNotDerivable(t *testing.T) {
	// Neither fixes nor device distance: no group length.
	ps := genLine(0, 1, 600, 0, 0, 1.4)
	for i := range ps {
		ps[i].noGPS = true
		ps[i].altitudeM, ps[i].hasAltitude = 500+0.1*float64(i), true
	}
	in := genInput(ps)
	ep := DeriveEffective(in, EffectiveOptions{Distance: SourceGroup, GroupTargetM: 1000, DeriveGrade: true})
	if ep.OK || ep.CumulativeM != nil || ep.SpeedMS != nil || ep.TotalM != 0 || ep.GradePct != nil {
		t.Fatalf("group without length: %+v", ep)
	}
	if mx := Check(CheckInput{Input: in}).Speeds.MaxSpeedMS(SourceGroup, 1000); mx != nil {
		t.Fatalf("summary group max %v without length", *mx)
	}
	// Stationary fixes: a gps distance of 0 is derivable, a group scaling
	// of it is not.
	st := genInput(genStationary(0, 1, 600, 0, 0, 3))
	if ep := DeriveEffective(st, EffectiveOptions{Distance: SourceGPS}); !ep.OK || ep.TotalM != CleanGPSDistance(st, MotionOptions{}).TotalM {
		t.Fatalf("stationary gps: %+v", ep)
	}
}

func TestDeriveEffectiveFile(t *testing.T) {
	ps := withDevice(genUpDown(700, 300, 300), 1, func(int) bool { return false })
	in := genInput(ps)
	ep := DeriveEffective(in, EffectiveOptions{Distance: SourceFile})
	if !ep.OK || ep.CumulativeM != nil || ep.SpeedMS != nil || ep.GradePct != nil || ep.TotalM != 0 {
		t.Fatalf("file without grade: %+v", ep)
	}
	ep = DeriveEffective(in, EffectiveOptions{Distance: SourceFile, AltitudeIsDEM: true, DeriveGrade: true})
	want := PointGrades(in, DeviceCumulative(in))
	if !ep.OK || ep.CumulativeM != nil || len(ep.GradePct) != len(want) {
		t.Fatalf("file with dem grade: %+v", ep)
	}
	n := 0
	for i := range want {
		if (want[i] == nil) != (ep.GradePct[i] == nil) || want[i] != nil && *want[i] != *ep.GradePct[i] {
			t.Fatalf("grade[%d] = %v, want %v", i, deref(ep.GradePct[i]), deref(want[i]))
		}
		if want[i] != nil {
			n++
		}
	}
	if n == 0 {
		t.Fatal("no grade derived")
	}
	// Without any device distance the grade stays nil.
	noDev := genInput(genUpDown(700, 300, 300))
	if ep := DeriveEffective(noDev, EffectiveOptions{Distance: SourceFile, DeriveGrade: true}); !ep.OK || ep.GradePct != nil {
		t.Fatalf("file grade without device distance: %+v", ep)
	}
}

func BenchmarkDeriveEffective50k(b *testing.B) {
	in := genInput(genWalk50k())
	b.ResetTimer()
	for b.Loop() {
		DeriveEffective(in, EffectiveOptions{Distance: SourceGPS, DeriveGrade: true})
	}
}
