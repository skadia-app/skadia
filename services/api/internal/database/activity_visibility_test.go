package database

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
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

	stats, err := f.db.GetLifetimeStats(ctx, f.userID, "", nil)
	if err != nil || stats.TotalActivities != 1 || stats.TotalDistanceM != wantDistance || stats.ActiveDays != 1 {
		t.Errorf("lifetime stats = %+v, err = %v; want one activity of %.0f m", stats, err, wantDistance)
	}
	eddington, err := f.db.GetEddingtonData(ctx, f.userID, "km", "", nil)
	if err != nil || len(eddington) != 1 || eddington[0] != wantDistance/1000 {
		t.Errorf("eddington = %v, err = %v; want [%.0f]", eddington, err, wantDistance/1000)
	}
	distribution, err := f.db.GetDistribution(ctx, f.userID, "sport", "distance_m", "", nil)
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
	progression, err := f.db.GetYearProgression(ctx, f.userID, "count", "", nil)
	if err != nil || len(progression) != 1 || progression[0].Value != 1 {
		t.Errorf("year progression = %+v, err = %v; want one activity", progression, err)
	}
	rolling, err := f.db.GetYearProgressionRolling(ctx, f.userID, "distance_m", 7, "day", "", nil, to, to)
	if err != nil || len(rolling) != 1 || rolling[0].Value != wantDistance {
		t.Errorf("rolling progression = %+v, err = %v; want %.0f m", rolling, err, wantDistance)
	}
	volume, err := f.db.GetTrainingVolume(ctx, f.userID, "day", "distance_m", "", nil)
	if err != nil || len(volume) != 1 || volume[0].Value != wantDistance {
		t.Errorf("training volume = %+v, err = %v; want %.0f m", volume, err, wantDistance)
	}
	zones, err := f.db.GetZoneDistribution(ctx, f.userID, "hr", "day", "", nil)
	if err != nil || len(zones) != 1 || zones[0].TotalSeconds != 600 {
		t.Errorf("zone distribution = %+v, err = %v; want 600 s", zones, err)
	}
	hrv, err := f.db.GetHRVCorrelation(ctx, f.userID, f.day, f.day.AddDate(0, 0, 1))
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

// Dissolving a group changes which recordings count. Stored gear totals follow.
func TestDissolvedFusionGroupRefreshesSourceGear(t *testing.T) {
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
	if err := f.db.DissolveRecordingGroup(t.Context(), f.userID, groupID); err != nil {
		t.Fatal(err)
	}
	applyCountingChanges(t, f.db, f.userID)
	if got := usage(); got != 0 {
		t.Errorf("usage after dissolving the group = %d, want 0: the result counts instead", got)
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
