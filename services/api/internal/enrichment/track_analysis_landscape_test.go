package enrichment

import (
	"context"
	"errors"
	"math"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/osm/coverage"
)

// fakeLandscape answers from a function and counts the questions per layer.
type fakeLandscape struct {
	value func(layer string, i int) (uint8, error)
	calls map[string]int
}

func newFakeLandscape(value func(layer string, i int) (uint8, error)) *fakeLandscape {
	return &fakeLandscape{value: value, calls: map[string]int{}}
}

// ValueAt reads the index of the point from its longitude (landscapeTestPoints).
func (f *fakeLandscape) ValueAt(layer string, _, lon float64) (uint8, error) {
	f.calls[layer]++
	return f.value(layer, int(math.Round((lon-landscapeTestWestLon)/landscapeTestStep)))
}

const (
	landscapeTestWestLon = -150.0
	landscapeTestStep    = 0.0001
)

// landscapeTestPoints returns n points in a row, each on a way.
func landscapeTestPoints(n int) []matchedPoint {
	points := make([]matchedPoint, n)
	for i := range points {
		points[i] = matchedPoint{Idx: i + 1, Lat: 20, Lon: landscapeTestWestLon + float64(i)*landscapeTestStep, DistM: new(5.0)}
	}
	return points
}

func requireShare(t *testing.T, name string, got *landscapeShare, want float64) {
	t.Helper()
	switch {
	case got == nil:
		t.Errorf("%s share not measured, want %.4f", name, want)
	case math.Abs(got.Pct-want) > 1e-9:
		t.Errorf("%s share = %.6f, want %.6f", name, got.Pct, want)
	case got.Ranges != nil:
		t.Errorf("%s share has ranges %v, the fallback knows none", name, got.Ranges)
	}
}

// Every point counts the same. A forest cell counts for the forest share,
// every protection class for the protected share, and neither for the other.
func TestMeasureLandscapeShares_CountsThePoints(t *testing.T) {
	// Half of the points on forest, a quarter in protected areas.
	protection := []uint8{1, 2, 3, 0, 0, 0, 0, 0, 0, 0, 0, 0}
	reader := newFakeLandscape(func(layer string, i int) (uint8, error) {
		if layer == coverage.LayerProtected {
			return protection[i], nil
		}
		if i >= len(protection)/2 {
			return 1, nil
		}
		return 0, nil
	})
	forest, protected, err := measureLandscapeShares(context.Background(), reader, "activity", landscapeTestPoints(len(protection)))
	if err != nil {
		t.Fatal(err)
	}
	requireShare(t, "forest", forest, 50)
	requireShare(t, "protected", protected, 25)
}

// A track measured without forest and without protected area has both shares
// at zero, as a measurement.
func TestMeasureLandscapeShares_MeasuredZero(t *testing.T) {
	reader := newFakeLandscape(func(string, int) (uint8, error) { return 0, nil })
	forest, protected, err := measureLandscapeShares(context.Background(), reader, "activity", landscapeTestPoints(8))
	if err != nil {
		t.Fatal(err)
	}
	requireShare(t, "forest", forest, 0)
	requireShare(t, "protected", protected, 0)
}

// A small share is kept as measured, without rounding and without a limit on
// the number of points.
func TestMeasureLandscapeShares_KeepsSmallShare(t *testing.T) {
	reader := newFakeLandscape(func(layer string, i int) (uint8, error) {
		if layer == coverage.LayerForest && i < 50 {
			return 1, nil
		}
		return 0, nil
	})
	forest, protected, err := measureLandscapeShares(context.Background(), reader, "activity", landscapeTestPoints(15000))
	if err != nil {
		t.Fatal(err)
	}
	requireShare(t, "forest", forest, 50.0/15000*100)
	requireShare(t, "protected", protected, 0)
	if reader.calls[coverage.LayerForest] != 15000 || reader.calls[coverage.LayerProtected] != 15000 {
		t.Errorf("questions per layer = %v, want one per point", reader.calls)
	}
}

// One point without a value leaves the share of its layer unknown, wherever
// the point lies; the share is not projected from the other points, and the
// other layer is still measured. The layer is not read further.
func TestMeasureLandscapeShares_OnePointWithoutValue(t *testing.T) {
	const n = 100
	noValue := errors.New("no value")
	for _, missingAt := range []int{0, 37, n - 1} {
		reader := newFakeLandscape(func(layer string, i int) (uint8, error) {
			if layer == coverage.LayerForest && i == missingAt {
				return 0, noValue
			}
			return 1, nil
		})
		forest, protected, err := measureLandscapeShares(context.Background(), reader, "activity", landscapeTestPoints(n))
		if err != nil {
			t.Fatal(err)
		}
		if forest != nil {
			t.Errorf("point %d without a forest value: forest share = %.2f, want it unknown", missingAt, forest.Pct)
		}
		requireShare(t, "protected", protected, 100)
		if got := reader.calls[coverage.LayerForest]; got != missingAt+1 {
			t.Errorf("point %d without a forest value: forest asked %d times, want %d", missingAt, got, missingAt+1)
		}
		if got := reader.calls[coverage.LayerProtected]; got != n {
			t.Errorf("point %d without a forest value: protected asked %d times, want %d", missingAt, got, n)
		}
	}

	// Without a value in either layer the sampling ends.
	reader := newFakeLandscape(func(string, int) (uint8, error) { return 0, noValue })
	forest, protected, err := measureLandscapeShares(context.Background(), reader, "activity", landscapeTestPoints(n))
	if err != nil || forest != nil || protected != nil {
		t.Errorf("no value in both layers: shares = %v, %v, err = %v, want both unknown", forest, protected, err)
	}
	if reader.calls[coverage.LayerForest] != 1 || reader.calls[coverage.LayerProtected] != 1 {
		t.Errorf("no value in both layers: questions = %v, want one per layer", reader.calls)
	}
}

