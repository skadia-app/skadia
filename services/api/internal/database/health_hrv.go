package database

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

type healthReader interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// HRVDay is the HRV value that counts for a calendar day, see the SQL function
// health_hrv_days. RmssdMS is nil on a day with only a weekly mean.
type HRVDay struct {
	Day           time.Time
	RmssdMS       *float64
	MeasuredAtUTC *time.Time
	SourceType    *string
	SeriesKind    *string
	WeeklyAvgMS   *float64
	WeeklySource  *string
}

// HRVDays returns the days from..to (YYYY-MM-DD or a time.Time) in ascending
// order. zone is the account zone, before an optional upper bound for the
// time of the readings.
func HRVDays(ctx context.Context, q healthReader, userID string, from, to any, zone string, before *time.Time) ([]HRVDay, error) {
	rows, err := q.Query(ctx, `SELECT * FROM health_hrv_days($1, $2::date, $3::date, $4, $5)`, userID, from, to, zone, before)
	if err != nil {
		return nil, fmt.Errorf("query hrv days: %w", err)
	}
	days, err := pgx.CollectRows(rows, pgx.RowToStructByPos[HRVDay])
	if err != nil {
		return nil, fmt.Errorf("read hrv days: %w", err)
	}
	return days, nil
}

// RecentHRVByDay returns the HRV value of each of the last days that has one,
// up to today in the account zone.
func (db *DB) RecentHRVByDay(ctx context.Context, userID string, days int) (map[string]float64, error) {
	now, err := db.AccountNow(ctx, userID)
	if err != nil {
		return nil, err
	}
	found, err := HRVDays(ctx, db.Pool, userID, now.AddDate(0, 0, 1-days).Format(time.DateOnly), now.Format(time.DateOnly), now.Location().String(), nil)
	if err != nil {
		return nil, err
	}
	values := make(map[string]float64, len(found))
	for _, d := range found {
		if d.RmssdMS != nil {
			values[d.Day.Format(time.DateOnly)] = *d.RmssdMS
		}
	}
	return values, nil
}

// GetHealthHRV returns the HRV series of the user in one account-bound
// snapshot, see ReadHealthHRV. An empty bound defaults as in
// healthRead.dateRange.
func (db *DB) GetHealthHRV(ctx context.Context, userID, from, to string) ([]model.HealthHRVEntry, error) {
	return healthValue(ctx, db, userID, func(r *healthRead) ([]model.HealthHRVEntry, error) {
		from, to, err := r.dateRange(ctx, from, to)
		if err != nil {
			return nil, err
		}
		profile, err := r.accountProfile(ctx)
		if err != nil {
			return nil, err
		}
		return ReadHealthHRV(ctx, r.tx, r.userID, profile.TimeZone, from, to)
	})
}

// ReadHealthHRV returns every single reading, a separate entry per day with a
// weekly mean, and one per day whose value is the mean of the 5-minute values
// of the night. from and to are whole calendar days (YYYY-MM-DD) or instants.
func ReadHealthHRV(ctx context.Context, q healthReader, userID, zone, from, to string) ([]model.HealthHRVEntry, error) {
	rows, err := q.Query(ctx, measurementBounds+`
		SELECT first_at, last_at,
		       CASE WHEN length($2::text)=10 THEN $2::text::date ELSE (first_at AT TIME ZONE 'UTC')::date - 1 END,
		       CASE WHEN length($3::text)=10 THEN $3::text::date ELSE (last_at AT TIME ZONE 'UTC')::date + 1 END
		FROM window_bounds WHERE $1::uuid IS NOT NULL`, userID, from, to, zone)
	if err != nil {
		return nil, fmt.Errorf("query hrv bounds: %w", err)
	}
	type window struct{ FirstAt, LastAt, FirstDay, LastDay time.Time }
	w, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[window])
	if err != nil {
		return nil, fmt.Errorf("read hrv bounds: %w", err)
	}
	days, err := HRVDays(ctx, q, userID, w.FirstDay, w.LastDay, zone, nil)
	if err != nil {
		return nil, err
	}

	rows, err = q.Query(ctx, measurementBounds+`
		SELECT `+localDay+`, user_id, measured_at_utc, rmssd_ms, sdrr_ms,
		       avg_heart_rate_bpm, spo2_pct, respiration_brpm, stress_level, title,
		       time_of_day, source_type, extra_data, created_at
		FROM health_snapshots CROSS JOIN window_bounds`+localDayJoin+measurementFilter+`
		  -- A row that only carries the weekly mean is no reading.
		  AND NOT (num_nonnulls(rmssd_ms, sdrr_ms, avg_heart_rate_bpm, spo2_pct, respiration_brpm, stress_level) = 0
		           AND COALESCE(extra_data ? 'weekly_avg_ms', false))`, userID, from, to, zone)
	if err != nil {
		return nil, fmt.Errorf("query health hrv: %w", err)
	}
	entries, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.HealthHRVEntry, error) {
		e := model.HealthHRVEntry{SeriesKind: model.HRVSnapshot}
		err := row.Scan(&e.CalendarDate, &e.UserID, &e.MeasuredAtUTC, &e.RmssdMS, &e.SdrrMS,
			&e.AvgHeartRateBPM, &e.SpO2Pct, &e.RespirationBRPM, &e.StressLevel, &e.Title,
			&e.TimeOfDay, &e.SourceType, &e.ExtraData, &e.CreatedAt)
		return e, err
	})
	if err != nil {
		return nil, fmt.Errorf("read health hrv: %w", err)
	}

	dayValue := make(map[string]time.Time, len(days))
	// Bounds given as days are applied by HRVDays, instants here.
	inWindow := func(at time.Time) bool {
		return (len(from) == len(time.DateOnly) || !at.Before(w.FirstAt)) &&
			(len(to) == len(time.DateOnly) || !at.After(w.LastAt))
	}
	for _, d := range days {
		if d.RmssdMS != nil && *d.SeriesKind == model.HRVSnapshot {
			dayValue[d.Day.Format(time.DateOnly)] = *d.MeasuredAtUTC
		}
		for _, e := range d.entries(userID) {
			if e.SeriesKind != model.HRVSnapshot && inWindow(e.MeasuredAtUTC) {
				entries = append(entries, e)
			}
		}
	}
	for i := range entries {
		if e := &entries[i]; e.SeriesKind == model.HRVSnapshot {
			at, ok := dayValue[e.CalendarDate]
			e.IsDayValue = ok && at.Equal(e.MeasuredAtUTC)
		}
	}
	slices.SortStableFunc(entries, func(a, b model.HealthHRVEntry) int { return a.MeasuredAtUTC.Compare(b.MeasuredAtUTC) })
	return entries, nil
}

