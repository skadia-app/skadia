package database_test

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func healthMetricsTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(testdb.RequireSafeDSN(t))
	if err != nil {
		t.Fatalf("pgxpool.ParseConfig: %v", err)
	}
	// Keep timestamp-to-date conversions independent of server defaults.
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "SET TIME ZONE 'UTC'")
		return err
	}
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatalf("pgxpool.NewWithConfig: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func healthMetricsUser(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	id := uuid.NewString()
	if _, err := pool.Exec(context.Background(), `INSERT INTO users
		(id, username, email, email_verified, registration_source)
		VALUES ($1, $2, $3, true, 'test')`, id, "metrics_"+id, id+"@example.com"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, table := range []string{"health_daily_summary", "health_sleep", "health_readiness_scores", "health_weight_entries", "users"} {
			column := "user_id"
			if table == "users" {
				column = "id"
			}
			if _, err := pool.Exec(context.Background(), "DELETE FROM "+table+" WHERE "+column+" = $1", id); err != nil {
				t.Errorf("cleanup %s: %v", table, err)
			}
		}
	})
	return id
}

func healthMetricsExec(t *testing.T, pool *pgxpool.Pool, query string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), query, args...); err != nil {
		t.Fatal(err)
	}
}

func TestGetHealthMetricsSparseSources(t *testing.T) {
	pool := healthMetricsTestPool(t)
	db := &database.DB{Pool: pool}
	userID := healthMetricsUser(t, pool)
	otherID := healthMetricsUser(t, pool)
	// Use the same dates for another user, plus rows immediately outside both
	// bounds. None may leak into the requested user's sparse series.
	for _, id := range []string{userID, otherID} {
		healthMetricsExec(t, pool, `INSERT INTO health_daily_summary
			(user_id, calendar_date, resting_heart_rate, total_steps, stress_avg, body_battery_max) VALUES
			($1, '2024-12-31', 999, 999, 999, 999),
			($1, '2025-01-01', 50, NULL, NULL, NULL),
			($1, '2025-01-02', NULL, 0, 0, 0),
			($1, '2025-01-03', NULL, NULL, NULL, NULL),
			($1, '2025-01-04', 0, NULL, NULL, NULL),
			($1, '2025-01-05', NULL, 42, NULL, NULL),
			($1, '2025-01-31', 60, 100, 25.5, 80),
			($1, '2025-02-01', 999, 999, 999, 999)`, id)
		healthMetricsExec(t, pool, `INSERT INTO health_sleep
			(user_id, calendar_date, sleep_start_utc, sleep_end_utc,
			 deep_seconds, light_seconds, rem_seconds, awake_seconds, score_overall)
			SELECT $1, d::date, d::date::timestamptz, d::date::timestamptz + minutes * interval '1 minute',
			       deep, light, rem, awake, score
			FROM (VALUES
			 ('2024-12-31', 600, 600, 600, NULL, 99, 480),
			 ('2025-01-01', NULL, NULL, NULL, NULL, 70, 0),
			 ('2025-01-02', 0, NULL, NULL, NULL, NULL, 7),
			 ('2025-01-04', NULL, 90, NULL, NULL, NULL, 480),
			 ('2025-01-06', 60, NULL, 120, 600, 0, 480),
			 ('2025-01-08', NULL, NULL, NULL, 600, NULL, 0),
			 ('2025-01-09', NULL, NULL, NULL, NULL, NULL, 0),
			 ('2025-01-31', NULL, NULL, NULL, NULL, 90, 0),
			 ('2025-02-01', 600, 600, 600, NULL, 99, 480)
			) AS fixture(d, deep, light, rem, awake, score, minutes)`, id)
		healthMetricsExec(t, pool, `INSERT INTO health_readiness_scores
			(user_id, calendar_date, hrv_weekly_avg_ms) VALUES
			($1, '2024-12-31', 999), ($1, '2025-01-01', 30),
			($1, '2025-01-03', NULL), ($1, '2025-01-31', 40), ($1, '2025-02-01', 999)`, id)
		healthMetricsExec(t, pool, `INSERT INTO health_weight_entries
			(user_id, measured_at_utc, weight_g) VALUES
			($1, '2024-12-31 23:59:59Z', 999000), ($1, '2025-01-01 00:00:00Z', 70000),
			($1, '2025-01-31 23:59:59Z', 71250), ($1, '2025-02-01 00:00:00Z', 999000)`, id)
	}
	from := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2025, 1, 31, 12, 0, 0, 0, time.UTC)
	want := []database.HealthMetric{
		{Name: "rhr", Current: 60, Unit: "bpm", Points: []database.HealthMetricPoint{{Date: "2025-01-01", Value: 50}, {Date: "2025-01-04", Value: 0}, {Date: "2025-01-31", Value: 60}}},
		{Name: "hrv_rmssd", Current: 40, Unit: "ms", Points: []database.HealthMetricPoint{{Date: "2025-01-01", Value: 30}, {Date: "2025-01-31", Value: 40}}},
		{Name: "sleep_duration", Current: 3, Unit: "min", Points: []database.HealthMetricPoint{{Date: "2025-01-02", Value: 7}, {Date: "2025-01-04", Value: 1.5}, {Date: "2025-01-06", Value: 3}}},
		{Name: "sleep_score", Current: 90, Unit: "pts", Points: []database.HealthMetricPoint{{Date: "2025-01-01", Value: 70}, {Date: "2025-01-06", Value: 0}, {Date: "2025-01-31", Value: 90}}},
		{Name: "weight", Current: 71.25, Unit: "kg", Points: []database.HealthMetricPoint{{Date: "2025-01-01", Value: 70}, {Date: "2025-01-31", Value: 71.25}}},
		{Name: "steps", Current: 100, Unit: "steps", Points: []database.HealthMetricPoint{{Date: "2025-01-02", Value: 0}, {Date: "2025-01-05", Value: 42}, {Date: "2025-01-31", Value: 100}}},
		{Name: "stress", Current: 25.5, Unit: "pts", Points: []database.HealthMetricPoint{{Date: "2025-01-02", Value: 0}, {Date: "2025-01-31", Value: 25.5}}},
		{Name: "body_battery", Current: 80, Unit: "pts", Points: []database.HealthMetricPoint{{Date: "2025-01-02", Value: 0}, {Date: "2025-01-31", Value: 80}}},
	}
	got, err := db.GetHealthMetrics(context.Background(), userID, from, &to)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("sparse metrics:\n got %#v\nwant %#v", got, want)
	}
	for _, tc := range []struct {
		name string
		id   string
		from time.Time
		to   time.Time
	}{
		{"empty user", healthMetricsUser(t, pool), from, to},
		{"empty range", userID, to.AddDate(0, 1, 0), to.AddDate(0, 2, 0)},
		{"all null daily", userID, from.AddDate(0, 0, 2), from.AddDate(0, 0, 2)},
		{"all null sleep", userID, from.AddDate(0, 0, 8), from.AddDate(0, 0, 8)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := db.GetHealthMetrics(context.Background(), tc.id, tc.from, &tc.to)
			if err != nil {
				t.Fatal(err)
			}
			if got == nil || len(got) != 0 {
				t.Fatalf("want non-nil empty metrics, got %#v", got)
			}
		})
	}
}

