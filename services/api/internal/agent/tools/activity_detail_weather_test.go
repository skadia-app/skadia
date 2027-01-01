package tools

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func executeActivityDetailForWeather(t *testing.T, deps *Deps, userID, activityID string) map[string]any {
	t.Helper()
	got, err := executeGetActivityDetail(context.Background(), deps, userID, json.RawMessage(`{"activity_id":"`+activityID+`"}`))
	if err != nil {
		t.Fatalf("executeGetActivityDetail returned error: %v", err)
	}
	result := requireWeatherToolMap(t, got)
	activity, ok := result["activity"].(map[string]any)
	if !ok {
		t.Fatalf("result = %#v, want an activity map", result)
	}
	return activity
}

func TestGetActivityDetailReadsStoredWeather(t *testing.T) {
	pool := testdb.Open(t)
	deps := readerDeps(t, &database.DB{Pool: pool})
	userID := uuid.NewString()
	recordedAt := time.Date(2026, 5, 12, 8, 30, 0, 0, time.UTC)

	t.Run("without a weather reading", func(t *testing.T) {
		activityID := insertWeatherToolActivity(t, pool, userID, false)
		activity := executeActivityDetailForWeather(t, deps, userID, activityID)
		if activity["weather_temp_c"] != nil || activity["weather_condition"] != nil {
			t.Fatalf("weather = %#v/%#v, want nil/nil", activity["weather_temp_c"], activity["weather_condition"])
		}
	})

	t.Run("with a weather reading", func(t *testing.T) {
		activityID := insertWeatherToolActivity(t, pool, userID, false)
		insertWeatherToolReading(t, pool, activityID, recordedAt)
		activity := executeActivityDetailForWeather(t, deps, userID, activityID)
		if activity["weather_temp_c"] != 12.3 {
			t.Fatalf("weather_temp_c = %#v, want 12.3", activity["weather_temp_c"])
		}
		if activity["weather_condition"] != "klar" {
			t.Fatalf("weather_condition = %#v, want klar", activity["weather_condition"])
		}
	})

	t.Run("prefers the single reading over a summit reading", func(t *testing.T) {
		activityID := insertWeatherToolActivity(t, pool, userID, false)
		if _, err := pool.Exec(context.Background(), `
			INSERT INTO activity_weather (activity_id, reading_type, recorded_at, temp_c, condition)
			VALUES ($1, 'summit', $2, -4.5, 'Schneefall')
		`, activityID, recordedAt); err != nil {
			t.Fatalf("insert summit reading: %v", err)
		}
		insertWeatherToolReading(t, pool, activityID, recordedAt)
		activity := executeActivityDetailForWeather(t, deps, userID, activityID)
		if activity["weather_temp_c"] != 12.3 {
			t.Fatalf("weather_temp_c = %#v, want 12.3 from the single reading", activity["weather_temp_c"])
		}
	})

	t.Run("withholds a condition outside the known label set", func(t *testing.T) {
		activityID := insertWeatherToolActivity(t, pool, userID, false)
		insertWeatherToolReading(t, pool, activityID, recordedAt)
		if _, err := pool.Exec(context.Background(),
			`UPDATE activity_weather SET condition = 'free text from an imported archive' WHERE activity_id = $1`, activityID); err != nil {
			t.Fatalf("update condition: %v", err)
		}
		activity := executeActivityDetailForWeather(t, deps, userID, activityID)
		if activity["weather_temp_c"] != 12.3 {
			t.Fatalf("weather_temp_c = %#v, want 12.3", activity["weather_temp_c"])
		}
		if activity["weather_condition"] != nil {
			t.Fatalf("weather_condition = %#v, want nil for an unknown label", activity["weather_condition"])
		}
	})
}

func TestGetActivityDetailReportsKnownTimes(t *testing.T) {
	pool := testdb.Open(t)
	deps := readerDeps(t, &database.DB{Pool: pool})
	userID := uuid.NewString()
	activityID := insertWeatherToolActivity(t, pool, userID, false)
	for _, tc := range []struct {
		moving, timer         *int
		wantMoving, wantTimer any
	}{
		{nil, nil, nil, nil},
		{new(3600), new(4500), "1h00min", int32(4500)},
		{new(3600), new(0), "1h00min", int32(0)},
		{new(3600), new(45), "1h00min", int32(45)},
		{new(3600), new(119), "1h00min", int32(119)},
	} {
		if _, err := pool.Exec(t.Context(), `UPDATE activities SET elapsed_time_s=7200, moving_time_s=$2, timer_time_s=$3 WHERE id=$1`, activityID, tc.moving, tc.timer); err != nil {
			t.Fatal(err)
		}
		activity := executeActivityDetailForWeather(t, deps, userID, activityID)
		if activity["duration"] != "2h00min" || activity["moving_time"] != tc.wantMoving || activity["device_timer_s"] != tc.wantTimer || activity["duration_s"] != int32(7200) || (activity["moving_time_s"] == int32(3600)) != (tc.moving != nil) {
			t.Errorf("times = %v / %v / %v, want 2h00min / %v / %v", activity["duration"], activity["moving_time"], activity["device_timer_s"], tc.wantMoving, tc.wantTimer)
		}
	}
}
