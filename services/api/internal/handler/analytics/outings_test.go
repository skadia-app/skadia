package analytics

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

// Filters on what was done select the matching legs of a multisport activity,
// filters on the outing all of it, and the limits of distance and elevation look
// at what is left. See testdb.SeedOutings for the activities.
func TestFiltersSelectOutings(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	seed := testdb.SeedOutings(t, db.Pool)
	for name, set := range map[string]string{
		"ride":           "sub_type = 'gravel_cycling'",
		"triathlon swim": "is_indoor = true",
		"triathlon bike": "is_virtual = true",
		"triathlon run":  "avg_speed_ms = 4.5, avg_power_w = 250, intensity = 'intensiv'",
	} {
		if _, err := db.Pool.Exec(t.Context(), "UPDATE activities SET "+set+" WHERE id = $1", seed.Activities[name]); err != nil {
			t.Fatal(err)
		}
	}

	for _, tt := range []struct {
		query      string
		activities int64
		distanceKm float64
		movingS    int64
	}{
		{"", 7, 176, 33260},

		// Values of the outing, with its own times as long as all legs are selected.
		{"dist_min=50", 1, 52, 9000},
		{"dist_min=50&is_electric=false", 1, 52, 9000},
		{"dist_min=50&sport_type=cycling", 0, 0, 0},
		{"dist_min=40&sport_type=cycling", 1, 40, 5000},
		{"dist_min=10&sport_type=running", 3, 30, 7500},
		{"dist_max=12.5", 1, 12, 3900},
		{"elev_min=400", 2, 64, 14000},
		{"elev_max=50.5", 1, 12, 3900},

		// Conditions on units.
		{"sport_type=cycling", 4, 115, 14400},
		{"sport_type=multisport", 4, 109, 21260},
		{"sport_type=multisport:", 4, 109, 21260},
		{"sport_type=multisport,alpine_skiing", 5, 121, 26260},
		{"sport_type=cycling:gravel_cycling,multisport", 5, 139, 24860},
		{"sport_type=cycling:gravel_cycling,running", 4, 60, 11100},
		{"sport_type=cycling&sub_type=gravel_cycling", 1, 30, 3600},
		{"is_electric=false", 7, 156, 30860},
		{"is_electric=true", 1, 20, 2400},
		{"is_indoor=true", 1, 2, 1600},
		{"is_virtual=false", 7, 136, 28160},
		{"hr_min=140&is_electric=false", 2, 60, 9400},
		{"hr_max=130", 3, 30, 3800},
		{"power_min=200&power_max=300", 1, 10, 2200},
		{"pace_min=200&pace_max=240", 1, 10, 2200},
		{"intensity=intensiv,moderat", 1, 10, 2200},
		{"gear_id=" + seed.Bike, 2, 70, 8600},
		{"include_gear=" + seed.Bike, 2, 70, 8600},
		{"exclude_gear=" + seed.Bike, 6, 106, 24560},
		// Gear of the whole is that of the legs without gear of their own.
		{"include_gear=" + seed.Shoes, 2, 42, 9460},
		{"exclude_gear=" + seed.Shoes, 6, 134, 23700},

		// Conditions on the outing: the date is that of its beginning, the others
		// apply if any part meets them.
		{"from=2026-02-01", 6, 124, 24260},
		{"to=2026-02-01", 1, 52, 9000},
		{"weekday=6", 3, 89, 17400},
		{"season=winter", 2, 64, 14000},
		{"time_of_day=nacht", 1, 52, 9000},
		{"country=DE", 3, 94, 18460},
		{"include_tags=" + seed.Brick, 1, 52, 9000},
		{"include_tags=" + seed.Brick + "&is_race=true", 1, 52, 9000},
		{"include_tags=" + seed.Brick + "&sport_type=cycling", 1, 40, 5000},
		{"exclude_tags=" + seed.Brick, 6, 124, 24260},
		{"is_race=true&sport_type=swimming", 1, 2, 1600},
		{"is_race=false", 6, 124, 24260},
		{"is_commute=true", 1, 30, 3600},
		{"is_commute=false", 6, 146, 29660},
	} {
		t.Run(tt.query, func(t *testing.T) {
			filter := ParseFilters(httptest.NewRequest(http.MethodGet, "/analytics?"+tt.query, nil))
			stats, err := db.GetLifetimeStats(t.Context(), seed.UserID, filter.Outings())
			if err != nil {
				t.Fatal(err)
			}
			if stats.TotalActivities != tt.activities || stats.TotalDistanceM != tt.distanceKm*1000 || stats.TotalMovingTimeS != tt.movingS {
				t.Errorf("%d activities, %v km, %d s; want %d, %v km, %d s", stats.TotalActivities, stats.TotalDistanceM/1000, stats.TotalMovingTimeS,
					tt.activities, tt.distanceKm, tt.movingS)
			}
		})
	}
}

// A leg that names a multisport activity of another account is no part of it.
func TestFiltersKeepAccountsApart(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	seed := testdb.SeedOutings(t, db.Pool)
	for query, want := range map[string]float64{"sport_type=multisport": 52000, "include_gear=" + seed.Shoes: 0} {
		filter := ParseFilters(httptest.NewRequest(http.MethodGet, "/analytics?"+query, nil))
		stats, err := db.GetLifetimeStats(t.Context(), seed.OtherID, filter.Outings())
		if err != nil || stats.TotalDistanceM != want {
			t.Errorf("%s: %+v, err = %v; want %v m", query, stats, err, want)
		}
	}
}

// The total of a period is that of its outings: a duathlon counts once, and the
// time of a triathlon includes the transitions, which no sport has.
func TestTrainingVolumeTotals(t *testing.T) {
	h := &Handler{DB: &database.DB{Pool: testdb.Open(t)}}
	seed := testdb.SeedOutings(t, h.DB.Pool)
	for query, want := range map[string][]TrainingVolumePeriod{
		"metric=moving_time_s&granularity=month&to=2026-02-01": {
			{Period: "2026-01-01", Total: 9000, BySport: map[string]float64{"swimming": 1600, "cycling": 5000, "running": 2200}},
		},
		"metric=count&granularity=month&from=2026-03-15&to=2026-04-01": {
			{Period: "2026-03-01", Total: 1, BySport: map[string]float64{"cycling": 1, "running": 1}},
		},
		"metric=moving_time_s&granularity=year&sport_type=transition": {
			{Period: "2026-01-01", Total: 260, BySport: map[string]float64{"transition": 260}},
		},
		"metric=distance_m&granularity=year&sport_type=swimming": {
			{Period: "2026-01-01", Total: 4000, BySport: map[string]float64{"swimming": 4000}},
		},
	} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/analytics/training-volume?"+query, nil)
		rec := httptest.NewRecorder()
		h.GetTrainingVolume(rec, req.WithContext(context.WithValue(t.Context(), middleware.UserIDKey, seed.UserID)))
		var got TrainingVolumeResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s, err = %v", query, rec.Code, rec.Body.String(), err)
		}
		if !reflect.DeepEqual(got.Periods, want) {
			t.Errorf("%s:\n got %+v\nwant %+v", query, got.Periods, want)
		}
	}
}
