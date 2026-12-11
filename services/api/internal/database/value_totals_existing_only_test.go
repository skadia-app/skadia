package database

import (
	"reflect"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// ExistingOnly without decision rows writes nothing: no rows, no columns,
// no change reported.
func TestApplyActivityTotals_ExistingOnlyWithoutRows(t *testing.T) {
	e := newVTEnv(t)
	id := e.activity(vtAct{})
	e.exec(`UPDATE activities SET distance_m = 1234.5, distance_source = 'device' WHERE id = $1`, id)
	before := e.cols(id)

	ch := e.apply(id, TotalsOptions{ExistingOnly: true})
	if !reflect.DeepEqual(ch, TotalsChange{}) {
		t.Fatalf("change = %+v, want zero", ch)
	}
	if rows := e.rows(id); len(rows) != 0 {
		t.Fatalf("decision rows written: %v", rows)
	}
	if after := e.cols(id); !reflect.DeepEqual(after, before) {
		t.Fatalf("columns changed: %+v, want %+v", after, before)
	}
	var cached bool
	if err := e.pool.QueryRow(e.ctx,
		`SELECT EXISTS (SELECT 1 FROM activity_value_check_cache WHERE activity_id = $1)`, id).Scan(&cached); err != nil {
		t.Fatal(err)
	}
	if cached {
		t.Fatal("check ran without decision rows")
	}
}

// ExistingOnly with decision rows is a re-evaluation of the stored file
// values: the stored state is restored from the check.
func TestApplyActivityTotals_ExistingOnlyReevaluates(t *testing.T) {
	e := newVTEnv(t)
	e.setSwitch(true)
	ref := vtReference(t, vtDefaultHike())
	id := e.activity(vtAct{})
	file := vtImpossibleDistance(ref)
	e.apply(id, TotalsOptions{File: file})
	r := e.rows(id)[valuecheck.MetricDistance]
	if vtDecision(r) != "auto/gps" || r.AppliedValue == nil {
		t.Fatalf("decision %s", vtDecision(r))
	}
	applied := *r.AppliedValue

	// A stale materialisation: applied value and column off.
	e.exec(`UPDATE activity_value_decisions SET applied_value = applied_value + 50 WHERE activity_id = $1 AND metric = 'distance'`, id)
	e.exec(`UPDATE activities SET distance_m = 1 WHERE id = $1`, id)

	ch := e.apply(id, TotalsOptions{ExistingOnly: true})
	if !ch.EffectiveChanged {
		t.Fatalf("change = %+v, want the distance restored", ch)
	}
	r = e.rows(id)[valuecheck.MetricDistance]
	if vtDecision(r) != "auto/gps" || !vtNear(r.AppliedValue, applied) {
		t.Fatalf("decision %s applied %v, want auto/gps %.3f", vtDecision(r), r.AppliedValue, applied)
	}
	if !vtNear(r.FileValue, *file.DistanceM) || r.FileOrigin != file.Origins.Distance {
		t.Fatalf("file value %v origin %s, want the stored file value", r.FileValue, r.FileOrigin)
	}
	if c := e.cols(id); !vtNear(c.DistanceM, applied) {
		t.Fatalf("distance_m %v, want %.3f", c.DistanceM, applied)
	}
}

func TestApplyActivityTotals_ExistingOnlyRefusesFile(t *testing.T) {
	e := newVTEnv(t)
	ref := vtReference(t, vtDefaultHike())
	id := e.activity(vtAct{})
	if _, err := e.db.ApplyActivityTotals(e.ctx, id, TotalsOptions{ExistingOnly: true, File: vtPlausible(ref)}); err == nil {
		t.Fatal("ExistingOnly with File: no error")
	}
	if rows := e.rows(id); len(rows) != 0 {
		t.Fatalf("decision rows written: %v", rows)
	}
}
