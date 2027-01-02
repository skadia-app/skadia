package database

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

type visibilityFixture struct {
	db     *DB
	userID string
	day    time.Time
}

func newVisibilityFixture(t *testing.T) visibilityFixture {
	t.Helper()
	db := &DB{Pool: testdb.Open(t)}
	return visibilityFixture{
		db:     db,
		userID: insertGearVisibilityUser(t, db),
		day:    time.Date(2026, 3, 4, 9, 0, 0, 0, time.UTC),
	}
}

func (f visibilityFixture) activity(t *testing.T, distance float64) string {
	t.Helper()
	id := uuid.NewString()
	if _, err := f.db.Pool.Exec(t.Context(), `INSERT INTO activities
		(id, user_id, sport_type, started_at, ended_at, distance_m, moving_time_s, elapsed_time_s, computed_tss, tss, avg_power_w)
		VALUES ($1, $2, 'cycling', $3, $3::timestamptz + INTERVAL '1 hour', $4::double precision, 3000, 3600, 50, 50, $4::double precision / 100)`,
		id, f.userID, f.day, distance); err != nil {
		t.Fatal(err)
	}
	f.exec(t, `INSERT INTO activity_time_in_zone (activity_id, zone_type, zone_index, seconds) VALUES ($1, 'hr', 1, 600)`, id)
	return id
}

func (f visibilityFixture) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := f.db.Pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func (f visibilityFixture) membership(t *testing.T, merged, source string) {
	t.Helper()
	f.exec(t, `INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id)
		VALUES ($1, $2, 'gps', $3), ($1, $2, 'hr', $3)`, merged, source, f.userID)
}

// group puts the activities into a recording group with the first as primary.
func (f visibilityFixture) group(t *testing.T, primary string, others ...string) string {
	t.Helper()
	id := uuid.NewString()
	f.exec(t, `INSERT INTO recording_groups (id, user_id, primary_activity_id, sport_type) VALUES ($1, $2, $3, 'cycling')`, id, f.userID, primary)
	f.exec(t, `INSERT INTO recording_group_members (group_id, activity_id) SELECT $1, unnest($2::uuid[])`, id, append([]string{primary}, others...))
	if err := f.db.SetRecordingGroupPrimary(t.Context(), f.userID, id, primary); err != nil {
		t.Fatal(err)
	}
	return id
}

