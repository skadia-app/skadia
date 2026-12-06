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
			res := CleanGPSDistance(genInput(ps))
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
			res := CleanGPSDistance(genInput(ps))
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

	res := CleanGPSDistance(genInput(ps))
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
		res := CleanGPSDistance(genInput(dup))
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
		res := CleanGPSDistance(in)
		want := lastPos(a).north + lastPos(b).north
		if e := relErr(res.TotalM, want); e > 0.005 {
			t.Fatalf("total = %.1f, want %.1f", res.TotalM, want)
		}
	})

	t.Run("gap over 5 min adds straight line", func(t *testing.T) {
		a := genLine(0, 1, 600, 0, 0, 3)
		b := genLine(lastPos(a).sec+600, 1, 600, 2000, lastPos(a).north, 3)
		ps := append(append([]genPos{}, a...), b...)
		res := CleanGPSDistance(genInput(ps))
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
		res := CleanGPSDistance(in)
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
		res := CleanGPSDistance(in)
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
	res := CleanGPSDistance(Input{})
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
