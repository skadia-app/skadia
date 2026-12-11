package valuecheck

import (
	"math"
	"testing"
)

// A recorder clock that jumps back by two hours in the middle of a walk
// puts later samples before the first one. The start-drift test measures
// its blocks from the earliest sample, so the elevation is still derived.
func TestDeriveElevationBackwardTimeJump(t *testing.T) {
	ps := genClimb(0, 1800, 0, 1.2, 500, 0.05)
	last := lastPos(ps)
	ps = append(ps, genClimb(last.sec+1-7200, 1800, last.north+1.2, 1.2, last.altitudeM+0.06, 0.05)...)
	in := genInput(ps)
	// The window spans the recording: from the earliest to the latest sample.
	for _, p := range in.Points {
		if p.Time.Before(in.Start) {
			in.Start = p.Time
		}
		if p.Time.After(in.End) {
			in.End = p.Time
		}
	}
	er := DeriveElevation(in, false)
	if !er.Available {
		t.Fatal("elevation unavailable after a backward time jump")
	}
	for name, v := range map[string]float64{"gain": er.GainM, "loss": er.LossM, "start drift": er.Quality.StartDriftM} {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			t.Fatalf("%s = %v, want finite", name, v)
		}
	}
	if er.GainM <= 0 {
		t.Fatalf("gain = %.1f on a climb, want > 0", er.GainM)
	}
}

// A NaN altitude counts as no altitude: that point gets no grade and its
// neighbours keep the grade of the climb instead of turning NaN.
func TestPointGradesNaNAltitude(t *testing.T) {
	ps := genLine(0, 1, 900, 0, 0, 1.5)
	cum := make([]float64, len(ps))
	for i := range ps {
		cum[i] = 1.5 * ps[i].sec
		ps[i].altitudeM = 500 + 0.10*cum[i]
		ps[i].hasAltitude = true
	}
	const bad = 450
	ps[bad].altitudeM = math.NaN()
	g := PointGrades(genInput(ps), cum)
	if g[bad] != nil {
		t.Fatalf("grade at the NaN altitude = %v, want nil", *g[bad])
	}
	for i := 50; i < len(ps)-50; i++ {
		if i == bad {
			continue
		}
		if g[i] == nil || math.IsNaN(*g[i]) || math.Abs(*g[i]-10) > 0.2 {
			t.Fatalf("grade[%d] = %v, want 10", i, deref(g[i]))
		}
	}
}
