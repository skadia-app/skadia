package database

import (
	"encoding/json"
	"math"
	"reflect"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

func courseRow(lat float64, distance, elevation *float64) model.StreamPoint {
	return model.StreamPoint{Lat: &lat, Lng: new(8.0), DistanceM: distance, AltitudeM: elevation}
}

func TestTourLineOfRows(t *testing.T) {
	const degree = 111_195.0 // meters per degree of latitude on the sphere
	line := tourLineOfRows([]model.StreamPoint{
		{DistanceM: new(100.0)}, // the recording began before the first position
		courseRow(47, new(120.0), new(500.0)),
		courseRow(47.001, nil, nil),
		courseRow(47.002, new(160.0), new(520.0)), // behind the estimate before it
		{DistanceM: new(900.0)},
		courseRow(47.003, new(1000.0), new(510.0)),
	}, 5000)
	want := []float64{5020, 5020 + degree/1000, 5020 + degree/1000, 5900}
	if len(line) != len(want) {
		t.Fatalf("%d points, want %d", len(line), len(want))
	}
	for i, p := range line {
		if math.Abs(p.DistanceM-want[i]) > 1 {
			t.Errorf("point %d at %.1f m, want %.1f", i, p.DistanceM, want[i])
		}
	}
	if line[1].ElevationM != nil || *line[3].ElevationM != 510 {
		t.Errorf("elevations %v and %v", line[1].ElevationM, line[3].ElevationM)
	}
}

// The first positions can come before the first recorded distance. The way to
// there counts, and the recorded distances go on from it.
func TestTourLineOfRows_DistanceBeginsLater(t *testing.T) {
	const degree = 111_195.0
	var rows []model.StreamPoint
	for i := range 200 {
		row := courseRow(47+float64(i)/10_000, nil, nil)
		if i >= 100 {
			row.DistanceM = new(float64(i) * degree / 10_000)
		}
		rows = append(rows, row)
	}
	for i, p := range tourLineOfRows(rows, 0) {
		if want := float64(i) * degree / 10_000; math.Abs(p.DistanceM-want) > 5 {
			t.Fatalf("point %d at %.1f m, want %.1f", i, p.DistanceM, want)
		}
	}
}

func TestThinTour(t *testing.T) {
	var long, short []model.TourPoint
	for i := range 9000 {
		p := model.TourPoint{Lat: 47, Lng: 8, DistanceM: float64(i) * 5}
		if i%2 == 0 { // every second row has no elevation
			p.ElevationM = new(500 + float64(i%700))
		}
		if i == 4002 {
			p.ElevationM = new(3000.0)
		}
		long = append(long, p)
	}
	for i := range 1000 {
		p := model.TourPoint{Lat: 47, Lng: 8, DistanceM: 45_000 + float64(i)*5, ElevationM: new(400.0)}
		if i == 500 {
			p.ElevationM = new(-3.0)
		}
		short = append(short, p)
	}
	lines := thinTour([][]model.TourPoint{long, short}, 800)
	if n := len(lines[0]) + len(lines[1]); n > 800 || n < 780 {
		t.Fatalf("%d points", n)
	}
	if len(lines[0]) < 8*len(lines[1]) || len(lines[1]) < 60 {
		t.Errorf("%d and %d points for 45 and 5 km", len(lines[0]), len(lines[1]))
	}
	if lines[0][0] != long[0] || lines[0][len(lines[0])-1] != long[len(long)-1] ||
		lines[1][0] != short[0] || lines[1][len(lines[1])-1] != short[len(short)-1] {
		t.Error("the end of a line is missing")
	}
	high, low, unknown := false, false, 0
	for _, line := range lines {
		for i, p := range line {
			if p.ElevationM == nil {
				unknown++
				continue
			}
			high, low = high || *p.ElevationM == 3000, low || *p.ElevationM == -3
			if i > 0 && p.DistanceM-line[i-1].DistanceM > 150 {
				t.Fatalf("gap of %.0f m", p.DistanceM-line[i-1].DistanceM)
			}
		}
	}
	if !high || !low {
		t.Errorf("highest kept: %v, lowest kept: %v", high, low)
	}
	if unknown > 1 { // only the end of the long line
		t.Errorf("%d points without an elevation although others are next to them", unknown)
	}
	if few := thinTour([][]model.TourPoint{long[:700]}, 800); len(few[0]) != 700 {
		t.Errorf("%d of 700 points kept, want all", len(few[0]))
	}
	// A recording that never moved, and more legs than fit twice.
	still := make([]model.TourPoint, 1000)
	if got := thinTour([][]model.TourPoint{still}, 800); len(got[0]) != 2 {
		t.Errorf("%d points of a standstill", len(got[0]))
	}
	// The distance stops in the middle, the way goes on.
	failed := make([]model.TourPoint, 2000)
	for i := range failed {
		failed[i] = model.TourPoint{Lat: 47 + float64(i)/10_000, Lng: 8, DistanceM: float64(min(i, 1000)) * 11.1}
	}
	thin := thinTour([][]model.TourPoint{failed}, 800)[0]
	for i := range thin[1:] {
		if hop := thin[i+1].Lat - thin[i].Lat; hop > 0.0005 {
			t.Fatalf("hop of %.4f degrees after point %d", hop, i)
		}
	}
	many := make([][]model.TourPoint, 500)
	for i := range many {
		many[i] = long[i : i+10]
	}
	for _, line := range thinTour(many, 800) {
		if len(line) < 2 {
			t.Fatal("a leg without its ends")
		}
	}
}

// The course has the values the activity page shows: without rows outside of the
// activity, and with the distance that was decided on.
func TestGetEffectiveCourseStream(t *testing.T) {
	e := newVTEnv(t)
	e.setSwitch(true)
	id := e.esActivity(esFixture{extras: true})
	e.apply(id, TotalsOptions{File: vtImpossibleDistance(vtReference(t, vtDefaultHike()))})
	if d := e.rows(id)[valuecheck.MetricDistance]; vtDecision(d) != "auto/gps" {
		t.Fatalf("decision %s, want auto/gps", vtDecision(d))
	}
	course, err := e.db.GetEffectiveCourseStream(e.ctx, e.user, id)
	if err != nil {
		t.Fatal(err)
	}
	shown, _, err := e.db.GetOwnedActivityStreams(e.ctx, e.user, id, "effective")
	if err != nil {
		t.Fatal(err)
	}
	stored, _, err := e.db.GetOwnedActivityStreams(e.ctx, e.user, id, "stored")
	if err != nil {
		t.Fatal(err)
	}
	if len(course) != len(shown) || len(course) >= len(stored) {
		t.Fatalf("%d rows, the activity page has %d of %d", len(course), len(shown), len(stored))
	}
	recorded := map[time.Time]*float64{}
	for _, p := range stored {
		recorded[p.Time] = p.DistanceM
	}
	changed := false
	for i, p := range course {
		want := shown[i]
		if !p.Time.Equal(want.Time) || !reflect.DeepEqual(p.Lat, want.Lat) || !reflect.DeepEqual(p.AltitudeM, want.AltitudeM) || !reflect.DeepEqual(p.DistanceM, want.DistanceM) {
			t.Fatalf("row %d is %+v, want %+v", i, p, want)
		}
		changed = changed || !reflect.DeepEqual(p.DistanceM, recorded[p.Time])
	}
	if !changed {
		t.Error("the decision changed no distance")
	}
}

func TestTourPointJSON(t *testing.T) {
	got, err := json.Marshal([]model.TourPoint{{Lng: 8.123456, Lat: -47.5, DistanceM: 1234.6, ElevationM: new(512.34)}, {}})
	if err != nil || string(got) != `[[8.12346,-47.50000,1235,512.3],[0.00000,0.00000,0,null]]` {
		t.Fatalf("%s, %v", got, err)
	}
}
