package database

import (
	"context"
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/paulmach/orb"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// A ride within the matching radius of both ends must pass at every latitude
// and across the antimeridian. One that only crosses the course, or reaches one
// end, cannot match.
func TestReachesCourseEndsSQL(t *testing.T) {
	pool := testdb.Open(t)
	metre := 180 / (math.Pi * orb.EarthRadius)
	for _, lat := range []float64{0, 47, -47, 70, 85} {
		for _, start := range []float64{20, 179.9999, -179.9999} {
			east := metre / math.Cos(lat*math.Pi/180)
			point := func(eastM, northM float64) string {
				lng := math.Remainder(start+eastM*east, 360)
				return fmt.Sprintf("%.9f %.9f", lng, lat+northM*metre)
			}
			course := "LINESTRING(" + point(0, 0) + "," + point(0, 1000) + "," + point(0, 2000) + ")"
			for _, tc := range []struct {
				name string
				ride string
				want bool
				// A lap needs its finish only, where the line starts.
				wantLap bool
			}{
				{"39 m east", point(39, 0) + "," + point(39, 2000), true, true},
				{"39 m west", point(-39, 0) + "," + point(-39, 2000), true, true},
				{"39 m outside the ends", point(0, -39) + "," + point(0, 2039), true, true},
				{"backwards", point(0, 2000) + "," + point(0, 0), true, true},
				{"beyond the ends", point(0, -5000) + "," + point(0, 0) + "," + point(0, 2000) + "," + point(0, 7000), true, true},
				{"300 m beside", point(300, 0) + "," + point(300, 2000), false, false},
				{"only the start", point(0, -1000) + "," + point(0, 500), false, true},
				{"only the end", point(0, 1500) + "," + point(0, 3000), false, false},
				{"only between the ends", point(20, 500) + "," + point(20, 1500), false, false},
			} {
				t.Run(fmt.Sprintf("%s at %g, %g", tc.name, lat, start), func(t *testing.T) {
					for kind, want := range map[string]bool{"standard": tc.want, SegmentTypeLap: tc.wantLap} {
						var got bool
						if err := pool.QueryRow(t.Context(), `
							SELECT `+reachesCourseEndsSQL("ride.track", "course")+`
							FROM (SELECT ST_GeomFromText($1, 4326) AS track) ride,
							     (SELECT ST_GeomFromText($2, 4326) AS track, $3::text AS eligibility_segment_type) course`,
							"LINESTRING("+tc.ride+")", course, kind).Scan(&got); err != nil {
							t.Fatal(err)
						}
						if got != want {
							t.Errorf("%s: got %v, want %v", kind, got, want)
						}
					}
				})
			}
		}
	}
}

// At 89.999 degrees, 10 degrees of longitude are only about 19 m: a lap
// passing there is within the 30 m finish radius despite the scale clamp.
func TestReachesCourseEndsSQLPolarLap(t *testing.T) {
	pool := testdb.Open(t)
	for _, lat := range []float64{-89.999, 89.999} {
		course := fmt.Sprintf("LINESTRING(0 %g,70 %g,0 %g)", lat, lat, lat)
		for _, tc := range []struct {
			name string
			lat  float64
			want bool
		}{
			{"passes the finish", lat, true},
			{"too far towards the equator", lat - math.Copysign(0.002, lat), false},
		} {
			t.Run(fmt.Sprintf("%s at %g", tc.name, lat), func(t *testing.T) {
				ride := fmt.Sprintf("LINESTRING(10 %g,70 %g,10 %g)", tc.lat, tc.lat, tc.lat)
				var got bool
				if err := pool.QueryRow(t.Context(), `
					SELECT `+reachesCourseEndsSQL("ride.track", "course")+`
					FROM (SELECT ST_GeomFromText($1, 4326) AS track) ride,
					     (SELECT ST_GeomFromText($2, 4326) AS track, $3::text AS eligibility_segment_type) course`,
					ride, course, SegmentTypeLap).Scan(&got); err != nil {
					t.Fatal(err)
				}
				if got != tc.want {
					t.Errorf("got %v, want %v", got, tc.want)
				}
			})
		}
	}
}

// The search must not compare every part of a long ride with every part of a
// long course. That took minutes for lines of this length.
func TestCandidateSearchOfLongRide(t *testing.T) {
	db, userID := segmentPRTestDB(t)
	activityID, startedAt := insertSpatialCandidateActivity(t, db, userID, "cycling")
	matching, crossed := uuid.NewString(), uuid.NewString()
	for _, id := range []string{matching, crossed} {
		insertCandidateSegment(t, db, userID, id, "Long course", "bike", "standard", "")
	}
	const line = `(SELECT ST_SetSRID(ST_MakeLine(ST_MakePoint(8 + i * 0.0001, 49 + 0.01 * sin(i / 300.0) + $2) ORDER BY i), 4326)
		FROM generate_series($3::int, $4::int) i)`
	for _, stmt := range []struct {
		sql        string
		id         string
		shift      float64
		start, end int
	}{
		{`UPDATE activity_tracks SET track_full = ` + line + ` WHERE activity_id = $1`, activityID, 0, 1, 14000},
		{`UPDATE segment_versions SET track = ` + line + `, valid_from_at = NULL WHERE segment_id = $1`, matching, 0.0001, 1000, 13000},
	} {
		if _, err := db.Pool.Exec(t.Context(), stmt.sql, stmt.id, stmt.shift, stmt.start, stmt.end); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Pool.Exec(t.Context(), `UPDATE segment_versions
		SET track = ST_GeomFromText('LINESTRING(8.7 48.9, 8.7 49.1)', 4326), valid_from_at = NULL WHERE segment_id = $1`, crossed); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	scope := SegmentMatchScope{ActivityID: activityID, UserID: userID, SegmentIDs: []string{matching, crossed}}
	candidates, err := GetSpatialCandidateSegments(ctx, db.Pool, scope, candidateBucketKey(t, "cycling", ""), startedAt)
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 1 || candidates[0].SegmentID != matching {
		t.Errorf("candidates %v, want only the course that is ridden", candidateIDs(candidates))
	}
	for segment, want := range map[string]int{matching: 1, crossed: 0} {
		ids, err := db.ListActivityIDsForSegmentBackfill(ctx, userID, segment)
		if err != nil {
			t.Fatal(err)
		}
		if len(ids) != want {
			t.Errorf("%d activities for a new segment, want %d", len(ids), want)
		}
	}

	recalculated := func(segment string) int {
		t.Helper()
		_, total, err := db.SeedSegmentRecalculationRun(ctx, userID, SegmentRecalculationScope{
			SegmentID: segment, Audience: SegmentUser(userID), OperationID: uuid.NewString(), IdempotencyKey: uuid.NewString(),
		}, "test", nil)
		if err != nil {
			t.Fatal(err)
		}
		return total
	}
	if got := recalculated(matching); got != 1 {
		t.Errorf("%d activities recalculated on the course that is ridden, want 1", got)
	}
	if got := recalculated(crossed); got != 0 {
		t.Errorf("%d activities recalculated on the crossed course, want 0", got)
	}
	// A time from before must be checked again, even if the ride only crosses.
	if _, err := db.Pool.Exec(ctx, `INSERT INTO segment_efforts (segment_id, segment_version_id, activity_id, user_id, started_at, elapsed_time_s)
		SELECT segment_id, id, $2, $3, $4, 100 FROM segment_versions WHERE segment_id = $1`, crossed, activityID, userID, startedAt); err != nil {
		t.Fatal(err)
	}
	if got := recalculated(crossed); got != 1 {
		t.Errorf("%d activities with a time recalculated, want 1", got)
	}
}
