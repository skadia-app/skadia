package database

import (
	"context"
	"maps"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// The training load of a multisport activity is that of its legs, each on its
// own day. The load the triathlons have themselves does not count as well.
func TestTrainingLoadCountsLegs(t *testing.T) {
	ctx := t.Context()
	db := &DB{Pool: testdb.Open(t)}
	seed := testdb.SeedOutings(t, db.Pool)
	from, to := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	if _, err := db.Pool.Exec(ctx, `UPDATE activities SET computed_tss = tss WHERE user_id = ANY($1::uuid[])`,
		[]string{seed.UserID, seed.OtherID}); err != nil {
		t.Fatal(err)
	}
	for account, want := range map[string]map[string]map[string]float64{
		seed.UserID: {
			"2026-01-31": {"swimming": 30},
			"2026-02-01": {"cycling": 80, "running": 45},
			"2026-02-14": {"other": 40},
			"2026-03-10": {"cycling": 60},
			"2026-03-20": {"running": 45, "cycling": 30},
			"2026-04-12": {"swimming": 30, "running": 45},
			"2026-04-20": {"other": 35},
			"2026-05-02": {"cycling": 50},
		},
		seed.OtherID: {
			"2026-03-10": {"swimming": 30, "cycling": 80, "running": 45},
			"2026-03-11": {"cycling": 10},
		},
	} {
		got, err := db.GetDailyTSSBySport(ctx, account, from, to)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("load per day:\n got %v\nwant %v", got, want)
		}
	}

	t.Cleanup(func() {
		if _, err := db.Pool.Exec(context.Background(), `DELETE FROM health_readiness_scores WHERE user_id = $1`, seed.UserID); err != nil {
			t.Error(err)
		}
	})
	if _, err := db.Pool.Exec(ctx, `INSERT INTO health_readiness_scores (user_id, calendar_date, hrv_weekly_avg_ms)
		SELECT $1, unnest($2::date[]), 50`, seed.UserID, []string{"2026-02-01", "2026-02-02", "2026-03-11", "2026-04-13", "2026-04-21"}); err != nil {
		t.Fatal(err)
	}
	got, err := db.GetHRVCorrelation(ctx, seed.UserID, from, &to)
	if err != nil {
		t.Fatal(err)
	}
	want := []HRVCorrelationPoint{
		{Date: "2026-02-01", RMSSD: 50, DailyTSS: 30},
		{Date: "2026-02-02", RMSSD: 50, DailyTSS: 125},
		{Date: "2026-03-11", RMSSD: 50, DailyTSS: 60},
		{Date: "2026-04-13", RMSSD: 50, DailyTSS: 75},
		{Date: "2026-04-21", RMSSD: 50, DailyTSS: 35},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("load of the day before:\n got %v\nwant %v", got, want)
	}
}

