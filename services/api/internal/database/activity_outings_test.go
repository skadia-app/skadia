package database

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// Every statistic counts a multisport activity once, with the values described
// at testdb.SeedOutings.
func TestStatisticsCountOutings(t *testing.T) {
	ctx := t.Context()
	db := &DB{Pool: testdb.Open(t)}
	seed := testdb.SeedOutings(t, db.Pool)
	all := OutingFilter{}
	date := func(month time.Month, day int) time.Time { return time.Date(2026, month, day, 0, 0, 0, 0, time.UTC) }
	check := func(name string, got any, err error, want any) {
		t.Helper()
		if err != nil {
			t.Errorf("%s: %v", name, err)
		} else if !reflect.DeepEqual(got, want) {
			t.Errorf("%s:\n got %+v\nwant %+v", name, got, want)
		}
	}

	stats, err := db.GetLifetimeStats(ctx, seed.UserID, all)
	check("lifetime", stats, err, &LifetimeStats{
		TotalActivities: 7, TotalDistanceM: 176000, TotalElevationM: 1340, TotalElevationLossM: 2240,
		TotalMovingTimeS: 33260, TotalElapsedTimeS: 37860, TotalCalories: 5850, ActiveDays: 8, Countries: 3,
		LiftRideCount: 3, LiftAscentM: 900, LiftDistanceM: 8000, LiftsDeducted: LiftsDeducted{Distance: true, Ascent: true},
	})
	stats, err = db.GetLifetimeStats(ctx, seed.OtherID, all)
	check("lifetime of the other account", stats, err, &LifetimeStats{
		TotalActivities: 2, TotalDistanceM: 59000, TotalElevationM: 520, TotalElevationLossM: 520,
		TotalMovingTimeS: 10000, TotalElapsedTimeS: 11000, TotalCalories: 1920, ActiveDays: 2, Countries: 2,
	})

	// The swim of the triathlon began on January 31, its other legs on February 1.
	eddington, err := db.GetEddingtonData(ctx, seed.UserID, "km", all)
	check("Eddington distance", eddington, err, []float64{50, 30, 30, 25, 15, 12, 12, 2})
	eddington, err = db.GetEddingtonData(ctx, seed.UserID, "elevation", all)
	check("Eddington ascent", eddington, err, []float64{450, 300, 200, 140, 100, 100, 50, 0})
	eddington, err = db.GetEddingtonData(ctx, seed.UserID, "descent", all)
	check("Eddington descent", eddington, err, []float64{1000, 450, 300, 200, 140, 100, 50, 0})

	days, err := db.GetActiveDays(ctx, seed.UserID)
	check("active days", days, err, []time.Time{date(1, 31), date(2, 1), date(2, 14), date(3, 10), date(3, 20), date(4, 12), date(4, 20), date(5, 2)})

	yearly, err := db.GetYearlyOverview(ctx, seed.UserID)
	check("yearly overview", yearly, err, []YearlyOverviewRow{
		{Year: 2026, Month: 1, Activities: 1, DistanceM: 52000, ElevationM: 450, DurationS: 9000},
		{Year: 2026, Month: 2, Activities: 1, DistanceM: 20000, ElevationM: 1000, DurationS: 5000},
		{Year: 2026, Month: 3, Activities: 2, DistanceM: 60000, ElevationM: 440, DurationS: 9160},
		{Year: 2026, Month: 4, Activities: 2, DistanceM: 27000, ElevationM: 150, DurationS: 6700},
		{Year: 2026, Month: 5, Activities: 1, DistanceM: 25000, ElevationM: 200, DurationS: 3400},
	})

	for metric, want := range map[string][]float64{
		"count":         {1, 1, 2, 2, 1},
		"distance_m":    {52000, 20000, 60000, 27000, 25000},
		"moving_time_s": {9000, 5000, 9160, 6700, 3400},
		"tss":           {155, 40, 135, 110, 50},
	} {
		rows, err := db.GetYearProgression(ctx, seed.UserID, metric, all)
		progression := make([]YearProgressionRow, len(want))
		for i, value := range want {
			progression[i] = YearProgressionRow{Year: 2026, Month: i + 1, Value: value}
		}
		check("year progression of "+metric, rows, err, progression)
	}
	// The legs after midnight are in the window of the day the triathlon began.
	rolling, err := db.GetYearProgressionRolling(ctx, seed.UserID, "distance_m", 1, "day", all, date(2, 1), date(2, 2))
	check("rolling progression", rolling, err, []YearProgressionRollingRow{
		{Year: 2026, Date: date(2, 1), Value: 52000}, {Year: 2026, Date: date(2, 2), Value: 0},
	})
	rolling, err = db.GetYearProgressionRolling(ctx, seed.UserID, "distance_m", 30, "week", all, date(3, 1), date(3, 30))
	check("rolling progression per week", rolling, err, []YearProgressionRollingRow{
		{Year: 2026, Date: date(3, 1), Value: 72000}, {Year: 2026, Date: date(3, 8), Value: 20000},
		{Year: 2026, Date: date(3, 15), Value: 50000}, {Year: 2026, Date: date(3, 22), Value: 60000},
		{Year: 2026, Date: date(3, 29), Value: 60000},
	})

	volume, err := db.GetTrainingVolume(ctx, seed.UserID, "month", "moving_time_s", all)
	for i := range volume {
		volume[i].Period = volume[i].Period.UTC()
	}
	check("volume of time", volume, err, []TrainingVolumeRow{
		{Period: date(1, 1), Total: 9000, BySport: map[string]float64{"swimming": 1600, "cycling": 5000, "running": 2200}},
		{Period: date(2, 1), Total: 5000, BySport: map[string]float64{"alpine_skiing": 5000}},
		{Period: date(3, 1), Total: 9160, BySport: map[string]float64{"cycling": 6000, "running": 3100}},
		{Period: date(4, 1), Total: 6700, BySport: map[string]float64{"swimming": 1600, "running": 2200, "multisport": 2800}},
		{Period: date(5, 1), Total: 3400, BySport: map[string]float64{"cycling": 3400}},
	})
	volume, err = db.GetTrainingVolume(ctx, seed.UserID, "year", "count", all)
	for i := range volume {
		volume[i].Period = volume[i].Period.UTC()
	}
	check("volume of activities", volume, err, []TrainingVolumeRow{
		{Period: date(1, 1), Total: 7, BySport: map[string]float64{
			"cycling": 4, "running": 3, "swimming": 2, "multisport": 1, "alpine_skiing": 1,
		}},
	})

	zones, err := db.GetZoneDistribution(ctx, seed.UserID, "hr", "month", all)
	for i := range zones {
		zones[i].Period = zones[i].Period.UTC()
	}
	check("zones", zones, err, []ZoneDistributionRow{
		{Period: date(1, 1), ZoneIndex: 3, TotalSeconds: 1000},
		{Period: date(1, 1), ZoneIndex: 4, TotalSeconds: 500},
		{Period: date(3, 1), ZoneIndex: 2, TotalSeconds: 600},
	})

	for _, tt := range []struct {
		kind, metric string
		want         map[string][2]float64
	}{
		{"sport", "distance_m", map[string][2]float64{
			"cycling": {4, 115000}, "running": {3, 30000}, "swimming": {2, 4000}, "multisport": {1, 15000}, "alpine_skiing": {1, 12000},
		}},
		{"sport", "count", map[string][2]float64{
			"cycling": {4, 4}, "running": {3, 3}, "swimming": {2, 2}, "multisport": {1, 1}, "alpine_skiing": {1, 1},
		}},
		{"gear", "distance_m", map[string][2]float64{"Bike": {2, 70000}, "Shoes": {2, 42000}, "No Gear": {4, 64000}}},
		{"country", "distance_m", map[string][2]float64{"DE": {3, 84000}, "CH": {2, 80000}, "AT": {1, 12000}, "Unknown": {2, 40000}}},
		{"distance_bucket", "moving_time_s", map[string][2]float64{"50–100 km": {1, 9000}, "20–50 km": {3, 12560}, "10–20 km": {3, 11700}}},
	} {
		rows, err := db.GetDistribution(ctx, seed.UserID, tt.kind, tt.metric, all)
		got, percent := map[string][2]float64{}, 0.0
		for _, row := range rows {
			got[row.Label] = [2]float64{float64(row.Count), row.Value}
			percent += row.Percentage
		}
		check("distribution by "+tt.kind+" of "+tt.metric, got, err, tt.want)
		if percent < 99.9 || percent > 100.1 {
			t.Errorf("distribution by %s of %s adds up to %v %%", tt.kind, tt.metric, percent)
		}
	}
}

