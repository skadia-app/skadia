package routing

import (
	"encoding/json"
	"errors"
	"math"
	"slices"
	"testing"

	"github.com/paulmach/orb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func testLeg(t *testing.T, from, to string, points [][]float64, ele ...*float64) model.RouteSegment {
	t.Helper()
	p := make([]ElevationPoint, len(points))
	for i, c := range points {
		if i > 0 {
			p[i].DistM = p[i-1].DistM + plannerDistance(orb.Point(points[i-1]), orb.Point(c))
		}
		p[i].EleM = ele[i]
	}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	return model.RouteSegment{GPXOriginal: true, Mode: "routed", FromWaypoint: from, ToWaypoint: to,
		Geometry: &model.GeoJSONLineString{Type: "LineString", Coordinates: points}, DistanceM: p[len(p)-1].DistM, ElevationProfile: raw}
}

func TestGPXOriginalSplitAndRejoin(t *testing.T) {
	points := [][]float64{{0, 0}, {.0000001, 0}, {.001, 0}, {0, 0}}
	heights := []*float64{new(0.0), nil, new(-5.0), new(0.0)}
	full := testLeg(t, "a", "b", points, heights...)
	first := testLeg(t, "a", "c", points[:2], heights[:2]...)
	last := testLeg(t, "c", "b", points[1:], heights[1:]...)
	changed := testLeg(t, "a", "c", points[:2], heights[0], new(0.0))
	one := []model.RouteSegment{full}
	split := []model.RouteSegment{first, last}
	for _, tc := range []struct {
		before, after []model.RouteSegment
		confirmed     bool
		want          error
	}{
		{one, split, false, nil}, {split, one, false, nil},
		{one, []model.RouteSegment{last}, false, ErrGPXReplacement},
		{one, []model.RouteSegment{last}, true, nil},
		{one, []model.RouteSegment{changed, last}, true, ErrGPXOriginal},
		{one, []model.RouteSegment{last, first}, true, ErrGPXOriginal},
		{one, []model.RouteSegment{first, first}, true, ErrGPXOriginal},
		{[]model.RouteSegment{first, {}, last}, one, true, ErrGPXOriginal},
	} {
		if got := CheckOriginals(tc.before, tc.after, tc.confirmed); !errors.Is(got, tc.want) {
			t.Fatalf("got %v, want %v", got, tc.want)
		}
	}
}

func TestGPXJoinedProfile(t *testing.T) {
	for _, join := range []*float64{new(20.0), nil} {
		first := testLeg(t, "a", "b", [][]float64{{0, 0}, {.001, 0}}, new(0.0), new(10.0))
		first.GPXOriginal = false
		first.Geometry.Coordinates = [][]float64{{.0002, 0, 66}, {.0008, 0, 66}}
		first.ApproachFrom = [][]float64{{0, 0}, {.0002, 0}}
		first.ApproachTo = [][]float64{{.0008, 0}, {.001, 0, 66}}
		second := testLeg(t, "b", "c", [][]float64{{.001, 0}, {.002, 0}}, join, new(20.0))
		r := &model.PlannedRoute{Name: "Mixed", Profile: "hiking", Segments: []model.RouteSegment{first, second},
			Waypoints:       []model.RouteWaypoint{{ID: "a", Type: "start"}, {ID: "b", Type: "via", LatLng: [2]float64{0, .001}}, {ID: "c", Type: "end", LatLng: [2]float64{0, .002}}},
			GeometryGeoJSON: `{"type":"LineString","coordinates":[[0,0],[0.0002,0],[0.0008,0],[0.001,0],[0.002,0]]}`,
			TotalDistanceM:  new(first.DistanceM + second.DistanceM)}
		r.ElevationProfile, _ = json.Marshal([]ElevationPoint{{0, new(0.0)}, {first.DistanceM, join}, {*r.TotalDistanceM, new(20.0)}})
		path, err := NormalizeGPXRoute(r)
		if err != nil {
			t.Fatal(err)
		}
		if join == nil && (r.TotalElevationGain != nil || r.TotalElevationLoss != nil) || join != nil && !sameHeight(r.TotalElevationGain, join) {
			t.Fatal("incorrect joined totals")
		}
		var shared, interior []*float64
		path.VisitPoints(func(_ int, p orb.Point, h *float64, _ bool) {
			if p[0] == .001 {
				shared = append(shared, h)
			} else if p[0] > 0 && p[0] < .001 {
				interior = append(interior, h)
			}
		})
		if !slices.EqualFunc(shared, []*float64{join, join}, sameHeight) {
			t.Fatal("inconsistent export boundary")
		}
		if len(interior) != 2 {
			t.Fatal("missing approach points")
		}
		for i, want := range []float64{4, 16} {
			h := interior[i]
			if join == nil && h != nil || join != nil && (h == nil || math.Abs(*h-want) > 1e-8) {
				t.Fatalf("interior point %d ignored joined profile", i)
			}
		}
		first.ApproachFrom[1][0] = .00021
		if _, err := BuildGPXPath(r); err == nil {
			t.Fatal("disconnected approach accepted")
		}
	}
}

