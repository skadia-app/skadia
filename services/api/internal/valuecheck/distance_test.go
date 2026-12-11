package valuecheck

import (
	"math"
	"slices"
	"testing"
	"time"
)

func TestNormalise(t *testing.T) {
	tests := []struct {
		name  string
		secs  []float64
		start float64
		end   float64
		want  [][]int
	}{
		{"ascending", []float64{0, 1, 2, 3}, 0, 3, [][]int{{0, 1, 2, 3}}},
		{"duplicate timestamps keep first", []float64{0, 1, 1, 2, 2, 2, 3}, 0, 3, [][]int{{0, 1, 3, 6}}},
		{"backward jump splits", []float64{10, 11, 12, 5, 6, 7}, 0, 20, [][]int{{0, 1, 2}, {3, 4, 5}}},
		{"duplicate dropped before jump test", []float64{10, 11, 12, 11, 13}, 0, 20, [][]int{{0, 1, 2, 4}}},
		{"duplicate across segments dropped", []float64{10, 11, 12, 5, 11, 13}, 0, 20, [][]int{{0, 1, 2}, {3, 5}}},
		{"window clipping", []float64{0, 1, 2, 3, 4, 5}, 1, 4, [][]int{{1, 2, 3, 4}}},
		{"all outside", []float64{0, 1}, 5, 6, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ps := make([]genPos, len(tc.secs))
			for i, s := range tc.secs {
				ps[i] = genPos{sec: s}
			}
			in := Input{Points: genPoints(ps), Start: genTime(tc.start), End: genTime(tc.end)}
			got := normalise(in)
			if !slices.EqualFunc(got, tc.want, slices.Equal[[]int]) {
				t.Fatalf("normalise = %v, want %v", got, tc.want)
			}
		})
	}
}

// genSubSecond moves north at speedMS with perSec records per second that
// all carry the same whole-second timestamp (sub-second recording stored
// at one-second resolution).
func genSubSecond(seconds, perSec int, speedMS float64) []genPos {
	var out []genPos
	for s := range seconds {
		for k := range perSec {
			north := speedMS * (float64(s) + float64(k)/float64(perSec))
			out = append(out, genPos{sec: float64(s), north: north, altitudeM: 500 + north/100, hasAltitude: true})
		}
	}
	return out
}

// doubled stores every sample twice in a row (exact duplicate rows).
func doubled(ps []genPos) []genPos {
	out := make([]genPos, 0, 2*len(ps))
	for _, p := range ps {
		out = append(out, p, p)
	}
	return out
}

func TestNormaliseSameTimestamp(t *testing.T) {
	flat := func(segs [][]int) []int {
		var out []int
		for _, s := range segs {
			out = append(out, s...)
		}
		return out
	}
	t.Run("exact duplicates collapse", func(t *testing.T) {
		ps := doubled(genLine(0, 1, 5, 0, 0, 1))
		got := normalise(genInput(ps))
		if want := [][]int{{0, 2, 4, 6, 8}}; !slices.EqualFunc(got, want, slices.Equal[[]int]) {
			t.Fatalf("normalise = %v, want %v", got, want)
		}
	})
	t.Run("distinct same-second records are kept in stored order", func(t *testing.T) {
		ps := genSubSecond(3, 4, 8)
		got := normalise(genInput(ps))
		if len(got) != 1 || len(got[0]) != 12 || !slices.IsSorted(got[0]) {
			t.Fatalf("normalise = %v, want one segment with all 12 records in order", got)
		}
	})
	t.Run("duplicated sub-second records collapse to the distinct ones", func(t *testing.T) {
		// Each second's four records stored twice, once interleaved and
		// once as a repeated block.
		base := genSubSecond(2, 4, 8)
		ps := append(doubled(base[:4]), append(append([]genPos{}, base[4:]...), base[4:]...)...)
		got := flat(normalise(genInput(ps)))
		if want := []int{0, 2, 4, 6, 8, 9, 10, 11}; !slices.Equal(got, want) {
			t.Fatalf("normalise = %v, want %v", got, want)
		}
	})
	t.Run("same time and position with a different altitude is kept", func(t *testing.T) {
		ps := []genPos{
			{sec: 0, altitudeM: 500, hasAltitude: true},
			{sec: 0, altitudeM: 501, hasAltitude: true},
			{sec: 1, altitudeM: 501, hasAltitude: true},
		}
		if got := flat(normalise(genInput(ps))); len(got) != 3 {
			t.Fatalf("normalise = %v, want all 3", got)
		}
	})
	t.Run("exact duplicate across a backward jump is dropped", func(t *testing.T) {
		ps := []genPos{{sec: 10}, {sec: 11, north: 1}, {sec: 12, north: 2}, {sec: 11, north: 1}, {sec: 11, north: 5}, {sec: 13, north: 6}}
		got := normalise(genInput(ps))
		if want := [][]int{{0, 1, 2}, {4, 5}}; !slices.EqualFunc(got, want, slices.Equal[[]int]) {
			t.Fatalf("normalise = %v, want %v", got, want)
		}
	})
}

