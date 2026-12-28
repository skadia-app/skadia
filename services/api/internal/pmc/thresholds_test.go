package pmc

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestEffectiveThresholds_RestingHR(t *testing.T) {
	pool := testdb.Open(t)
	db := strictDB(t)
	ctx := context.Background()

	userID := uuid.New().String()
	ctx = dbaccount.As(ctx, userID)
	username := "pmc_rhr_" + userID[:8]
	if _, err := pool.Exec(ctx,
		`INSERT INTO users (id, username, email, display_name, resting_hr_bpm) VALUES ($1, $2, $3, 'PMC RHR', 57)`,
		userID, username, username+"@example.test"); err != nil {
		t.Fatalf("insert test user: %v", err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(ctx, `DELETE FROM health_daily_summary WHERE user_id = $1`, userID); err != nil {
			t.Errorf("delete daily summaries: %v", err)
		}
		if _, err := pool.Exec(ctx, `DELETE FROM users WHERE id = $1`, userID); err != nil {
			t.Errorf("delete user: %v", err)
		}
	})

	daily := 48
	avg7d := 53
	// Day 1 has both daily RHR and 7d reference average.
	if err := db.UpsertHealthDailySummary(ctx, &model.HealthDailySummary{
		UserID:                userID,
		CalendarDate:          "2026-06-15",
		RestingHeartRate:      &daily,
		RestingHeartRate7dAvg: &avg7d,
		SourceType:            "garmin",
	}); err != nil {
		t.Fatalf("seed day 1: %v", err)
	}

	// Day 2 has only the 7d reference average (daily RHR is nil).
	if err := db.UpsertHealthDailySummary(ctx, &model.HealthDailySummary{
		UserID:                userID,
		CalendarDate:          "2026-06-16",
		RestingHeartRate7dAvg: &avg7d,
		SourceType:            "garmin",
	}); err != nil {
		t.Fatalf("seed day 2: %v", err)
	}

	th1, err := EffectiveThresholds(ctx, db, userID, 1, 0, time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("EffectiveThresholds day 1: %v", err)
	}
	if th1.RestingHR != 48 || th1.Sources["resting_hr"] != "health_daily_summary:2026-06-15" {
		t.Errorf("day 1 RestingHR = %d (%s), want 48 (health_daily_summary:2026-06-15)", th1.RestingHR, th1.Sources["resting_hr"])
	}

	th2, err := EffectiveThresholds(ctx, db, userID, 1, 0, time.Date(2026, 6, 16, 10, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("EffectiveThresholds day 2: %v", err)
	}
	if th2.RestingHR != 53 || th2.Sources["resting_hr"] != "health_daily_summary_7d_avg:2026-06-16" {
		t.Errorf("day 2 RestingHR = %d (%s), want 53 (health_daily_summary_7d_avg:2026-06-16)", th2.RestingHR, th2.Sources["resting_hr"])
	}

	// Without any value for the day the profile applies.
	th3, err := EffectiveThresholds(ctx, db, userID, 1, 0, time.Date(2026, 6, 17, 10, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("EffectiveThresholds day 3: %v", err)
	}
	if th3.RestingHR != 57 || th3.Sources["resting_hr"] != "user_profile" {
		t.Errorf("day 3 RestingHR = %d (%s), want 57 (user_profile)", th3.RestingHR, th3.Sources["resting_hr"])
	}

	// Without an activity zone, the same instant belongs to June 16 in the account.
	start := time.Date(2026, 6, 15, 22, 30, 0, 0, time.UTC)
	if _, err := pool.Exec(ctx, `UPDATE users SET timezone = 'Europe/Berlin' WHERE id = $1`, userID); err != nil {
		t.Fatal(err)
	}
	preview, err := EffectiveThresholds(ctx, db, userID, 1, 0, start)
	if err != nil || preview.RestingHR != 53 {
		t.Fatalf("account-day preview = %+v, %v", preview, err)
	}
	var id string
	if err := pool.QueryRow(ctx, `
		INSERT INTO activities(user_id, sport_type, started_at) VALUES ($1,'running',$2) RETURNING id`,
		userID, start).Scan(&id); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		zone string
		want int
	}{{"", 53}, {"-03:00", 48}, {"UTC+02:00", 53}} {
		if _, err := pool.Exec(ctx, `UPDATE activities SET timezone = NULLIF($2,'') WHERE id = $1`, id, tc.zone); err != nil {
			t.Fatal(err)
		}
		th, err := activityThresholds(ctx, db, userID, id, 1, 0, start)
		if err != nil || th.RestingHR != tc.want {
			t.Errorf("activity zone %q: thresholds = %+v, %v, want RHR %d", tc.zone, th, err, tc.want)
		}
		hc, err := db.GetHealthContextForActivity(ctx, userID, id)
		if err != nil {
			t.Fatal(err)
		}
		if tc.want == 48 {
			if hc == nil || hc.RestingHR == nil || *hc.RestingHR != 48 {
				t.Errorf("activity zone %q: health context = %+v, want RHR 48", tc.zone, hc)
			}
		} else if hc != nil && hc.RestingHR != nil {
			t.Errorf("activity zone %q: unexpected RHR %d", tc.zone, *hc.RestingHR)
		}
	}
}