// Legs hold the records, not the multisport activity they belong to, and not the
// changes between them.
func TestRecordsOfLegs(t *testing.T) {
	ctx := t.Context()
	db := &DB{Pool: testdb.Open(t)}
	seed := testdb.SeedOutings(t, db.Pool)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	id := seed.Activities
	exec(`UPDATE activities a SET avg_speed_ms = v.speed, avg_power_w = v.power, max_heart_rate = v.heart_rate
		FROM (VALUES
			($1::uuid, 9.0, 300, 199), -- whole triathlon
			($6::uuid, 12.0, 500, 230), -- its first change
			($2::uuid, 8.0, 210, 180), -- its bike leg
			($3::uuid, 4.5, NULL, 180), -- its run leg
			($4::uuid, 7.5, 200, 180), -- ride
			($5::uuid, 11.0, 400, 220) -- bike leg left out of the statistics
		) v(id, speed, power, heart_rate) WHERE a.id = v.id`,
		id["triathlon"], id["triathlon bike"], id["triathlon run"], id["ride"], id["partial bike"], id["triathlon change 1"])

	records, err := db.GetPersonalRecords(ctx, seed.UserID)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, record := range records {
		got[record.Type] = record.ActivityID
	}
	want := map[string]string{
		"max_distance": id["triathlon bike"], "max_elevation": id["skiing"],
		"fastest_pace": id["triathlon bike"], "max_avg_power": id["triathlon bike"],
	}
	if !maps.Equal(got, want) {
		t.Errorf("records = %v\nwant %v", got, want)
	}

	if hr, err := db.GetMaxHRPercentile(ctx, seed.UserID); err != nil || hr != 180 {
		t.Errorf("maximum heart rate = %d, %v; want 180", hr, err)
	}

	for name, power := range map[string]int{"triathlon": 300, "triathlon change 1": 500, "triathlon bike": 210, "partial bike": 400, "ride": 200} {
		exec(`INSERT INTO activity_streams (activity_id, time, power_w) SELECT id, started_at, $2 FROM activities WHERE id = $1`, id[name], power)
		exec(`INSERT INTO best_efforts (user_id, activity_id, category, sport_group, elapsed_time_s, achieved_at)
			SELECT user_id, id, '10km', 'cycling', 1200 - $2::int, started_at FROM activities WHERE id = $1`, id[name], power)
	}
	var powers []int
	err = db.ForEachPowerStream(ctx, seed.UserID, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC), "",
		func(stream []model.StreamPointLight) {
			for _, point := range stream {
				powers = append(powers, int(*point.PowerW))
			}
		})
	slices.Sort(powers)
	if want := []int{200, 210}; err != nil || !slices.Equal(powers, want) {
		t.Errorf("power curve reads %v, %v; want %v", powers, err, want)
	}
	efforts, err := db.GetBestEffortsForActivity(ctx, id["triathlon bike"], seed.UserID)
	if err != nil || len(efforts) != 1 || efforts[0].Rank != 1 {
		t.Errorf("best efforts of the bike leg = %+v, %v; want rank 1", efforts, err)
	}
	for _, name := range []string{"triathlon", "triathlon change 1"} {
		if efforts, err = db.GetBestEffortsForActivity(ctx, id[name], seed.UserID); err != nil || len(efforts) != 0 {
			t.Errorf("best efforts of the %s = %+v, %v; want none", name, efforts, err)
		}
	}
}

// A multisport activity counts once for each of its sports and once as
// multisport. Its parts belong to the period in which it began, and a part left
// out of the statistics keeps its sport in the filters.
func TestSportTypeStatsCountOutings(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	seed := testdb.SeedOutings(t, db.Pool)
	date := func(month time.Month, day int) *SportStatsBound {
		return &SportStatsBound{Time: time.Date(2026, month, day, 0, 0, 0, 0, time.UTC)}
	}
	for _, tt := range []struct {
		name, account string
		from, to      *SportStatsBound
		want          map[string]int
	}{
		{"all", seed.UserID, nil, nil, map[string]int{"multisport": 4, "cycling": 5, "running": 3, "swimming": 2, "alpine_skiing": 1}},
		{"other account", seed.OtherID, nil, nil, map[string]int{"multisport": 1, "cycling": 2, "running": 1, "swimming": 1}},
		{"January", seed.UserID, date(1, 1), date(2, 1), map[string]int{"multisport": 1, "cycling": 1, "running": 1, "swimming": 1}},
		{"February", seed.UserID, date(2, 1), date(3, 1), map[string]int{"alpine_skiing": 1}},
	} {
		rows, err := db.GetSportTypeStats(t.Context(), tt.account, tt.from, tt.to)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]int{}
		for _, row := range rows {
			got[row.SportType] += row.Count
		}
		if !maps.Equal(got, tt.want) {
			t.Errorf("%s: %v, want %v", tt.name, got, tt.want)
		}
	}

	// A dissolved multisport activity leaves its changes as activities of the list.
	if _, err := db.Pool.Exec(t.Context(), `UPDATE activities SET parent_id = NULL WHERE id = $1`, seed.Activities["triathlon change 1"]); err != nil {
		t.Fatal(err)
	}
	rows, err := db.GetSportTypeStats(t.Context(), seed.UserID, nil, nil)
	if err != nil || !slices.ContainsFunc(rows, func(row SportTypeStatRow) bool { return row.SportType == "transition" && row.Count == 1 }) {
		t.Errorf("sports with a separate change = %v, %v; want one transition", rows, err)
	}
}