func TestCleanGPSDistance_SameTimestamp(t *testing.T) {
	t.Run("sub-second records add their distance", func(t *testing.T) {
		ps := genSubSecond(600, 4, 8)
		in := genInput(ps)
		res := CleanGPSDistance(in, MotionOptions{})
		want := 8 * (599 + 0.75)
		if relErr(res.TotalM, want) > 1e-4 || res.FixCount != len(ps) {
			t.Fatalf("total = %.2f over %d fixes, want %.2f over %d", res.TotalM, res.FixCount, want, len(ps))
		}
		if res.RejectedShare > 0 {
			t.Fatalf("rejected share = %v, want 0", res.RejectedShare)
		}
		for i, v := range PointSpeeds(in, res.CumulativeM, res.StopWindows, 0) {
			if v == nil || math.IsNaN(*v) || math.IsInf(*v, 0) {
				t.Fatalf("speed[%d] = %v, want a finite value", i, v)
			}
			// Whole-second timestamps make the per-window speed coarse,
			// but never zero or wildly off inside the track.
			if i >= 40 && i < len(ps)-40 && (*v < 6 || *v > 10) {
				t.Fatalf("speed[%d] = %.2f, want ≈ 8", i, *v)
			}
		}
		mt := RecordingMovingTime(in, res, MovingTimeOptions{})
		if math.Abs(mt.Seconds-599) > 1 {
			t.Fatalf("moving = %.0f s, want ≈ 599", mt.Seconds)
		}
	})
	t.Run("fast sub-second records are not outliers", func(t *testing.T) {
		// Zero time steps carry no speed; they must not drag the local
		// median down and turn regular fixes into outliers.
		for _, perSec := range []int{2, 4} {
			res := CleanGPSDistance(genInput(genSubSecond(300, perSec, 25)), MotionOptions{})
			if res.RejectedShare > 0 {
				t.Fatalf("%d per second: rejected share = %v, want 0", perSec, res.RejectedShare)
			}
		}
	})
	t.Run("every row stored twice gives the same result", func(t *testing.T) {
		ps := genLine(0, 1, 1200, 0, 0, 1.4)
		once := CleanGPSDistance(genInput(ps), MotionOptions{})
		twice := CleanGPSDistance(genInput(doubled(ps)), MotionOptions{})
		if math.Abs(once.TotalM-twice.TotalM) > 1e-6 || once.FixCount != twice.FixCount {
			t.Fatalf("doubled: total %.3f fixes %d, single: total %.3f fixes %d", twice.TotalM, twice.FixCount, once.TotalM, once.FixCount)
		}
	})
}

