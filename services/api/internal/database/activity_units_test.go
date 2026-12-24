package database

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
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
	got, err := db.GetHRVCorrelation(ctx, seed.UserID, from, to)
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
