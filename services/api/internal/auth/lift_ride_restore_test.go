package auth

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/dataimport"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// A ride with two stops consists of three lifts. An export leaves out the ride
// itself, so one of the lifts stands for it after the restore. Once the ride is
// found again, all three belong to it, and it still counts once.
func TestRideOfRestoredLiftsCountsOnce(t *testing.T) {
	const osmID, line = int64(9_000_000_005_301), "LINESTRING(6 31.5, 6.004 31.5)"
	pool := openGearExportDB(t)
	source, target := createUserForGearTest(t, pool), createUserForGearTest(t, pool)
	program, accounts := strict.Open(t)
	db := &database.DB{Pool: program, Accounts: accounts}
	ctx := dbaccount.As(t.Context(), target)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	activity := insertActivityForGear(t, pool, source)
	exec(`UPDATE activities SET sport_type = 'alpine_skiing', has_gps = true, started_at = date_trunc('second', started_at) WHERE id = $1`, activity)
	var start time.Time
	if err := pool.QueryRow(ctx, `SELECT started_at FROM activities WHERE id = $1`, activity).Scan(&start); err != nil {
		t.Fatal(err)
	}
	points := make([]model.StreamPoint, 3)
	for i := range points {
		points[i] = model.StreamPoint{
			Time: start.Add(time.Duration(i) * 30 * time.Second),
			Lat:  new(31.5), Lng: new(6 + float64(i)*0.002), AltitudeM: new(1000 + float64(i)*25),
		}
	}
	segment, version, effort := uuid.NewString(), uuid.NewString(), uuid.NewString()
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM segments WHERE id = $1`, segment)
		_, _ = pool.Exec(context.Background(), `DELETE FROM osm_lifts WHERE osm_id = $1`, osmID)
	})
	exec(`INSERT INTO osm_lifts (osm_id, name, geom) VALUES ($1, 'synthetic lift', ST_GeomFromText($2, 4326))`, osmID, line)
	exec(`INSERT INTO segments (id, name, segment_type, osm_lift_id, distance_m, sport_group, visibility, created_by)
		VALUES ($1, 'synthetic lift', 'lift', $2, 380, 'generic', 'public', $3)`, segment, osmID, source)
	exec(`INSERT INTO segment_versions (id, segment_id, version_number, track, valid_from, created_by)
		VALUES ($1, $2, 1, ST_GeomFromText($3, 4326), CURRENT_DATE, $4)`, version, segment, line, source)
	exec(`INSERT INTO segment_efforts (id, activity_id, segment_id, segment_version_id, user_id, started_at, elapsed_time_s,
			distance_m, elevation_gain_m, sport_type, sub_type, in_leaderboard, is_lift_segment_match)
		VALUES ($1, $2, $3, $4, $5, $6, 60, 380, 50, 'alpine_skiing', 'generic', false, true)`, effort, activity, segment, version, source, start)
	for _, part := range [][2]int{{0, 10}, {11, 50}, {51, 60}} {
		exec(`INSERT INTO activity_lift_candidates (activity_id, started_at, ended_at, duration_s, ascent_m, descent_m, distance_m,
				confidence, confirmed, source, segment_effort_id)
			VALUES ($1, $2, $3, $4, 15, 0, 120, 'high', true, 'osm', $5)`, activity,
			start.Add(time.Duration(part[0])*time.Second), start.Add(time.Duration(part[1])*time.Second), part[1]-part[0], effort)
	}
	counted := func(step string) {
		t.Helper()
		if err := db.RecomputeLiftStats(ctx, target, activity); err != nil {
			t.Fatal(err)
		}
		var count int
		var ascent float64
		if err := pool.QueryRow(ctx, `SELECT lift_count, lift_ascent_m FROM activities WHERE id = $1`, activity).Scan(&count, &ascent); err != nil {
			t.Fatal(err)
		}
		if count != 1 || ascent > 50 {
			t.Errorf("%s: %d rides with %.0f m count, want one with at most 50 m", step, count, ascent)
		}
	}

	src, err := dataimport.NewZipSource(runExportForUser(t, pool, source))
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	engine := &dataimport.Engine{Accounts: accounts, DB: program, ShadowFS: newRoundtripShadowFS()}
	if result, err := engine.RunImport(ctx, dataimport.ImportInput{Source: src, TargetUserID: target}); err != nil || len(result.Errors) != 0 {
		t.Fatalf("restore: %+v, %v", result, err)
	}
	var lift string
	if err := pool.QueryRow(ctx, `
		SELECT a.id, c.id FROM activities a JOIN activity_lift_candidates c ON c.activity_id = a.id
		WHERE a.user_id = $1 AND c.duration_s = 39 AND c.source = 'osm' AND c.segment_effort_id IS NULL`, target).Scan(&activity, &lift); err != nil {
		t.Fatalf("restored lift without its ride: %v", err)
	}
	// The recording comes from the original file, which this archive lacks.
	if err := db.InsertStreams(ctx, activity, points); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsureActivityTrack(ctx, activity); err != nil {
		t.Fatal(err)
	}
	counted("restored")

	if _, lost, err := db.RestoreLiftCandidate(ctx, target, lift); err != nil || !lost {
		t.Fatalf("lift without its ride: %t, %v", lost, err)
	}
	if err := enrichment.RunStreamEnrichment(ctx, db, target, activity, enrichment.StreamEnrichmentSettings{
		EnableLiftDetection: true, RequireLifts: true, OnlyLift: lift, FailOnModuleError: true,
	}); err != nil {
		t.Fatal(err)
	}
	counted("found again")
	var lifts, rides int
	if err := pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE confirmed AND source = 'osm'), count(DISTINCT segment_effort_id)
		FROM activity_lift_candidates WHERE activity_id = $1 AND segment_effort_id IS NOT NULL`, activity).Scan(&lifts, &rides); err != nil || lifts != 3 || rides != 1 {
		t.Errorf("%d confirmed lifts of %d rides, %v; want 3 of one", lifts, rides, err)
	}
}