func TestCleanGPSDistance_StraightLine(t *testing.T) {
	tests := []struct {
		name    string
		stepS   float64
		n       int
		speedMS float64
	}{
		{"walk 1 Hz", 1, 3600, 1.4},
		{"run 1 Hz", 1, 3600, 3},
		{"ride 1 Hz", 1, 3600, 8},
		{"walk sparse", 5, 720, 1.2},
		{"slow hike 1 Hz", 1, 3600, 0.6},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ps := genLine(0, tc.stepS, tc.n, 0, 0, tc.speedMS)
			res := CleanGPSDistance(genInput(ps), MotionOptions{})
			want := lastPos(ps).north
			if e := relErr(res.TotalM, want); e > 0.005 {
				t.Fatalf("total = %.1f, want %.1f (err %.2f%%)", res.TotalM, want, e*100)
			}
			if len(res.CumulativeM) != len(ps) {
				t.Fatalf("cumulative len = %d, want %d", len(res.CumulativeM), len(ps))
			}
			if res.CumulativeM[len(ps)-1] != res.TotalM {
				t.Fatalf("last cumulative %.1f != total %.1f", res.CumulativeM[len(ps)-1], res.TotalM)
			}
			if !slices.IsSorted(res.CumulativeM) {
				t.Fatal("cumulative not monotone")
			}
			if res.RejectedShare != 0 {
				t.Fatalf("rejected share = %v, want 0", res.RejectedShare)
			}
			// Accepted fixes inside the noise radius are interpolated, so the
			// cumulative distance has no staircase steps.
			for i := 1; i < len(ps); i++ {
				if step := res.CumulativeM[i] - res.CumulativeM[i-1]; step > 1.05*tc.speedMS*tc.stepS {
					t.Fatalf("cumulative step %d = %.2f m, want <= %.2f", i, step, 1.05*tc.speedMS*tc.stepS)
				}
			}
			if len(res.StopWindows) != 0 {
				t.Fatalf("stop windows = %v, want none", res.StopWindows)
			}
		})
	}
}

func TestCleanGPSDistance_Outliers(t *testing.T) {
	base := func() []genPos { return genLine(0, 1, 1200, 0, 0, 3) }
	tests := []struct {
		name     string
		mutate   func([]genPos) []genPos
		rejected []int
	}{
		{
			name: "single spikes",
			mutate: func(ps []genPos) []genPos {
				for _, i := range []int{100, 400, 401 + 300, 1000} {
					ps[i].east += 250
				}
				return ps
			},
			rejected: []int{100, 400, 701, 1000},
		},
		{
			name: "multi-point excursion",
			mutate: func(ps []genPos) []genPos {
				for i := 500; i < 506; i++ {
					ps[i].east += 80
				}
				return ps
			},
			rejected: []int{500, 501, 502, 503, 504, 505},
		},
		{
			name: "endpoint outliers",
			mutate: func(ps []genPos) []genPos {
				ps[0].east -= 400
				ps[1].east -= 380
				ps[len(ps)-1].north += 600
				return ps
			},
			rejected: []int{0, 1, 1199},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			clean := base()
			ps := tc.mutate(base())
			res := CleanGPSDistance(genInput(ps), MotionOptions{})
			want := lastPos(clean).north
			if e := relErr(res.TotalM, want); e > 0.005 {
				t.Fatalf("total = %.1f, want %.1f (err %.2f%%)", res.TotalM, want, e*100)
			}
			for _, i := range tc.rejected {
				if res.Accepted[i] {
					t.Errorf("point %d accepted, want rejected", i)
				}
			}
			wantShare := float64(len(tc.rejected)) / float64(len(ps))
			if math.Abs(res.RejectedShare-wantShare) > 1e-9 {
				t.Errorf("rejected share = %v, want %v", res.RejectedShare, wantShare)
			}
		})
	}
}

func TestCleanGPSDistance_StationaryJitter(t *testing.T) {
	var ps []genPos
	ps = append(ps, genLine(0, 1, 1200, 0, 0, 1.4)...) // 20 min walk
	p := lastPos(ps)
	ps = append(ps, genStationary(p.sec+1, 1, 2400, p.east, p.north, 7)...) // 40 min stop
	ps = append(ps, genLine(lastPos(ps).sec+1, 1, 1200, p.east, p.north, 1.4)...)
	p = lastPos(ps)
	ps = append(ps, genStationary(p.sec+1, 1, 3600, p.east, p.north, 11)...) // 60 min stop

	res := CleanGPSDistance(genInput(ps), MotionOptions{})
	want := 2 * 1199 * 1.4
	if res.TotalM < want*0.995 || res.TotalM > want*1.01 {
		t.Fatalf("total = %.1f, want %.1f within -0.5 %%/+1 %%", res.TotalM, want)
	}
	var stopped time.Duration
	for _, w := range res.StopWindows {
		stopped += w.End.Sub(w.Start)
	}
	if stopped < 90*time.Minute {
		t.Fatalf("stop windows cover %v, want >= 90 min", stopped)
	}
}

