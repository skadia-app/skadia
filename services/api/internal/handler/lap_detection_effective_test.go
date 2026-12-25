package handler

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// lapLoopStream builds a synthetic circular track sampled once per second:
// total seconds [0, totalS), one revolution every lapS seconds plus a 15 s spur phase.
func lapLoopStream(start time.Time, fromS, toS, lapS int) []model.StreamPoint {
	const (
		lat0, lng0 = 10.0, 20.0
		radiusM    = 200.0
	)
	pts := make([]model.StreamPoint, 0, toS-fromS)
	for s := fromS; s < toS; s++ {
		// Each revolution ends with a short spur away from the circle and
		// back, so the start cell is entered twice per lap and is the unique
		// most-visited grid cell (a plain circle ties between cells).
		phase := s % (lapS + 15)
		ang, spurM := 0.0, 0.0
		if phase < lapS {
			ang = 2 * math.Pi * float64(phase) / float64(lapS)
		} else if phase >= lapS+5 && phase < lapS+10 {
			spurM = 40
		}
		lat := lat0 + radiusM*math.Sin(ang)/111_000
		lng := lng0 + (radiusM*math.Cos(ang)+spurM)/(111_000*math.Cos(lat0*math.Pi/180))
		pts = append(pts, model.StreamPoint{
			Time: start.Add(time.Duration(s) * time.Second),
			Lat:  &lat, Lng: &lng,
		})
	}
	return pts
}

func TestDetectAndStoreLaps(t *testing.T) {
	pool := fusionTestPool(t)
	db := &database.DB{Pool: pool}
	ctx := context.Background()
	start := time.Date(2026, 1, 1, 8, 0, 0, 0, time.UTC)
	const lapS = 200

	newActivity := func(t *testing.T, userID string, derived bool) string {
		t.Helper()
		// Window [start+1000s, start+2000s]: five revolutions; rows exist
		// from -600 s to +2600 s.
		winStart, winEnd := start.Add(1000*time.Second), start.Add(2000*time.Second)
		var id string
		if err := pool.QueryRow(ctx, `
			INSERT INTO activities (user_id, sport_type, started_at, ended_at, distance_m, has_gps)
			VALUES ($1, 'running', $2, $3, 6280, true) RETURNING id`, userID, winStart, winEnd).Scan(&id); err != nil {
			t.Fatalf("insert activity: %v", err)
		}
		if err := db.InsertStreams(ctx, id, lapLoopStream(start, 400, 3600, lapS)); err != nil {
			t.Fatalf("insert streams: %v", err)
		}
		if derived {
			if _, err := pool.Exec(ctx, `UPDATE activities SET distance_source = 'computed' WHERE id = $1`, id); err != nil {
				t.Fatalf("mirror: %v", err)
			}
			if _, err := pool.Exec(ctx, `
				INSERT INTO activity_value_decisions (activity_id, user_id, metric, source, origin, applied_value, algorithm_version)
				VALUES ($1, $2, 'distance', 'gps', 'auto', 6280, 1)`, id, userID); err != nil {
				t.Fatalf("decision: %v", err)
			}
		}
		return id
	}

	t.Run("derived activity detects inside the window only", func(t *testing.T) {
		userID := insertTestUser(t, pool)
		id := newActivity(t, userID, true)
		_, meta, err := db.GetEffectiveGPSStream(ctx, id)
		if err != nil || meta.Sources.DistanceSource != "gps" {
			t.Fatalf("effective load: sources %+v err %v", meta.Sources, err)
		}
		if err := DetectAndStoreLaps(ctx, db, id, userID); err != nil {
			t.Fatalf("DetectAndStoreLaps: %v", err)
		}
		laps, err := db.GetDetectedLaps(ctx, id)
		if err != nil || len(laps) == 0 {
			t.Fatalf("laps %d err %v", len(laps), err)
		}
		winStart, winEnd := start.Add(1000*time.Second), start.Add(2000*time.Second)
		for _, l := range laps {
			if l.StartTime.Before(winStart) || l.EndTime.After(winEnd) {
				t.Errorf("lap %d [%v, %v] outside window", l.LapNumber, l.StartTime, l.EndTime)
			}
		}
		// A second run replaces, never duplicates.
		if err := DetectAndStoreLaps(ctx, db, id, userID); err != nil {
			t.Fatal(err)
		}
		again, _ := db.GetDetectedLaps(ctx, id)
		if len(again) != len(laps) {
			t.Errorf("rerun: %d laps, want %d", len(again), len(laps))
		}
	})

	t.Run("file activity equals DetectLaps on the raw GPS rows of the window", func(t *testing.T) {
		userID := insertTestUser(t, pool)
		id := newActivity(t, userID, false)
		all, err := db.GetActivityGPSStream(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		winStart, winEnd := start.Add(1000*time.Second), start.Add(2000*time.Second)
		var raw []database.GPSStreamPoint
		for _, p := range all {
			if !p.Time.Before(winStart) && !p.Time.After(winEnd) {
				raw = append(raw, p)
			}
		}
		if len(raw) == len(all) {
			t.Fatal("fixture: no GPS row outside the window")
		}
		want := DetectLaps(id, raw)
		if len(want) == 0 {
			t.Fatal("fixture produces no laps")
		}
		if err := DetectAndStoreLaps(ctx, db, id, userID); err != nil {
			t.Fatal(err)
		}
		got, err := db.GetDetectedLaps(ctx, id)
		if err != nil || len(got) != len(want) {
			t.Fatalf("got %d laps (err %v), want %d", len(got), err, len(want))
		}
		for i := range want {
			if !got[i].StartTime.Equal(want[i].StartTime) || !got[i].EndTime.Equal(want[i].EndTime) {
				t.Errorf("lap %d: got [%v,%v] want [%v,%v]", i+1, got[i].StartTime, got[i].EndTime, want[i].StartTime, want[i].EndTime)
			}
		}
	})

	t.Run("disabled detection writes and deletes nothing", func(t *testing.T) {
		userID := insertTestUser(t, pool)
		id := newActivity(t, userID, false)
		if _, err := pool.Exec(ctx, `INSERT INTO user_enrichment_settings (user_id, enable_lap_detection) VALUES ($1, false)
			ON CONFLICT (user_id) DO UPDATE SET enable_lap_detection = false`, userID); err != nil {
			t.Fatalf("settings: %v", err)
		}
		if err := DetectAndStoreLaps(ctx, db, id, userID); err != nil {
			t.Fatal(err)
		}
		if laps, _ := db.GetDetectedLaps(ctx, id); len(laps) != 0 {
			t.Errorf("%d laps written while disabled", len(laps))
		}
		stale := []model.DetectedLap{{LapNumber: 1, StartTime: start, EndTime: start.Add(time.Minute), ElapsedTimeS: 60}}
		if err := db.InsertDetectedLaps(ctx, id, stale); err != nil {
			t.Fatal(err)
		}
		if err := DetectAndStoreLaps(ctx, db, id, userID); err != nil {
			t.Fatal(err)
		}
		if laps, _ := db.GetDetectedLaps(ctx, id); len(laps) != 1 {
			t.Errorf("%d laps after disabled run, want the 1 existing row kept", len(laps))
		}
	})
}
