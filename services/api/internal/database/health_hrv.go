package database

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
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

// AccountTimeZone returns the zone of the account (users.timezone), UTC when
// it is unset or unknown.
func (db *DB) AccountTimeZone(ctx context.Context, userID string) (string, error) {
	var zone *string
	err := db.Pool.QueryRow(ctx, `SELECT timezone FROM users WHERE id = $1`, userID).Scan(&zone)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("read account time zone: %w", err)
	}
	if zone == nil || *zone == "" {
		return "UTC", nil
	}
	if _, err := time.LoadLocation(*zone); err != nil {
		return "UTC", nil
	}
	return *zone, nil
}
