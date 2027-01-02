package database

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func (db *DB) InsertMonitoringSamples(ctx context.Context, samples []model.MonitoringSample) error {
	if len(samples) == 0 {
		return nil
	}

	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback(ctx)

	// 1. Create temp staging table (unlogged, no constraints — plain heap table, NOT a hypertable)
	_, err = tx.Exec(ctx, `CREATE TEMP TABLE _hms_staging (LIKE health_monitoring_samples EXCLUDING ALL) ON COMMIT DROP`)
	if err != nil {
		return fmt.Errorf("create staging table: %w", err)
	}

	// 2. CopyFrom into staging table
	columns := []string{
		"user_id", "ts", "heart_rate", "activity_type", "intensity",
		"temperature_c", "temperature_min_c", "temperature_max_c",
		"stress", "body_battery",
		"respiration_rate", "sleep_level",
		"spo2_pct", "spo2_confidence", "wrist_temperature_c",
	}
	rows := make([][]any, len(samples))
	for i, s := range samples {
		rows[i] = []any{
			s.UserID, s.TS, s.HeartRate, s.ActivityType, s.Intensity,
			s.TemperatureC, s.TemperatureMinC, s.TemperatureMaxC,
			s.Stress, s.BodyBattery,
			s.RespirationRate, s.SleepLevel,
			s.SpO2Pct, s.SpO2Confidence, s.WristTemperatureC,
		}
	}
	_, err = tx.CopyFrom(ctx, pgx.Identifier{"_hms_staging"}, columns, pgx.CopyFromRows(rows))
	if err != nil {
		return fmt.Errorf("copy to staging: %w", err)
	}

	// 3. Upsert from staging into real table — COALESCE preserves existing non-NULL values.
	// Oxygen value and confidence belong to one reading: the higher value counts,
	// then the higher confidence. GREATEST ignores NULL.
	_, err = tx.Exec(ctx, `
		INSERT INTO health_monitoring_samples (
			user_id, ts, heart_rate, activity_type, intensity,
			temperature_c, temperature_min_c, temperature_max_c,
			stress, body_battery,
			respiration_rate, sleep_level,
			spo2_pct, spo2_confidence, wrist_temperature_c
		)
		SELECT
			user_id, ts, heart_rate, activity_type, intensity,
			temperature_c, temperature_min_c, temperature_max_c,
			stress, body_battery,
			respiration_rate, sleep_level,
			spo2_pct, spo2_confidence, wrist_temperature_c
		FROM _hms_staging
		WHERE true
		ON CONFLICT (user_id, ts) DO UPDATE SET
			heart_rate          = COALESCE(EXCLUDED.heart_rate,          health_monitoring_samples.heart_rate),
			activity_type       = COALESCE(EXCLUDED.activity_type,       health_monitoring_samples.activity_type),
			intensity           = COALESCE(EXCLUDED.intensity,           health_monitoring_samples.intensity),
			temperature_c       = COALESCE(EXCLUDED.temperature_c,       health_monitoring_samples.temperature_c),
			temperature_min_c   = COALESCE(EXCLUDED.temperature_min_c,   health_monitoring_samples.temperature_min_c),
			temperature_max_c   = COALESCE(EXCLUDED.temperature_max_c,   health_monitoring_samples.temperature_max_c),
			stress              = COALESCE(EXCLUDED.stress,              health_monitoring_samples.stress),
			body_battery        = COALESCE(EXCLUDED.body_battery,        health_monitoring_samples.body_battery),
			respiration_rate    = COALESCE(EXCLUDED.respiration_rate,    health_monitoring_samples.respiration_rate),
			sleep_level         = COALESCE(EXCLUDED.sleep_level,         health_monitoring_samples.sleep_level),
			spo2_pct            = GREATEST(EXCLUDED.spo2_pct, health_monitoring_samples.spo2_pct),
			spo2_confidence     = CASE
				WHEN EXCLUDED.spo2_pct IS NULL OR EXCLUDED.spo2_pct < health_monitoring_samples.spo2_pct
					THEN health_monitoring_samples.spo2_confidence
				WHEN EXCLUDED.spo2_pct = health_monitoring_samples.spo2_pct
					THEN GREATEST(EXCLUDED.spo2_confidence, health_monitoring_samples.spo2_confidence)
				ELSE EXCLUDED.spo2_confidence END,
			wrist_temperature_c = COALESCE(EXCLUDED.wrist_temperature_c, health_monitoring_samples.wrist_temperature_c)
	`)
	if err != nil {
		return fmt.Errorf("upsert from staging: %w", err)
	}

	return tx.Commit(ctx)
}

