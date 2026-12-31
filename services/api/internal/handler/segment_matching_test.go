package handler

import (
	"slices"
	"testing"
	"time"

	"github.com/paulmach/orb"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/geo"
)

func TestTimingTraversalPairing(t *testing.T) {
	ep := &database.SegmentEndpoints{StartLng: 1, EndLng: 1.002, LengthM: 2000}
	for _, tc := range []struct {
		name   string
		points map[int]float64
		want   []traversal
	}{
		{"nearest, first tie, five index gap", map[int]float64{0: 1.0002, 5: 1, 6: 1, 9: 1.002, 10: 1.0021, 16: 1}, []traversal{{5, 9, false}, {9, 16, true}}},
		{"two starts share first finish regardless of length", map[int]float64{0: 1, 6: 1, 10: 1.002, 16: 1.002}, []traversal{{0, 10, false}, {6, 10, false}}},
		{"skip early exit", map[int]float64{0: 1, 2: 1.002, 8: 1.002, 11: 1}, []traversal{{0, 8, false}, {2, 11, true}, {8, 11, true}}},
		{"one end", map[int]float64{0: 1}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stream := make([]database.GPSStreamPoint, 17)
			for i, x := range tc.points {
				stream[i].Lng = x
			}
			if got := findTraversals(stream, ep); !slices.Equal(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

// A course may consist of few points with long edges between them. A ride that
// passes all points but leaves out an edge has not ridden the course.
func TestCourseEffortsNeedTheWholeCourse(t *testing.T) {
	const metre = 1 / geo.MetersPerDegreeLat
	at := func(x, y float64) orb.Point { return orb.Point{10 + x*metre, y * metre} }
	// A loop: over the hill to the far end and straight back along the valley.
	course := orb.LineString{at(0, 0), at(200, 300), at(600, 300), at(800, 0), at(0, 0)}
	ride := func(corners ...orb.Point) []database.GPSStreamPoint {
		var stream []database.GPSStreamPoint
		for i := 1; i < len(corners); i++ {
			for step := range 20 {
				share := float64(step) / 20
				stream = append(stream, database.GPSStreamPoint{
					Time: time.Date(2026, 5, 1, 10, 0, 5*len(stream), 0, time.UTC),
					Lng:  corners[i-1][0] + share*(corners[i][0]-corners[i-1][0]),
					Lat:  corners[i-1][1] + share*(corners[i][1]-corners[i-1][1]),
				})
			}
		}
		last := corners[len(corners)-1]
		return append(stream, database.GPSStreamPoint{Time: stream[len(stream)-1].Time.Add(5 * time.Second), Lng: last[0], Lat: last[1]})
	}
	track, err := geo.MarshalWKB(course)
	if err != nil {
		t.Fatal(err)
	}
	endpoints := &database.SegmentEndpoints{
		StartLng: course[0][0], StartLat: course[0][1], EndLng: course[0][0], EndLat: course[0][1], LengthM: geo.Length(course),
	}
	for _, tc := range []struct {
		name   string
		stream []database.GPSStreamPoint
		want   int
	}{
		{"whole loop", ride(course...), 1},
		{"no points recorded in the valley", append(ride(course[:4]...), database.GPSStreamPoint{
			Time: time.Date(2026, 5, 1, 10, 10, 0, 0, time.UTC), Lng: course[0][0], Lat: course[0][1],
		}), 1},
		{"back over the hill instead of the valley", ride(course[0], course[1], course[2], course[3], course[2], course[1], course[0]), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := effortSource{}.courseEfforts(tc.stream, database.CandidateSegment{TrackWKB: track}, endpoints)
			if len(got) != tc.want {
				t.Fatalf("got %d efforts, want %d", len(got), tc.want)
			}
		})
	}
}
