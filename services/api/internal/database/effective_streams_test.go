package database

import (
	"cmp"
	"context"
	"errors"
	"math"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// --- fixtures ----------------------------------------------------------------

// esFixture is a hike whose stored rows carry values the layer must
// replace or drop (grade 99 %, device grade-adjusted speed). With extras it
// adds rows outside the activity window and three rows sharing one second,
// inserted out of device-distance order and marked by heart rate (1, 2, 3
// in distance order).
type esFixture struct {
	hike    vtHike
	extras  bool // out-of-window and same-second rows
	pauseAt int  // > 0: timer pause [pauseAt, pauseAt+pauseS]
	pauseS  int
}

const esSameSecond = 600

func (f esFixture) streams() (main, extra []model.StreamPoint) {
	pts, _ := f.hike.points()
	for i := range pts {
		pts[i].GradePct = new(99.0)
		pts[i].GapSpeedMS = new(7.5)
	}
	if !f.extras {
		return pts, nil
	}
	base := pts[esSameSecond]
	base.HeartRate = new(int16(1))
	pts[esSameSecond] = base
	shifted := func(dm float64, hr int16) model.StreamPoint {
		p := base
		p.DistanceM = new(*base.DistanceM + dm)
		p.Lat = new(*base.Lat + dm/111_000)
		p.HeartRate = new(hr)
		return p
	}
	// Inserted before the main rows, highest distance first.
	extra = append(extra, shifted(0.6, 3), shifted(0.3, 2))
	far := func(s int) model.StreamPoint {
		return model.StreamPoint{
			Time: vtStart.Add(time.Duration(s) * time.Second),
			Lat:  new(vtLat0 + 0.5), Lng: new(vtLng0 + 0.5), AltitudeM: new(2000.0),
			DistanceM: new(-500.0 + float64(s)), SpeedMS: new(40.0), GradePct: new(99.0), GapSpeedMS: new(7.5),
		}
	}
	for _, s := range []int{-30, -20, -10, f.hike.DurationS + 10, f.hike.DurationS + 20} {
		extra = append(extra, far(s))
	}
	return pts, extra
}

func (e *vtEnv) esActivity(f esFixture) string {
	e.t.Helper()
	if f.hike.DurationS == 0 {
		f.hike = vtDefaultHike()
	}
	id := e.activity(vtAct{hike: f.hike, noStream: true})
	main, extra := f.streams()
	if len(extra) > 0 {
		if err := e.db.InsertStreams(e.ctx, id, extra); err != nil {
			e.t.Fatalf("insert extra streams: %v", err)
		}
	}
	if err := e.db.InsertStreams(e.ctx, id, main); err != nil {
		e.t.Fatalf("insert streams: %v", err)
	}
	if f.pauseAt > 0 {
		e.exec(`INSERT INTO activity_events (activity_id, timestamp, event, event_type)
		        VALUES ($1, $2, 0, 1), ($1, $3, 0, 0)`, id,
			vtStart.Add(time.Duration(f.pauseAt)*time.Second),
			vtStart.Add(time.Duration(f.pauseAt+f.pauseS)*time.Second))
	}
	return id
}

// esTotals reads the stored totals the layer must agree with.
func (e *vtEnv) esTotals(id string) (dist, maxSpeed *float64) {
	e.t.Helper()
	if err := e.pool.QueryRow(e.ctx, `SELECT distance_m, max_speed_ms FROM activities WHERE id = $1`, id).Scan(&dist, &maxSpeed); err != nil {
		e.t.Fatalf("totals: %v", err)
	}
	return dist, maxSpeed
}

// esLoads holds the results of every effective loader for one activity.
type esLoads struct {
	streams  []model.StreamResponse
	sMeta    EffectiveStreamMeta
	points   []model.StreamPoint
	pMeta    EffectiveStreamMeta
	pointsF  []model.StreamPoint
	fMeta    EffectiveStreamMeta
	light    []model.StreamPointLight
	gps      []GPSStreamPoint
	gMeta    EffectiveStreamMeta
	sources  model.EffectiveStreamSources
	rawPts   []model.StreamPoint
	rawStr   []model.StreamResponse
	rawLight []model.StreamPointLight
	rawGPS   []GPSStreamPoint
}

func (e *vtEnv) esLoad(id string) esLoads {
	e.t.Helper()
	var l esLoads
	var err error
	fail := func(what string) {
		if err != nil {
			e.t.Fatalf("%s: %v", what, err)
		}
	}
	srcs, err := LoadEffectiveStreamSources(e.ctx, e.pool, []string{id})
	fail("LoadEffectiveStreamSources")
	var ok bool
	if l.sources, ok = srcs[id]; !ok {
		// What the single-activity loaders use for an unknown id.
		l.sources = model.EffectiveStreamSources{ActivityID: id, DistanceSource: "file"}
	}
	l.streams, l.sMeta, err = e.db.GetEffectiveStreams(e.ctx, id)
	fail("GetEffectiveStreams")
	l.points, l.pMeta, err = e.db.GetEffectiveStreamPoints(e.ctx, id)
	fail("GetEffectiveStreamPoints")
	l.pointsF, l.fMeta, err = e.db.GetEffectiveStreamPointsFor(e.ctx, l.sources)
	fail("GetEffectiveStreamPointsFor")
	l.light, err = e.db.GetEffectiveStreamPointsLightweight(e.ctx, l.sources)
	fail("GetEffectiveStreamPointsLightweight")
	l.gps, l.gMeta, err = e.db.GetEffectiveGPSStream(e.ctx, id)
	fail("GetEffectiveGPSStream")
	l.rawPts, err = e.db.GetStreamPoints(e.ctx, id)
	fail("GetStreamPoints")
	l.rawStr, err = e.db.GetStreams(e.ctx, id)
	fail("GetStreams")
	l.rawLight, err = e.db.GetStreamPointsLightweight(e.ctx, id)
	fail("GetStreamPointsLightweight")
	l.rawGPS, err = e.db.GetActivityGPSStream(e.ctx, id)
	fail("GetActivityGPSStream")
	return l
}

// assertRaw checks that every effective loader returned exactly the raw
// loader's result.
func (l esLoads) assertRaw(t *testing.T, wantStale bool) {
	t.Helper()
	if !reflect.DeepEqual(l.streams, l.rawStr) {
		t.Error("GetEffectiveStreams differs from GetStreams")
	}
	if !reflect.DeepEqual(l.points, l.rawPts) || !reflect.DeepEqual(l.pointsF, l.rawPts) {
		t.Error("GetEffectiveStreamPoints[For] differs from GetStreamPoints")
	}
	if !reflect.DeepEqual(l.light, l.rawLight) {
		t.Error("GetEffectiveStreamPointsLightweight differs from GetStreamPointsLightweight")
	}
	if !reflect.DeepEqual(l.gps, l.rawGPS) {
		t.Error("GetEffectiveGPSStream differs from GetActivityGPSStream")
	}
	for _, m := range []EffectiveStreamMeta{l.sMeta, l.pMeta, l.fMeta, l.gMeta} {
		if m.DerivedFields != nil || m.Stale != wantStale {
			t.Errorf("meta %+v, want no derived fields, stale %t", m, wantStale)
		}
	}
}

// esWindowSorted returns the stored rows inside [start, end] in the
// layer's order (time, then device distance, NULL last).
func esWindowSorted(raw []model.StreamPoint, start, end time.Time) []model.StreamPoint {
	var out []model.StreamPoint
	for _, p := range raw {
		if !p.Time.Before(start) && !p.Time.After(end) {
			out = append(out, p)
		}
	}
	slices.SortStableFunc(out, func(a, b model.StreamPoint) int {
		if c := a.Time.Compare(b.Time); c != 0 {
			return c
		}
		switch {
		case a.DistanceM == nil && b.DistanceM == nil:
			return 0
		case a.DistanceM == nil:
			return 1
		case b.DistanceM == nil:
			return -1
		}
		return cmp.Compare(*a.DistanceM, *b.DistanceM)
	})
	return out
}

// esUngoverned clears the governed per-point fields.
func esUngoverned(p model.StreamPoint) model.StreamPoint {
	p.DistanceM, p.SpeedMS, p.GradePct, p.GapSpeedMS = nil, nil, nil, nil
	return p
}

func esMaxSpeed(pts []model.StreamPoint) *float64 {
	var best *float64
	for _, p := range pts {
		if p.SpeedMS != nil && (best == nil || *p.SpeedMS > *best) {
			best = p.SpeedMS
		}
	}
	return best
}

var esDistanceFields = []string{"distance_m", "speed_ms", "grade_pct", "gap_speed_ms"}

// assertDerived checks the consistency invariant for a derived distance:
// every loader ends at the stored distance, the maximum speed equals the
// stored maximum, the stored rows outside the window are gone, the order
// and the non-governed fields are the stored ones, and device GAP and
// grade are replaced. relTol is the tolerance of the distance and speed
// comparison (0: exact).
func (l esLoads) assertDerived(t *testing.T, wantDist, wantMax *float64, relTol float64) {
	t.Helper()
	near := func(got, want *float64) bool {
		if got == nil || want == nil {
			return false
		}
		if relTol == 0 {
			return *got == *want
		}
		return math.Abs(*got-*want) <= relTol*math.Abs(*want)
	}
	start := l.sources.StartedAt
	end := *l.sources.EndedAt
	want := esWindowSorted(l.rawPts, start, end)
	if len(want) == len(l.rawPts) {
		t.Fatal("fixture: no stored row outside the window")
	}

	for name, pts := range map[string][]model.StreamPoint{"points": l.points, "points for": l.pointsF} {
		if len(pts) != len(want) {
			t.Fatalf("%s: %d rows, want %d in the window", name, len(pts), len(want))
		}
		for i := range pts {
			if !reflect.DeepEqual(esUngoverned(pts[i]), esUngoverned(want[i])) {
				t.Fatalf("%s row %d: ungoverned fields differ from the stored row", name, i)
			}
			if pts[i].GapSpeedMS != nil {
				t.Fatalf("%s row %d: device GAP kept", name, i)
			}
			if pts[i].GradePct != nil && *pts[i].GradePct == 99 {
				t.Fatalf("%s row %d: stored grade kept", name, i)
			}
			if pts[i].DistanceM == nil {
				t.Fatalf("%s row %d: no distance", name, i)
			}
			if i > 0 && *pts[i].DistanceM < *pts[i-1].DistanceM {
				t.Fatalf("%s row %d: cumulative distance decreases", name, i)
			}
		}
		if last := pts[len(pts)-1].DistanceM; !near(last, wantDist) {
			t.Errorf("%s: last distance %v, want %v", name, *last, *wantDist)
		}
		if mx := esMaxSpeed(pts); !near(mx, wantMax) {
			t.Errorf("%s: max speed %v, want %v", name, mx, *wantMax)
		}
	}
	if !reflect.DeepEqual(l.points, l.pointsF) {
		t.Error("GetEffectiveStreamPoints and GetEffectiveStreamPointsFor differ")
	}

	// Streams: the same values as the points.
	if len(l.streams) != len(l.points) {
		t.Fatalf("streams: %d rows, want %d", len(l.streams), len(l.points))
	}
	for i, s := range l.streams {
		p := l.points[i]
		if !s.Time.Equal(p.Time) || !reflect.DeepEqual(s.HeartRate, p.HeartRate) ||
			!reflect.DeepEqual(s.DistanceM, p.DistanceM) || !reflect.DeepEqual(s.SpeedMS, p.SpeedMS) ||
			!reflect.DeepEqual(s.GradePct, p.GradePct) || s.GapSpeedMS != nil {
			t.Fatalf("streams row %d differs from the points", i)
		}
	}

	// Lightweight: the effective distance, nothing else changed.
	if len(l.light) != len(l.points) {
		t.Fatalf("lightweight: %d rows, want %d", len(l.light), len(l.points))
	}
	for i, p := range l.light {
		q := l.points[i]
		if !p.Time.Equal(q.Time) || !reflect.DeepEqual(p.DistanceM, q.DistanceM) ||
			!reflect.DeepEqual(p.AltitudeM, q.AltitudeM) || !reflect.DeepEqual(p.GpsAccuracyM, q.GpsAccuracyM) {
			t.Fatalf("lightweight row %d differs from the points", i)
		}
	}

	// GPS: the rows with a position, effective speed.
	var withPos []model.StreamPoint
	for _, p := range l.points {
		if p.Lat != nil && p.Lng != nil {
			withPos = append(withPos, p)
		}
	}
	if len(l.gps) != len(withPos) {
		t.Fatalf("gps: %d rows, want %d", len(l.gps), len(withPos))
	}
	for i, g := range l.gps {
		p := withPos[i]
		if !g.Time.Equal(p.Time) || g.Lat != *p.Lat || !reflect.DeepEqual(g.SpeedMs, p.SpeedMS) {
			t.Fatalf("gps row %d differs from the points", i)
		}
	}

	for _, m := range []EffectiveStreamMeta{l.sMeta, l.pMeta, l.fMeta, l.gMeta} {
		if m.Stale || !slices.Equal(m.DerivedFields, esDistanceFields) {
			t.Errorf("meta %+v, want derived %v, not stale", m, esDistanceFields)
		}
	}
}

// --- tests -------------------------------------------------------------------

func TestEffectiveStreams_FileOnlyEqualsRaw(t *testing.T) {
	e := newVTEnv(t)
	ref := vtReference(t, vtDefaultHike())
	id := e.esActivity(esFixture{extras: true})
	e.apply(id, TotalsOptions{File: vtPlausible(ref)})
	if d := e.rows(id)[valuecheck.MetricDistance]; d.Decision != nil && d.Decision.Source != valuecheck.SourceFile {
		t.Fatalf("decision %s", vtDecision(d))
	}
	l := e.esLoad(id)
	if l.sources.Derives() {
		t.Fatalf("sources derive: %+v", l.sources)
	}
	l.assertRaw(t, false)

	// An activity without any stream.
	empty := e.activity(vtAct{noStream: true})
	e.esLoad(empty).assertRaw(t, false)

	// An unknown id behaves like the raw loaders.
	e.esLoad(uuid.NewString()).assertRaw(t, false)
}

func TestEffectiveStreams_GPSDecision(t *testing.T) {
	e := newVTEnv(t)
	ref := vtReference(t, vtDefaultHike())
	id := e.esActivity(esFixture{extras: true})
	e.apply(id, TotalsOptions{File: vtImpossibleDistance(ref)})
	if d := e.rows(id)[valuecheck.MetricDistance]; vtDecision(d) != "auto/gps" {
		t.Fatalf("decision %s", vtDecision(d))
	}
	dist, maxSpeed := e.esTotals(id)
	l := e.esLoad(id)
	if l.sources.DistanceSource != "gps" || l.sources.AlgorithmVersion != valuecheck.AlgorithmVersion {
		t.Fatalf("sources %+v", l.sources)
	}
	l.assertDerived(t, dist, maxSpeed, 0)

	// The three rows of one second come in device-distance order.
	at := vtStart.Add(esSameSecond * time.Second)
	var marks []int16
	for _, p := range l.points {
		if p.Time.Equal(at) {
			if p.HeartRate == nil {
				t.Fatal("same-second row without marker")
			}
			marks = append(marks, *p.HeartRate)
		}
	}
	if !slices.Equal(marks, []int16{1, 2, 3}) {
		t.Fatalf("same-second order %v, want [1 2 3]", marks)
	}
}

func TestEffectiveStreams_GroupDecision(t *testing.T) {
	e := newVTEnv(t)
	h := vtDefaultHike()
	ref := vtReference(t, h)
	devA := vcDevice(t, e.ctx, e.pool, e.user)
	devB := vcDevice(t, e.ctx, e.pool, e.user)
	own := e.esActivity(esFixture{extras: true})
	e.exec(`UPDATE activities SET recording_device_id = $2 WHERE id = $1`, own, devA)
	sh := h
	sh.SpeedMS = 1.4
	sib := e.activity(vtAct{deviceID: devB, hike: sh})
	var groupID string
	if err := e.pool.QueryRow(e.ctx, `INSERT INTO recording_groups (user_id) VALUES ($1) RETURNING id`, e.user).Scan(&groupID); err != nil {
		t.Fatalf("group: %v", err)
	}
	e.exec(`INSERT INTO recording_group_members (group_id, activity_id, is_fused)
	        SELECT $1, m.id, false FROM unnest($2::uuid[]) AS m(id)`, groupID, []string{own, sib})
	e.apply(own, TotalsOptions{File: vtPlausible(ref)})
	e.apply(own, TotalsOptions{UserDecision: &UserDecision{Metric: valuecheck.MetricDistance, Source: valuecheck.SourceGroup, SourceActivityID: sib}})
	if d := e.rows(own)[valuecheck.MetricDistance]; vtDecision(d) != "user/group" {
		t.Fatalf("decision %s", vtDecision(d))
	}
	dist, maxSpeed := e.esTotals(own)
	l := e.esLoad(own)
	if l.sources.DistanceSource != "group" || l.sources.DistanceAppliedM == nil || *l.sources.DistanceAppliedM != *dist {
		t.Fatalf("sources %+v, distance %v", l.sources, *dist)
	}
	// Scaled speeds match the stored maximum up to rounding.
	l.assertDerived(t, dist, maxSpeed, 1e-12)
}

func TestEffectiveStreams_DEMGradeOnly(t *testing.T) {
	e := newVTEnv(t)
	ref := vtReference(t, vtDefaultHike())
	id := e.esActivity(esFixture{})
	e.apply(id, TotalsOptions{File: vtPlausible(ref)})
	// The elevation_source mirror is all the layer reads; a dem decision
	// needs an elevation-model rewrite of the stream, which the mirror
	// stands for here.
	e.exec(`UPDATE activities SET elevation_source = 'dem' WHERE id = $1`, id)
	l := e.esLoad(id)
	if !l.sources.ElevationDEM || l.sources.DerivesDistance() {
		t.Fatalf("sources %+v", l.sources)
	}
	if len(l.points) != len(l.rawPts) {
		t.Fatalf("%d rows, want %d", len(l.points), len(l.rawPts))
	}
	graded := 0
	for i, p := range l.points {
		r := l.rawPts[i]
		gp, gr := p.GradePct, r.GradePct
		p.GradePct, r.GradePct = nil, nil
		if !reflect.DeepEqual(p, r) {
			t.Fatalf("row %d: more than the grade differs", i)
		}
		if gp != nil {
			graded++
			if *gp == *gr {
				t.Fatalf("row %d: stored grade kept", i)
			}
		}
	}
	if graded < len(l.points)/2 {
		t.Fatalf("only %d of %d rows graded", graded, len(l.points))
	}
	for _, m := range []EffectiveStreamMeta{l.sMeta, l.pMeta, l.fMeta} {
		if m.Stale || !slices.Equal(m.DerivedFields, []string{"grade_pct"}) {
			t.Errorf("meta %+v", m)
		}
	}
	// No grade field: the stored rows (all inside the window here).
	if !reflect.DeepEqual(l.light, l.rawLight) || !reflect.DeepEqual(l.gps, l.rawGPS) {
		t.Error("lightweight or GPS load differs from the raw load")
	}
	for i, s := range l.streams {
		if !reflect.DeepEqual(s.GradePct, l.points[i].GradePct) || !reflect.DeepEqual(s.DistanceM, l.rawStr[i].DistanceM) ||
			!reflect.DeepEqual(s.GapSpeedMS, l.rawStr[i].GapSpeedMS) {
			t.Fatalf("streams row %d", i)
		}
	}
}

func TestEffectiveStreams_FallbackAndStale(t *testing.T) {
	e := newVTEnv(t)
	ref := vtReference(t, vtDefaultHike())
	gpsActivity := func() (string, *float64, *float64) {
		id := e.esActivity(esFixture{extras: true})
		e.apply(id, TotalsOptions{File: vtImpossibleDistance(ref)})
		if d := e.rows(id)[valuecheck.MetricDistance]; vtDecision(d) != "auto/gps" {
			t.Fatalf("decision %s", vtDecision(d))
		}
		dist, mx := e.esTotals(id)
		return id, dist, mx
	}

	t.Run("fallback reads the stored rows", func(t *testing.T) {
		id, _, _ := gpsActivity()
		// What the write path stores for a fallback: the decision stays,
		// the mirror goes back to device.
		e.exec(`UPDATE activity_value_decisions SET reason_code = 'source_unavailable' WHERE activity_id = $1 AND metric = 'distance'`, id)
		e.exec(`UPDATE activities SET distance_source = 'device' WHERE id = $1`, id)
		e.esLoad(id).assertRaw(t, false)
	})

	t.Run("computed mirror without an applicable decision", func(t *testing.T) {
		id, _, _ := gpsActivity()
		e.exec(`UPDATE activity_value_decisions SET reason_code = 'source_unavailable' WHERE activity_id = $1 AND metric = 'distance'`, id)
		l := e.esLoad(id)
		if !l.sources.MirrorStale || l.sources.DistanceSource != "file" {
			t.Fatalf("sources %+v", l.sources)
		}
		l.assertRaw(t, true)

		id2 := e.esActivity(esFixture{})
		e.exec(`UPDATE activities SET distance_source = 'computed' WHERE id = $1`, id2)
		e.esLoad(id2).assertRaw(t, true)
	})

	stale := func(t *testing.T, id string, ref esLoads) {
		t.Helper()
		l := e.esLoad(id)
		for _, m := range []EffectiveStreamMeta{l.sMeta, l.pMeta, l.fMeta, l.gMeta} {
			if !m.Stale || !slices.Equal(m.DerivedFields, esDistanceFields) {
				t.Errorf("meta %+v, want stale with derived fields", m)
			}
		}
		// The values stay as derived.
		if !reflect.DeepEqual(l.points, ref.points) || !reflect.DeepEqual(l.gps, ref.gps) || !reflect.DeepEqual(l.light, ref.light) {
			t.Error("stale load changed the derived values")
		}
	}

	t.Run("migrated applied value", func(t *testing.T) {
		id, _, _ := gpsActivity()
		before := e.esLoad(id)
		e.exec(`UPDATE activity_value_decisions SET applied_value = applied_value * 1.5, reason_code = 'migrated' WHERE activity_id = $1 AND metric = 'distance'`, id)
		stale(t, id, before)
	})

	t.Run("applied value within the tolerance", func(t *testing.T) {
		id, dist, mx := gpsActivity()
		e.exec(`UPDATE activity_value_decisions SET applied_value = applied_value + 0.9 WHERE activity_id = $1 AND metric = 'distance'`, id)
		l := e.esLoad(id)
		l.assertDerived(t, dist, mx, 0)
	})

	for _, v := range []any{nil, 2} {
		t.Run("algorithm version", func(t *testing.T) {
			id, _, _ := gpsActivity()
			before := e.esLoad(id)
			e.exec(`UPDATE activity_value_decisions SET algorithm_version = $2 WHERE activity_id = $1 AND metric = 'distance'`, id, v)
			stale(t, id, before)
		})
	}

	t.Run("not derivable keeps the stored rows of the window", func(t *testing.T) {
		h := vtDefaultHike()
		h.NoGPS = true
		id := e.esActivity(esFixture{hike: h})
		e.apply(id, TotalsOptions{File: vtPlausible(ref)})
		e.exec(`UPDATE activities SET distance_source = 'computed' WHERE id = $1`, id)
		e.exec(`INSERT INTO activity_value_decisions (activity_id, user_id, metric, source, origin, applied_value, algorithm_version)
		        VALUES ($1, $2, 'distance', 'gps', 'user', 4000, 1)
		        ON CONFLICT (activity_id, metric) DO UPDATE SET source = 'gps', origin = 'user', applied_value = 4000, algorithm_version = 1, reason_code = NULL`,
			id, e.user)
		l := e.esLoad(id)
		if l.sources.DistanceSource != "gps" {
			t.Fatalf("sources %+v", l.sources)
		}
		for _, m := range []EffectiveStreamMeta{l.sMeta, l.pMeta, l.fMeta, l.gMeta} {
			if !m.Stale || m.DerivedFields != nil {
				t.Errorf("meta %+v, want stale without derived fields", m)
			}
		}
		if !reflect.DeepEqual(l.points, esWindowSorted(l.rawPts, l.sources.StartedAt, *l.sources.EndedAt)) {
			t.Error("stored rows of the window changed")
		}
	})
}

func TestEffectiveStreams_Pause(t *testing.T) {
	e := newVTEnv(t)
	ref := vtReference(t, vtDefaultHike())
	const at, dur = 1000, 200
	id := e.esActivity(esFixture{pauseAt: at, pauseS: dur})
	e.apply(id, TotalsOptions{File: vtImpossibleDistance(ref)})
	if d := e.rows(id)[valuecheck.MetricDistance]; vtDecision(d) != "auto/gps" {
		t.Fatalf("decision %s", vtDecision(d))
	}
	dist, _ := e.esTotals(id)
	pts, meta, err := e.db.GetEffectiveStreamPoints(e.ctx, id)
	if err != nil || meta.Stale || meta.DerivedFields == nil {
		t.Fatalf("load: %v %+v", err, meta)
	}
	if last := pts[len(pts)-1].DistanceM; *last != *dist {
		t.Fatalf("last %v, want %v", *last, *dist)
	}
	stop, start := pts[at].DistanceM, pts[at+dur].DistanceM
	if *start != *stop {
		t.Fatalf("distance counted across the pause: %v → %v", *stop, *start)
	}
	for s := at + 1; s < at+dur; s++ {
		if *pts[s].DistanceM != *stop || pts[s].SpeedMS != nil {
			t.Fatalf("paused row %d: distance %v speed %v", s, *pts[s].DistanceM, pts[s].SpeedMS)
		}
	}
	if *pts[at+dur+10].DistanceM <= *start {
		t.Fatal("no distance after the pause")
	}
}

func TestLoadEffectiveStreamSources_Batch(t *testing.T) {
	e := newVTEnv(t)
	ref := vtReference(t, vtDefaultHike())
	fileID := e.esActivity(esFixture{})
	e.apply(fileID, TotalsOptions{File: vtPlausible(ref)})
	gpsID := e.esActivity(esFixture{})
	e.apply(gpsID, TotalsOptions{File: vtImpossibleDistance(ref)})
	demID := e.esActivity(esFixture{})
	e.exec(`UPDATE activities SET elevation_source = 'dem' WHERE id = $1`, demID)
	openID := e.activity(vtAct{noStream: true})
	e.exec(`UPDATE activities SET ended_at = NULL WHERE id = $1`, openID)
	e.exec(`INSERT INTO activity_tracks (activity_id, point_count) VALUES ($1, 1000)`, fileID)

	other := newVTEnv(t)
	foreignID := other.esActivity(esFixture{})
	other.apply(foreignID, TotalsOptions{File: vtImpossibleDistance(ref)})

	missing := uuid.NewString()
	got, err := LoadEffectiveStreamSources(e.ctx, e.pool, []string{fileID, gpsID, demID, openID, foreignID, missing, gpsID})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 5 {
		t.Fatalf("%d sources, want 5", len(got))
	}
	if _, ok := got[missing]; ok {
		t.Fatal("missing id present")
	}
	gpsDist, _ := e.esTotals(gpsID)
	for id, want := range map[string]struct {
		src     string
		dem     bool
		applied bool
		hint    int
	}{
		fileID:    {"file", false, true, 2000}, // the file decision's applied value
		gpsID:     {"gps", false, true, 3601},
		demID:     {"file", true, false, 3601},
		openID:    {"file", false, false, 0},
		foreignID: {"gps", false, true, 3601},
	} {
		s := got[id]
		if s.ActivityID != id || s.DistanceSource != want.src || s.ElevationDEM != want.dem ||
			(s.DistanceAppliedM != nil) != want.applied || s.PointCountHint != want.hint || s.MirrorStale {
			t.Errorf("%s: %+v, want %+v", id, s, want)
		}
	}
	if s := got[gpsID]; *s.DistanceAppliedM != *gpsDist || s.AlgorithmVersion != valuecheck.AlgorithmVersion || s.EndedAt == nil {
		t.Errorf("gps sources %+v", s)
	}
	if got[openID].EndedAt != nil {
		t.Error("open activity has an end")
	}

	if m, err := LoadEffectiveStreamSources(e.ctx, e.pool, nil); err != nil || len(m) != 0 {
		t.Fatalf("empty batch: %v %v", m, err)
	}

	// An open window loads with an open end.
	if pts, meta, err := e.db.GetEffectiveStreamPoints(e.ctx, openID); err != nil || len(pts) != 0 || meta.Sources.EndedAt != nil {
		t.Fatalf("open activity: %v %d %+v", err, len(pts), meta)
	}
}

func TestEffectiveStreams_OpenWindowEnd(t *testing.T) {
	e := newVTEnv(t)
	ref := vtReference(t, vtDefaultHike())
	id := e.esActivity(esFixture{extras: true})
	e.apply(id, TotalsOptions{File: vtImpossibleDistance(ref)})
	e.exec(`UPDATE activities SET ended_at = NULL WHERE id = $1`, id)
	pts, _, err := e.db.GetEffectiveStreamPoints(e.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := e.db.GetStreamPoints(e.ctx, id)
	// Rows before the start are left out, rows after the old end are kept.
	if want := len(raw) - 3; len(pts) != want {
		t.Fatalf("%d rows, want %d", len(pts), want)
	}
}

// The check loader reads the streams without parallel workers and leaves
// the caller's transaction setting as it was.
func TestLoadValueCheckInput_RestoresParallelGather(t *testing.T) {
	e := newVTEnv(t)
	id := e.esActivity(esFixture{extras: true})
	e.exec(`INSERT INTO activity_tracks (activity_id, point_count) VALUES ($1, 3601)`, id)
	tx, err := e.pool.Begin(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(e.ctx) //nolint:errcheck // read only
	if _, err := tx.Exec(e.ctx, `SET LOCAL max_parallel_workers_per_gather = 3`); err != nil {
		t.Fatal(err)
	}
	ci, k, err := LoadValueCheckInputTx(e.ctx, tx, id, valuecheck.FileValues{}, false)
	if err != nil {
		t.Fatal(err)
	}
	if k.pointCount != 3601 || len(ci.Input.Points) != 3601+7 {
		t.Fatalf("point count %d, %d points", k.pointCount, len(ci.Input.Points))
	}
	if c := cap(ci.Input.Points); c != 2*3601 {
		t.Fatalf("capacity %d, want %d", c, 2*3601)
	}
	var v string
	if err := tx.QueryRow(e.ctx, `SHOW max_parallel_workers_per_gather`).Scan(&v); err != nil || v != "3" {
		t.Fatalf("max_parallel_workers_per_gather = %q (%v), want 3", v, err)
	}
}

func TestStreamCapacityHint(t *testing.T) {
	for _, c := range []struct {
		pc   int
		ws   int64
		want int
	}{
		{0, -1, 0},
		{0, 99, 100},
		{1000, -1, 2000},
		{1000, 3600, 2000},
		{1000, 100, 404},
		{1000, 0, 4},
		{100_000, -1, streamCapacityHintMax},
		{0, 1_000_000, streamCapacityHintMax},
	} {
		if got := streamCapacityHint(c.pc, c.ws); got != c.want {
			t.Errorf("streamCapacityHint(%d, %d) = %d, want %d", c.pc, c.ws, got, c.want)
		}
	}
}

// A failing load restores the caller's setting too: the transaction goes
// on after the error with its own planner setting.
func TestWithoutParallelGather_RestoresAfterError(t *testing.T) {
	e := newVTEnv(t)
	tx, err := e.pool.Begin(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(e.ctx) //nolint:errcheck // read only
	if _, err := tx.Exec(e.ctx, `SET LOCAL max_parallel_workers_per_gather = 3`); err != nil {
		t.Fatal(err)
	}
	failed := errors.New("load failed")
	var inside string
	err = withoutParallelGather(e.ctx, tx, func() error {
		if err := tx.QueryRow(e.ctx, `SHOW max_parallel_workers_per_gather`).Scan(&inside); err != nil {
			return err
		}
		return failed
	})
	if !errors.Is(err, failed) || inside != "0" {
		t.Fatalf("err %v, setting inside %q, want the load's error and 0", err, inside)
	}
	var v string
	if err := tx.QueryRow(e.ctx, `SHOW max_parallel_workers_per_gather`).Scan(&v); err != nil || v != "3" {
		t.Fatalf("max_parallel_workers_per_gather after the error = %q (%v), want 3", v, err)
	}
}

func BenchmarkGetEffectiveStreamPoints50k(b *testing.B) {
	pool := testdb.Open(b)
	ctx := context.Background()
	db := &DB{Pool: pool}
	user := benchUser(b, ctx, pool)

	hike := vtHike{DurationS: 50_000, SpeedMS: 1.3, ClimbM: 900, StopFrom: 20_000, StopS: 1800}
	ref := vtReference(b, hike)
	insert := func(file *FileTotals) string {
		b.Helper()
		var id string
		if err := pool.QueryRow(ctx, `
			INSERT INTO activities (user_id, sport_type, started_at, ended_at, elapsed_time_s, original_file_format)
			VALUES ($1, 'hiking', $2, $3, 50000, 'fit') RETURNING id`, user, vtStart, vtStart.Add(50_000*time.Second)).Scan(&id); err != nil {
			b.Fatalf("insert activity: %v", err)
		}
		pts, _ := hike.points()
		if err := db.InsertStreams(ctx, id, pts); err != nil {
			b.Fatalf("insert streams: %v", err)
		}
		if _, err := db.ApplyActivityTotals(ctx, id, TotalsOptions{File: file}); err != nil {
			b.Fatalf("ApplyActivityTotals: %v", err)
		}
		return id
	}
	for _, c := range []struct {
		name string
		file *FileTotals
	}{{"file", vtPlausible(ref)}, {"gps", vtImpossibleDistance(ref)}} {
		id := insert(c.file)
		b.Run(c.name, func(b *testing.B) {
			for b.Loop() {
				pts, meta, err := db.GetEffectiveStreamPoints(ctx, id)
				if err != nil || len(pts) < 50_000 || meta.Stale || (c.name == "gps") != (meta.DerivedFields != nil) {
					b.Fatalf("load: %v %d %+v", err, len(pts), meta)
				}
			}
		})
	}
}
