package analytics

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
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
			filter := mustParseFilters(t, httptest.NewRequest(http.MethodGet, "/analytics?"+tt.query, nil))
			stats, err := db.GetLifetimeStats(t.Context(), seed.UserID, filter.outings())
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
		filter := mustParseFilters(t, httptest.NewRequest(http.MethodGet, "/analytics?"+query, nil))
		stats, err := db.GetLifetimeStats(t.Context(), seed.OtherID, filter.outings())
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

func TestStatisticsRejectInvalidDates(t *testing.T) {
	h := &Handler{}
	for _, read := range []http.HandlerFunc{h.GetTrainingVolume, h.GetZoneDistribution, h.GetYearProgression, h.GetLifetimeStats, h.GetEddington, h.GetDistributions} {
		for _, query := range []string{
			"from=&from=2026-02-31", "to=2026-01-01&to=2026-01-02", "from=2026-01-01&from=2026-01-01",
			"to=2026-03-01%ZZ", "from=2026-01-01;to=2026-03-01", "from=2026-02-31", "to=0000-01-01", "from=2026-04-03&to=2026-04-02",
		} {
			r := httptest.NewRequest(http.MethodGet, "/analytics?"+query, nil)
			w := httptest.NewRecorder()
			read(w, r.WithContext(context.WithValue(t.Context(), middleware.UserIDKey, "test")))
			if w.Code != http.StatusBadRequest {
				t.Errorf("%s: %d", query, w.Code)
			}
		}
	}
}

func TestOutingCalendarAcrossReaders(t *testing.T) {
	ctx := t.Context()
	db := &database.DB{Pool: testdb.Open(t)}
	seed := testdb.SeedOutings(t, db.Pool)
	// The run has its own zone and starts the next day. Only the whole's
	// zone is relevant to the filter, totals, sport series and zone series.
	update := func(name, zone, at string) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, "UPDATE activities SET timezone=$1,started_at=$2::timestamptz WHERE id=$3", zone, at, seed.Activities[name]); err != nil {
			t.Fatal(err)
		}
	}
	update("triathlon", "UTC+05:45", "2025-12-31T23:15:00Z")
	update("triathlon run", "-14:00", "2026-01-02T18:00:00Z")
	update("skiing", "Unknown/Zone", "2025-12-31T23:15:00Z")
	update("ride", "+15:00", "2025-12-31T23:15:00Z")
	update("merged", "Missing/Other", "2025-12-31T23:15:00Z")
	filter := func(q string) database.OutingFilter {
		f := mustParseFilters(t, httptest.NewRequest(http.MethodGet, "/analytics?"+q, nil))
		return f.outings()
	}
	f := filter("from=+2026-01-01+&to=2026-01-01&weekday=4&season=winter&sport_type=running")
	for gran, key := range map[string]string{"day": "2026-01-01", "week": "2025-12-29", "month": "2026-01-01", "year": "2026-01-01"} {
		v, err := db.GetTrainingVolume(ctx, seed.UserID, gran, "count", f)
		if err != nil || len(v) != 1 || v[0].Period.Format(time.DateOnly) != key || v[0].Total != 1 || v[0].BySport["running"] != 1 {
			t.Errorf("%s volume: %+v %v", gran, v, err)
		}
		z, err := db.GetZoneDistribution(ctx, seed.UserID, "hr", gran, f)
		if err != nil || len(z) != 1 || z[0].Period.Format(time.DateOnly) != key || z[0].TotalSeconds != 500 {
			t.Errorf("%s zones: %+v %v", gran, z, err)
		}
	}
	for _, kind := range []string{"country", "sport", "gear", "distance_bucket"} {
		rows, err := db.GetDistribution(ctx, seed.UserID, kind, "count", f)
		if err != nil || len(rows) != 1 || rows[0].Count != 1 {
			t.Errorf("%s: %+v %v", kind, rows, err)
		}
	}
	snap, err := db.GetLifetimeStatsWithStreak(ctx, seed.UserID, f)
	if err != nil || snap.Stats.TotalActivities != 1 || snap.Stats.ActiveDays != 1 || snap.Stats.Countries != 1 {
		t.Fatalf("lifetime: %+v %v", snap, err)
	}
	days, err := db.GetEddingtonData(ctx, seed.UserID, "km", f)
	if err != nil || len(days) != 1 || days[0] != 10 {
		t.Errorf("Eddington: %+v %v", days, err)
	}
	rows, err := db.GetYearProgression(ctx, seed.UserID, "count", filter("to=2025-12-31"))
	if err != nil || len(rows) != 1 || rows[0].Year != 2025 || rows[0].Month != 12 || rows[0].Value != 3 {
		t.Errorf("progression: %+v %v", rows, err)
	}
	overview, err := db.GetYearlyOverview(ctx, seed.UserID)
	if err != nil || len(overview) == 0 || overview[len(overview)-1].Activities != 3 {
		t.Errorf("overview: %+v %v", overview, err)
	}
	// Short IANA names can also be fixed abbreviations in the database.
	for _, tc := range []struct{ zone, at, date string }{
		{"CET", "2026-06-30T22:30:00Z", "2026-07-01"},
		{"CET", "2026-01-31T22:30:00Z", "2026-01-31"},
		{"MET", "2026-06-30T22:30:00Z", "2026-07-01"},
		{"WET", "2026-06-30T23:30:00Z", "2026-07-01"},
		{"EET", "2026-06-30T21:30:00Z", "2026-07-01"},
		{"+01:00", "2026-06-30T22:30:00Z", "2026-06-30"},
		{"Europe/Berlin", "2026-03-29T21:59:59.999999Z", "2026-03-29"}, {"Europe/Berlin", "2026-03-29T22:00:00Z", "2026-03-30"},
		{"Europe/Berlin", "2026-10-25T00:30:00Z", "2026-10-25"}, {"Europe/Berlin", "2026-10-25T01:30:00Z", "2026-10-25"},
	} {
		update("skiing", tc.zone, tc.at)
		v, err := db.GetTrainingVolume(ctx, seed.UserID, "day", "count", filter("sport_type=alpine_skiing&from="+tc.date+"&to="+tc.date))
		if err != nil || len(v) != 1 || v[0].Period.Format(time.DateOnly) != tc.date {
			t.Errorf("%s %s: %+v %v", tc.zone, tc.at, v, err)
		}
	}
}