// The lifts of a multisport activity are subtracted per leg, unless it is set
// to keep them.
func TestOutingNetValues(t *testing.T) {
	ctx := t.Context()
	db := &DB{Pool: testdb.Open(t)}
	seed := testdb.SeedOutings(t, db.Pool)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	distance := func() float64 {
		t.Helper()
		var filter OutingFilter
		filter.Whole("a.id = " + filter.Arg(seed.Activities["triathlon"]) + "::uuid")
		stats, err := db.GetLifetimeStats(ctx, seed.UserID, filter)
		if err != nil {
			t.Fatal(err)
		}
		return stats.TotalDistanceM
	}
	// The run has more lifts than distance: its value is zero, not negative.
	exec(`UPDATE activities SET lift_distance_m = 11000 WHERE id = $1`, seed.Activities["triathlon run"])
	if got := distance(); got != 42000 {
		t.Errorf("net distance = %v, want 42000", got)
	}
	exec(`UPDATE activities SET exclude_lift_subtraction = true WHERE id = $1`, seed.Activities["triathlon"])
	if got := distance(); got != 52000 {
		t.Errorf("net distance with the lifts kept = %v, want 52000", got)
	}
}

// A request of the restricted role sees the same outings, and only its own.
func TestCountedOutingsInRequest(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	seed := testdb.SeedOutings(t, db.Pool)
	for _, tt := range []struct {
		name, account, user string
		outings, units      int
	}{
		{"own", seed.UserID, seed.UserID, 7, 18},
		{"other account", seed.OtherID, seed.OtherID, 2, 6},
		{"foreign", seed.OtherID, seed.UserID, 0, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tx, err := db.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(t.Context()) //nolint:errcheck
			testdb.SetRequestAccount(t, tx, tt.account)
			var outings, units int
			if err := tx.QueryRow(t.Context(), `WITH `+CountedOutingsSQL(CountingTotals, OutingFilter{})+`
				SELECT (SELECT count(*) FROM outings), (SELECT count(*) FROM units)`, tt.user).Scan(&outings, &units); err != nil {
				t.Fatal(err)
			}
			if outings != tt.outings || units != tt.units {
				t.Errorf("%d outings of %d units, want %d of %d", outings, units, tt.outings, tt.units)
			}
		})
	}
}

