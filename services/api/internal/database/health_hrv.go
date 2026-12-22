package database

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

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