func TestCleanGPSDistance_VerticalMotion(t *testing.T) {
	t.Run("steep slow climb is not a stop", func(t *testing.T) {
		// 0.15 m/s horizontally (9 m per stop window) while the barometer
		// climbs 0.08 m/s (4.8 m per stop window).
		ps := withClimb(genLine(0, 1, 1200, 0, 0, 0.15), 0.08)
		want := 1199 * 0.15
		res := CleanGPSDistance(genInput(ps), MotionOptions{Vertical: true})
		if relErr(res.TotalM, want) > 0.02 {
			t.Fatalf("total = %.1f, want %.1f ± 2 %%", res.TotalM, want)
		}
		if len(res.StopWindows) != 0 {
			t.Fatalf("stop windows = %v, want none", res.StopWindows)
		}
		// Without vertical evidence the same track is horizontally a run of
		// short stops (the distance is still kept, see StopShape).
		if res := CleanGPSDistance(genInput(ps), MotionOptions{}); len(res.StopWindows) == 0 {
			t.Fatalf("horizontal only: no stop windows, want short stops")
		}
	})

	t.Run("altitude noise and interleaved series at rest stay a stop", func(t *testing.T) {
		// Two records per second whose altitudes come from two series
		// 3.2 m apart, in varying order, plus a single 4 m spike: the
		// altitude range exceeds stopVerticalM, the altitude trend does not.
		base := genStationary(0, 1, 1800, 0, 0, 23)
		var ps []genPos
		for i, p := range base {
			a, b := p, p
			a.altitudeM, a.hasAltitude = 500, true
			b.altitudeM, b.hasAltitude = 503.2, true
			b.east += 0.1
			if i%3 == 0 {
				a, b = b, a
			}
			if i == 900 {
				a.altitudeM += 4
			}
			ps = append(ps, a, b)
		}
		in := genInput(ps)
		res := CleanGPSDistance(in, MotionOptions{Vertical: true})
		if mt := RecordingMovingTime(in, res, MovingTimeOptions{}); mt.Seconds > 60 {
			t.Fatalf("moving = %.0f s, want ≈ 0 while standing", mt.Seconds)
		}
	})

	t.Run("barometric noise at rest stays a stop", func(t *testing.T) {
		ps := genStationary(0, 1, 1800, 0, 0, 21)
		for i := range ps {
			// ±1 m sensor noise around a constant altitude.
			ps[i].altitudeM = 500 + math.Sin(ps[i].sec/7)*0.6 + math.Sin(ps[i].sec/3)*0.4
			ps[i].hasAltitude = true
		}
		res := CleanGPSDistance(genInput(ps), MotionOptions{Vertical: true})
		if res.TotalM > 15 {
			t.Fatalf("total = %.1f m, want < 15 m while standing", res.TotalM)
		}
	})
}

func TestCleanGPSDistance_StopShape(t *testing.T) {
	t.Run("slow walking does not chain into one long stop", func(t *testing.T) {
		// 0.15 m/s for 20 min: every 60 s window stays within 15 m of its
		// first fix, but the person leaves any fixed 15 m circle within
		// about two minutes, so no stop may last much longer than that.
		ps := genLine(0, 1, 1200, 0, 0, 0.15)
		res := CleanGPSDistance(genInput(ps), MotionOptions{})
		for _, w := range res.StopWindows {
			if d := w.End.Sub(w.Start); d > 4*time.Minute {
				t.Fatalf("stop window of %v, want none longer than 4 min", d)
			}
		}
		want := 1199 * 0.15
		if relErr(res.TotalM, want) > 0.03 {
			t.Fatalf("total = %.1f, want %.1f ± 3 %%", res.TotalM, want)
		}
	})

	t.Run("walking around inside a stop counts beyond the accuracy gate", func(t *testing.T) {
		// Circling a 6 m radius at 0.5 m/s for 10 min (a summit or a
		// viewpoint), 2 m reported accuracy: the circle never leaves the
		// stop radius, but the walking is real and far above the gate.
		var ps []genPos
		for i := range 600 {
			a := 0.5 * float64(i) / 6
			ps = append(ps, genPos{sec: float64(i), east: 6 * math.Cos(a), north: 6 * math.Sin(a), accuracyM: 2, hasAccuracy: true})
		}
		res := CleanGPSDistance(genInput(ps), MotionOptions{})
		if len(res.StopWindows) == 0 {
			t.Fatalf("no stop window, want the circle classified as a stop")
		}
		want := 599 * 0.5
		if res.TotalM < 0.9*want || res.TotalM > 1.01*want {
			t.Fatalf("total = %.1f, want ≈ %.1f (≥ 90 %%)", res.TotalM, want)
		}
	})
}