func TestOutingFilterNumbersArguments(t *testing.T) {
	var filter OutingFilter
	filter.Units("a.sport_type = " + filter.Arg("running"))
	filter.Totals("outing.distance_m >= " + filter.Arg(10000.0))
	if got := filter.QueryArgs("user", "more"); !reflect.DeepEqual(got, []any{"user", "running", 10000.0, "more"}) {
		t.Errorf("arguments = %v", got)
	}
	sql := CountedOutingsSQL(CountingTotals, filter)
	for _, want := range []string{"a.sport_type = $2", "outing.distance_m >= $3"} {
		if !strings.Contains(sql, want) {
			t.Errorf("query without %q:\n%s", want, sql)
		}
	}
	if next := fmt.Sprintf("$%d", filter.nextArg()); next != "$4" {
		t.Errorf("next argument = %s, want $4", next)
	}
}

// Active days, streaks and Eddington numbers take each part of an outing on the
// day it began in its own zone, or without one in that of the outing. Everything
// else stays with the outing.
func TestDaysOfAnOutingOverSeveralDays(t *testing.T) {
	ctx := t.Context()
	db := &DB{Pool: testdb.Open(t)}
	f := visibilityFixture{db: db, userID: insertGearVisibilityUser(t, db)}
	at := func(day, hour int) time.Time { return time.Date(2026, 6, day, hour, 0, 0, 0, time.UTC) }
	insert := func(parent any, sport string, start time.Time, zone any, km float64) string {
		t.Helper()
		id := uuid.NewString()
		f.exec(t, `INSERT INTO activities (id, user_id, parent_id, sport_type, started_at, timezone,
				distance_m, elevation_gain_m, elevation_loss_m, file_hash)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`, id, f.userID, parent, sport, start, zone, km*1000, km*10, km*20, uuid.NewString())
		return id
	}
	tour := insert(nil, "multisport", at(9, 6), "Europe/Berlin", 0)
	insert(tour, "cycling", at(9, 6), "Europe/Berlin", 70)
	insert(tour, "hiking", at(9, 15), "Europe/Berlin", 5)
	insert(tour, "cycling", at(10, 23), nil, 60)          // June 11 in the zone of the tour
	insert(tour, "cycling", at(12, 16), "Asia/Tokyo", 50) // June 13 there, June 12 in the zone of the tour
	left := insert(tour, "cycling", at(14, 8), "Europe/Berlin", 40)
	f.exec(t, `UPDATE activities SET exclude_from_stats = true WHERE id = $1`, left)
	insert(nil, "running", at(11, 8), "Europe/Berlin", 10)

	var cycling, longTour, june OutingFilter
	cycling.Units("a.sport_type = " + cycling.Arg("cycling"))
	longTour.Totals("outing.distance_m >= " + longTour.Arg(150000.0))
	june.Whole("a.started_at < " + june.Arg(at(10, 0)))
	for _, tt := range []struct {
		name                string
		filter              OutingFilter
		outings             int64
		km, ascent, descent []float64
	}{
		{"all", OutingFilter{}, 2, []float64{75, 70, 50}, []float64{750, 700, 500}, []float64{1500, 1400, 1000}},
		{"a sport", cycling, 1, []float64{70, 60, 50}, []float64{700, 600, 500}, []float64{1400, 1200, 1000}},
		{"a distance of the whole", longTour, 1, []float64{75, 60, 50}, []float64{750, 600, 500}, []float64{1500, 1200, 1000}},
		{"a period in which the whole began", june, 1, []float64{75, 60, 50}, []float64{750, 600, 500}, []float64{1500, 1200, 1000}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			stats, err := db.GetLifetimeStats(ctx, f.userID, tt.filter)
			if err != nil || stats.ActiveDays != 3 || stats.TotalActivities != tt.outings {
				t.Errorf("lifetime = %+v, err = %v; want 3 active days, %d outings", stats, err, tt.outings)
			}
			for metric, want := range map[string][]float64{"km": tt.km, "elevation": tt.ascent, "descent": tt.descent} {
				values, err := db.GetEddingtonData(ctx, f.userID, metric, tt.filter)
				if err != nil || !reflect.DeepEqual(values, want) {
					t.Errorf("Eddington %s = %v, err = %v; want %v", metric, values, err, want)
				}
			}
		})
	}
	days, err := db.GetActiveDays(ctx, f.userID)
	want := []time.Time{at(9, 0), at(11, 0), at(13, 0)}
	if err != nil || !reflect.DeepEqual(days, want) {
		t.Errorf("active days = %v, err = %v; want %v", days, err, want)
	}
}