func TestRollingLocalDayFilters(t *testing.T) {
	pool, accounts := strict.Open(t)
	h := Handler{DB: &database.DB{Pool: pool, Accounts: accounts}}
	seed := testdb.SeedOutings(t, testdb.Open(t))
	// Sunday in March at the start, Saturday in February in UTC.
	_, err := testdb.Open(t).Exec(t.Context(), `UPDATE activities SET started_at='2026-02-28T23:15:00Z',timezone='UTC+05:45' WHERE id=$1`, seed.Activities["ride"])
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/analytics/year-progression-rolling?from=2026-03-01&to=2026-03-02&period_days=1&weekday=0&season=fruehling", nil)
	ctx := dbaccount.As(context.WithValue(req.Context(), middleware.UserIDKey, seed.UserID), seed.UserID)
	rr := httptest.NewRecorder()
	h.GetYearProgressionRolling(rr, req.WithContext(ctx))
	var result YearProgressionRollingResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &result); err != nil || len(result.Years) != 1 {
		t.Fatalf("rolling: %s (%v)", rr.Body, err)
	}
	if points := result.Years[0].Points; len(points) != 2 || points[0].Value != 0 || points[1].Value != 30000 {
		t.Errorf("rolling points: %+v", points)
	}
}

func TestRollingAccountDates(t *testing.T) {
	pool, accounts := strict.Open(t)
	h := Handler{DB: &database.DB{Pool: pool, Accounts: accounts}}
	admin := testdb.Open(t)
	seed := testdb.SeedOutings(t, admin)
	// Choose a zone whose calendar day differs from UTC at test time.
	zone, offset := "Etc/GMT+12", -12
	if time.Now().UTC().Hour() >= 12 {
		zone, offset = "Pacific/Kiritimati", 14
	}
	if _, err := admin.Exec(t.Context(), "UPDATE users SET timezone=$1 WHERE id=$2", zone, seed.UserID); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/analytics/year-progression-rolling", nil)
	ctx := dbaccount.As(context.WithValue(req.Context(), middleware.UserIDKey, seed.UserID), seed.UserID)
	from, end, dimensions, ok := h.rollingDates(httptest.NewRecorder(), req.WithContext(ctx), seed.UserID)
	today := database.CalendarDay(time.Now().UTC().Add(time.Duration(offset) * time.Hour))
	if !ok || !end.Equal(today) || !from.Equal(time.Date(today.Year()-5, 1, 1, 0, 0, 0, 0, time.UTC)) || dimensions.From != "" {
		t.Errorf("span %v to %v, filter %q, want account day %v", from, end, dimensions.From, today)
	}
}