func TestCleanGPSDistance_WindingSlowPath(t *testing.T) {
	// A switchback path walked at 0.8 m/s with 1 Hz fixes: 4 m legs that
	// turn by 90° every 5 s (net progress 0.4 m/s, so never a stop). Moving stretches count every accepted step,
	// so the path length is kept; a chord from an anchor that waits for
	// the noise radius would cut every corner.
	var ps []genPos
	e, n := 0.0, 0.0
	dirs := [][2]float64{{1, 0}, {0, 1}, {-1, 0}, {0, 1}}
	for i := range 2400 {
		ps = append(ps, genPos{sec: float64(i), east: e, north: n})
		d := dirs[(i/5)%len(dirs)]
		e, n = e+0.8*d[0], n+0.8*d[1]
	}
	want := 2399 * 0.8
	res := CleanGPSDistance(genInput(ps), MotionOptions{})
	if relErr(res.TotalM, want) > 0.01 {
		t.Fatalf("total = %.1f, want %.1f ± 1 %%", res.TotalM, want)
	}
}

func TestCleanGPSDistance_Structure(t *testing.T) {
	t.Run("duplicate timestamps", func(t *testing.T) {
		ps := genLine(0, 1, 600, 0, 0, 3)
		var dup []genPos
		for i, p := range ps {
			dup = append(dup, p)
			if i%50 == 0 {
				q := p
				q.east += 40 // a conflicting second sample for the same second
				dup = append(dup, q)
			}
		}
		res := CleanGPSDistance(genInput(dup), MotionOptions{})
		if e := relErr(res.TotalM, lastPos(ps).north); e > 0.005 {
			t.Fatalf("total = %.1f, want %.1f", res.TotalM, lastPos(ps).north)
		}
		if len(res.CumulativeM) != len(dup) {
			t.Fatalf("cumulative len = %d, want %d", len(res.CumulativeM), len(dup))
		}
	})

	t.Run("backward time jump is never joined", func(t *testing.T) {
		a := genLine(600, 1, 600, 0, 0, 3)
		b := genLine(0, 1, 300, 5000, 0, 3) // restarts earlier, 5 km east
		ps := append(append([]genPos{}, a...), b...)
		in := genInput(ps)
		in.Start, in.End = genTime(0), genTime(1200)
		res := CleanGPSDistance(in, MotionOptions{})
		want := lastPos(a).north + lastPos(b).north
		if e := relErr(res.TotalM, want); e > 0.005 {
			t.Fatalf("total = %.1f, want %.1f", res.TotalM, want)
		}
	})

	t.Run("gap over 5 min adds straight line", func(t *testing.T) {
		a := genLine(0, 1, 600, 0, 0, 3)
		b := genLine(lastPos(a).sec+600, 1, 600, 2000, lastPos(a).north, 3)
		ps := append(append([]genPos{}, a...), b...)
		res := CleanGPSDistance(genInput(ps), MotionOptions{})
		want := lastPos(a).north + 2000 + (lastPos(b).north - lastPos(a).north)
		if e := relErr(res.TotalM, want); e > 0.005 {
			t.Fatalf("total = %.1f, want %.1f", res.TotalM, want)
		}
	})

	t.Run("timer pause contributes nothing", func(t *testing.T) {
		a := genLine(0, 1, 600, 0, 0, 3)
		moved := genLine(lastPos(a).sec+1, 1, 120, 0, lastPos(a).north, 15) // recorded while paused
		b := genLine(lastPos(moved).sec+1, 1, 600, 3000, 0, 3)
		ps := append(append(append([]genPos{}, a...), moved...), b...)
		in := genInput(ps)
		in.Paused = []TimeRange{{Start: genTime(lastPos(a).sec), End: genTime(lastPos(moved).sec + 1)}}
		res := CleanGPSDistance(in, MotionOptions{})
		want := lastPos(a).north + lastPos(b).north
		if e := relErr(res.TotalM, want); e > 0.005 {
			t.Fatalf("total = %.1f, want %.1f", res.TotalM, want)
		}
		for i := len(a); i < len(a)+len(moved); i++ {
			if res.Accepted[i] {
				t.Fatalf("paused point %d accepted", i)
			}
		}
	})

	t.Run("window clipping and points without position", func(t *testing.T) {
		ps := genLine(0, 1, 1200, 0, 0, 3)
		for i := 300; i < 310; i++ {
			ps[i].noGPS = true
		}
		in := Input{Points: genPoints(ps), Start: genTime(100), End: genTime(1000)}
		res := CleanGPSDistance(in, MotionOptions{})
		want := 900 * 3.0
		if e := relErr(res.TotalM, want); e > 0.005 {
			t.Fatalf("total = %.1f, want %.1f", res.TotalM, want)
		}
		if res.CumulativeM[50] != 0 || res.Accepted[50] {
			t.Fatalf("point before window: cum %.1f accepted %v", res.CumulativeM[50], res.Accepted[50])
		}
		if res.CumulativeM[1100] != res.TotalM {
			t.Fatalf("point after window carries %.1f, want %.1f", res.CumulativeM[1100], res.TotalM)
		}
		if res.CumulativeM[305] != res.CumulativeM[299] {
			t.Fatalf("point without position %.1f, want carried %.1f", res.CumulativeM[305], res.CumulativeM[299])
		}
		if res.RejectedShare != 0 {
			t.Fatalf("rejected share = %v, want 0 (no-position points are not rejections)", res.RejectedShare)
		}
	})
}

