package database

import (
	"math"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// The probe derives what the layer serves for the given sources: the last
// cumulative distance and the maximum speed equal the materialised totals
// of the decision, rows outside the window are counted, a file source
// derives nothing, and a wrong applied value is stale.
func TestProbeEffectiveStream(t *testing.T) {
	e := newVTEnv(t)
	ref := vtReference(t, vtDefaultHike())
	id := e.esActivity(esFixture{extras: true})
	e.apply(id, TotalsOptions{File: vtImpossibleDistance(ref)})
	if d := e.rows(id)[valuecheck.MetricDistance]; vtDecision(d) != "auto/gps" {
		t.Fatalf("decision %s", vtDecision(d))
	}
	dist, maxSpeed := e.esTotals(id)

	pr, err := ProbeEffectiveStream(e.ctx, e.pool, id, valuecheck.SourceGPS, dist, false)
	if err != nil {
		t.Fatalf("probe: %v", err)
	}
	if !pr.Applied || pr.Stale || pr.Rows == 0 || pr.OutsideWindow == 0 {
		t.Fatalf("probe %+v", pr)
	}
	if pr.LastCumulativeM == nil || math.Abs(*pr.LastCumulativeM-*dist) > 1e-6 {
		t.Errorf("last cumulative %v, want %v", pr.LastCumulativeM, *dist)
	}
	if pr.MaxSpeedMS == nil || maxSpeed == nil || math.Abs(*pr.MaxSpeedMS-*maxSpeed) > 1e-9 {
		t.Errorf("max speed %v, want %v", pr.MaxSpeedMS, maxSpeed)
	}

	off := *dist * 0.9
	if pr, err = ProbeEffectiveStream(e.ctx, e.pool, id, valuecheck.SourceGPS, &off, false); err != nil || !pr.Stale {
		t.Errorf("wrong applied value: %+v %v, want stale", pr, err)
	}
	if pr, err = ProbeEffectiveStream(e.ctx, e.pool, id, valuecheck.SourceFile, nil, false); err != nil ||
		pr.Applied || pr.Rows != 0 || pr.OutsideWindow == 0 {
		t.Errorf("file source: %+v %v, want nothing derived", pr, err)
	}
}
