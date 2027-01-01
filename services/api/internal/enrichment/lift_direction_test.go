package enrichment

import (
	"context"
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// directionLiftM is the length of the synthetic lift.
const directionLiftM = 1500.0

// directionRide records a ride along the whole lift at 5 m/s, which gains or
// loses 2 m per second. With a stop it consists of two rides with a pause
// between them, with ways it begins and ends with 200 m beside the lift in the
// other direction. The altitude jumps up and down by half a meter.
func directionRide(start time.Time, uphill, stop, ways bool) []EnrichmentStreamPoint {
	var stream []EnrichmentStreamPoint
	at := start
	leg := func(from, to float64) {
		steps := int(math.Abs(to-from) / 5)
		for i := 0; i <= steps; i++ {
			x := from + (to-from)*float64(i)/float64(steps)
			lat, lng := projectXYToLatLng(x, 0)
			altitude := 2000 - 0.4*x + 0.5*float64(len(stream)%2)
			if uphill {
				altitude += 0.8 * x
			}
			stream = append(stream, EnrichmentStreamPoint{
				Time: at, Lat: &lat, Lng: &lng, AltitudeM: &altitude, SpeedMs: new(5.0), DistanceM: new(5 * float64(len(stream))),
			})
			at = at.Add(time.Second)
		}
	}
	if ways {
		leg(200, 5)
	}
	if stop {
		leg(0, 700)
		at = at.Add(5 * time.Minute)
		leg(710, directionLiftM)
	} else {
		leg(0, directionLiftM)
	}
	if ways {
		leg(directionLiftM-5, directionLiftM-200)
	}
	return stream
}

// A ride on a lift from map data adds what the recording climbed to the ascent
// and what it lost to the descent, whichever way the map draws the lift and
// whichever stage of the detection found the ride. Neither the noise of the
// altitude nor the ways beside the lift add to it.
func TestLiftMetersFollowTheRecording(t *testing.T) {
	const osmID = int64(9_000_000_004_001)
	owner := testdb.Open(t)
	pool, accounts := strict.Open(t)
	db := &database.DB{Pool: pool, Accounts: accounts}
	both := model.EnrichmentSettings{EnableLiftDetection: true, EnableLiftDetectionOSM: true, EnableLiftDetectionHeuristic: true}
	mapOnly := model.EnrichmentSettings{EnableLiftDetection: true, EnableLiftDetectionOSM: true}

	for _, stage := range []struct {
		name           string
		stop, ways     bool
		settings       model.EnrichmentSettings
		mapOnly, merge bool
		candidates     int
	}{
		{name: "one ride", settings: both, candidates: 1},
		{name: "ride with a stop", stop: true, settings: both, merge: true, candidates: 2},
		{name: "ride found by the map only", settings: mapOnly, mapOnly: true, candidates: 1},
		{name: "ride found by the map only with ways beside the lift", ways: true, settings: mapOnly, mapOnly: true, candidates: 1},
	} {
		for _, uphill := range []bool{true, false} {
			for _, drawnAlong := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s/uphill=%t/drawn along=%t", stage.name, uphill, drawnAlong), func(t *testing.T) {
					exec := func(ctx context.Context, sql string, args ...any) {
						t.Helper()
						if _, err := owner.Exec(ctx, sql, args...); err != nil {
							t.Fatal(err)
						}
					}
					user := liftTestUser(t, owner)
					activity, segment := uuid.NewString(), uuid.NewString()
					t.Cleanup(func() {
						for _, sql := range []string{
							`DELETE FROM segment_efforts WHERE activity_id = $1`,
							`DELETE FROM activities WHERE id = $1`,
						} {
							exec(context.Background(), sql, activity)
						}
						exec(context.Background(), `DELETE FROM segments WHERE id = $1`, segment)
						exec(context.Background(), `DELETE FROM osm_lifts WHERE osm_id = $1`, osmID)
					})

					stream := directionRide(time.Now().UTC().Truncate(time.Second).Add(-time.Hour), uphill, stage.stop, stage.ways)
					ctx := t.Context()
					exec(ctx, `INSERT INTO activities (id, user_id, sport_type, started_at, ended_at, file_hash, has_gps)
						VALUES ($1, $2, 'alpine_skiing', $3, $4, $5, true)`,
						activity, user, stream[0].Time, stream[len(stream)-1].Time, uuid.NewString())
					for _, p := range stream {
						exec(ctx, `INSERT INTO activity_streams (activity_id, time, lat, lng, altitude_m, speed_ms, distance_m)
							VALUES ($1, $2, $3, $4, $5, $6, $7)`, activity, p.Time, *p.Lat, *p.Lng, *p.AltitudeM, *p.SpeedMs, *p.DistanceM)
					}
					exec(ctx, `INSERT INTO activity_tracks (activity_id, track_full, point_count)
						SELECT $1, ST_MakeLine(ST_SetSRID(ST_MakePoint(lng, lat), 4326) ORDER BY time), count(*)
						FROM activity_streams WHERE activity_id = $1`, activity)
					lat1, lng1 := projectXYToLatLng(0, 0)
					lat2, lng2 := projectXYToLatLng(directionLiftM, 0)
					line := fmt.Sprintf("LINESTRING(%f %f, %f %f)", lng1, lat1, lng2, lat2)
					if !drawnAlong {
						line = fmt.Sprintf("LINESTRING(%f %f, %f %f)", lng2, lat2, lng1, lat1)
					}
					exec(ctx, `INSERT INTO osm_lifts (osm_id, name, geom) VALUES ($1, 'synthetic direction lift', ST_GeomFromText($2, 4326))`, osmID, line)
					exec(ctx, `INSERT INTO segments (id, created_by, name, segment_type, visibility, osm_lift_id, distance_m)
						VALUES ($1, $2, 'synthetic direction lift', 'lift', 'public', $3, $4)`, segment, user, osmID, directionLiftM)
					exec(ctx, `INSERT INTO segment_versions (segment_id, version_number, track, valid_from, created_by)
						VALUES ($1, 1, ST_GeomFromText($2, 4326), CURRENT_DATE, $3)`, segment, line, user)

					ctx = dbaccount.As(ctx, user)
					if result, err := detectStreamLifts(ctx, db, user, activity, stream, liftRun{}, &stage.settings); err != nil || !result.detected {
						t.Fatalf("detect = %+v, %v", result, err)
					}
					if err := db.ConfirmAllLiftCandidates(ctx, user, activity); err != nil {
						t.Fatal(err)
					}

					var efforts, candidates int
					var reverse, byMap, merged bool
					if err := owner.QueryRow(ctx, `
						SELECT (SELECT count(*) FROM segment_efforts WHERE activity_id = $1),
						       (SELECT count(*) FROM activity_lift_candidates WHERE activity_id = $1 AND segment_effort_id = e.id),
						       e.is_reverse, e.is_method_a_only, e.is_cable_hold_merge
						FROM segment_efforts e WHERE e.activity_id = $1 LIMIT 1`, activity).
						Scan(&efforts, &candidates, &reverse, &byMap, &merged); err != nil {
						t.Fatal(err)
					}
					if efforts != 1 || candidates != stage.candidates || reverse == drawnAlong || byMap != stage.mapOnly || merged != stage.merge {
						t.Fatalf("thin fixture: %d efforts, %d lifts, reverse %t, by the map %t, merged %t", efforts, candidates, reverse, byMap, merged)
					}

					var count int
					var ascent, descent float64
					if err := owner.QueryRow(ctx, `SELECT lift_count, lift_ascent_m, lift_descent_m FROM activities WHERE id = $1`, activity).
						Scan(&count, &ascent, &descent); err != nil {
						t.Fatal(err)
					}
					// The detection may cut a few seconds off the ends of a ride.
					meters, other := ascent, descent
					if !uphill {
						meters, other = descent, ascent
					}
					if count != 1 || math.Abs(meters-600) > 40 || other > 5 {
						t.Errorf("%d lifts with %.0f m up and %.0f m down, want 600 m in one direction", count, ascent, descent)
					}
				})
			}
		}
	}
}