// assertCounted checks every aggregate against one counted recording.
func (f visibilityFixture) assertCounted(t *testing.T, wantID string, wantDistance float64) {
	t.Helper()
	ctx := t.Context()
	from, to := f.day.AddDate(0, 0, -1), f.day.AddDate(0, 0, 1)
	f.exec(t, `INSERT INTO health_readiness_scores (user_id, calendar_date, hrv_weekly_avg_ms)
		VALUES ($1, ($2::timestamptz AT TIME ZONE 'UTC')::date + 1, 50)`, f.userID, f.day)
	t.Cleanup(func() {
		if _, err := f.db.Pool.Exec(context.Background(), `DELETE FROM health_readiness_scores WHERE user_id = $1`, f.userID); err != nil {
			t.Error(err)
		}
	})

	stats, err := f.db.GetLifetimeStats(ctx, f.userID, OutingFilter{})
	if err != nil || stats.TotalActivities != 1 || stats.TotalDistanceM != wantDistance || stats.ActiveDays != 1 {
		t.Errorf("lifetime stats = %+v, err = %v; want one activity of %.0f m", stats, err, wantDistance)
	}
	eddington, err := f.db.GetEddingtonData(ctx, f.userID, "km", OutingFilter{})
	if err != nil || len(eddington) != 1 || eddington[0] != wantDistance/1000 {
		t.Errorf("eddington = %v, err = %v; want [%.0f]", eddington, err, wantDistance/1000)
	}
	distribution, err := f.db.GetDistribution(ctx, f.userID, "sport", "distance_m", OutingFilter{})
	if err != nil || len(distribution) != 1 || distribution[0].Count != 1 || distribution[0].Value != wantDistance {
		t.Errorf("distribution = %+v, err = %v", distribution, err)
	}
	yearly, err := f.db.GetYearlyOverview(ctx, f.userID)
	if err != nil || len(yearly) != 1 || yearly[0].Activities != 1 || yearly[0].DistanceM != wantDistance {
		t.Errorf("yearly overview = %+v, err = %v", yearly, err)
	}
	days, err := f.db.GetActiveDays(ctx, f.userID)
	if err != nil || len(days) != 1 {
		t.Errorf("active days = %v, err = %v", days, err)
	}
	bySport, err := f.db.GetDailyTSSBySport(ctx, f.userID, from, to)
	if err != nil || bySport["2026-03-04"]["cycling"] != 50 {
		t.Errorf("daily load by sport = %v, err = %v; want 50", bySport, err)
	}
	records, err := f.db.GetPersonalRecords(ctx, f.userID)
	if err != nil || len(records) == 0 {
		t.Errorf("personal records = %+v, err = %v", records, err)
	}
	for _, record := range records {
		if record.ActivityID != wantID {
			t.Errorf("record %s belongs to a hidden recording", record.Type)
		}
	}
	progression, err := f.db.GetYearProgression(ctx, f.userID, "count", OutingFilter{})
	if err != nil || len(progression) != 1 || progression[0].Value != 1 {
		t.Errorf("year progression = %+v, err = %v; want one activity", progression, err)
	}
	rolling, err := f.db.GetYearProgressionRolling(ctx, f.userID, "distance_m", 7, "day", OutingFilter{}, to, to)
	if err != nil || len(rolling) != 1 || rolling[0].Value != wantDistance {
		t.Errorf("rolling progression = %+v, err = %v; want %.0f m", rolling, err, wantDistance)
	}
	volume, err := f.db.GetTrainingVolume(ctx, f.userID, "day", "distance_m", OutingFilter{})
	if err != nil || len(volume) != 1 || volume[0].Total != wantDistance {
		t.Errorf("training volume = %+v, err = %v; want %.0f m", volume, err, wantDistance)
	}
	zones, err := f.db.GetZoneDistribution(ctx, f.userID, "hr", "day", OutingFilter{})
	if err != nil || len(zones) != 1 || zones[0].TotalSeconds != 600 {
		t.Errorf("zone distribution = %+v, err = %v; want 600 s", zones, err)
	}
	hrv, err := f.db.GetHRVCorrelation(ctx, f.userID, f.day, new(f.day.AddDate(0, 0, 1)))
	if err != nil || len(hrv) != 1 || hrv[0].DailyTSS != 50 {
		t.Errorf("hrv correlation = %+v, err = %v; want load 50", hrv, err)
	}
}

