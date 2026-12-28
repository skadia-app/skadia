package database

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

// requestPrefix keeps legacy reads explicitly in public. Managed sessions
// resolve through their protected views before reaching public.
func requestPrefix(tx interface{ Conn() *pgx.Conn }) string {
	if dbaccount.Bound(tx) {
		return ""
	}
	return "public."
}

// requestAccountProfile holds the fields of its own account that a reader
// under the request role may see. The role has no privilege on users.
type requestAccountProfile struct {
	// TimeZone is the IANA name of the account zone, UTC when the account has
	// none that this process knows (accountZone).
	TimeZone string
	// Location is TimeZone as a location, for the local day of an instant.
	Location *time.Location
	// StoredTimeZone is the zone name as the account stores it, for rules
	// that the database evaluates. It is nil when the account has no row.
	StoredTimeZone *string
	// HeightCm is nil when the account has no height.
	HeightCm *int
}

// readRequestAccountProfile reads the profile of the account that tx is bound
// to. tx is a transaction of withRequestTx or withRequestReadSnapshot; in a
// snapshot the profile belongs to the same state of the database as everything
// else read there.
//
// An account without a row has the zone UTC and no height, like
// ReadAccountTimeZone, and no stored zone name: a reader that must not answer
// for such an account checks StoredTimeZone. Every other failure is returned,
// also a refusal by the database: UTC and a missing height never stand for a
// profile that could not be read.
func readRequestAccountProfile(ctx context.Context, tx pgx.Tx) (requestAccountProfile, error) {
	var zone *string
	var height *int
	err := tx.QueryRow(ctx, `SELECT timezone, height_cm FROM `+requestPrefix(tx)+`skadia_account_profile`).Scan(&zone, &height)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return requestAccountProfile{}, fmt.Errorf("read request account profile: %w", err)
	}
	profile := requestAccountProfile{StoredTimeZone: zone, HeightCm: height}
	profile.TimeZone, profile.Location = accountZone(zone)
	return profile, nil
}
