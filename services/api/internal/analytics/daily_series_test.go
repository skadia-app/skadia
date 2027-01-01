package analytics

import (
	"context"
	"encoding/json"
	"math"
	"reflect"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// seriesUser returns a new account whose zone is far from UTC.
func seriesUser(t *testing.T, db *database.DB) string {
	t.Helper()
	uid := uuid.New().String()
	seriesExec(t, db, `INSERT INTO users (id, username, timezone) VALUES ($1::uuid, 'series_' || left($1::uuid::text, 8), 'Pacific/Kiritimati')`, uid)
	t.Cleanup(func() {
		for _, table := range []string{"analytics_cache", "health_daily_summary", "health_spo2_snapshots", "health_sleep", "health_snapshots"} {
			if _, err := db.Pool.Exec(context.Background(), "DELETE FROM "+table+" WHERE user_id = $1", uid); err != nil {
				t.Errorf("cleanup %s: %v", table, err)
			}
		}
		if _, err := db.Pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, uid); err != nil {
			t.Errorf("cleanup user: %v", err)
		}
	})
	return uid
}

func seriesExec(t *testing.T, db *database.DB, sql, uid string) {
	t.Helper()
	if _, err := db.Pool.Exec(t.Context(), sql, uid); err != nil {
		t.Fatal(err)
	}
}

// seriesDay returns the account's calendar day that many days ago.
func seriesDay(t *testing.T, db *database.DB, ago int) string {
	t.Helper()
	var day string
	if err := db.Pool.QueryRow(t.Context(), `SELECT ((now() AT TIME ZONE 'Pacific/Kiritimati')::date - $1::int)::text`, ago).Scan(&day); err != nil {
		t.Fatal(err)
	}
	return day
}

const (
	seedRestingHR = `
		INSERT INTO health_daily_summary (user_id, calendar_date, resting_heart_rate, source_type)
		SELECT $1::uuid, (now() AT TIME ZONE 'Pacific/Kiritimati')::date - d, CASE d WHEN 2 THEN 75 ELSE 50 + d % 3 END, 'garmin'
		FROM generate_series(1, 30) d`
	// 01:00 and 05:00 in the account zone, still the day before in UTC.
	seedSpO2 = `
		INSERT INTO health_spo2_snapshots (user_id, measured_at_utc, spo2_pct, source_type)
		SELECT $1::uuid, ((now() AT TIME ZONE 'Pacific/Kiritimati')::date - d + h) AT TIME ZONE 'Pacific/Kiritimati',
		       CASE d WHEN 2 THEN 82 ELSE 95 + d % 3 END + CASE h WHEN time '01:00' THEN -1 ELSE 1 END, 'garmin'
		FROM generate_series(1, 30) d, (VALUES (time '01:00'), (time '05:00')) r(h)`
	seedSleepAndHRV = `
		WITH sleep AS (
			INSERT INTO health_sleep (user_id, calendar_date, sleep_start_utc, sleep_end_utc, score_overall, source_type)
			SELECT $1::uuid, day, day::timestamp AT TIME ZONE 'UTC', (day::timestamp + interval '7 hours') AT TIME ZONE 'UTC', 60 + d, 'garmin'
			FROM generate_series(1, 20) d, LATERAL (SELECT (now() AT TIME ZONE 'Pacific/Kiritimati')::date - d) x(day)
		)
		INSERT INTO health_snapshots (user_id, measured_at_utc, rmssd_ms, source_type)
		SELECT $1::uuid, ((now() AT TIME ZONE 'Pacific/Kiritimati')::date - d + time '06:00') AT TIME ZONE 'Pacific/Kiritimati', 30 + d, 'garmin'
		FROM generate_series(1, 20) d`
)

func TestDetectAnomaliesReadsDailyValues(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	for metric, tc := range map[string]struct {
		seed  string
		value float64
	}{
		"resting_hr": {seedRestingHR, 75},
		"spo2":       {seedSpO2, 82},
	} {
		t.Run(metric, func(t *testing.T) {
			uid := seriesUser(t, db)
			seriesExec(t, db, tc.seed, uid)
			if err := DetectAnomalies(t.Context(), db, uid); err != nil {
				t.Fatal(err)
			}
			raw, err := db.GetAnalyticsCache(t.Context(), uid, anomaliesCacheKey)
			if err != nil {
				t.Fatal(err)
			}
			var got []AnomalyEntry
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			if len(got) != 1 || got[0].Date != seriesDay(t, db, 2) || len(got[0].Details) != 1 ||
				got[0].Details[0].Metric != metric || got[0].Details[0].Value != tc.value {
				t.Errorf("anomalies = %+v, want %s %g on %s", got, metric, tc.value, seriesDay(t, db, 2))
			}
		})
	}
}

func TestComputeCorrelationsReadsDailyValues(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	uid := seriesUser(t, db)
	seriesExec(t, db, seedSleepAndHRV, uid)
	if err := ComputeCorrelations(t.Context(), db, uid); err != nil {
		t.Fatal(err)
	}
	raw, err := db.GetAnalyticsCache(t.Context(), uid, correlationsCacheKey)
	if err != nil {
		t.Fatal(err)
	}
	var got CorrelationsResult
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	for _, c := range got.Correlations {
		if c.FeatureA == "sleep_score" && c.FeatureB == "hrv_rmssd" && c.LagDays == 0 {
			if c.N != 20 || c.RPearson != 1 {
				t.Errorf("correlation = %+v, want r=1 over 20 days", c)
			}
			return
		}
	}
	t.Errorf("no correlation between sleep and HRV in %+v", got)
}