func TestGPXExportRegularLegBetweenOriginals(t *testing.T) {
	first := testLeg(t, "a", "b", [][]float64{{-.001, 0}, {0, 0}}, nil, new(10.0))
	middle := testLeg(t, "b", "c", [][]float64{{0, 0}, {.001, 0}, {.002, 0}}, new(50.0), new(0.0), nil)
	middle.GPXOriginal = false
	middle.Geometry.Coordinates = [][]float64{{0, 0}, {.0005, 0}, {.001, 0}, {.0015, 0}, {.002, 0}}
	last := testLeg(t, "c", "d", [][]float64{{.002, 0}, {.003, 0}}, nil, new(2.0))
	path, err := BuildGPXPath(&model.PlannedRoute{
		Segments: []model.RouteSegment{first, middle, last},
		Waypoints: []model.RouteWaypoint{
			{ID: "a", Type: "start", LatLng: [2]float64{0, -.001}},
			{ID: "b", Type: "via"},
			{ID: "c", Type: "via", LatLng: [2]float64{0, .002}},
			{ID: "d", Type: "end", LatLng: [2]float64{0, .003}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var got []*float64
	path.VisitPoints(func(i int, _ orb.Point, h *float64, _ bool) {
		if i == 1 {
			got = append(got, h)
		}
	})
	if len(got) != 5 || !sameHeight(got[0], new(10.0)) || got[1] == nil || math.Abs(*got[1]-5) > 1e-8 ||
		!sameHeight(got[2], new(0.0)) || got[3] != nil || got[4] != nil {
		raw, _ := json.Marshal(got)
		t.Fatalf("exported %s, want [10,5,0,null,null]", raw)
	}
}

func TestGPXAxisAndLimits(t *testing.T) {
	if math.Abs(plannerDistance(orb.Point{}, orb.Point{1, 0})-111194.92664455874) > 1e-7 {
		t.Fatal("wrong planner radius")
	}
	if got := CompactLine(orb.LineString{{180, 2}, {-180, 2}, {3, 0}, {-180, 2}}); !slices.Equal(got, orb.LineString{{-180, 2}, {3, 0}, {-180, 2}}) {
		t.Fatal(got)
	}
	s := testLeg(t, "a", "b", [][]float64{{0, 0}, {1, 0}}, nil, nil)
	s.DistanceM += .011
	if _, err := gpxLeg(&s); err == nil {
		t.Fatal("accepted incorrect distance")
	}
	s.DistanceM -= .005
	if _, err := gpxLeg(&s); err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{50_000, 50_001, 100_001} {
		points := make([][]float64, n)
		for i := range points {
			points[i] = []float64{float64(i) / 1e5, 0}
		}
		leg := testLeg(t, "a", "b", points, make([]*float64, n)...)
		r := &model.PlannedRoute{Waypoints: []model.RouteWaypoint{{ID: "a", Type: "start"}, {ID: "b", Type: "end", LatLng: [2]float64{0, points[n-1][0]}}}, Segments: []model.RouteSegment{leg}}
		_, err := BuildGPXPath(r)
		if n == 50_000 && err != nil || n > 50_000 && !errors.Is(err, ErrGPXSize) {
			t.Fatalf("%d: %v", n, err)
		}
	}
}
