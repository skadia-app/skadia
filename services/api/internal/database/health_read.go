package database

import (
	"cmp"
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// errHealthProfileUnavailable means the account has no profile. A health
// answer must not replace its zone by UTC or leave out its height.
var errHealthProfileUnavailable = errors.New("health profile of the account is not available")

// healthRead is the account-bound, read-only snapshot of one health answer.
// Its readers run one after another on tx and never use the pool.
type healthRead struct {
	tx      pgx.Tx
	userID  string
	profile *requestAccountProfile
}

// healthValue returns what read found in one snapshot under the request role,
// and nothing of it when the read or the commit failed.
func healthValue[T any](ctx context.Context, db *DB, userID string, read func(*healthRead) (T, error)) (T, error) {
	var result T
	err := db.withRequestReadSnapshot(ctx, userID, func(tx pgx.Tx, accountID string) (err error) {
		result, err = read(&healthRead{tx: tx, userID: accountID})
		return err
	})
	if err != nil {
		var none T
		return none, err
	}
	return result, nil
}

// accountProfile reads the zone and the height of the bound account once per
// snapshot (readRequestAccountProfile). Unlike that reader it does not answer
// for an account without a row.
func (r *healthRead) accountProfile(ctx context.Context) (requestAccountProfile, error) {
	if r.profile != nil {
		return *r.profile, nil
	}
	profile, err := readRequestAccountProfile(ctx, r.tx)
	if err != nil {
		return requestAccountProfile{}, err
	}
	if profile.StoredTimeZone == nil {
		return requestAccountProfile{}, errHealthProfileUnavailable
	}
	r.profile = &profile
	return profile, nil
}

// dateRange returns the bounds of a health list. A missing bound defaults to
// the last month up to the present day of the account. The defaults are
// dates, so the whole of that day counts, also a reading of this second.
func (r *healthRead) dateRange(ctx context.Context, from, to string) (first, last string, err error) {
	if from != "" && to != "" {
		return from, to, nil
	}
	profile, err := r.accountProfile(ctx)
	if err != nil {
		return "", "", err
	}
	now := time.Now().In(profile.Location)
	return cmp.Or(from, now.AddDate(0, -1, 0).Format(time.DateOnly)), cmp.Or(to, now.Format(time.DateOnly)), nil
}

// lastDay returns an explicit upper bound unchanged, including 0001-01-01.
// Only nil defaults to the present day of the account in this snapshot.
func (r *healthRead) lastDay(ctx context.Context, to *time.Time) (time.Time, error) {
	if to != nil {
		return *to, nil
	}
	profile, err := r.accountProfile(ctx)
	if err != nil {
		return time.Time{}, err
	}
	now := time.Now().In(profile.Location)
	return time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC), nil
}

// listHealth returns the rows of one health table between two bounds.
func listHealth[T any](ctx context.Context, r *healthRead, h healthRows[T], from, to string) ([]T, error) {
	from, to, err := r.dateRange(ctx, from, to)
	if err != nil {
		return nil, err
	}
	profile, err := h.profileOf(ctx, r)
	if err != nil {
		return nil, err
	}
	return h.between(ctx, r.tx, requestPrefix(r.tx), profile, r.userID, from, to)
}

// latestHealth returns the last row of one health table, nil if there is none.
func latestHealth[T any](ctx context.Context, r *healthRead, h healthRows[T]) (*T, error) {
	profile, err := h.profileOf(ctx, r)
	if err != nil {
		return nil, err
	}
	return h.latest(ctx, r.tx, profile, r.userID)
}

// getHealthList is listHealth in a snapshot of its own.
func getHealthList[T any](ctx context.Context, db *DB, userID string, h healthRows[T], from, to string) ([]T, error) {
	return healthValue(ctx, db, userID, func(r *healthRead) ([]T, error) { return listHealth(ctx, r, h, from, to) })
}