func TestCleanGPSDistance_Empty(t *testing.T) {
	res := CleanGPSDistance(Input{}, MotionOptions{})
	if res.TotalM != 0 || res.LowerBoundM != 0 || len(res.CumulativeM) != 0 {
		t.Fatalf("empty input: %+v", res)
	}
}

func TestRejectSpikes(t *testing.T) {
	fixesOf := func(ps []genPos) []fix {
		pts := genPoints(ps)
		fs := make([]fix, len(pts))
		for i := range pts {
			fs[i] = fix{idx: i, t: pts[i].Time, lat: *pts[i].Lat, lng: *pts[i].Lng, radius: noiseRadius(&pts[i])}
		}
		return fs
	}
	tests := []struct {
		name   string
		mutate func([]genPos)
		want   []int
	}{
		{"single spike", func(ps []genPos) { ps[100].east += 250 }, []int{100}},
		{"spike just above threshold", func(ps []genPos) { ps[50].east += 14 }, []int{50}}, // 3 m/s median: threshold 13 m/s, step 14.3 m/s
		{"deviation below threshold", func(ps []genPos) { ps[50].east += 12 }, nil},        // step 12.4 m/s,
		{"fast on one side only", func(ps []genPos) {
			for i := 150; i < len(ps); i++ {
				ps[i].east += 500 // a jump that stays: not a spike
			}
		}, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ps := genLine(0, 1, 300, 0, 0, 3)
			tc.mutate(ps)
			fs := fixesOf(ps)
			rejected := make([]bool, len(fs))
			rejectSpikes(fs, localMedianSpeeds(fs), rejected)
			var got []int
			for i, r := range rejected {
				if r {
					got = append(got, i)
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("rejected = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestInputExcluded(t *testing.T) {
	in := Input{
		Paused: []TimeRange{{Start: genTime(10), End: genTime(20)}},
		Lifts:  []TimeRange{{Start: genTime(100), End: genTime(200)}},
	}
	for _, tc := range []struct {
		sec  float64
		want bool
	}{{5, false}, {10, false}, {15, true}, {20, false}, {150, true}, {200, false}, {300, false}} {
		if got := in.Excluded(genTime(tc.sec)); got != tc.want {
			t.Errorf("Excluded(%v s) = %v, want %v", tc.sec, got, tc.want)
		}
	}
}