func TestAnalyticsCountHiddenRecordingsOnce(t *testing.T) {
	t.Run("sources merged outside a group", func(t *testing.T) {
		f := newVisibilityFixture(t)
		merged, first, second := f.activity(t, 20000), f.activity(t, 21000), f.activity(t, 22000)
		for _, source := range []string{first, second} {
			f.exec(t, `UPDATE activities SET parent_id = $1 WHERE id = $2`, merged, source)
			f.membership(t, merged, source)
		}
		f.assertCounted(t, merged, 20000)
	})

	t.Run("fused result as group primary", func(t *testing.T) {
		f := newVisibilityFixture(t)
		merged, source := f.activity(t, 20000), f.activity(t, 21000)
		f.membership(t, merged, source)
		f.group(t, merged, source)
		f.assertCounted(t, merged, 20000)
	})

	t.Run("source chosen as group primary", func(t *testing.T) {
		f := newVisibilityFixture(t)
		merged, source := f.activity(t, 20000), f.activity(t, 21000)
		f.membership(t, merged, source)
		f.group(t, source, merged)
		f.assertCounted(t, source, 21000)
	})

	t.Run("group with a fused result dissolved", func(t *testing.T) {
		f := newVisibilityFixture(t)
		merged, first, second := f.activity(t, 20000), f.activity(t, 21000), f.activity(t, 22000)
		f.membership(t, merged, first)
		f.membership(t, merged, second)
		f.assertCounted(t, merged, 20000)
	})

	t.Run("fused result grouped again without its sources", func(t *testing.T) {
		f := newVisibilityFixture(t)
		merged, first, second, other := f.activity(t, 20000), f.activity(t, 21000), f.activity(t, 22000), f.activity(t, 23000)
		f.membership(t, merged, first)
		f.membership(t, merged, second)
		f.group(t, other, merged)
		f.assertCounted(t, other, 23000)
	})

	t.Run("group primary source removed from the group", func(t *testing.T) {
		f := newVisibilityFixture(t)
		merged, first, second := f.activity(t, 20000), f.activity(t, 21000), f.activity(t, 22000)
		f.membership(t, merged, first)
		f.membership(t, merged, second)
		groupID := f.group(t, first, second, merged)
		if err := f.db.RemoveRecordingGroupMember(t.Context(), groupID, first); err != nil {
			t.Fatal(err)
		}
		if err := f.db.SetRecordingGroupPrimary(t.Context(), f.userID, groupID, second); err != nil {
			t.Fatal(err)
		}
		f.assertCounted(t, second, 22000)
	})

	t.Run("fused result merged again in another group", func(t *testing.T) {
		f := newVisibilityFixture(t)
		merged, first, second, other, outer := f.activity(t, 20000), f.activity(t, 21000), f.activity(t, 22000), f.activity(t, 23000), f.activity(t, 24000)
		f.membership(t, merged, first)
		f.membership(t, merged, second)
		f.membership(t, outer, merged)
		f.membership(t, outer, other)
		f.group(t, outer, merged, other)
		f.assertCounted(t, outer, 24000)
	})

	t.Run("legs of a hidden source", func(t *testing.T) {
		f := newVisibilityFixture(t)
		merged, source, leg := f.activity(t, 20000), f.activity(t, 21000), f.activity(t, 9000)
		f.exec(t, `UPDATE activities SET parent_id = $1 WHERE id = $2`, merged, source)
		f.exec(t, `UPDATE activities SET parent_id = $1 WHERE id = $2`, source, leg)
		f.membership(t, merged, source)
		f.assertCounted(t, merged, 20000)
	})

	t.Run("merge of another user", func(t *testing.T) {
		f, other := newVisibilityFixture(t), newVisibilityFixture(t)
		own, foreign := f.activity(t, 20000), other.activity(t, 30000)
		other.membership(t, foreign, own)
		f.assertCounted(t, own, 20000)
		other.assertCounted(t, foreign, 30000)
	})
}