func TestStrongestPerPair(t *testing.T) {
	entry := func(a, b string, lag int, r float64) CorrelationEntry {
		return CorrelationEntry{FeatureA: a, FeatureB: b, LagDays: lag, RPearson: r, AbsR: math.Abs(r)}
	}
	got := strongestPerPair([]CorrelationEntry{
		entry("sleep_score", "tss", 0, 0.2), entry("hrv_rmssd", "tss", 0, 0.3),
		entry("sleep_score", "tss", 1, 0.2), entry("hrv_rmssd", "tss", 1, -0.6),
	})
	want := []CorrelationEntry{entry("hrv_rmssd", "tss", 1, -0.6), entry("sleep_score", "tss", 0, 0.2)}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("strongest pairs = %+v, want %+v", got, want)
	}
}

func TestComputeProjectionUsesCombinedLoad(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	uid := seriesUser(t, db)
	seriesExec(t, db, `
		INSERT INTO pmc_daily (user_id, date, ctl, sport_group)
		SELECT $1::uuid, (now() AT TIME ZONE 'Pacific/Kiritimati')::date - d, CASE sport WHEN '__combined__' THEN 60 - d ELSE 5 END, sport
		FROM generate_series(1, 20) d, unnest(ARRAY['__combined__', 'cycling', 'running']) sport`, uid)
	if err := ComputeProjection(t.Context(), db, uid); err != nil {
		t.Fatal(err)
	}
	raw, err := db.GetAnalyticsCache(t.Context(), uid, projectionCacheKey)
	if err != nil {
		t.Fatal(err)
	}
	var got ProjectionResult
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.DataPoints != 20 || got.CurrentCTL == nil || *got.CurrentCTL != 59 || *got.Slope != 1 {
		t.Errorf("projection = %s, want 20 days rising by 1 to 59", raw)
	}
}

// The stored curve goes on without training for 90 days after today.
func TestCombinedLoadEndsOnAccountDay(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	uid := seriesUser(t, db)
	for _, zone := range []string{"Pacific/Kiritimati", "Pacific/Pago_Pago"} {
		if _, err := db.Pool.Exec(t.Context(), `UPDATE users SET timezone = $2 WHERE id = $1`, uid, zone); err != nil {
			t.Fatal(err)
		}
		seriesExec(t, db, `DELETE FROM pmc_daily WHERE user_id = $1`, uid)
		seriesExec(t, db, `
			INSERT INTO pmc_daily (user_id, date, tss, atl, ctl, sport_group)
			SELECT id, (now() AT TIME ZONE timezone)::date + d, 50, 50, 60 - abs(d), '__combined__'
			FROM users, generate_series(-20, 90) d WHERE id = $1`, uid)
		var today string
		if err := db.Pool.QueryRow(t.Context(), `SELECT (now() AT TIME ZONE $1)::date::text`, zone).Scan(&today); err != nil {
			t.Fatal(err)
		}
		for _, metric := range []string{"tss", "atl", "ctl"} {
			series, err := fetchDailySeries(t.Context(), db, uid, metric, 90)
			if err != nil {
				t.Fatal(err)
			}
			if days := sortedKeys(series); len(days) != 21 || days[20] != today {
				t.Errorf("%s in %s: %d days up to %s, want 21 up to %s", metric, zone, len(days), days[len(days)-1], today)
			}
		}
		if err := ComputeProjection(t.Context(), db, uid); err != nil {
			t.Fatal(err)
		}
		raw, err := db.GetAnalyticsCache(t.Context(), uid, projectionCacheKey)
		if err != nil {
			t.Fatal(err)
		}
		var got ProjectionResult
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if got.CurrentCTL == nil || *got.CurrentCTL != 60 || *got.TrendKey != "building" {
			t.Errorf("projection in %s = %s, want a rise to 60 today", zone, raw)
		}
	}
}

func TestDailySeriesQueriesRun(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	uid := seriesUser(t, db)
	for metric := range dailySeriesSQL {
		if series, err := fetchDailySeries(t.Context(), db, uid, metric, 90); err != nil || len(series) != 0 {
			t.Errorf("%s: %v, %v", metric, series, err)
		}
	}
	if _, err := fetchDailySeries(t.Context(), db, uid, "unknown", 90); err == nil {
		t.Error("unknown series accepted")
	}
}

func TestFetchDailySeriesSetKeepsReadableMetrics(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	uid := seriesUser(t, db)
	seriesExec(t, db, seedRestingHR, uid)
	set, err := fetchDailySeriesSet(t.Context(), db, uid, []string{"unknown", "resting_hr"}, 30)
	if err == nil || len(set) != 1 || len(set["resting_hr"]) == 0 {
		t.Errorf("set = %v, error = %v", set, err)
	}
}

// One series that cannot be read is reported, but the results of the others
// are still stored.
func TestInsightsSurviveAFailingSeries(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	uid := seriesUser(t, db)
	for name, tc := range map[string]struct {
		broken, cache string
		compute       func(context.Context, *database.DB, string) error
	}{
		"anomalies":    {"spo2", anomaliesCacheKey, DetectAnomalies},
		"correlations": {"atl", correlationsCacheKey, ComputeCorrelations},
	} {
		t.Run(name, func(t *testing.T) {
			query := dailySeriesSQL[tc.broken]
			dailySeriesSQL[tc.broken] = "SELECT broken"
			t.Cleanup(func() { dailySeriesSQL[tc.broken] = query })
			if err := tc.compute(t.Context(), db, uid); err == nil {
				t.Error("failing series not reported")
			}
			if raw, err := db.GetAnalyticsCache(t.Context(), uid, tc.cache); err != nil || len(raw) == 0 {
				t.Errorf("no stored result: %v", err)
			}
		})
	}
}