// A part without a zone has that of the whole, else that of the first part with
// one, also if this part is left out.
func TestDayOfAPartWithoutZone(t *testing.T) {
	ctx := t.Context()
	db := &DB{Pool: testdb.Open(t)}
	const berlin, newYork = "Europe/Berlin", "America/New_York"
	for _, tt := range []struct {
		name          string
		whole         any
		first, second any
		leftOut       bool   // the first part
		sport         string // of the part without a zone, on June 11 only in Berlin
		days          []int
	}{
		{"zone of the whole", berlin, newYork, newYork, false, "running", []int{10, 11}},
		{"zone of the first part", nil, berlin, newYork, false, "running", []int{10, 11}},
		{"zone of the second part", "", nil, berlin, false, "running", []int{10, 11}},
		{"zone of a part left out", nil, berlin, nil, true, "running", []int{10, 11}},
		{"no zone", nil, nil, nil, false, "running", []int{10}},
		{"change between the parts", berlin, berlin, berlin, false, "transition", []int{10, 11}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := visibilityFixture{db: db, userID: insertGearVisibilityUser(t, db)}
			// The id of the first part is the larger one.
			first, second := uuid.NewString(), uuid.NewString()
			if first < second {
				first, second = second, first
			}
			whole := uuid.NewString()
			insert := func(id string, parent any, sport string, hour int, zone any) {
				t.Helper()
				f.exec(t, `INSERT INTO activities (id, user_id, parent_id, sport_type, started_at, timezone, file_hash, exclude_from_stats)
					VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`, id, f.userID, parent, sport,
					time.Date(2026, 6, 10, hour, 0, 0, 0, time.UTC), zone, uuid.NewString(), id == first && tt.leftOut)
			}
			insert(whole, nil, "multisport", 12, tt.whole)
			insert(first, whole, "cycling", 12, tt.first)
			insert(second, whole, "cycling", 14, tt.second)
			insert(uuid.NewString(), whole, tt.sport, 23, nil)
			days, err := db.GetActiveDays(ctx, f.userID)
			var got []int
			for _, day := range days {
				got = append(got, day.Day())
			}
			if err != nil || !reflect.DeepEqual(got, tt.days) {
				t.Errorf("active days in June = %v, err = %v; want %v", got, err, tt.days)
			}
		})
	}
}