// hrvDaysAround returns the days on which a reading taken at the given instant
// can count. Its local day differs from the UTC day by at most one.
func hrvDaysAround(ctx context.Context, q healthReader, userID, zone string, at time.Time) ([]HRVDay, error) {
	return HRVDays(ctx, q, userID, at.UTC().AddDate(0, 0, -1), at.UTC().AddDate(0, 0, 1), zone, nil)
}

// IsHRVDayValue reports whether the single reading taken at the given instant is
// the value of its calendar day.
func IsHRVDayValue(ctx context.Context, q healthReader, userID, zone string, at time.Time) (bool, error) {
	days, err := hrvDaysAround(ctx, q, userID, zone, at)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(days, func(d HRVDay) bool {
		return d.RmssdMS != nil && *d.SeriesKind == model.HRVSnapshot && d.MeasuredAtUTC.Equal(at.Truncate(time.Microsecond))
	}), nil
}

// entries returns the value of the day and the weekly mean as series entries.
func (d HRVDay) entries(userID string) []model.HealthHRVEntry {
	var out []model.HealthHRVEntry
	day := d.Day.Format(time.DateOnly)
	if d.WeeklyAvgMS != nil {
		e := model.HealthHRVEntry{CalendarDate: day, SeriesKind: model.HRVWeeklyAvg, WeeklyAvgMS: d.WeeklyAvgMS}
		e.UserID, e.MeasuredAtUTC, e.SourceType = userID, d.Day, *d.WeeklySource
		out = append(out, e)
	}
	if d.RmssdMS != nil {
		e := model.HealthHRVEntry{CalendarDate: day, SeriesKind: *d.SeriesKind, IsDayValue: true}
		e.UserID, e.MeasuredAtUTC, e.RmssdMS, e.SourceType = userID, *d.MeasuredAtUTC, d.RmssdMS, *d.SourceType
		out = append(out, e)
	}
	return out
}

// dayOnly reports whether only the day of the value is known. The time it is
// stored with then has no meaning.
func (d HRVDay) dayOnly(ctx context.Context, q healthWriter, userID string) (only bool, err error) {
	if *d.SeriesKind != model.HRVSnapshot {
		return false, nil
	}
	if err := q.QueryRow(ctx, `SELECT health_date_only(measured_at_utc, metric_meta, source_type) FROM health_snapshots
		WHERE user_id = $1 AND measured_at_utc = $2`, userID, d.MeasuredAtUTC).Scan(&only); err != nil {
		return false, fmt.Errorf("read whether the hrv has a time: %w", err)
	}
	return only, nil
}

// latestHealthHRV returns the newer of the last value of a day and the last
// weekly mean, on the same day the value of the day. It looks up the last
// readings first so that only their days are evaluated.
func latestHealthHRV(ctx context.Context, r *healthRead) (*model.HealthHRVEntry, error) {
	profile, err := r.accountProfile(ctx)
	if err != nil {
		return nil, err
	}
	var last *time.Time
	if err := r.tx.QueryRow(ctx, `SELECT GREATEST(
			(SELECT measured_at_utc FROM health_snapshots WHERE user_id = $1
			  AND (rmssd_ms > 0 OR jsonb_path_exists(extra_data, '$.weekly_avg_ms ? (@ > 0)')) ORDER BY measured_at_utc DESC LIMIT 1),
			(SELECT ts FROM health_hrv_night_values WHERE user_id = $1 AND rmssd_ms > 0 ORDER BY ts DESC LIMIT 1),
			(SELECT calendar_date::timestamp AT TIME ZONE 'UTC' FROM health_readiness_scores
			  WHERE user_id = $1 AND hrv_weekly_avg_ms > 0 ORDER BY calendar_date DESC LIMIT 1))`,
		r.userID).Scan(&last); err != nil {
		return nil, fmt.Errorf("find latest hrv: %w", err)
	}
	if last == nil {
		return nil, nil
	}
	days, err := hrvDaysAround(ctx, r.tx, r.userID, profile.TimeZone, *last)
	if err != nil {
		return nil, err
	}
	for _, d := range slices.Backward(days) {
		// The value of the day comes last.
		if entries := d.entries(r.userID); len(entries) > 0 {
			return &entries[len(entries)-1], nil
		}
	}
	return nil, nil
}
