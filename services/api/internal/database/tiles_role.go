package database

import (
	"context"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/xdg-go/stringprep"

	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
)

// TilesRoleName is the least-privilege login role the tile server connects
// with (dbrole.Tiles).
const TilesRoleName = dbrole.Tiles

// TilesRolePasswordFromDSN returns the password the tile server connection
// string carries for TilesRoleName. ok is false when the connection string
// names another role or has no password: the API then leaves every role
// password untouched, so a connection string that still points at the owner
// role can never change the owner's password.
func TilesRolePasswordFromDSN(databaseURL string) (password string, ok bool, err error) {
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return "", false, fmt.Errorf("parse tile server database config: %w", err)
	}
	if config.ConnConfig.User != TilesRoleName || config.ConnConfig.Password == "" {
		return "", false, nil
	}
	return config.ConnConfig.Password, true, nil
}

// TilesPasswordMatchesOwner reports whether the tile server connection string
// carries the same password as the owner connection string. That is the case
// on installations that have not generated TILES_DB_PASSWORD yet, where
// docker-compose.yml falls back to POSTGRES_PASSWORD. Unparsable or
// password-less connection strings never match.
func TilesPasswordMatchesOwner(ownerURL, tilesURL string) bool {
	owner, err := pgxpool.ParseConfig(ownerURL)
	if err != nil {
		return false
	}
	tiles, err := pgxpool.ParseConfig(tilesURL)
	if err != nil {
		return false
	}
	return tiles.ConnConfig.Password != "" &&
		hmac.Equal([]byte(tiles.ConnConfig.Password), []byte(owner.ConnConfig.Password))
}

// tilesRolePasswordRetryDelay is the pause before the single retry after a
// concurrent role update. The advisory lock only serializes API replicas of
// one database; installations that share a cluster can still update the
// cluster-wide role at the same time.
const tilesRolePasswordRetryDelay = 200 * time.Millisecond

// EnsureTilesRolePassword sets the password of TilesRoleName to the one in
// the tile server connection string. It runs on every API start, before the
// tile server is started (the tile server waits for a healthy API), so the
// role password follows TILES_DATABASE_URL without a separate rotation step.
// applied is false when the connection string does not name TilesRoleName or
// carries no password.
func (db *DB) EnsureTilesRolePassword(ctx context.Context, databaseURL string) (applied bool, err error) {
	password, ok, err := TilesRolePasswordFromDSN(databaseURL)
	if err != nil || !ok {
		return false, err
	}
	verifier, err := scramSHA256Verifier(password)
	if err != nil {
		return false, err
	}
	update := func() error {
		return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", LockTilesRolePassword); err != nil {
				return fmt.Errorf("lock tile server role password update: %w", err)
			}
			return setRolePasswordVerifier(ctx, tx, TilesRoleName, verifier)
		})
	}
	err = update()
	if isConcurrentRoleUpdate(err) {
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(tilesRolePasswordRetryDelay):
		}
		err = update()
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// isConcurrentRoleUpdate matches the error PostgreSQL raises when two
// sessions update the same pg_authid row at once.
func isConcurrentRoleUpdate(err error) bool {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	return ok && pgErr.Code == "XX000" && strings.Contains(pgErr.Message, "concurrently updated")
}

// setRolePasswordVerifier stores a SCRAM-SHA-256 verifier as the password of
// role. PostgreSQL keeps a verifier passed to ALTER ROLE ... PASSWORD as is,
// so the clear-text password never reaches the server, its statement log, or
// an error message for a failed statement.
func setRolePasswordVerifier(ctx context.Context, tx pgx.Tx, role, verifier string) error {
	var stmt string
	if err := tx.QueryRow(ctx,
		`SELECT format('ALTER ROLE %I WITH PASSWORD %L', $1::text, $2::text)`,
		role, verifier,
	).Scan(&stmt); err != nil {
		return fmt.Errorf("render role password update for %s: %w", role, err)
	}
	if _, err := tx.Exec(ctx, stmt); err != nil {
		return fmt.Errorf("alter role password for %s: %w", role, err)
	}
	return nil
}

// SCRAM-SHA-256 parameters PostgreSQL uses when it hashes a password itself
// (scram_iterations default, SCRAM_DEFAULT_SALT_LEN).
const (
	scramIterations = 4096
	scramSaltLen    = 16
)

// scramSHA256Verifier computes the verifier PostgreSQL would store for
// password: "SCRAM-SHA-256$<iterations>:<salt>$<StoredKey>:<ServerKey>"
// (RFC 5802, RFC 7677). Like PostgreSQL, it normalizes the password with
// SASLprep and falls back to the raw bytes when SASLprep rejects it, so
// clients that apply the same rule log in with the original password.
func scramSHA256Verifier(password string) (string, error) {
	salt := make([]byte, scramSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("generate SCRAM salt: %w", err)
	}
	return scramSHA256VerifierWithSalt(password, salt, scramIterations)
}

func scramSHA256VerifierWithSalt(password string, salt []byte, iterations int) (string, error) {
	prepared, err := stringprep.SASLprep.Prepare(password)
	if err != nil {
		prepared = password
	}
	salted, err := pbkdf2.Key(sha256.New, prepared, salt, iterations, sha256.Size)
	if err != nil {
		return "", fmt.Errorf("derive SCRAM salted password: %w", err)
	}
	clientKey := hmacSHA256(salted, "Client Key")
	storedKey := sha256.Sum256(clientKey)
	serverKey := hmacSHA256(salted, "Server Key")
	enc := base64.StdEncoding
	return "SCRAM-SHA-256$" + strconv.Itoa(iterations) + ":" + enc.EncodeToString(salt) +
		"$" + enc.EncodeToString(storedKey[:]) + ":" + enc.EncodeToString(serverKey), nil
}

func hmacSHA256(key []byte, msg string) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(msg))
	return mac.Sum(nil)
}