// The list carries what a multisport activity adds to the statistics, also in
// pages. Added up, the list differs from the statistics only by the lifts.
func TestActivityListCountedTotals(t *testing.T) {
	ctx := t.Context()
	db := &DB{Pool: testdb.Open(t)}
	seed := testdb.SeedOutings(t, db.Pool)
	excluded := seed.Activities["duathlon"]
	if _, err := db.Pool.Exec(ctx, `UPDATE activities SET exclude_from_stats = true WHERE parent_id = $1`, excluded); err != nil {
		t.Fatal(err)
	}
	totals := func(distance float64, elapsed, moving int, ascent float64) *model.CountedTotals {
		return &model.CountedTotals{Count: 1, DistanceM: &distance, ElapsedTimeS: &elapsed, MovingTimeS: &moving, ElevationGainM: &ascent}
	}
	for _, tt := range []struct {
		account string
		want    map[string]*model.CountedTotals
	}{
		{seed.UserID, map[string]*model.CountedTotals{
			seed.Activities["triathlon"]: totals(52000, 10000, 9000, 450),
			seed.Activities["partial"]:   totals(12000, 4440, 3900, 50),
			excluded:                     {},
			seed.Activities["ride"]:      nil, seed.Activities["skiing"]: nil,
			seed.Activities["multisport"]: nil, seed.Activities["merged"]: nil,
		}},
		{seed.OtherID, map[string]*model.CountedTotals{
			seed.Activities["other triathlon"]: totals(52000, 10000, 9000, 450),
			// It names a multisport activity of the first account as its parent.
			seed.Activities["other ride"]: nil,
		}},
	} {
		for _, limit := range []int{2, 100} {
			got := map[string]*model.CountedTotals{}
			for cursor := ""; ; {
				page, err := db.ListActivities(ctx, tt.account, cursor, limit, "started_at", "desc", model.ActivityFilters{})
				if err != nil {
					t.Fatal(err)
				}
				for _, a := range page.Activities {
					got[a.ID] = a.CountedTotals
				}
				if cursor = page.NextCursor; cursor == "" {
					break
				}
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("counted totals in pages of %d:\n got %+v\nwant %+v", limit, got, tt.want)
			}
		}
	}
	page, err := db.ListActivities(ctx, seed.UserID, "", 100, "started_at", "desc", model.ActivityFilters{})
	if err != nil {
		t.Fatal(err)
	}
	stats, err := db.GetLifetimeStats(ctx, seed.UserID, OutingFilter{})
	if err != nil {
		t.Fatal(err)
	}
	var got LifetimeStats
	for _, a := range page.Activities {
		counted := model.CountedTotals{Count: 1, DistanceM: a.DistanceM, MovingTimeS: a.MovingTimeS, ElevationGainM: a.ElevationGainM}
		if a.CountedTotals != nil {
			counted = *a.CountedTotals
		}
		if counted.Count > 0 {
			got.TotalActivities++
			got.TotalDistanceM += *counted.DistanceM
			got.TotalMovingTimeS += int64(*counted.MovingTimeS)
			got.TotalElevationM += *counted.ElevationGainM
		}
	}
	want := LifetimeStats{
		TotalActivities: stats.TotalActivities, TotalMovingTimeS: stats.TotalMovingTimeS,
		TotalDistanceM: stats.TotalDistanceM + stats.LiftDistanceM, TotalElevationM: stats.TotalElevationM + stats.LiftAscentM,
	}
	if got != want {
		t.Errorf("the list adds up to %+v, the statistics to %+v", got, want)
	}
}
