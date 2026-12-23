package database

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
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

// The training-load loader of an activity with stored values equals the
// window rows of getStreamPoints with filled power on its fields; rows of one
// second are ordered by device distance, which getStreamPoints leaves open.
func TestEffectiveStreamPointsPMC_FileOnlyEqualsRawWindow(t *testing.T) {
	e := newVTEnv(t)
	id := e.esActivity(esFixture{extras: true})
	e.exec(`UPDATE activity_streams SET power_w = 150 + (EXTRACT(EPOCH FROM time)::int % 50)::int,
	        cadence = 80 WHERE activity_id = $1 AND heart_rate IS NULL`, id)
	pts, meta, src := e.pmcLoad(id)
	all, err := e.db.GetStreamPoints(e.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	raw := esWindowSorted(all, src.StartedAt, *src.EndedAt)
	activityutil.FillStreamPower(raw, model.RecordingKind{})
	if len(raw) != len(all)-5 || len(pts) != len(raw) {
		t.Fatalf("%d rows, want the %d window rows of %d", len(pts), len(raw), len(all))
	}
	// The fixture marks its three same-second rows 1, 2, 3 in distance order.
	first := slices.IndexFunc(pts, func(p model.StreamPoint) bool { return p.HeartRate != nil && *p.HeartRate == 1 })
	if first < 0 || first+2 >= len(pts) {
		t.Fatalf("same-second rows not found (%d)", first)
	}
	for i, want := range []int16{1, 2, 3} {
		if hr := pts[first+i].HeartRate; hr == nil || *hr != want {
			t.Fatalf("same-second row %d: heart rate %v, want %d", i, hr, want)
		}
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
	if !reflect.DeepEqual(meta.DerivedFields, []string{"grade_pct", "vertical_speed_ms", "ascent_rate_ms"}) {
		t.Errorf("meta %+v", meta)
	}
}

func TestSortSameSecondByDistance(t *testing.T) {
	t0 := time.Date(2032, 1, 1, 0, 0, 0, 0, time.UTC)
	row := func(sec int, dist *float64, hr int16) model.StreamPoint {
		return model.StreamPoint{Time: t0.Add(time.Duration(sec) * time.Second), DistanceM: dist, HeartRate: new(hr)}
	}
	pts := []model.StreamPoint{
		row(0, new(5.0), 1),
		row(1, nil, 2), row(1, new(9.0), 3), row(1, new(2.0), 4), row(1, nil, 5),
		row(2, new(1.0), 6),
	}
	sortSameSecondByDistance(pts)
	var got []int16
	for _, p := range pts {
		got = append(got, *p.HeartRate)
	}
	// Equal keys (the two NULL distances) keep their input order.
	if want := []int16{1, 4, 3, 2, 5, 6}; !reflect.DeepEqual(got, want) {
		t.Fatalf("order %v, want %v", got, want)
	}
}

func BenchmarkSortSameSecondByDistance50k(b *testing.B) {
	t0 := time.Date(2032, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name     string
		reversed bool
	}{{"ordered", false}, {"reversed", true}} {
		b.Run(tc.name, func(b *testing.B) {
			src := make([]model.StreamPoint, 50000)
			for i := range src {
				d := float64(i%2) * 0.3
				if tc.reversed {
					d = 0.3 - d
				}
				src[i] = model.StreamPoint{Time: t0.Add(time.Duration(i/2) * time.Second), DistanceM: &d}
			}
			pts := make([]model.StreamPoint, len(src))
			for range b.N {
				copy(pts, src)
				sortSameSecondByDistance(pts)
			}
		})
	}
}

func BenchmarkCopyOnly50k(b *testing.B) {
	src := make([]model.StreamPoint, 50000)
	pts := make([]model.StreamPoint, len(src))
	for range b.N {
		copy(pts, src)
	}
}