// SupplementMonitoringSamples adds the pulse, body battery and oxygen that a
// platform names for one day of an account. Other fields are ignored. A value is
// left out if one of its kind already stands in the same minute, whatever its
// source: the platform only fills gaps. The result is how many values were added.
//
// What is already stored is read first, because that decompresses nothing. A day
// without a gap is therefore not written to, and one with gaps can decompress only
// samples of this account. The lock keeps two runs from filling the same gap.
// InsertMonitoringSamples does not take it: values of a device are stored next to
// those of the platform, and at the same time the rules there apply.
func (db *DB) SupplementMonitoringSamples(ctx context.Context, userID string, day []model.MonitoringSample) (added int, err error) {
	if len(day) == 0 {
		return 0, nil
	}
	day = slices.SortedStableFunc(slices.Values(day), func(a, b model.MonitoringSample) int { return a.TS.Compare(b.TS) })
	from := day[0].TS.Truncate(time.Minute)
	to := day[len(day)-1].TS.Truncate(time.Minute).Add(time.Minute)
	err = db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "health_monitoring:"+userID); err != nil {
			return fmt.Errorf("lock monitoring samples: %w", err)
		}
		if err := forceCustomPlanTx(ctx, tx); err != nil {
			return err
		}
		taken, err := monitoringMinutes(ctx, tx, userID, from, to)
		if err != nil {
			return err
		}
		var times []time.Time
		var pulse, battery, oxygen []*int16
		for _, s := range day {
			minute := s.TS.Truncate(time.Minute).Unix()
			free := func(kind int, value *int16) *int16 {
				slot := monitoringSlot{minute, kind}
				if value == nil || taken[slot] {
					return nil
				}
				taken[slot] = true
				added++
				return value
			}
			before := added
			p, b, o := free(0, s.HeartRate), free(1, s.BodyBattery), free(2, s.SpO2Pct)
			if added > before {
				times, pulse, battery, oxygen = append(times, s.TS), append(pulse, p), append(battery, b), append(oxygen, o)
			}
		}
		if added == 0 {
			return nil
		}
		// The time can belong to a stored sample without this value.
		if _, err := tx.Exec(ctx, `
			INSERT INTO health_monitoring_samples (user_id, ts, heart_rate, body_battery, spo2_pct)
			SELECT $1, ts, heart_rate, body_battery, spo2_pct
			FROM unnest($2::timestamptz[], $3::smallint[], $4::smallint[], $5::smallint[]) AS sample(ts, heart_rate, body_battery, spo2_pct)
			ORDER BY ts
			ON CONFLICT (user_id, ts) DO UPDATE SET
				heart_rate   = COALESCE(health_monitoring_samples.heart_rate,   EXCLUDED.heart_rate),
				body_battery = COALESCE(health_monitoring_samples.body_battery, EXCLUDED.body_battery),
				spo2_pct     = COALESCE(health_monitoring_samples.spo2_pct,     EXCLUDED.spo2_pct)
		`, userID, times, pulse, battery, oxygen); err != nil {
			return fmt.Errorf("supplement monitoring samples: %w", err)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return added, nil
}

// monitoringSlot is a minute of the clock for one kind of value.
type monitoringSlot struct {
	minute int64 // start in Unix seconds
	kind   int   // 0 pulse, 1 body battery, 2 oxygen
}

