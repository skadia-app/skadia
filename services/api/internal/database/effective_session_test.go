package database

import (
	"math"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

func gradePt(base time.Time, s int, g *float64) model.StreamPoint {
	return model.StreamPoint{Time: base.Add(time.Duration(s) * time.Second), GradePct: g}
}

// approx compares a rounded statistic with an exact expectation.
func approx(t *testing.T, name string, got *float64, want float64) {
	t.Helper()
	if got == nil || math.Abs(*got-want) > 1e-9 {
		t.Errorf("%s = %v, want %v", name, got, want)
	}
}

func TestSessionGradeStats_Intervals(t *testing.T) {
	base := time.Date(2030, 1, 1, 8, 0, 0, 0, time.UTC)
	pts := []model.StreamPoint{
		gradePt(base, 0, new(2.0)),
		gradePt(base, 10, new(4.0)),    // 10 s, interval grade 3
		gradePt(base, 40, new(-2.0)),   // 30 s, interval grade 1
		gradePt(base, 50, new(-6.0)),   // 10 s, interval grade -4
		gradePt(base, 200, new(9.0)),   // gap > 60 s: not counted
		gradePt(base, 210, nil),        // no grade: not counted
		gradePt(base, 220, new(1.0)),   // previous has no grade: not counted
		gradePt(base, 230, new(1.0)),   // overlaps the pause below: not counted
		gradePt(base, 240, new(1.0)),   // overlaps the pause below: not counted
		gradePt(base, 240, new(100.0)), // dt 0: not counted, but a point maximum
	}
	paused := []valuecheck.TimeRange{{Start: base.Add(225 * time.Second), End: base.Add(232 * time.Second)}}
	got := sessionGradeStats(pts, paused)

	// counted: 10 s @3, 30 s @1, 10 s @-4
	approx(t, "avg", got.AvgGradePct, (30.0+30.0-40.0)/50)
	approx(t, "avg_pos", got.AvgPosGradePct, (30.0+30.0)/40)
	approx(t, "avg_neg", got.AvgNegGradePct, -4)
	approx(t, "max_pos", got.MaxPosGradePct, 100)
	approx(t, "max_neg", got.MaxNegGradePct, -6)
}

func TestSessionGradeStats_NoIntervals(t *testing.T) {
	base := time.Date(2030, 1, 1, 8, 0, 0, 0, time.UTC)
	got := sessionGradeStats([]model.StreamPoint{gradePt(base, 0, new(-3.0))}, nil)
	if got.AvgGradePct != nil || got.AvgPosGradePct != nil || got.AvgNegGradePct != nil || got.MaxPosGradePct != nil {
		t.Errorf("unexpected values %+v", got)
	}
	approx(t, "max_neg", got.MaxNegGradePct, -3)
}

// expectedGradeStats recomputes the statistics from loaded points with a
// plain loop (no pauses in the fixtures using it).
func expectedGradeStats(pts []model.StreamPoint) (avg, pos, neg, maxPos, maxNeg float64) {
	var sum, t, ps, pt, ns, nt float64
	for i, p := range pts {
		if p.GradePct == nil {
			continue
		}
		if *p.GradePct > maxPos {
			maxPos = *p.GradePct
		}
		if *p.GradePct < maxNeg {
			maxNeg = *p.GradePct
		}
		if i == 0 || pts[i-1].GradePct == nil {
			continue
		}
		dt := p.Time.Sub(pts[i-1].Time).Seconds()
		if dt <= 0 || dt > 60 {
			continue
		}
		g := (*pts[i-1].GradePct + *p.GradePct) / 2
		sum, t = sum+g*dt, t+dt
		if g > 0 {
			ps, pt = ps+g*dt, pt+dt
		} else if g < 0 {
			ns, nt = ns+g*dt, nt+dt
		}
	}
	r := func(v float64) float64 { return math.Round(v*100) / 100 }
	return r(sum / t), r(ps / pt), r(ns / nt), r(maxPos), r(maxNeg)
}

func (e *vtEnv) checkGradeStats(id string, wantDerived bool) {
	e.t.Helper()
	pts, _, src := e.pmcLoad(id)
	got, err := e.db.EffectiveSessionGradeStats(e.ctx, src)
	if err != nil {
		e.t.Fatal(err)
	}
	if !wantDerived {
		if got != nil {
			e.t.Fatalf("stats %+v for a file activity, want nil", got)
		}
		return
	}
	if got == nil || len(pts) == 0 {
		e.t.Fatalf("stats %+v over %d points", got, len(pts))
	}
	avg, pos, neg, maxPos, maxNeg := expectedGradeStats(pts)
	approx(e.t, "avg", got.AvgGradePct, avg)
	approx(e.t, "avg_pos", got.AvgPosGradePct, pos)
	approx(e.t, "avg_neg", got.AvgNegGradePct, neg)
	approx(e.t, "max_pos", got.MaxPosGradePct, maxPos)
	approx(e.t, "max_neg", got.MaxNegGradePct, maxNeg)
	if got.AvgGradePct != nil && *got.AvgGradePct == 99 {
		e.t.Fatal("stored grade used")
	}
}

func TestEffectiveSessionGradeStats_GPSDecision(t *testing.T) {
	e := newVTEnv(t)
	ref := vtReference(t, vtDefaultHike())
	id := e.esActivity(esFixture{extras: true})
	e.apply(id, TotalsOptions{File: vtImpossibleDistance(ref)})
	e.checkGradeStats(id, true)
}

func TestEffectiveSessionGradeStats_DEMOnly(t *testing.T) {
	e := newVTEnv(t)
	ref := vtReference(t, vtDefaultHike())
	id := e.esActivity(esFixture{})
	e.apply(id, TotalsOptions{File: vtPlausible(ref)})
	e.exec(`UPDATE activities SET elevation_source = 'dem' WHERE id = $1`, id)
	_, _, src := e.pmcLoad(id)
	if src.DerivesDistance() || !src.ElevationDEM {
		t.Fatalf("sources %+v", src)
	}
	e.checkGradeStats(id, true)
}

func TestEffectiveSessionGradeStats_FileActivity(t *testing.T) {
	e := newVTEnv(t)
	ref := vtReference(t, vtDefaultHike())
	id := e.esActivity(esFixture{})
	e.apply(id, TotalsOptions{File: vtPlausible(ref)})
	e.checkGradeStats(id, false)
}

// A statistic without a value keeps the stored device value.
func TestSessionGradeStats_ApplyToKeepsStoredWithoutValue(t *testing.T) {
	a := &model.Activity{
		AvgGradePct: new(7.0), AvgPosGradePct: new(8.0), AvgNegGradePct: new(-8.0),
		MaxPosGradePct: new(9.0), MaxNegGradePct: new(-9.0),
	}
	(&SessionGradeStats{AvgGradePct: new(1.5), MaxNegGradePct: new(-2.5)}).ApplyTo(a)
	approx(t, "avg", a.AvgGradePct, 1.5)
	approx(t, "max_neg", a.MaxNegGradePct, -2.5)
	approx(t, "avg_pos", a.AvgPosGradePct, 8)
	approx(t, "avg_neg", a.AvgNegGradePct, -8)
	approx(t, "max_pos", a.MaxPosGradePct, 9)
	(*SessionGradeStats)(nil).ApplyTo(a)
	approx(t, "avg after nil", a.AvgGradePct, 1.5)
}
