//go:build integration

package enrichment

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

type zeroCoordinateWeather struct {
	calls    int
	requests []WeatherRequest
}

func (w *zeroCoordinateWeather) FetchReadings(_ context.Context, reqs []WeatherRequest) ([]model.WeatherReading, error) {
	w.calls++
	w.requests = append(w.requests, reqs...)
	if len(reqs) == 0 {
		return nil, nil
	}
	return []model.WeatherReading{{ReadingType: "single", RecordedAt: reqs[0].At}}, nil
}

type zeroCoordinateGeocoder struct {
	positions [][2]float64
}

func (g *zeroCoordinateGeocoder) Reverse(_ context.Context, _ *database.DB, _ string, spot Spot) (*GeoResult, error) {
	g.positions = append(g.positions, [2]float64{spot.Lat, spot.Lng})
	return &GeoResult{City: "Testville", Country: "Testland"}, nil
}

func zeroCoordinateStage1TestDB(t *testing.T, startedAt time.Time) (*database.DB, string, string) {
	t.Helper()
	pool := testdb.Open(t)
	ctx := context.Background()
	userID, activityID := uuid.NewString(), uuid.NewString()
	if _, err := pool.Exec(ctx, `
		INSERT INTO users (id, username, email, email_verified, registration_source)
		VALUES ($1, $2, $3, true, 'test')`, userID,
		"position_test_"+userID[:8], "position_test_"+userID[:8]+"@example.com"); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() {
		for _, query := range []string{
			"DELETE FROM activity_weather WHERE activity_id IN (SELECT id FROM activities WHERE user_id = $1)",
			"DELETE FROM activity_tags WHERE activity_id IN (SELECT id FROM activities WHERE user_id = $1)",
			"DELETE FROM activities WHERE user_id = $1",
			// Deleting the owner cascades to its tags without violating system-tag protection.
			"DELETE FROM users WHERE id = $1",
		} {
			if _, err := pool.Exec(context.Background(), query, userID); err != nil {
				t.Errorf("clean up fixture: %v", err)
			}
		}
	})
	if _, err := pool.Exec(ctx, `
		INSERT INTO activities (id, user_id, sport_type, started_at, ended_at, file_hash, has_gps)
		VALUES ($1, $2, 'cycling', $3, $4, $5, true)`,
		activityID, userID, startedAt, startedAt.Add(30*time.Minute), uuid.NewString()); err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	return &database.DB{Pool: pool}, userID, activityID
}

// A single zero coordinate is valid at either endpoint. Weather and timezone
// use the start position; a valid end must not hide a skipped start lookup.
func TestRunStage1_ZeroCoordinatePositions(t *testing.T) {
	tests := []struct {
		name          string
		start, end    [2]float64
		virtual       bool
		wantPositions [][2]float64
		wantStart     bool
	}{
		{name: "equator endpoints", start: [2]float64{0, 36}, end: [2]float64{0, 37}, wantPositions: [][2]float64{{0, 36}, {0, 37}}, wantStart: true},
		{name: "prime meridian endpoints", start: [2]float64{51.5, 0}, end: [2]float64{51.75, 0}, wantPositions: [][2]float64{{51.5, 0}, {51.75, 0}}, wantStart: true},
		{name: "axis start and regular end", start: [2]float64{0, 36}, end: [2]float64{1, 37}, wantPositions: [][2]float64{{0, 36}, {1, 37}}, wantStart: true},
		{name: "missing start", end: [2]float64{0, 37}, wantPositions: [][2]float64{{0, 37}}},
		{name: "missing end", start: [2]float64{0, 36}, wantPositions: [][2]float64{{0, 36}}, wantStart: true},
		{name: "both missing"},
		{name: "virtual", start: [2]float64{0, 36}, end: [2]float64{51.5, 0}, virtual: true},
		{name: "regular", start: [2]float64{48.1, 11.5}, end: [2]float64{48.2, 11.6}, wantPositions: [][2]float64{{48.1, 11.5}, {48.2, 11.6}}, wantStart: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			startedAt := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
			db, userID, activityID := zeroCoordinateStage1TestDB(t, startedAt)
			weather, geocoder := &zeroCoordinateWeather{}, &zeroCoordinateGeocoder{}
			data := &model.ActivityData{
				SportType: "cycling", StartedAt: startedAt, EndedAt: startedAt.Add(30 * time.Minute),
				ElapsedTimeS: 1800, HasGPS: true, IsVirtual: tt.virtual,
				StartLat: tt.start[0], StartLng: tt.start[1], EndLat: tt.end[0], EndLng: tt.end[1],
			}

			RunStage1(context.Background(), db, userID, activityID, data, false, true, TrackSources{}, true, &Stage1Deps{Weather: weather, Geocoder: geocoder})

			if !slices.Equal(geocoder.positions, tt.wantPositions) {
				t.Errorf("geocoded positions = %v, want %v", geocoder.positions, tt.wantPositions)
			}
			wantWeatherCalls := 0
			if tt.wantStart {
				wantWeatherCalls = 1
			}
			if weather.calls != wantWeatherCalls {
				t.Errorf("weatherFetcher calls = %d, want %d", weather.calls, wantWeatherCalls)
			}
			if tt.wantStart {
				if len(weather.requests) != 1 {
					t.Errorf("weather requests = %d, want 1", len(weather.requests))
				} else if req := weather.requests[0]; req.Lat != tt.start[0] || req.Lng != tt.start[1] || !req.At.Equal(startedAt.Add(15*time.Minute)) {
					t.Errorf("weather request position/time = (%v, %v) %v, want %v %v", req.Lat, req.Lng, req.At, tt.start, startedAt.Add(15*time.Minute))
				}
			}
			var timezone string
			if err := db.Pool.QueryRow(context.Background(), `SELECT COALESCE(timezone, '') FROM activities WHERE id = $1`, activityID).Scan(&timezone); err != nil {
				t.Fatalf("read timezone: %v", err)
			}
			if (timezone != "") != tt.wantStart {
				t.Errorf("timezone = %q, want position-derived timezone present: %v", timezone, tt.wantStart)
			}
		})
	}
}