// monitoringMinutes returns the minutes before to, from from on, that have a
// value, for each kind.
func monitoringMinutes(ctx context.Context, tx pgx.Tx, userID string, from, to time.Time) (map[monitoringSlot]bool, error) {
	rows, err := tx.Query(ctx, `
		SELECT ts, ARRAY[heart_rate IS NOT NULL, body_battery IS NOT NULL, spo2_pct IS NOT NULL]
		FROM health_monitoring_samples
		WHERE user_id = $1 AND ts >= $2 AND ts < $3
	`, userID, from, to)
	if err != nil {
		return nil, fmt.Errorf("query monitoring minutes: %w", err)
	}
	taken := map[monitoringSlot]bool{}
	var at time.Time
	var has []bool
	_, err = pgx.ForEachRow(rows, []any{&at, &has}, func() error {
		for kind, there := range has {
			if there {
				taken[monitoringSlot{at.Truncate(time.Minute).Unix(), kind}] = true
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read monitoring minutes: %w", err)
	}
	return taken, nil
}

func (db *DB) GetMonitoringSamples(ctx context.Context, userID string, from, to time.Time) ([]model.MonitoringSample, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT user_id, ts, heart_rate, activity_type, intensity,
		       temperature_c, temperature_min_c, temperature_max_c,
		       stress, body_battery,
		       respiration_rate, sleep_level,
		       spo2_pct, spo2_confidence, wrist_temperature_c
		FROM health_monitoring_samples
		WHERE user_id = $1 AND ts BETWEEN $2 AND $3
		ORDER BY ts
	`, userID, from, to)
	if err != nil {
		return nil, fmt.Errorf("query monitoring samples: %w", err)
	}
	return scanMonitoringSamples(rows)
}

// GetMonitoringSamplesBucketed combines the samples between two instants per
// period: 15m, 1h or 1d, the calendar day of the account. A day is named by its
// midnight in UTC and has no result if all its values are missing.
func (db *DB) GetMonitoringSamplesBucketed(ctx context.Context, userID string, from, to time.Time, bucket string) ([]model.MonitoringSample, error) {
	var period, having string
	args := []any{userID, from, to}
	switch bucket {
	case "15m":
		period = `time_bucket('15 minutes', ts)`
	case "1h":
		period = `time_bucket('1 hour', ts)`
	case "1d":
		zone, err := db.AccountTimeZone(ctx, userID)
		if err != nil {
			return nil, err
		}
		args = append(args, zone)
		period = `date_trunc('day', ts AT TIME ZONE $4::text) AT TIME ZONE 'UTC'`
		having = `HAVING num_nonnulls(min(heart_rate), min(temperature_c), min(temperature_min_c), min(temperature_max_c),
		       min(stress), min(body_battery), min(respiration_rate), min(spo2_pct), min(wrist_temperature_c)) > 0`
	default:
		return nil, fmt.Errorf("unknown monitoring bucket %q", bucket)
	}
	rows, err := db.Pool.Query(ctx, `
		SELECT $1::UUID AS user_id,
		       `+period+` AS period,
		       avg(heart_rate)::SMALLINT, NULL::SMALLINT, NULL::SMALLINT,
		       avg(temperature_c)::REAL, min(temperature_min_c)::REAL, max(temperature_max_c)::REAL,
		       avg(stress)::SMALLINT, min(body_battery)::SMALLINT,
		       avg(respiration_rate)::REAL, NULL::SMALLINT,
		       avg(spo2_pct)::SMALLINT, NULL::SMALLINT, avg(wrist_temperature_c)::REAL
		FROM health_monitoring_samples
		WHERE user_id = $1 AND ts BETWEEN $2 AND $3
		GROUP BY period
		`+having+`
		ORDER BY period
	`, args...)
	if err != nil {
		return nil, fmt.Errorf("query bucketed monitoring: %w", err)
	}
	return scanMonitoringSamples(rows)
}

// GetMonitoringDaily combines the samples of each calendar day of the account
// from first to last, which are dates at midnight in UTC.
func (db *DB) GetMonitoringDaily(ctx context.Context, userID string, first, last time.Time) ([]model.MonitoringSample, error) {
	// Midnight in the account zone can occur twice or not at all. A window that
	// covers the days in every zone contains them completely, and the cut days at
	// its ends are left out.
	const maxZoneOffset = 14 * time.Hour
	days, err := db.GetMonitoringSamplesBucketed(ctx, userID, first.Add(-maxZoneOffset), last.Add(24*time.Hour+maxZoneOffset), "1d")
	if err != nil {
		return nil, err
	}
	days = slices.DeleteFunc(days, func(day model.MonitoringSample) bool {
		return day.TS.Before(first) || day.TS.After(last)
	})
	if len(days) == 0 {
		return nil, nil // as without any sample in the window
	}
	return days, nil
}

// scanMonitoringSamples reads the rows of a query that selects all columns of
// a sample in the order of the table, and closes them.
func scanMonitoringSamples(rows pgx.Rows) ([]model.MonitoringSample, error) {
	defer rows.Close()

	var results []model.MonitoringSample
	for rows.Next() {
		var s model.MonitoringSample
		if err := rows.Scan(
			&s.UserID, &s.TS, &s.HeartRate, &s.ActivityType, &s.Intensity,
			&s.TemperatureC, &s.TemperatureMinC, &s.TemperatureMaxC,
			&s.Stress, &s.BodyBattery,
			&s.RespirationRate, &s.SleepLevel,
			&s.SpO2Pct, &s.SpO2Confidence, &s.WristTemperatureC,
		); err != nil {
			return nil, fmt.Errorf("scan monitoring sample: %w", err)
		}
		results = append(results, s)
	}
	return results, rows.Err()
}
