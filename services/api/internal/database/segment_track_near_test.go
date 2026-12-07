package database

import (
	"context"
	"fmt"
	"math"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// TestSegmentTrackNearSQL checks that the bounding-box prefilter never drops a
// segment within 100 m and the predicate still rejects one beyond it, also at
// high latitudes where a fixed degree margin is shorter than 100 m east-west
// and across the antimeridian.
func TestSegmentTrackNearSQL(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()

	// Metres per degree of longitude on the WGS84 ellipsoid at latitude lat.
	lonDeg := func(lat, m float64) float64 {
		const a, e2 = 6378137.0, 0.00669437999014
		phi := lat * math.Pi / 180
		perDeg := math.Pi / 180 * a * math.Cos(phi) / math.Sqrt(1-e2*math.Sin(phi)*math.Sin(phi))
		return m / perDeg
	}
	latDeg := func(m float64) float64 { return m / 111132.0 }

	cases := []struct {
		name  string
		lat   float64
		west  float64 // activity track offset west of longitude 180, metres; 0 places it at 20E
		east  float64 // segment offset east of the activity track, metres
		north float64 // segment start offset north of the activity track end, metres
		// For a positive north offset the segment lies beyond the activity's
		// box at a higher latitude, where the east-west margin must still
		// hold.
		wantNear bool
	}{
		{"equator, 95 m east", 0, 0, 95, -400, true},
		{"equator, 150 m east", 0, 0, 150, -400, false},
		{"70N, 95 m east", 70, 0, 95, -400, true},
		{"70N, 150 m east", 70, 0, 150, -400, false},
		{"80N, 98 m east", 80, 0, 98, -400, true},
		{"60N, 95 m north of the end", 60, 0, 0, 95, true},
		{"60N, 150 m north of the end", 60, 0, 0, 150, false},
		{"80N, 69 m east and 69 m north of the end", 80, 0, 69, 69, true},
		{"85N, 99.5 m east", 85, 0, 99.5, -400, true},
		{"85N, 101 m east", 85, 0, 101, -400, false},
		{"equator, 95 m east across the antimeridian", 0, 40, 95, -400, true},
		{"equator, 150 m east across the antimeridian", 0, 40, 150, -400, false},
		{"65S, 95 m east across the antimeridian", -65, 60, 95, -400, true},
		{"65S, 150 m east across the antimeridian", -65, 60, 150, -400, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lon := 20.0
			if tc.west > 0 {
				lon = 180 - lonDeg(tc.lat, tc.west)
			}
			endLat := tc.lat + 0.01
			act := fmt.Sprintf("LINESTRING(%[1]f %[2]f, %[1]f %[3]f)", lon, tc.lat, endLat)
			sLon := lon + lonDeg(tc.lat, tc.east)
			if sLon > 180 {
				sLon -= 360
			}
			sStart := endLat + latDeg(tc.north)
			seg := fmt.Sprintf("LINESTRING(%.9f %.9f, %.9f %.9f)", sLon, sStart, sLon, sStart+0.002)

			// Both directions of the per-row predicate, and the box of the
			// segment's versions as used for the activity index probe.
			for _, pred := range []string{
				segmentTracksNearSQL("sv.track", "at.track_full"),
				segmentTracksNearSQL("at.track_full", "sv.track"),
				// As in segmentVersionsNearSQL, with the extent of the one
				// segment track.
				segmentExtentNearSQL("at.track_full", "SELECT sv.track::box2d AS e") +
					" AND ST_DWithin(at.track_full::geography, sv.track::geography, 100)",
			} {
				var near bool
				err := pool.QueryRow(ctx, `
					SELECT `+pred+`
					FROM (SELECT ST_GeomFromText($1, 4326) AS track_full) at,
					     (SELECT ST_GeomFromText($2, 4326) AS track) sv`, act, seg).Scan(&near)
				if err != nil {
					t.Fatalf("query %q: %v", pred, err)
				}
				if near != tc.wantNear {
					t.Errorf("predicate %q: near = %v, want %v", pred, near, tc.wantNear)
				}
			}
		})
	}
}