// A zone that the database does not know, as older versions stored them, counts
// as not recorded: the next leg decides, and at last UTC.
func TestLocalDaysWithUnknownZones(t *testing.T) {
	ctx := t.Context()
	db := &DB{Pool: testdb.Open(t)}
	seed := testdb.SeedOutings(t, db.Pool)
	f := visibilityFixture{db: db, userID: seed.UserID}
	var filter OutingFilter
	filter.Units("a.sport_type = " + filter.Arg("running"))
	check := func(running []float64, march ...int) {
		t.Helper()
		days, err := db.GetActiveDays(ctx, seed.UserID)
		var got []int
		for _, day := range days {
			if day.Month() == time.March {
				got = append(got, day.Day())
			}
		}
		if err != nil || !reflect.DeepEqual(got, march) {
			t.Errorf("active days in March = %v, err = %v; want %v", got, err, march)
		}
		stats, err := db.GetLifetimeStats(ctx, seed.UserID, filter)
		if err != nil || stats.ActiveDays != int64(len(running)) || stats.TotalDistanceM != 30000 {
			t.Errorf("lifetime of running = %+v, err = %v", stats, err)
		}
		values, err := db.GetEddingtonData(ctx, seed.UserID, "km", filter)
		if err != nil || !reflect.DeepEqual(values, running) {
			t.Errorf("Eddington distance of running = %v, err = %v; want %v", values, err, running)
		}
	}
	const zone = `UPDATE activities SET timezone = 'Mars/Base' WHERE id = ANY($1)`
	f.exec(t, zone, []string{seed.Activities["duathlon run 1"]})
	check([]float64{10, 10, 10}, 10, 20)
	f.exec(t, `UPDATE activities SET timezone = 'Mars/Base' WHERE parent_id = $1`, seed.Activities["duathlon"])
	check([]float64{10, 10, 5, 5}, 10, 19, 20)
}

// Of a group only the primary recording counts, with its legs if it is a
// multisport activity. A part left out stays left out when the whole counts
// again.
func TestOutingsOfGroupsAndExclusions(t *testing.T) {
	ctx := t.Context()
	db := &DB{Pool: testdb.Open(t)}
	const exclude = `UPDATE activities SET exclude_from_stats = $2 WHERE id = $1`
	for _, tt := range []struct {
		name            string
		primary, second string
		excluded        []string
		distance        float64
		outings         int64
	}{
		{name: "multisport as primary", primary: "triathlon", second: "ride", distance: 146000, outings: 6},
		{name: "multisport as second recording", primary: "ride", second: "triathlon", distance: 124000, outings: 6},
		{name: "merged activity in a group", primary: "merged", second: "ride", distance: 146000, outings: 6},
		{name: "whole left out", excluded: []string{"triathlon", "triathlon bike"}, distance: 124000, outings: 6},
		{name: "part left out", excluded: []string{"triathlon bike"}, distance: 136000, outings: 7},
	} {
		t.Run(tt.name, func(t *testing.T) {
			seed := testdb.SeedOutings(t, db.Pool)
			f := visibilityFixture{db: db, userID: seed.UserID}
			if tt.primary != "" {
				f.group(t, seed.Activities[tt.primary], seed.Activities[tt.second])
			}
			for _, name := range tt.excluded {
				f.exec(t, exclude, seed.Activities[name], true)
			}
			stats, err := db.GetLifetimeStats(ctx, seed.UserID, OutingFilter{})
			if err != nil || stats.TotalActivities != tt.outings || stats.TotalDistanceM != tt.distance {
				t.Errorf("%+v, err = %v; want %d outings of %v m", stats, err, tt.outings, tt.distance)
			}
			if tt.name != "whole left out" {
				return
			}
			f.exec(t, exclude, seed.Activities["triathlon"], false)
			stats, err = db.GetLifetimeStats(ctx, seed.UserID, OutingFilter{})
			if err != nil || stats.TotalActivities != 7 || stats.TotalDistanceM != 136000 {
				t.Errorf("%+v, err = %v; want 7 outings of 136000 m after the whole counts again", stats, err)
			}
		})
	}
}