// Without a reader, without a track that has a length, and without a point on
// a way nothing is measured, and the coverage is not read.
func TestMeasureLandscapeShares_NotMeasured(t *testing.T) {
	offWay := func(points []matchedPoint) []matchedPoint {
		for i := range points {
			points[i].DistM = new(surfaceMatchToleranceM + 0.5)
		}
		return points
	}
	samePlace := landscapeTestPoints(3)
	for i := range samePlace {
		samePlace[i].Lon = landscapeTestWestLon
	}
	noWayFound := landscapeTestPoints(8)
	for i := range noWayFound {
		noWayFound[i].DistM = nil
	}
	for name, points := range map[string][]matchedPoint{
		"no point":                     nil,
		"one point":                    landscapeTestPoints(1),
		"all points at one place":      samePlace,
		"every way beyond the limit":   offWay(landscapeTestPoints(8)),
		"no way in the search for any": noWayFound,
	} {
		reader := newFakeLandscape(func(string, int) (uint8, error) { return 1, nil })
		forest, protected, err := measureLandscapeShares(context.Background(), reader, "activity", points)
		if err != nil || forest != nil || protected != nil {
			t.Errorf("%s: shares = %v, %v, err = %v, want both unknown", name, forest, protected, err)
		}
		if len(reader.calls) != 0 {
			t.Errorf("%s: coverage read %v", name, reader.calls)
		}
	}

	forest, protected, err := measureLandscapeShares(context.Background(), nil, "activity", landscapeTestPoints(8))
	if err != nil || forest != nil || protected != nil {
		t.Errorf("no reader: shares = %v, %v, err = %v, want both unknown", forest, protected, err)
	}
}

// One point on a way is enough, also the last one and at the limit of the
// way search.
func TestMeasureLandscapeShares_OnePointOnWayIsEnough(t *testing.T) {
	points := landscapeTestPoints(8)
	for i := range points {
		points[i].DistM = new(surfaceMatchToleranceM + 0.5)
	}
	points[len(points)-1].DistM = new(surfaceMatchToleranceM)
	reader := newFakeLandscape(func(string, int) (uint8, error) { return 1, nil })
	forest, protected, err := measureLandscapeShares(context.Background(), reader, "activity", points)
	if err != nil {
		t.Fatal(err)
	}
	requireShare(t, "forest", forest, 100)
	requireShare(t, "protected", protected, 100)
}

// The smoothing of the surfaces may hand a point to a way farther away. The
// shares follow the way search itself: its points stay as they were found.
func TestMeasureLandscapeShares_ReadsWayHitsBeforeSmoothing(t *testing.T) {
	farWay, nearWay := int64(1), int64(2)
	points := landscapeTestPoints(5)
	for i := range points {
		points[i].OsmID = &farWay
		points[i].DistM = new(surfaceMatchToleranceM + 10)
		points[i].SurfaceClass, points[i].HighwayClass = "offroad", "offroad"
	}
	points[2].OsmID = &nearWay
	points[2].DistM = new(3.0)
	points[2].SurfaceClass, points[2].HighwayClass = "gravel", "path"

	surfaces, _ := surfaceBreakdownsOfMatchedPoints(points)
	if len(surfaces) != 1 || surfaces[0].Type != "offroad" {
		t.Fatalf("surfaces = %+v, want the smoothing to hand the single point to the far way", surfaces)
	}
	if !points[2].onWay() {
		t.Fatal("the smoothing changed the way hit of the point")
	}
	reader := newFakeLandscape(func(string, int) (uint8, error) { return 1, nil })
	forest, protected, err := measureLandscapeShares(context.Background(), reader, "activity", points)
	if err != nil {
		t.Fatal(err)
	}
	requireShare(t, "forest", forest, 100)
	requireShare(t, "protected", protected, 100)
}

// A cancelled context ends the sampling with its error before the next point,
// also on a short track.
func TestMeasureLandscapeShares_StopsOnCancelledContext(t *testing.T) {
	const n, cancelAt = 100, 10
	ctx, cancel := context.WithCancel(context.Background())
	reader := newFakeLandscape(func(_ string, i int) (uint8, error) {
		if i == cancelAt {
			cancel()
		}
		return 1, nil
	})
	forest, protected, err := measureLandscapeShares(ctx, reader, "activity", landscapeTestPoints(n))
	if !errors.Is(err, context.Canceled) || forest != nil || protected != nil {
		t.Fatalf("shares = %v, %v, err = %v, want the cancellation and no share", forest, protected, err)
	}
	for _, layer := range []string{coverage.LayerForest, coverage.LayerProtected} {
		if got := reader.calls[layer]; got != cancelAt+1 {
			t.Errorf("%s asked %d times, want %d: no point after the cancellation at point %d", layer, got, cancelAt+1, cancelAt)
		}
	}
}
