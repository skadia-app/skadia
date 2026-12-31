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

func (db *DB) TilesRoleName() string {
	return dbrole.ForDatabase(dbrole.Tiles, db.Pool.Config().ConnConfig.Database)
}

func TilesRolePasswordFromDSN(databaseURL string) (string, bool, error) {
	return restrictedPassword(databaseURL, dbrole.Tiles)
}

// TilesPasswordMatchesOwner reports whether the tile server connection string
// carries the same password as the owner connection string. Unparsable or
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
	return tiles.ConnConfig.Password != "" && tiles.ConnConfig.Password == explicitPassword(tilesURL) &&
		sameSCRAMPassword(tiles.ConnConfig.Password, owner.ConnConfig.Password)
}

const tilesRolePasswordRetryDelay = 200 * time.Millisecond

func (db *DB) EnsureTilesRolePassword(ctx context.Context, databaseURL string) (bool, error) {
	return db.ensureRestrictedPassword(ctx, databaseURL, dbrole.Tiles)
}

// Derive the target from the connected owner database, never from a role
// name supplied by the caller. Verify the migration's direct CONNECT grant
// before changing credentials, including after a rename or restore.
func (db *DB) ensureRestrictedPassword(ctx context.Context, databaseURL, base string) (bool, error) {
	password, ok, err := restrictedPassword(databaseURL, base)
	if err != nil || !ok {
		return false, err
	}
	config, err := restrictedConfig(databaseURL, base)
	if err != nil {
		return false, err
	}
	if sameSCRAMPassword(password, db.Pool.Config().ConnConfig.Password) {
		return false, fmt.Errorf("refusing to reuse the database owner password for %s", base)
	}
	update := func() error {
		return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", LockTilesRolePassword); err != nil {
				return fmt.Errorf("lock restricted role password update: %w", err)
			}
			var database string
			var allowed bool
			if err := tx.QueryRow(ctx, `SELECT current_database(), EXISTS (
				SELECT FROM pg_database d, aclexplode(d.datacl) a JOIN pg_roles r ON r.oid = a.grantee
				WHERE d.datname = current_database() AND a.privilege_type = 'CONNECT'
				  AND r.rolname = $1 AND r.rolcanlogin
				  AND NOT (r.rolsuper OR r.rolbypassrls OR r.rolcreatedb OR r.rolcreaterole OR r.rolreplication)
			)`, config.ConnConfig.User).Scan(&database, &allowed); err != nil {
				return fmt.Errorf("check restricted database role: %w", err)
			}
			if !allowed || database != config.ConnConfig.Database {
				return fmt.Errorf("role %q does not belong to this database", config.ConnConfig.User)
			}
			return setRolePassword(ctx, tx, dbrole.ForDatabase(base, database), password)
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
	if errors.Is(err, errSCRAMIterations) && acceptsLogin(ctx, config.ConnConfig) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// acceptsLogin reports whether the database accepts the password of config.
func acceptsLogin(ctx context.Context, config *pgx.ConnConfig) bool {
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return false
	}
	_ = conn.Close(ctx)
	return true
}

// setRolePassword gives role the password. A password that is in place stays:
// a verifier with a new salt would change the role on every run.
func setRolePassword(ctx context.Context, tx pgx.Tx, role, password string) error {
	stored, err := storedRolePassword(ctx, tx, role)
	if err != nil {
		return err
	}
	verifier, err := replacementVerifier(stored, password)
	if err != nil {
		return fmt.Errorf("password of role %q: %w", role, err)
	}
	if verifier == "" {
		return nil
	}
	return setRolePasswordVerifier(ctx, tx, role, verifier)
}

// storedRolePassword returns what the server keeps as the password of role,
// "" when there is none or this login may not read it.
func storedRolePassword(ctx context.Context, tx pgx.Tx, role string) (string, error) {
	var readable bool
	if err := tx.QueryRow(ctx, `SELECT has_table_privilege('pg_catalog.pg_authid', 'SELECT')`).Scan(&readable); err != nil || !readable {
		return "", err
	}
	var stored string
	if err := tx.QueryRow(ctx, `SELECT COALESCE(rolpassword, '') FROM pg_catalog.pg_authid WHERE rolname = $1`, role).Scan(&stored); err != nil {
		return "", fmt.Errorf("read restricted role password: %w", err)
	}
	return stored, nil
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
// (scram_iterations default, SCRAM_DEFAULT_SALT_LEN). maxSCRAMIterations
// bounds the work of comparing with a stored verifier to about a second.
const (
	scramIterations    = 4096
	maxSCRAMIterations = 1_000_000
	scramSaltLen       = 16
)

// errSCRAMIterations marks a stored verifier that this server does not
// compute. Only the database can tell whether it stands for a password.
var errSCRAMIterations = errors.New("too many SCRAM iterations")

// scramSHA256Verifier computes the verifier PostgreSQL would store for
// password: "SCRAM-SHA-256$<iterations>:<salt>$<StoredKey>:<ServerKey>"
// (RFC 5802, RFC 7677). Like PostgreSQL, it normalizes the password with
// SASLprep and falls back to the raw bytes when SASLprep rejects it, so
// clients that apply the same rule log in with the original password.
func scramSHA256Verifier(password string, iterations int) (string, error) {
	salt := make([]byte, scramSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("generate SCRAM salt: %w", err)
	}
	return scramSHA256VerifierWithSalt(password, salt, iterations)
}

// replacementVerifier returns the verifier that replaces stored to make
// password valid, "" when stored already stands for it. The new one takes at
// least as many iterations, so it is never weaker; a count this server does
// not compute is an error.
func replacementVerifier(stored, password string) (string, error) {
	iterations, salt, ok := scramParameters(stored)
	if !ok {
		return scramSHA256Verifier(password, scramIterations)
	}
	if iterations > maxSCRAMIterations {
		return "", fmt.Errorf("%w: the stored one takes %d, more than %d; set it in the database", errSCRAMIterations, iterations, maxSCRAMIterations)
	}
	same, err := scramSHA256VerifierWithSalt(password, salt, iterations)
	if err != nil || hmac.Equal([]byte(same), []byte(stored)) {
		return "", err
	}
	return scramSHA256Verifier(password, max(iterations, scramIterations))
}

// scramParameters reads the iteration count and the salt of a stored
// SCRAM-SHA-256 verifier; ok is false for any other password.
func scramParameters(stored string) (iterations int, salt []byte, ok bool) {
	parameters, ok := strings.CutPrefix(stored, "SCRAM-SHA-256$")
	if !ok {
		return 0, nil, false
	}
	parameters, _, _ = strings.Cut(parameters, "$")
	count, encoded, _ := strings.Cut(parameters, ":")
	iterations, err := strconv.Atoi(count)
	if err != nil || iterations < 1 {
		return 0, nil, false
	}
	salt, err = base64.StdEncoding.DecodeString(encoded)
	return iterations, salt, err == nil && len(salt) > 0
}

func prepareSCRAMPassword(password string) string {
	prepared, err := stringprep.SASLprep.Prepare(password)
	if err != nil {
		return password
	}
	return prepared
}

func sameSCRAMPassword(a, b string) bool {
	return hmac.Equal([]byte(prepareSCRAMPassword(a)), []byte(prepareSCRAMPassword(b)))
}

func scramSHA256VerifierWithSalt(password string, salt []byte, iterations int) (string, error) {
	salted, err := pbkdf2.Key(sha256.New, prepareSCRAMPassword(password), salt, iterations, sha256.Size)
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