func TestGetHealthMetricsSparseObservationTrends(t *testing.T) {
	pool := healthMetricsTestPool(t)
	db := &database.DB{Pool: pool}
	id := healthMetricsUser(t, pool)
	from := time.Date(2025, 3, 1, 0, 0, 0, 0, time.UTC)
	var rhrPoints, durationPoints, scorePoints, stepsPoints []database.HealthMetricPoint
	// Fifteen observations: the first must not enter either seven-observation
	// average. Sleep scores fall on different dates from sleep durations.
	for i := range 15 {
		date := from.AddDate(0, 0, 2*i).Format("2006-01-02")
		scoreDate := from.AddDate(0, 0, 2*i+1).Format("2006-01-02")
		rhr, duration, score, steps := 20.0, 60.0, 10.0, 0.0
		if i == 0 {
			rhr, duration, score = 10, 30, 5
		} else if i >= 8 {
			rhr, duration, score, steps = 40, 120, 30, 2
		}
		healthMetricsExec(t, pool, `INSERT INTO health_daily_summary
			(user_id, calendar_date, resting_heart_rate, total_steps) VALUES ($1, $2, $3, $4)`, id, date, int(rhr), int(steps))
		healthMetricsExec(t, pool, `INSERT INTO health_sleep
			(user_id, calendar_date, sleep_start_utc, sleep_end_utc, light_seconds, score_overall) VALUES
			($1, $2::date, $2::date::timestamptz, $2::date::timestamptz + interval '8 hours', $3, NULL),
			($1, $4::date, $4::date::timestamptz, $4::date::timestamptz, NULL, $5)`,
			id, date, int(duration*60), scoreDate, int(score))
		rhrPoints = append(rhrPoints, database.HealthMetricPoint{Date: date, Value: rhr})
		durationPoints = append(durationPoints, database.HealthMetricPoint{Date: date, Value: duration})
		scorePoints = append(scorePoints, database.HealthMetricPoint{Date: scoreDate, Value: score})
		stepsPoints = append(stepsPoints, database.HealthMetricPoint{Date: date, Value: steps})
	}
	// Expected summaries are independent of buildMetricFromPoints. In particular,
	// a zero prior average keeps the steps trend zero rather than dividing by zero.
	want := []database.HealthMetric{
		{Name: "rhr", Current: 40, Unit: "bpm", Trend: 100, Points: rhrPoints},
		{Name: "sleep_duration", Current: 120, Unit: "min", Trend: 100, Points: durationPoints},
		{Name: "sleep_score", Current: 30, Unit: "pts", Trend: 200, Points: scorePoints},
		{Name: "steps", Current: 2, Unit: "steps", Points: stepsPoints},
	}
	got, err := db.GetHealthMetrics(context.Background(), id, from, new(from.AddDate(0, 0, 30)))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("observation trends:\n got %#v\nwant %#v", got, want)
	}
}
