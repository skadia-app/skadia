package main

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// The lift recompute command runs over many activities: when its lift step
// re-evaluates an activity's totals, the derived recompute it queues is bulk
// work.
func TestLiftRecomputeAll_QueuesBulkDerivedRecompute(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("exec %q: %v", sql, err)
		}
	}

	var userID string
	name := "lift-bulk-" + uuid.NewString()[:8]
	if err := pool.QueryRow(ctx, `
		INSERT INTO users (username, email, registration_source)
		VALUES ($1, $2, 'test') RETURNING id`, name, name+"@example.test").Scan(&userID); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID) })
	exec(`
		INSERT INTO user_enrichment_settings (user_id, enable_value_auto_correction, enable_lift_detection)
		VALUES ($1, true, true)
		ON CONFLICT (user_id) DO UPDATE SET enable_value_auto_correction = true, enable_lift_detection = true`, userID)

	// Synthetic 1 Hz walk north at an arbitrary synthetic origin; the
	// device stores half the walked distance, so the check corrects the
	// distance automatically to the gps value.
	const (
		lat0, lng0 = -44.3, -133.9
		durationS  = 1800
		speed      = 1.3
	)
	start := time.Date(2035, 7, 8, 8, 0, 0, 0, time.UTC)
	var pts []model.StreamPoint
	walked := 0.0
	for s := 0; s <= durationS; s++ {
		north := speed * float64(s)
		east := 40 * math.Sin(north/300)
		if s > 0 {
			prevN := speed * float64(s-1)
			walked += math.Hypot(east-40*math.Sin(prevN/300), speed)
		}
		pts = append(pts, model.StreamPoint{
			Time:      start.Add(time.Duration(s) * time.Second),
			Lat:       new(lat0 + north/geo.MetersPerDegreeLat),
			Lng:       new(lng0 + east/(geo.MetersPerDegreeLat*math.Cos(lat0*math.Pi/180))),
			AltitudeM: new(800 + 0.05*north),
			SpeedMS:   new(3.0),
			DistanceM: new(walked * 0.5),
		})
	}
	var id string
	if err := pool.QueryRow(ctx, `
		INSERT INTO activities (user_id, sport_type, started_at, ended_at, elapsed_time_s, original_file_format, has_gps)
		VALUES ($1, 'hiking', $2, $3, $4, 'fit', true) RETURNING id`,
		userID, start, start.Add(durationS*time.Second), durationS).Scan(&id); err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	if err := db.InsertStreams(ctx, id, pts); err != nil {
		t.Fatalf("insert streams: %v", err)
	}
	el := float64(durationS)
	r := valuecheck.Check(valuecheck.CheckInput{
		Input:    valuecheck.Input{Points: pts, Start: pts[0].Time, End: pts[len(pts)-1].Time},
		ElapsedS: &el,
	})
	recording := func(mr valuecheck.MetricResult) valuecheck.Candidate {
		for _, c := range mr.Candidates {
			if c.Source == valuecheck.SourceRecording {
				return c
			}
		}
		t.Fatalf("no recording candidate for %s", mr.Metric)
		return valuecheck.Candidate{}
	}
	elev, mt := recording(r.Elevation), recording(r.MovingTime)
	fileDist := walked * 0.5
	origin := model.OriginDeviceSession
	if _, err := db.ApplyActivityTotals(ctx, id, database.TotalsOptions{File: &database.FileTotals{
		DistanceM: new(fileDist), ElevationGainM: new(elev.Value), ElevationLossM: elev.LossValue,
		MovingTimeS: new(mt.Value), AvgSpeedMS: new(fileDist / mt.Value), MaxSpeedMS: new(3.0),
		Origins: model.TotalsOrigins{Distance: origin, Elevation: origin, MovingTime: origin},
	}}); err != nil {
		t.Fatalf("apply totals: %v", err)
	}
	var src, org string
	if err := pool.QueryRow(ctx, `
		SELECT coalesce(source, ''), coalesce(origin, '') FROM activity_value_decisions
		WHERE activity_id = $1 AND metric = 'distance'`, id).Scan(&src, &org); err != nil || src != "gps" || org != "auto" {
		t.Fatalf("distance decision %s/%s (%v), want auto/gps", org, src, err)
	}

	// Stale totals: the lift step's re-evaluation changes the distance.
	exec(`UPDATE activities SET distance_m = 1 WHERE id = $1`, id)
	exec(`DELETE FROM activity_derived_recompute_queue WHERE activity_id = $1`, id)

	if _, _, err := processActivity(ctx, db, liftEligibleActivity{ID: id}, userID, func(s string) string { return s }); err != nil {
		t.Fatalf("processActivity: %v", err)
	}
	var distance float64
	var bulk bool
	if err := pool.QueryRow(ctx, `SELECT distance_m FROM activities WHERE id = $1`, id).Scan(&distance); err != nil || distance <= 1 {
		t.Fatalf("distance after the lift step %v (%v), want the re-evaluated value", distance, err)
	}
	if err := pool.QueryRow(ctx, `SELECT bulk FROM activity_derived_recompute_queue WHERE activity_id = $1`, id).Scan(&bulk); err != nil || !bulk {
		t.Fatalf("queued derived recompute: bulk %v (%v), want bulk", bulk, err)
	}
}
