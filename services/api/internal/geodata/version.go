package geodata

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

// Querier is implemented by *pgxpool.Pool and pgx.Tx.
type Querier interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// DB is a Querier that can open a transaction (a savepoint inside a
// transaction): *pgxpool.Pool and pgx.Tx.
type DB interface {
	Querier
	Begin(ctx context.Context) (pgx.Tx, error)
}

// VersionKey is the server_settings key of the geodata version: an integer
// bumped by every run that changed OSM tables or any geodata file. Every
// instance reloads its geodata readers when it sees a new value; clients
// append it to tile requests. It is not a registered setting: it is written
// only through BumpVersion and read past the settings cache.
const VersionKey = "geodata.version"

// AdoptedKey is the server_settings key recorded once the existing
// installation was adopted into areas (value: the adopting version). The
// geodata tasks are not claimable before it exists.
const AdoptedKey = "geodata.adopted"

// BumpVersion increments geodata.version atomically and returns the new
// value (1 on the first bump).
func BumpVersion(ctx context.Context, q Querier) (int64, error) {
	var v string
	err := q.QueryRow(ctx, `
		INSERT INTO server_settings (key, value, encrypted, updated_at)
		VALUES ($1, '1', false, now())
		ON CONFLICT (key) DO UPDATE
		   SET value = (server_settings.value::bigint + 1)::text, updated_at = now()
		RETURNING value`, VersionKey).Scan(&v)
	if err != nil {
		return 0, fmt.Errorf("bump geodata version: %w", err)
	}
	return strconv.ParseInt(v, 10, 64)
}

// ReadVersion returns geodata.version; 0 when it was never bumped.
func ReadVersion(ctx context.Context, q Querier) (int64, error) {
	var v string
	err := q.QueryRow(dbaccount.System(ctx, dbaccount.Settings), `SELECT value FROM server_settings WHERE key = $1`, VersionKey).Scan(&v)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read geodata version: %w", err)
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("parse geodata version %q: %w", v, err)
	}
	return n, nil
}

// ReadAdopted returns the value of geodata.adopted and whether it is set.
func ReadAdopted(ctx context.Context, q Querier) (string, bool, error) {
	var v string
	err := q.QueryRow(ctx, `SELECT value FROM server_settings WHERE key = $1`, AdoptedKey).Scan(&v)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read geodata adoption marker: %w", err)
	}
	return v, true, nil
}

// MarkAdopted records geodata.adopted = value.
func MarkAdopted(ctx context.Context, q Querier, value string) error {
	if _, err := q.Exec(ctx, `
		INSERT INTO server_settings (key, value, encrypted, updated_at)
		VALUES ($1, $2, false, now())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = now()`, AdoptedKey, value); err != nil {
		return fmt.Errorf("record geodata adoption: %w", err)
	}
	return nil
}
