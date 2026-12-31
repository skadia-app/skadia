package database

import (
	"context"
	"encoding/hex"
	"errors"
	"math"
	"reflect"
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func mapPassageControls(x ...float64) []mapPassageControl {
	controls := make([]mapPassageControl, len(x))
	for i, m := range x {
		controls[i] = mapPassageControl{Center: [2]float64{checkpointX(m), 0}, RadiusM: 30}
	}
	return controls
}

func testMapPassageCourse(t *testing.T, controls []mapPassageControl) mapPassageCourse {
	t.Helper()
	c, err := newMapPassageCourse(controls)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func allowMapPassageEdge(_, _ CheckpointPosition) bool { return true }

func TestMapPassageValidation(t *testing.T) {
	full := make([]mapPassageControl, 20)
	for i := range full {
		full[i] = mapPassageControl{Center: [2]float64{float64(i), 5}, RadiusM: 5000}
	}
	full[0].RadiusM = 1
	testMapPassageCourse(t, full)
	for name, controls := range map[string][]mapPassageControl{
		"empty": nil, "one": full[:1], "too many": append(full, full[0]),
		"touch": mapPassageControls(0, 60), "non-neighbor": mapPassageControls(0, 120, 35),
		"date line":  {{[2]float64{179.9999, 0}, 30}, {[2]float64{-179.9999, 0}, 30}},
		"world copy": {{[2]float64{15, 2}, 30}, {[2]float64{375, 2}, 30}},
	} {
		if _, err := newMapPassageCourse(controls); !errors.Is(err, ErrSegmentValidation) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, bad := range []mapPassageControl{
		{[2]float64{0, 90.1}, 30}, {[2]float64{0, -90.1}, 30},
		{[2]float64{math.Inf(1), 0}, 30}, {[2]float64{0, math.NaN()}, 30},
		{[2]float64{31, 0}, 0.99}, {[2]float64{31, 0}, 5000.1},
		{[2]float64{31, 0}, math.NaN()}, {[2]float64{31, 0}, math.Inf(1)},
	} {
		if _, err := newMapPassageCourse([]mapPassageControl{full[0], bad}); !errors.Is(err, ErrSegmentValidation) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
}

func TestMapPassageDirections(t *testing.T) {
	controls := mapPassageControls(0, 80, 160, 240)
	c := testMapPassageCourse(t, controls)
	controls[0].RadiusM = 1 // The prepared course owns its geometry.
	rec := passageTrack(nil, passageSample{0, 0, 0}, passageSample{16, 80, 5}, passageSample{32, 0, 0},
		passageSample{80, 240, 48}, passageSample{92, 240, 0}, passageSample{140, 0, 0}, passageSample{188, 240, 0})
	forward, reverse, err := c.measure(t.Context(), rec, allowMapPassageEdge)
	if err != nil {
		t.Fatal(err)
	}
	// Compare full evidence, including unrounded fractions, at identical
	// control coordinates. The map accepts twelve decimal places.
	route := func(x ...float64) []model.CheckpointControl {
		points := checkpointRoute(x...)
		for i, m := range x {
			points[i] = checkpointPoint(i, points[i].Role, math.Round(checkpointX(m)*1e12)/1e12, 0, 30)
		}
		return points
	}
	if !reflect.DeepEqual(forward, measureTrack(t, rec, route(0, 80, 160, 240), 2)) ||
		!reflect.DeepEqual(reverse, measureTrack(t, rec, route(240, 160, 80, 0), 1)) {
		t.Fatal("map measurements differ from the directed checkpoint courses")
	}
	checkPassage(t, forward[0], 38, 74, 180, 36)
	checkPassage(t, reverse[0], 98, 134, 180, 0)
	checkPassage(t, forward[1], 146, 182, 180, 0)
	wrong := testMapPassageCourse(t, mapPassageControls(0, 160, 80, 240))
	if f, r, err := wrong.measure(t.Context(), rec, allowMapPassageEdge); err != nil || len(f)+len(r) != 0 {
		t.Fatalf("out-of-order controls: %d / %d, %v", len(f), len(r), err)
	}
}

func TestMapPassageID(t *testing.T) {
	rec := passageTrack(nil, passageSample{0, 0, 0}, passageSample{24, 120, 0}, passageSample{48, 0, 0}, passageSample{72, 120, 0})
	controls := mapPassageControls(0, 120)
	c := testMapPassageCourse(t, controls)
	f, _, err := c.measure(t.Context(), rec, allowMapPassageEdge)
	if err != nil || len(f) != 2 {
		t.Fatalf("passages: %v, %v", f, err)
	}
	id := c.passageID("user", "track", "forward", f[0])
	if decoded, err := hex.DecodeString(id); err != nil || len(decoded) != 32 {
		t.Fatal(id)
	}
	controls[0].Center = [2]float64{372, math.Copysign(0, -1)}
	again := testMapPassageCourse(t, controls)
	if again.passageID("user", "track", "forward", f[0]) != id {
		t.Fatal("equivalent course changed the ID")
	}
	controls[0].RadiusM++
	changed := testMapPassageCourse(t, controls)
	slices.Reverse(controls)
	reordered := testMapPassageCourse(t, controls)
	if reordered.passageID("user", "track", "forward", f[0]) == changed.passageID("user", "track", "forward", f[0]) {
		t.Fatal("control order not included")
	}
	later := passageTrack(nil, passageSample{0.000001, 0, 0}, passageSample{24.000001, 120, 0})
	p := measureTrack(t, later, checkpointRoute(0, 120), 1)[0]
	for _, other := range []string{
		changed.passageID("user", "track", "forward", f[0]),
		c.passageID("another", "track", "forward", f[0]),
		c.passageID("user", "another", "forward", f[0]),
		c.passageID("user", "track", "reverse", f[0]),
		c.passageID("user", "track", "forward", f[1]),
		c.passageID("user", "track", "forward", p),
	} {
		if other == id {
			t.Fatal("different identity produced the same passage ID")
		}
	}
}

func TestMapPassageDecimalWorldCopies(t *testing.T) {
	rec := passageTrack(nil, passageSample{0, 0, 0}, passageSample{120, 1200, 10}, passageSample{240, 0, 0})
	course := func(a, b float64) mapPassageCourse {
		return testMapPassageCourse(t, []mapPassageControl{{[2]float64{a, 0}, 30}, {[2]float64{b, 0}, 30}})
	}
	base := course(12.001, 12.01)
	f, r, err := base.measure(t.Context(), rec, allowMapPassageEdge)
	if err != nil || len(f) != 1 || len(r) != 1 {
		t.Fatalf("base passages: %d / %d, %v", len(f), len(r), err)
	}
	for _, copyCourse := range []mapPassageCourse{course(372.001, 372.01), course(-347.999, -347.99)} {
		fwd, rev, err := copyCourse.measure(t.Context(), rec, allowMapPassageEdge)
		if err != nil || !reflect.DeepEqual(f, fwd) || !reflect.DeepEqual(r, rev) {
			t.Fatalf("different measurements for a world copy: %v", err)
		}
		if base.passageID("user", "track", "forward", f[0]) != copyCourse.passageID("user", "track", "forward", fwd[0]) {
			t.Fatal("different identity for a decimal world copy")
		}
	}
	if base.key == course(12.001, 12.010000000001).key {
		t.Fatal("lost a distinct longitude at map precision")
	}
}

func TestMapPassageVisibilityAndCancellation(t *testing.T) {
	rec := passageTrack(nil, passageSample{0, 0, 0}, passageSample{24, 120, 0})
	c := testMapPassageCourse(t, mapPassageControls(0, 120))
	if f, r, err := c.measure(t.Context(), rec, nil); err == nil || f != nil || r != nil {
		t.Fatal("accepted a missing visibility policy")
	}
	p := measureTrack(t, rec, checkpointRoute(0, 120), 1)[0]
	if lines, err := mapPassageLines(t.Context(), rec, p, nil); err == nil || lines != nil {
		t.Fatal("returned unfiltered geometry")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	f, r, err := c.measure(ctx, rec, func(_, _ CheckpointPosition) bool {
		calls++
		if calls == 2 {
			cancel()
		}
		return true
	})
	if !errors.Is(err, context.Canceled) || f != nil || r != nil {
		t.Fatalf("partial results on cancellation: %v / %v, %v", f, r, err)
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	lines, err := mapPassageLines(ctx, rec, p, func(_, _ CheckpointPosition) bool {
		stop()
		return true
	})
	if !errors.Is(err, context.Canceled) || lines != nil {
		t.Fatalf("partial lines on cancellation: %v, %v", lines, err)
	}
}

func checkMapPassageLines(t *testing.T, rec CheckpointRecording, p CheckpointPassage, allow func(CheckpointPosition, CheckpointPosition) bool, want ...[]float64) {
	t.Helper()
	lines, err := mapPassageLines(t.Context(), rec, p, allow)
	if err != nil || len(lines) != len(want) {
		t.Fatalf("lines %v, want %v: %v", lines, want, err)
	}
	for i, line := range lines {
		if len(line) != len(want[i]) {
			t.Fatalf("line %v, want %v", line, want[i])
		}
		for j, point := range line {
			if math.Abs(point[0]-checkpointX(want[i][j])) > 1e-11 || point[1] != 0 {
				t.Errorf("point %v, want x = %g m", point, want[i][j])
			}
		}
	}
}

func TestMapPassageSharedEdge(t *testing.T) {
	// All boundaries fall between samples. Times round to microseconds,
	// so reconstructing the geometry from timestamps would move the cuts.
	rec := passageTrack(nil, passageSample{0, -40, 0}, passageSample{40.000001, 160, 40}, passageSample{80, -40, 0})
	c := testMapPassageCourse(t, mapPassageControls(0, 120))
	f, r, err := c.measure(t.Context(), rec, allowMapPassageEdge)
	if err != nil || len(f) != 1 || len(r) != 1 {
		t.Fatalf("passages: %v / %v, %v", f, r, err)
	}
	checkMapPassageLines(t, rec, f[0], allowMapPassageEdge, []float64{30, 90})
	checkMapPassageLines(t, rec, r[0], allowMapPassageEdge, []float64{90, 30})
	if lines, err := mapPassageLines(t.Context(), CheckpointRecording{}, f[0], allowMapPassageEdge); err == nil || lines != nil {
		t.Fatal("accepted missing support")
	}
}

func TestMapPassageMaskedEdges(t *testing.T) {
	rec := passageTrack(nil, passageSample{0, 0, 0}, passageSample{8, 40, 1}, passageSample{16, 80, 2}, passageSample{24, 120, 3})
	c := testMapPassageCourse(t, mapPassageControls(0, 120))
	for _, blocked := range []int{1, 2, 3} {
		allow := func(a, b CheckpointPosition) bool {
			if a != rec.points[b.Index-1].CheckpointPosition || b != rec.points[b.Index].CheckpointPosition {
				t.Fatal("visibility check received a clipped edge")
			}
			return b.Index != blocked
		}
		f, r, err := c.measure(t.Context(), rec, allow)
		if err != nil || len(r) != 0 {
			t.Fatalf("passages: %v / %v, %v", f, r, err)
		}
		if blocked != 2 {
			if len(f) != 0 {
				t.Fatal("masked boundary supplied a crossing")
			}
			continue
		}
		if len(f) != 1 {
			t.Fatal("lost passage across a masked gap")
		}
		checkPassage(t, f[0], 6, 18, -1, -1)
		checkMapPassageLines(t, rec, f[0], allow, []float64{30, 40}, []float64{80, 90})
	}
}

func TestMapPassageInterruptions(t *testing.T) {
	stop := model.EventRecord{Timestamp: checkpointSecond(8), EventType: 1}
	restart := model.EventRecord{Timestamp: checkpointSecond(20), EventType: 0}
	rec := passageTrack([]model.EventRecord{stop, restart}, passageSample{0, 0, 0}, passageSample{8, 40, 1},
		passageSample{14, 120, 2}, passageSample{20, 60, 3}, passageSample{32, 120, 4})
	c := testMapPassageCourse(t, mapPassageControls(0, 120))
	measure := func(rec CheckpointRecording) CheckpointPassage {
		t.Helper()
		f, r, err := c.measure(t.Context(), rec, allowMapPassageEdge)
		if err != nil || len(f) != 1 || len(r) != 0 {
			t.Fatalf("passages: %v / %v, %v", f, r, err)
		}
		return f[0]
	}
	p := measure(rec)
	checkPassage(t, p, 6, 26, -1, -1)
	checkMapPassageLines(t, rec, p, allowMapPassageEdge, []float64{30, 40}, []float64{60, 90})
	restart.Timestamp = stop.Timestamp
	rec = passageTrack([]model.EventRecord{stop, restart}, passageSample{0, 0, 0}, passageSample{8, 40, 1}, passageSample{24, 120, 4})
	checkMapPassageLines(t, rec, measure(rec), allowMapPassageEdge, []float64{30, 40}, []float64{40, 90})
	rec = passageTrack(nil, passageSample{0, 0, 0}, passageSample{8, 40, 1}, passageSample{10, 50, 1},
		passageSample{10, 70, 2}, passageSample{16, 80, 3}, passageSample{24, 120, 4})
	checkMapPassageLines(t, rec, measure(rec), allowMapPassageEdge, []float64{30, 40}, []float64{80, 90})
	rec = passageTrack(nil, passageSample{0, 0, 0}, passageSample{6, 30, 1}, passageSample{12, 60, 2},
		passageSample{12, 60, 3}, passageSample{18, 90, 4}, passageSample{24, 120, 5})
	p = measure(rec)
	checkPassage(t, p, 6, 18, 60, -1)
	checkMapPassageLines(t, rec, p, allowMapPassageEdge, []float64{30, 60, 90})
}

func TestMapPassageArcAndDateLine(t *testing.T) {
	for name, positions := range map[string][][2]float64{
		"polar arc": {{-42, 89.99}, {42, 89.99}},
		"date line": {{179.998, 0}, {179.999, 0}, {-179.999, 0}, {-179.998, 0}},
	} {
		t.Run(name, func(t *testing.T) {
			var reader checkpointReader
			for i, xy := range positions {
				reader.add(checkpointSecond(i*30), &xy[1], &xy[0], nil)
			}
			rec := reader.finish()
			controls := []mapPassageControl{{positions[0], 50}, {positions[len(positions)-1], 70}}
			c := testMapPassageCourse(t, controls)
			f, _, err := c.measure(t.Context(), rec, allowMapPassageEdge)
			if err != nil || len(f) != 1 {
				t.Fatalf("passages: %v, %v", f, err)
			}
			lines, err := mapPassageLines(t.Context(), rec, f[0], allowMapPassageEdge)
			if err != nil || len(lines) != len(positions)/2 {
				t.Fatalf("lines: %v, %v", lines, err)
			}
			for _, line := range lines {
				if len(line) != 2 || math.Abs(line[0][0]-line[1][0]) > 180 {
					t.Fatalf("unexpected edge: %v", line)
				}
			}
			if len(lines) == 2 && (lines[0][1] != positions[1] || lines[1][0] != positions[2] || f[0].DistanceM != nil) {
				t.Fatalf("bridged date line: %v", lines)
			}
			for i, xy := range [][2]float64{lines[0][0], lines[len(lines)-1][1]} {
				center := controls[i].Center
				d := checkpointDistanceM(center[1], center[0], xy[1], xy[0])
				if math.Abs(d-controls[i].RadiusM) > 1e-6 {
					t.Fatalf("boundary %v at %g m", xy, d)
				}
			}
		})
	}
}

func TestMapPassageDetailOnlyVisitsSelectedEdges(t *testing.T) {
	const n = 20_000
	track := make([]passageSample, n)
	for i := range track {
		track[i] = passageSample{seconds: float64(i), x: -40}
		if i >= n/2 {
			track[i].x = 160
		}
	}
	rec := passageTrack(nil, track...)
	c := testMapPassageCourse(t, mapPassageControls(0, 120))
	f, _, err := c.measure(t.Context(), rec, allowMapPassageEdge)
	if err != nil || len(f) != 1 {
		t.Fatalf("passages: %v, %v", f, err)
	}
	calls := 0
	checkMapPassageLines(t, rec, f[0], func(_, _ CheckpointPosition) bool {
		calls++
		return true
	}, []float64{30, 90})
	if calls != 1 {
		t.Fatalf("visited %d edges for a one-edge passage", calls)
	}
}