// An activity left out of the statistics counts nowhere, and neither do the
// legs of an excluded multisport activity. An excluded activity is the longest,
// so that it would hold the records.
func TestAnalyticsLeaveOutExcludedActivities(t *testing.T) {
	exclude := `UPDATE activities SET exclude_from_stats = true WHERE id = $1`

	t.Run("activity", func(t *testing.T) {
		f := newVisibilityFixture(t)
		counted, excluded := f.activity(t, 20000), f.activity(t, 21000)
		f.exec(t, exclude, excluded)
		f.assertCounted(t, counted, 20000)
	})

	t.Run("multisport activity with its legs", func(t *testing.T) {
		f := newVisibilityFixture(t)
		counted, parent, leg := f.activity(t, 20000), f.activity(t, 21000), f.activity(t, 9000)
		f.exec(t, `UPDATE activities SET parent_id = $1 WHERE id = $2`, parent, leg)
		f.exec(t, exclude, parent)
		f.assertCounted(t, counted, 20000)
	})

	t.Run("leg alone", func(t *testing.T) {
		f := newVisibilityFixture(t)
		parent, excluded, leg := f.activity(t, 20000), f.activity(t, 9000), f.activity(t, 8000)
		f.exec(t, `UPDATE activities SET parent_id = $1 WHERE id = ANY($2)`, parent, []string{excluded, leg})
		f.exec(t, exclude, excluded)
		stats, err := f.db.GetLifetimeStats(t.Context(), f.userID, OutingFilter{})
		if err != nil || stats.TotalActivities != 1 || stats.TotalDistanceM != 8000 {
			t.Errorf("lifetime stats = %+v, err = %v; want one activity with the 8000 m of the other leg", stats, err)
		}
		f.exec(t, exclude, leg)
		stats, err = f.db.GetLifetimeStats(t.Context(), f.userID, OutingFilter{})
		if err != nil || stats.TotalActivities != 0 {
			t.Errorf("lifetime stats = %+v, err = %v; want none without a leg that counts", stats, err)
		}
	})

	t.Run("sum of the load", func(t *testing.T) {
		f := newVisibilityFixture(t)
		f.activity(t, 20000)
		f.exec(t, exclude, f.activity(t, 19000))
		volume, err := f.db.GetTrainingVolume(t.Context(), f.userID, "day", "tss", OutingFilter{})
		if err != nil || len(volume) != 1 || volume[0].Total != 50 {
			t.Errorf("training volume = %+v, err = %v; want a load of 50", volume, err)
		}
	})

	t.Run("maximum heart rate and power curve", func(t *testing.T) {
		f := newVisibilityFixture(t)
		counted, excluded, secondary := f.activity(t, 10000), f.activity(t, 9000), f.activity(t, 8000)
		f.exec(t, `UPDATE activities SET max_heart_rate = CASE WHEN id = $1 THEN 170 ELSE 200 END WHERE user_id = $2`, counted, f.userID)
		f.exec(t, `INSERT INTO activity_streams (activity_id, time, power_w)
			SELECT id, started_at, CASE WHEN id = $1 THEN 200 ELSE 900 END FROM activities WHERE user_id = $2`, counted, f.userID)
		f.exec(t, exclude, excluded)
		f.exec(t, `UPDATE activities SET is_group_secondary = true WHERE id = $1`, secondary)
		maxHR, err := f.db.GetMaxHRPercentile(t.Context(), f.userID)
		if err != nil || maxHR != 170 {
			t.Errorf("maximum heart rate = %d, err = %v; want 170", maxHR, err)
		}
		var power []int16
		err = f.db.ForEachPowerStream(t.Context(), f.userID, f.day.Add(-time.Hour), f.day.Add(time.Hour), "", func(stream []model.StreamPointLight) {
			for _, point := range stream {
				power = append(power, *point.PowerW)
			}
		})
		if err != nil || !slices.Equal(power, []int16{200}) {
			t.Errorf("power = %v, err = %v; want only that of the counted activity", power, err)
		}
	})

	t.Run("running form", func(t *testing.T) {
		f := newVisibilityFixture(t)
		f.day = time.Now().UTC().AddDate(0, 0, -1)
		counted, excluded := f.activity(t, 10000), f.activity(t, 10000)
		f.exec(t, `UPDATE activities SET sport_type = 'running', running_form_tier = 1, running_form_duty_factor = 0.30 WHERE user_id = $1`, f.userID)
		f.exec(t, exclude, excluded)
		baseline, err := f.db.GetRunningFormBaseline(t.Context(), f.userID)
		if err != nil || baseline.ActivityCount != 1 {
			t.Errorf("running form baseline = %+v, err = %v; want one activity", baseline, err)
		}
		trend, err := f.db.GetRunningFormTrend(t.Context(), f.userID, nil, nil)
		if err != nil || len(trend) != 1 || trend[0].ActivityID != counted {
			t.Errorf("running form trend = %+v, err = %v; want the counted activity", trend, err)
		}
	})

	t.Run("workout", func(t *testing.T) {
		f := newVisibilityFixture(t)
		counted, excluded := f.activity(t, 10000), f.activity(t, 9000)
		workoutID, err := f.db.UpsertWorkout(t.Context(), f.userID, model.WorkoutRecord{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		f.exec(t, `UPDATE activities SET workout_id = $2 WHERE user_id = $1`, f.userID, workoutID)
		f.exec(t, exclude, excluded)
		workouts, err := f.db.ListWorkouts(t.Context(), f.userID, 10, 0)
		if err != nil || len(workouts) != 1 || workouts[0].ActivityCount == nil || *workouts[0].ActivityCount != 1 {
			t.Errorf("workouts = %+v, err = %v; want one with one activity", workouts, err)
		}
		_, _, activities, err := f.db.GetWorkout(t.Context(), workoutID, f.userID)
		if err != nil || len(activities) != 1 || activities[0].ID != counted {
			t.Errorf("activities of the workout = %+v, err = %v; want the counted one", activities, err)
		}
	})
}

func TestPersonalRecords(t *testing.T) {
	f := newVisibilityFixture(t)
	now := time.Now()
	at := func(daysAgo int, distance, speed float64) string {
		f.day = now.AddDate(0, 0, -daysAgo)
		id := f.activity(t, distance)
		f.exec(t, `UPDATE activities SET avg_speed_ms = $2, avg_power_w = NULL WHERE id = $1`, id, speed)
		return id
	}
	longest := at(400, 90000, 6)
	at(300, 90000, 5)
	at(120, 50000, 8)
	fastest := at(10, 40000, 9)
	at(5, 9000, 12) // too short for the pace

	got, err := f.db.GetPersonalRecords(t.Context(), f.userID)
	if err != nil {
		t.Fatal(err)
	}
	want := []PersonalRecord{
		{Type: "max_distance", Value: 90000, Unit: "m", ActivityID: longest, Date: now.AddDate(0, 0, -400).Format(time.DateOnly), Trend: "down"},
		{Type: "fastest_pace", Value: 9, Unit: "m/s", ActivityID: fastest, Date: now.AddDate(0, 0, -10).Format(time.DateOnly), Trend: "up"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("records = %+v\nwant %+v", got, want)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got, err := f.db.GetPersonalRecords(ctx, f.userID); err == nil {
		t.Errorf("records = %+v without an error although they could not be read", got)
	}
}

// The sport filters also serve the activity list, which shows excluded
// activities.
func TestSportTypeStatsCountVisibleActivitiesInRange(t *testing.T) {
	f := newVisibilityFixture(t)
	merged, source, excluded, earlier := f.activity(t, 20000), f.activity(t, 21000), f.activity(t, 5000), f.activity(t, 6000)
	f.exec(t, `UPDATE activities SET parent_id = $1 WHERE id = $2`, merged, source)
	f.membership(t, merged, source)
	f.exec(t, `UPDATE activities SET sport_type = 'running', exclude_from_stats = true WHERE id = $1`, excluded)
	f.exec(t, `UPDATE activities SET sport_type = 'hiking', started_at = started_at - INTERVAL '10 days' WHERE id = $1`, earlier)
	counts := func(from, to *SportStatsBound) map[string]int {
		t.Helper()
		rows, err := f.db.GetSportTypeStats(t.Context(), f.userID, from, to)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]int{}
		for _, row := range rows {
			out[row.SportType] = row.Count
		}
		return out
	}
	if got, want := counts(nil, nil), map[string]int{"cycling": 1, "running": 1, "hiking": 1}; !maps.Equal(got, want) {
		t.Errorf("all sports = %v, want %v", got, want)
	}
	from, to := f.day.AddDate(0, 0, -1), f.day.AddDate(0, 0, 1)
	if got, want := counts(&SportStatsBound{Time: from}, &SportStatsBound{Time: to}), map[string]int{"cycling": 1, "running": 1}; !maps.Equal(got, want) {
		t.Errorf("sports in the range = %v, want %v", got, want)
	}
}

// A request from an older client cannot hide a primary source and its gear.
func TestDissolveRecordingGroupProtectsPrimarySourceGear(t *testing.T) {
	f := newVisibilityFixture(t)
	gearID := insertGearForUsageTest(t, f.db, f.userID, "Tour Bike")
	source := insertActivityForUsageTest(t, f.db, f.userID, gearID, 25000, 3000, 3600, 200, 300)
	merged := f.activity(t, 25000)
	f.membership(t, merged, source)
	groupID := f.group(t, source, merged)
	usage := func() (count int64) {
		t.Helper()
		if err := f.db.Pool.QueryRow(t.Context(), `SELECT total_activities FROM gear WHERE id = $1`, gearID).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	if err := f.db.UpdateGearStatsOwnerVerified(t.Context(), gearID); err != nil {
		t.Fatal(err)
	}
	if got := usage(); got != 1 {
		t.Fatalf("usage with the source as group primary = %d, want 1", got)
	}
	if err := f.db.DissolveRecordingGroup(t.Context(), f.userID, groupID); !errors.Is(err, ErrRecordingGroupConnected) {
		t.Fatalf("dissolve = %v", err)
	}
	applyCountingChanges(t, f.db, f.userID)
	if got := usage(); got != 1 {
		t.Errorf("usage after refused dissolution = %d, want 1", got)
	}
	// The allowed dissolution makes the merged result a leg. Its former
	// primary source no longer contributes to the stored gear totals.
	parent := &model.Activity{ID: uuid.NewString(), UserID: f.userID, SportType: "multisport"}
	if err := f.db.CreateMultisportGroup(t.Context(), parent, []string{merged, f.activity(t, 15000)}); err != nil {
		t.Fatal(err)
	}
	applyCountingChanges(t, f.db, f.userID)
	if got := usage(); got != 0 {
		t.Errorf("usage after creating multisport = %d, want 0", got)
	}
}

func TestRunningFormAndMaxHeartRateSkipHiddenRecordings(t *testing.T) {
	f := newVisibilityFixture(t)
	f.day = time.Now().UTC().AddDate(0, 0, -1)
	merged, source := f.activity(t, 10000), f.activity(t, 10000)
	f.exec(t, `UPDATE activities SET sport_type = 'running', running_form_tier = 1, running_form_duty_factor = 0.30, max_heart_rate = 170 WHERE id = $1`, merged)
	f.exec(t, `UPDATE activities SET sport_type = 'running', running_form_tier = 1, running_form_duty_factor = 0.40, max_heart_rate = 200, parent_id = $1 WHERE id = $2`, merged, source)
	f.membership(t, merged, source)

	baseline, err := f.db.GetRunningFormBaseline(t.Context(), f.userID)
	if err != nil || baseline.ActivityCount != 1 {
		t.Errorf("running form baseline = %+v, err = %v; want one activity", baseline, err)
	}
	trend, err := f.db.GetRunningFormTrend(t.Context(), f.userID, nil, nil)
	if err != nil || len(trend) != 1 || trend[0].ActivityID != merged {
		t.Errorf("running form trend = %+v, err = %v; want the merged activity", trend, err)
	}
	maxHR, err := f.db.GetMaxHRPercentile(t.Context(), f.userID)
	if err != nil || maxHR != 170 {
		t.Errorf("max heart rate = %d, err = %v; want 170", maxHR, err)
	}
}

func TestRunningFormAccountsKeepMediansAndVisibleHistory(t *testing.T) {
	a, b := newVisibilityFixture(t), newVisibilityFixture(t)
	day := time.Now().UTC().Truncate(24 * time.Hour).Add(-12 * time.Hour)
	a.day, b.day = day, day
	first, selected, merged, missing := a.activity(t, 10000), a.activity(t, 10000), a.activity(t, 10000), a.activity(t, 10000)
	otherFirst, otherSecond := b.activity(t, 10000), b.activity(t, 10000)
	a.membership(t, merged, selected)
	a.group(t, selected, merged)

	set := func(f visibilityFixture, id string, offset, tier int, duty, ratio, asymmetry any) {
		t.Helper()
		f.exec(t, `UPDATE activities SET sport_type = 'running', running_form_tier = $3,
			started_at = $2, ended_at = $2::timestamptz + INTERVAL '1 hour',
			running_form_duty_factor = $4, running_form_vertical_ratio = $5,
			running_form_gct_asymmetry_pct = $6 WHERE id = $1`,
			id, day.AddDate(0, 0, offset), tier, duty, ratio, asymmetry)
	}
	set(a, first, -2, 3, 0.30, 0.07, 1.0)
	set(a, selected, -1, 3, 0.32, 0.09, 1.4)
	set(a, merged, -1, 3, 0.45, 0.13, 4.0)
	// A stored, sparse historical row, not a result produced by runningform.Compute.
	set(a, missing, 0, 1, nil, nil, nil)
	set(b, otherFirst, -2, 3, 0.36, 0.09, 2.0)
	set(b, otherSecond, -1, 3, 0.38, 0.11, 2.8)
	old := a.activity(t, 10000)
	set(a, old, -100, 3, 0.50, 0.15, 5.0)

	checkValue := func(t *testing.T, label string, got *float64, want float64) {
		t.Helper()
		const epsilon = 0.000001
		if got == nil {
			t.Errorf("%s = nil; want %g", label, want)
		} else if delta := *got - want; !(delta >= -epsilon && delta <= epsilon) {
			t.Errorf("%s = %g; want %g", label, *got, want)
		}
	}
	type expectedPoint struct {
		id      string
		tier    int
		values  [3]float64
		missing bool
	}
	own := []expectedPoint{
		{id: first, tier: 3, values: [3]float64{0.30, 0.07, 1.0}},
		{id: selected, tier: 3, values: [3]float64{0.32, 0.09, 1.4}},
		{id: missing, tier: 1, missing: true},
	}
	foreign := []expectedPoint{
		{id: otherFirst, tier: 3, values: [3]float64{0.36, 0.09, 2.0}},
		{id: otherSecond, tier: 3, values: [3]float64{0.38, 0.11, 2.8}},
	}
	from, to := day.AddDate(0, 0, -3), day
	for _, tc := range []struct {
		name    string
		userID  string
		medians [3]float64
		points  []expectedPoint
	}{
		{name: "account A", userID: a.userID, medians: [3]float64{0.31, 0.08, 1.2}, points: own},
		{name: "account B", userID: b.userID, medians: [3]float64{0.37, 0.10, 2.4}, points: foreign},
		{name: "account A again", userID: a.userID, medians: [3]float64{0.31, 0.08, 1.2}, points: own},
	} {
		t.Run(tc.name, func(t *testing.T) {
			baseline, err := a.db.GetRunningFormBaseline(t.Context(), tc.userID)
			if err != nil {
				t.Fatal(err)
			}
			if baseline == nil {
				t.Fatal("baseline is nil")
			}
			if baseline.ActivityCount != len(tc.points) {
				t.Errorf("activity count = %d; want %d", baseline.ActivityCount, len(tc.points))
			}
			checkValue(t, "duty median", baseline.DutyFactorMedian, tc.medians[0])
			checkValue(t, "vertical ratio median", baseline.VerticalRatioMedian, tc.medians[1])
			checkValue(t, "asymmetry median", baseline.GCTAsymmetryMedian, tc.medians[2])
			points, err := a.db.GetRunningFormTrend(t.Context(), tc.userID, &from, &to)
			if err != nil {
				t.Fatal(err)
			}
			if len(points) != len(tc.points) {
				t.Fatalf("trend = %+v; want %d visible points", points, len(tc.points))
			}
			for i, want := range tc.points {
				got := points[i]
				if got.ActivityID != want.id || got.Tier != want.tier {
					t.Errorf("point %d = %+v; want activity %s at tier %d", i, got, want.id, want.tier)
				}
				if want.missing {
					if got.DutyFactor != nil || got.VerticalRatio != nil || got.GCTAsymmetry != nil {
						t.Errorf("missing metrics = %+v; want null metrics", got)
					}
					continue
				}
				checkValue(t, "point duty", got.DutyFactor, want.values[0])
				checkValue(t, "point vertical ratio", got.VerticalRatio, want.values[1])
				checkValue(t, "point asymmetry", got.GCTAsymmetry, want.values[2])
			}
		})
	}

	t.Run("unbounded trend keeps history outside the baseline window", func(t *testing.T) {
		points, err := a.db.GetRunningFormTrend(t.Context(), a.userID, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		wantIDs := []string{old, first, selected, missing}
		if len(points) != len(wantIDs) {
			t.Fatalf("unbounded trend = %+v; want %d visible points", points, len(wantIDs))
		}
		for i, id := range wantIDs {
			if points[i].ActivityID != id {
				t.Errorf("unbounded point %d = %s; want %s", i, points[i].ActivityID, id)
			}
		}
		checkValue(t, "old duty", points[0].DutyFactor, 0.50)
		checkValue(t, "old vertical ratio", points[0].VerticalRatio, 0.15)
		checkValue(t, "old asymmetry", points[0].GCTAsymmetry, 5.0)
	})

	t.Run("single calendar day excludes earlier and later visible runs", func(t *testing.T) {
		onlyDay := day.AddDate(0, 0, -1).Truncate(24 * time.Hour)
		points, err := a.db.GetRunningFormTrend(t.Context(), a.userID, &onlyDay, &onlyDay)
		if err != nil {
			t.Fatal(err)
		}
		if len(points) != 1 || points[0].ActivityID != selected || points[0].Tier != 3 {
			t.Fatalf("single-day trend = %+v; want only activity %s at tier 3", points, selected)
		}
	})
}
