package database

import (
	"context"
	"errors"
	"math"
	"reflect"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/activitytime"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Synthetic equatorial track. Define metres independently of the matcher.
func checkpointX(m float64) float64 { return 12 + m*180/(math.Pi*6371000) }

func checkpointRoute(x ...float64) []model.CheckpointControl {
	var controls []model.CheckpointControl
	for i, m := range x {
		role := model.CheckpointControlCheckpoint
		if i == 0 {
			role = model.CheckpointControlStart
		}
		if i == len(x)-1 {
			role = model.CheckpointControlFinish
		}
		controls = append(controls, checkpointPoint(i, role, checkpointX(m), 0, 30))
	}
	return controls
}

type passageSample struct{ seconds, x, height float64 }

func passageTrack(events []model.EventRecord, samples ...passageSample) CheckpointRecording {
	r := checkpointReader{timer: activitytime.Transitions(events)}
	for _, s := range samples {
		at := checkpointSecond(0).Add(time.Duration(math.Round(s.seconds*1e6)) * time.Microsecond)
		r.add(at, new(0.0), new(checkpointX(s.x)), &s.height)
	}
	return r.finish()
}

func measureTrack(t *testing.T, rec CheckpointRecording, controls []model.CheckpointControl, want int) []CheckpointPassage {
	t.Helper()
	got, err := MeasureCheckpointPassages(t.Context(), rec, controls, nil)
	if err != nil || len(got) != want {
		t.Fatalf("want %d passages, got %+v: %v", want, got, err)
	}
	return got
}

func checkPassage(t *testing.T, p CheckpointPassage, start, end int, meters, gain float64) {
	t.Helper()
	if !p.StartedAt.Equal(checkpointSecond(start)) || !p.FinishedAt.Equal(checkpointSecond(end)) || p.ElapsedTimeS != end-start {
		t.Errorf("want %d..%d, got %v..%v (%ds)", start, end, p.StartedAt, p.FinishedAt, p.ElapsedTimeS)
	}
	for name, value := range map[string]struct {
		got  *float64
		want float64
	}{"distance": {p.DistanceM, meters}, "gain": {p.ElevationGainM, gain}} {
		if value.want < 0 {
			if value.got != nil {
				t.Errorf("%s = %v, want unknown", name, *value.got)
			}
		} else if value.got == nil {
			t.Errorf("%s unknown, want %v", name, value.want)
		} else if math.Abs(*value.got-value.want) > 1e-6 {
			t.Errorf("%s = %v, want %v", name, *value.got, value.want)
		}
	}
}

func TestCheckpointPassageCommute(t *testing.T) {
	ab, ba := checkpointRoute(0, 120), checkpointRoute(120, 0)
	rec := passageTrack(nil, passageSample{0, 0, 10}, passageSample{24, 120, 34},
		passageSample{624, 120, 10}, passageSample{648, 0, 10}, passageSample{672, 120, 34})
	out := measureTrack(t, rec, ab, 2)
	back := measureTrack(t, rec, ba, 1)
	checkPassage(t, out[0], 6, 18, 60, 12)
	checkPassage(t, back[0], 630, 642, 60, 0)
	checkPassage(t, out[1], 654, 666, 60, 12)
	start := out[0].ControlHits[0]
	if !start.StartInside || start.StartEntry != nil || !start.EnteredAt.Equal(checkpointSecond(0)) ||
		start.ExitedAt == nil || !start.ExitedAt.Equal(out[0].StartedAt) || start.ActivityStreamIndex != 1 {
		t.Fatalf("inside start: %+v", start)
	}
	if !reflect.DeepEqual(out, measureTrack(t, rec, ab, 2)) || out[0].OccurrenceHash == out[1].OccurrenceHash {
		t.Fatal("unstable or reused occurrence")
	}
	// Both visits to the turning point can happen without stopping there.
	rec = passageTrack(nil, passageSample{0, -40, 0}, passageSample{40, 160, 40}, passageSample{80, -40, 0})
	p := measureTrack(t, rec, ab, 1)[0]
	checkPassage(t, p, 14, 26, 60, 12)
	checkPassage(t, measureTrack(t, rec, ba, 1)[0], 54, 66, 60, 0)
	a, b := p.ControlHits[0], p.ControlHits[1]
	if a.StartInside || a.StartEntry == nil || !a.EnteredAt.Equal(checkpointSecond(2)) ||
		a.Boundary.LeftIndex != 0 || !a.Boundary.LeftAt.Equal(checkpointSecond(0)) ||
		b.ActivityStreamIndex != 1 || !b.Boundary.RightAt.Equal(checkpointSecond(40)) || b.ExitedAt != nil ||
		a.EvidenceHash == b.EvidenceHash || a.EvidenceHash == "" || p.OccurrenceHash == "" {
		t.Fatalf("boundary evidence: %+v", p)
	}
}

func TestCheckpointPassageOrder(t *testing.T) {
	c := checkpointRoute(0, 80, 160, 240)
	c[1] = checkpointCircle(1, model.CheckpointControlCheckpoint, checkpointX(80), 0, 30)
	rec := passageTrack(nil, passageSample{0, 0, 0}, passageSample{48, 240, 48})
	p := measureTrack(t, rec, c, 1)[0]
	checkPassage(t, p, 6, 42, 180, 36)
	for i, at := range []int{6, 10, 26, 42} {
		h := p.ControlHits[i]
		if h.ActivityStreamIndex != 1 || !h.Boundary.At.Equal(checkpointSecond(at)) || h.SequenceIndex != i {
			t.Errorf("control %d: %+v", i, h)
		}
	}
	measureTrack(t, rec, checkpointRoute(0, 160, 80, 240), 0)
	// Returning to the start discards the first intermediate. A jump over
	// that control cannot restore it, even when the remaining order fits.
	rec = passageTrack(nil, passageSample{0, 0, 0}, passageSample{16, 80, 0}, passageSample{32, 0, 0},
		passageSample{40, 40, 0}, passageSample{350, 120, 0}, passageSample{374, 240, 0})
	measureTrack(t, rec, c, 0)
	rec = passageTrack(nil, passageSample{0, 0, 0}, passageSample{16, 80, 0}, passageSample{32, 0, 0},
		passageSample{80, 240, 0}, passageSample{96, 160, 0}, passageSample{112, 240, 0})
	p = measureTrack(t, rec, c, 1)[0]
	checkPassage(t, p, 38, 74, 180, 0)
	// Ignore a premature finish, then use the next entry after the control.
	rec = passageTrack(nil, passageSample{0, 0, 0}, passageSample{24, 120, 0}, passageSample{48, 240, 0}, passageSample{72, 120, 0})
	checkPassage(t, measureTrack(t, rec, checkpointRoute(0, 240, 120), 1)[0], 6, 66, 300, 0)
}

func TestCheckpointPassageBorders(t *testing.T) {
	c := checkpointRoute(0, 120)
	rec := passageTrack(nil, passageSample{0, 0, 0}, passageSample{6, 30, 1}, passageSample{10, 0, 0},
		passageSample{16, 30, 1}, passageSample{20, 30, 2}, passageSample{26, 60, 5},
		passageSample{32, 90, 4}, passageSample{45, 90, 8}, passageSample{51, 120, 10})
	p := measureTrack(t, rec, c, 1)[0]
	checkPassage(t, p, 20, 32, 60, 3)
	if p.ControlHits[0].ActivityStreamIndex != 5 || p.ControlHits[1].ActivityStreamIndex != 6 ||
		!p.ControlHits[0].EnteredAt.Equal(checkpointSecond(0)) {
		t.Fatal(p.ControlHits)
	}
	measureTrack(t, passageTrack(nil, passageSample{0, 60, 0}, passageSample{6, 30, 0}, passageSample{24, 120, 0}), c, 0)
	measureTrack(t, passageTrack(nil, passageSample{0, 0, 0}, passageSample{18, 90, 0}, passageSample{24, 60, 0}), c, 0)
	c[0] = checkpointPoint(0, model.CheckpointControlStart, checkpointX(0), 30*180/(math.Pi*6371000), 30)
	measureTrack(t, passageTrack(nil, passageSample{0, -40, 0}, passageSample{32, 120, 0}), c, 0)
}

func TestCheckpointPassageBreaks(t *testing.T) {
	c := checkpointRoute(0, 120)
	events := []model.EventRecord{{Timestamp: checkpointSecond(8), EventType: 1}, {Timestamp: checkpointSecond(20), EventType: 0}}
	rec := passageTrack(events, passageSample{0, 0, 0}, passageSample{8, 40, 1}, passageSample{14, 120, 2}, passageSample{20, 60, 3}, passageSample{32, 120, 4})
	checkPassage(t, measureTrack(t, rec, c, 1)[0], 6, 26, -1, -1)
	// The stop occurs on the edge of A. Neither the pause nor a subsequent
	// observation outside A can manufacture its exit.
	measureTrack(t, passageTrack(events, passageSample{0, 0, 0}, passageSample{8, 30, 1}, passageSample{20, 30, 3}, passageSample{38, 120, 4}), c, 0)
	rec = passageTrack(nil, passageSample{0, 0, 0}, passageSample{8, 40, 2}, passageSample{10, 50, 5},
		passageSample{10, 60, 5}, passageSample{16, 80, 8}, passageSample{24, 120, 10})
	checkPassage(t, measureTrack(t, rec, c, 1)[0], 6, 18, -1, -1)
	rec = passageTrack(nil, passageSample{0, 0, 0}, passageSample{12, 60, 1}, passageSample{12, 60, 2}, passageSample{24, 120, 4})
	checkPassage(t, measureTrack(t, rec, c, 1)[0], 6, 18, 60, -1)
	measureTrack(t, passageTrack(nil, passageSample{0, 0, 0}, passageSample{301, 120, 0}), c, 0)
	measureTrack(t, passageTrack(nil, passageSample{0, 0, 0}, passageSample{20, 2001, 0}), c, 0)
}

func TestCheckpointPassageFilter(t *testing.T) {
	rec := passageTrack(nil, passageSample{0, 0, 0}, passageSample{8, 40, 1}, passageSample{16, 80, 2}, passageSample{24, 120, 3})
	c := checkpointRoute(0, 120)
	for i := 1; i <= 3; i++ {
		p, err := MeasureCheckpointPassages(t.Context(), rec, c, func(_, to CheckpointPosition) bool { return to.Index != i })
		if err != nil {
			t.Fatal(err)
		}
		if i == 2 {
			if len(p) != 1 {
				t.Fatalf("lost timed passage across a masked gap: %+v", p)
			}
			checkPassage(t, p[0], 6, 18, -1, -1)
		} else if len(p) > 0 {
			t.Fatalf("masked edge %d: %+v", i, p)
		}
	}
	checkPassage(t, measureTrack(t, rec, c, 1)[0], 6, 18, 60, 1.5)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if p, err := MeasureCheckpointPassages(ctx, rec, c, func(_, _ CheckpointPosition) bool { cancel(); return true }); !errors.Is(err, context.Canceled) || p != nil {
		t.Fatalf("cancel: %v %v", p, err)
	}
}

func TestCheckpointPassagePrecision(t *testing.T) {
	c := checkpointRoute(0, 120)
	var prev string
	for _, tc := range []struct {
		seconds float64
		rounded int
	}{{5, 3}, {4.999996, 2}, {0.2, 1}} {
		rec := passageTrack(nil, passageSample{0, 0, 0}, passageSample{tc.seconds, 120, 1})
		p := measureTrack(t, rec, c, 1)[0]
		if p.ElapsedTimeS != tc.rounded || p.OccurrenceHash == prev || p.StartedAt.Nanosecond()%1000 != 0 || p.FinishedAt.Nanosecond()%1000 != 0 {
			t.Fatalf("duration %g: %+v", tc.seconds, p)
		}
		prev = p.OccurrenceHash
	}
	// A sub-microsecond difference that collapses at storage precision
	// may never be promoted into a one-second attempt.
	measureTrack(t, passageTrack(nil, passageSample{0, -40, 0}, passageSample{0.000002, 160, 1}), c, 0)
}

func TestCheckpointPassageGreatCircle(t *testing.T) {
	// Equal latitudes near the pole. Only the great circle reaches the
	// finish, hundreds of metres north of the latitude of either fix.
	const latitude, longitude = 89.99, 42.0
	phi, lambda := latitude*math.Pi/180, longitude*math.Pi/180
	middle := math.Atan2(math.Sin(phi), math.Cos(phi)*math.Cos(lambda)) * 180 / math.Pi
	length := 2 * 6371000 * math.Asin(math.Cos(phi)*math.Sin(lambda))
	c := []model.CheckpointControl{
		checkpointPoint(0, model.CheckpointControlStart, -longitude, latitude, 100),
		checkpointCircle(1, model.CheckpointControlFinish, 0, middle, 30),
	}
	var r checkpointReader
	r.add(checkpointSecond(0), new(latitude), new(-longitude), nil)
	r.add(checkpointSecond(100), new(latitude), new(longitude), nil)
	p := measureTrack(t, r.finish(), c, 1)[0]
	if math.Abs(*p.DistanceM-(length/2-130)) > 1e-6 ||
		math.Abs(p.StartedAt.Sub(checkpointSecond(0)).Seconds()-10000/length) > 0.00000051 ||
		math.Abs(p.FinishedAt.Sub(checkpointSecond(0)).Seconds()-(50-3000/length)) > 0.00000051 {
		t.Fatalf("great circle %g: %+v", length, p)
	}
}

func TestCheckpointPassagePolygon(t *testing.T) {
	box := func(left, right, bottom, top float64) [][]float64 {
		a, b := checkpointX(left), checkpointX(right)
		return [][]float64{{a, bottom}, {b, bottom}, {b, top}, {a, top}, {a, bottom}}
	}
	rec := passageTrack(nil, passageSample{0, -40, 0}, passageSample{40, 160, 40})
	c := checkpointRoute(0, 120)
	c[0] = checkpointPolygon(0, model.CheckpointControlStart, [][][]float64{box(-30, 30, -0.01, 0.01), box(-10, 10, -0.001, 0.001)})
	p := measureTrack(t, rec, c, 1)[0]
	checkPassage(t, p, 14, 26, 60, 12)
	if !p.ControlHits[0].EnteredAt.Equal(checkpointSecond(10)) {
		t.Fatalf("hole did not split visit: %+v", p)
	}
	// Starting inside a hole is outside the polygon. The first rim
	// crossed is the entry, even though no observation lies in the area.
	c[1] = checkpointPolygon(1, model.CheckpointControlFinish, [][][]float64{box(-60, 160, -0.1, 0.1), box(-50, 90, -0.05, 0.05)})
	checkPassage(t, measureTrack(t, rec, c, 1)[0], 14, 26, 60, 12)
	c[0].GeometryShape = model.CheckpointControlGeometryMultiPolygon
	c[0].Geometry = mustCheckpointJSON(map[string]any{"type": "MultiPolygon", "coordinates": [][][][]float64{
		{box(-30, -20, -0.01, 0.01)}, {box(-10, 20, -0.01, 0.01)}, {box(10, 30, -0.01, 0.01)},
	}})
	p = measureTrack(t, rec, c, 1)[0]
	if !p.ControlHits[0].EnteredAt.Equal(checkpointSecond(6)) {
		t.Fatalf("union entry: %+v", p)
	}
	checkPassage(t, p, 14, 26, 60, 12)
	c[0] = checkpointPolygon(0, model.CheckpointControlStart, [][][]float64{box(-30, 30, 0, 0.01)})
	measureTrack(t, rec, c, 0)
	// A corner touched in passing never supplies the required interior.
	c[0] = checkpointPolygon(0, model.CheckpointControlStart, [][][]float64{{
		{checkpointX(-30), 0.01}, {checkpointX(0), 0}, {checkpointX(30), 0.01}, {checkpointX(-30), 0.01},
	}})
	measureTrack(t, rec, c, 0)
}

func TestCheckpointPassagePolygonBoundaryRun(t *testing.T) {
	c := checkpointRoute(0, 120)
	// The horizontal track leaves the interior at x=10 but runs along
	// the boundary to x=30. The finish boundary starts at x=90.
	for i, ring := range [][][]float64{
		{{-20, -1}, {10, -1}, {10, 0}, {30, 0}, {30, 1}, {-20, 1}, {-20, -1}},
		{{90, 0}, {110, 0}, {110, -1}, {130, -1}, {130, 1}, {90, 1}, {90, 0}},
	} {
		for _, p := range ring {
			p[0] = checkpointX(p[0])
			p[1] *= 0.001
		}
		c[i] = checkpointPolygon(i, c[i].Role, [][][]float64{ring})
	}
	rec := passageTrack(nil, passageSample{0, 0, 0}, passageSample{24, 120, 12})
	checkPassage(t, measureTrack(t, rec, c, 1)[0], 6, 18, 60, 6)
}

func TestCheckpointPassageInitialRim(t *testing.T) {
	c := checkpointRoute(0, 120)
	rec := passageTrack(nil, passageSample{0, -30, 0}, passageSample{30, 120, 15})
	p := measureTrack(t, rec, c, 1)[0]
	checkPassage(t, p, 12, 24, 60, 6)
	start := p.ControlHits[0]
	if start.StartInside || start.StartEntry == nil || !start.StartEntry.At.Equal(checkpointSecond(0)) {
		t.Fatalf("initial boundary is not an interior fix: %+v", start)
	}
	measureTrack(t, passageTrack(nil, passageSample{0, 30, 0}, passageSample{18, 120, 0}), c, 0)
	measureTrack(t, passageTrack(nil, passageSample{0, 0, 0}, passageSample{300, 2000, 0}), c, 1)
}

// Both measured boundaries remain in the edited window. Losing either
// outside support still removes the passage, even with no interior rows.
func TestCheckpointPassageEditedSupports(t *testing.T) {
	fixture, owner := activitiesParentTestDB(t)
	db := strictDB(t)
	id := insertVersioningTestActivity(t, fixture, owner, checkpointSecond(0))
	rows := []model.StreamPoint{
		{Time: checkpointSecond(0), Lat: new(0.0), Lng: new(checkpointX(-40)), AltitudeM: new(1.0)},
		{Time: checkpointSecond(40), Lat: new(0.0), Lng: new(checkpointX(160)), AltitudeM: new(41.0)},
	}
	if err := fixture.InsertStreams(t.Context(), id, rows); err != nil {
		t.Fatal(err)
	}
	load := func() CheckpointRecording {
		t.Helper()
		rec, err := loadCheckpointTestRecording(t, db, owner, owner, id)
		if err != nil {
			t.Fatal(err)
		}
		return rec
	}
	c := checkpointRoute(0, 120)
	checkPassage(t, measureTrack(t, load(), c, 1)[0], 14, 26, 60, 12)
	for _, window := range [][2]int{{1, 40}, {0, 39}} {
		if _, err := fixture.Pool.Exec(t.Context(), `INSERT INTO activity_edits(activity_id,user_id,edit_type,edit_data)
			VALUES ($1,$2,'trim',jsonb_build_object('trim_start',$3::timestamptz,'trim_end',$4::timestamptz))`,
			id, owner, checkpointSecond(window[0]), checkpointSecond(window[1])); err != nil {
			t.Fatal(err)
		}
		measureTrack(t, load(), c, 0)
	}
}

func TestCheckpointPolygonComb(t *testing.T) {
	const teeth = 4096
	ring := [][]float64{{0, -1}}
	for i := range teeth {
		x := float64(2 * i)
		ring = append(ring, []float64{x, 1}, []float64{x + 1, 1}, []float64{x + 1, -0.5}, []float64{x + 2, -0.5})
	}
	ring = append(ring, []float64{2 * teeth, -1}, ring[0])
	area, err := prepareCheckpointArea(t.Context(), checkpointEffectiveGeometry{kind: "polygon", polygon: [][][]float64{ring}})
	if err != nil {
		t.Fatal(err)
	}
	var a, b checkpointFix
	a.Lng, b.Lng = -1, 2*teeth
	spans, err := area.spans(t.Context(), a, b, nil)
	if err != nil || len(spans) != 2*teeth+1 {
		t.Fatalf("spans=%d err=%v", len(spans), err)
	}
	for i, s := range spans {
		if (s.side == checkpointInside) != (i%2 == 1) || math.Abs(s.from-float64(i)/(2*teeth+1)) > 1e-12 {
			t.Fatalf("interval %d: %+v", i, s)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := area.spans(ctx, a, b, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation: %v", err)
	}
}
