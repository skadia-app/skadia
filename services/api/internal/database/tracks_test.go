package database

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestRebuildHeatmapData_MissingActivityNoOp(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}

	if err := db.RebuildHeatmapData(context.Background(), uuid.NewString()); err != nil {
		t.Fatalf("RebuildHeatmapData for missing activity returned error: %v", err)
	}
}

func TestRebuildHeatmapData_ExcludedAndConcurrentNoDuplicates(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	db := &DB{Pool: pool}

	userID := uuid.NewString()
	actID := uuid.NewString()
	if _, err := pool.Exec(ctx,
		`INSERT INTO users (id, username, email, email_verified, registration_source)
		 VALUES ($1, $2, $3, true, 'test')`,
		userID, "hm-test-"+userID[:8], "hm-test-"+userID[:8]+"@example.com",
	); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
	})

	if _, err := pool.Exec(ctx,
		`INSERT INTO activities (id, user_id, sport_type, title, started_at, has_gps, exclude_from_heatmap, is_group_secondary)
		 VALUES ($1, $2, 'running', 'HM Test', $3, true, false, false)`,
		actID, userID, time.Now().UTC(),
	); err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	if _, err := pool.Exec(ctx,
		`INSERT INTO activity_tracks (activity_id, track_full, track_simplified, bbox, point_count)
		 VALUES ($1,
		   ST_SetSRID(ST_MakeLine(ARRAY[ST_MakePoint(11.0, 47.0), ST_MakePoint(11.001, 47.001)]), 4326),
		   ST_SetSRID(ST_MakeLine(ARRAY[ST_MakePoint(11.0, 47.0), ST_MakePoint(11.001, 47.001)]), 4326),
		   ST_Envelope(ST_SetSRID(ST_MakeLine(ARRAY[ST_MakePoint(11.0, 47.0), ST_MakePoint(11.001, 47.001)]), 4326)),
		   2)`,
		actID,
	); err != nil {
		t.Fatalf("insert track: %v", err)
	}

	// Concurrent RebuildHeatmapData calls must serialize on FOR NO KEY UPDATE
	// and never duplicate heatmap_lines rows.
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- db.RebuildHeatmapData(ctx, actID)
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent RebuildHeatmapData failed: %v", err)
		}
	}

	var lineCount int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM heatmap_lines WHERE activity_id = $1`, actID).Scan(&lineCount); err != nil {
		t.Fatalf("count heatmap_lines: %v", err)
	}
	if lineCount != 1 {
		t.Fatalf("heatmap_lines count after concurrent rebuilds = %d, want 1", lineCount)
	}

	// Marking the activity excluded and rebuilding must clear existing heatmap rows.
	if _, err := pool.Exec(ctx, `UPDATE activities SET exclude_from_heatmap = true WHERE id = $1`, actID); err != nil {
		t.Fatalf("set exclude_from_heatmap: %v", err)
	}
	if err := db.RebuildHeatmapData(ctx, actID); err != nil {
		t.Fatalf("RebuildHeatmapData (excluded): %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM heatmap_lines WHERE activity_id = $1`, actID).Scan(&lineCount); err != nil {
		t.Fatalf("count heatmap_lines after exclude: %v", err)
	}
	if lineCount != 0 {
		t.Fatalf("heatmap_lines count after exclude = %d, want 0", lineCount)
	}
}

func TestInsertWeatherReadings_MissingActivityNoOp(t *testing.T) {
	pool := testdb.Open(t)
	db := &DB{Pool: pool}

	lat, lng, tempC := 47.0, 11.0, 15.0
	cond := "sonnig"
	readings := []model.WeatherReading{{
		ReadingType: "start",
		RecordedAt:  time.Now().UTC(),
		Lat:         &lat,
		Lng:         &lng,
		TempC:       &tempC,
		Condition:   &cond,
	}}
	if err := db.InsertWeatherReadings(context.Background(), uuid.NewString(), readings); err != nil {
		t.Fatalf("InsertWeatherReadings for missing activity returned error: %v", err)
	}
}
