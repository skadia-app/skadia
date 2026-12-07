package database

import (
	"reflect"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// pmcFields keeps the fields the training-load loader returns for every
// load and clears the rest.
func pmcFields(p model.StreamPoint) model.StreamPoint {
	return model.StreamPoint{
		Time: p.Time, PowerW: p.PowerW, HeartRate: p.HeartRate, Cadence: p.Cadence,
		SpeedMS: p.SpeedMS, GradePct: p.GradePct, GapSpeedMS: p.GapSpeedMS,
		DeveloperFields: p.DeveloperFields, DeveloperFieldsFormat: p.DeveloperFieldsFormat,
	}
}

func (e *vtEnv) pmcLoad(id string) ([]model.StreamPoint, EffectiveStreamMeta, model.EffectiveStreamSources) {
	e.t.Helper()
	srcs, err := LoadEffectiveStreamSources(e.ctx, e.pool, []string{id})
	if err != nil {
		e.t.Fatalf("LoadEffectiveStreamSources: %v", err)
	}
	pts, meta, err := e.db.GetEffectiveStreamPointsPMC(e.ctx, srcs[id])
	if err != nil {
		e.t.Fatalf("GetEffectiveStreamPointsPMC: %v", err)
	}
	return pts, meta, srcs[id]
}

// The training-load loader of an activity with stored values equals
// getStreamPoints on its fields, in the same order.
func TestEffectiveStreamPointsPMC_FileOnlyEqualsRaw(t *testing.T) {
	e := newVTEnv(t)
	id := e.esActivity(esFixture{extras: true})
	e.exec(`UPDATE activity_streams SET power_w = 150 + (EXTRACT(EPOCH FROM time)::int % 50)::int,
	        cadence = 80 WHERE activity_id = $1 AND heart_rate IS NULL`, id)
	pts, meta, _ := e.pmcLoad(id)
	raw, err := e.db.GetStreamPoints(e.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if len(pts) != len(raw) || len(pts) == 0 {
		t.Fatalf("%d rows, want %d", len(pts), len(raw))
	}
	for i := range raw {
		if !reflect.DeepEqual(pts[i], pmcFields(raw[i])) {
			t.Fatalf("row %d differs from the raw row on the loader's fields", i)
		}
	}
	if meta.DerivedFields != nil || meta.Stale {
		t.Errorf("meta %+v", meta)
	}
}

// Unknown ids and activities without streams load nothing, without error.
func TestEffectiveStreamPointsPMC_Empty(t *testing.T) {
	e := newVTEnv(t)
	pts, err := func() ([]model.StreamPoint, error) {
		p, _, err := e.db.GetEffectiveStreamPointsPMC(e.ctx, model.EffectiveStreamSources{ActivityID: "00000000-0000-0000-0000-000000000000"})
		return p, err
	}()
	if err != nil || len(pts) != 0 {
		t.Fatalf("unknown id: %d rows, %v", len(pts), err)
	}
}

// A derived distance gives the speed and grade of GetEffectiveStreamPoints,
// no device GAP, and the window of the derived loads.
func TestEffectiveStreamPointsPMC_GPSDecision(t *testing.T) {
	e := newVTEnv(t)
	ref := vtReference(t, vtDefaultHike())
	id := e.esActivity(esFixture{extras: true})
	e.apply(id, TotalsOptions{File: vtImpossibleDistance(ref)})
	if d := e.rows(id)[valuecheck.MetricDistance]; vtDecision(d) != "auto/gps" {
		t.Fatalf("decision %s", vtDecision(d))
	}
	e.exec(`UPDATE activity_streams SET power_w = 200, cadence = 85 WHERE activity_id = $1`, id)

	pts, meta, src := e.pmcLoad(id)
	if !src.DerivesDistance() {
		t.Fatalf("sources %+v", src)
	}
	want, wantMeta, err := e.db.GetEffectiveStreamPoints(e.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if len(pts) != len(want) || len(pts) == 0 {
		t.Fatalf("%d rows, want %d", len(pts), len(want))
	}
	for i := range want {
		got, w := pts[i], want[i]
		if !reflect.DeepEqual(pmcFields(got), pmcFields(w)) {
			t.Fatalf("row %d: loader fields differ from GetEffectiveStreamPoints", i)
		}
		if got.GapSpeedMS != nil || (got.GradePct != nil && *got.GradePct == 99) {
			t.Fatalf("row %d: stored GAP or grade kept", i)
		}
	}
	if !reflect.DeepEqual(meta, wantMeta) {
		t.Errorf("meta %+v, want %+v", meta, wantMeta)
	}
}

// Elevation-model altitude with the file distance changes the grade only.
func TestEffectiveStreamPointsPMC_DEMGradeOnly(t *testing.T) {
	e := newVTEnv(t)
	ref := vtReference(t, vtDefaultHike())
	id := e.esActivity(esFixture{})
	e.apply(id, TotalsOptions{File: vtPlausible(ref)})
	e.exec(`UPDATE activities SET elevation_source = 'dem' WHERE id = $1`, id)
	pts, meta, _ := e.pmcLoad(id)
	want, _, err := e.db.GetEffectiveStreamPoints(e.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if len(pts) != len(want) || len(pts) == 0 {
		t.Fatalf("%d rows, want %d", len(pts), len(want))
	}
	for i := range want {
		if !reflect.DeepEqual(pmcFields(pts[i]), pmcFields(want[i])) {
			t.Fatalf("row %d differs from GetEffectiveStreamPoints", i)
		}
	}
	if !reflect.DeepEqual(meta.DerivedFields, []string{"grade_pct"}) {
		t.Errorf("meta %+v", meta)
	}
}
