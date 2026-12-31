package database

import (
	"context"
	"errors"
	"fmt"
	"net/url"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
)

const readonlyPasswordPlaceholder = "skadia_readonly_password"

// A legacy username is a configuration alias only. Never connect as the
// shared login, even when the cluster still accepts its password.
func restrictedConfig(databaseURL, base string) (*pgxpool.Config, error) {
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("parse %s database config: %w", base, err)
	}
	cfg := config.ConnConfig
	if cfg.User == base {
		cfg.User = dbrole.ForDatabase(base, cfg.Database)
	}
	if base == dbrole.Readonly && cfg.Password == readonlyPasswordPlaceholder {
		return nil, fmt.Errorf("refusing to use placeholder password for the readonly role")
	}
	return config, nil
}

// Only provision a login from an explicit password. The driver also reads
// ambient credentials (PGPASSWORD and password files) for connections.
func explicitPassword(databaseURL string) string {
	u, err := url.Parse(databaseURL)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
		return ""
	}
	if q := u.Query(); q.Has("password") {
		return q.Get("password")
	}
	password, _ := u.User.Password()
	return password
}

func restrictedPassword(databaseURL, base string) (string, bool, error) {
	config, err := restrictedConfig(databaseURL, base)
	if err != nil {
		return "", false, err
	}
	cfg := config.ConnConfig
	if cfg.Database == "" || cfg.User != dbrole.ForDatabase(base, cfg.Database) || cfg.Password == "" || cfg.Password != explicitPassword(databaseURL) {
		return "", false, nil
	}
	return cfg.Password, true, nil
}

func ReadonlyRolePasswordFromDSN(databaseURL string) (string, bool, error) {
	return restrictedPassword(databaseURL, dbrole.Readonly)
}

func IsReadonlyAuthError(err error) bool {
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok {
		return pgErr.Code == "28P01"
	}
	return false
}

// ReadonlyAccessHelp tells an administrator how to give the readonly role its
// access to this database back. Backups of a database do not contain it.
func (db *DB) ReadonlyAccessHelp() string {
	database := db.Pool.Config().ConnConfig.Database
	return fmt.Sprintf("After a restore the login may lack its access to the database; as the database owner run: GRANT CONNECT ON DATABASE %s TO %s",
		pgx.Identifier{database}.Sanitize(), pgx.Identifier{dbrole.ForDatabase(dbrole.Readonly, database)}.Sanitize())
}

func (db *DB) EnsureReadonlyRolePassword(ctx context.Context, databaseURL string) error {
	_, err := db.ensureRestrictedPassword(ctx, databaseURL, dbrole.Readonly)
	return err
}
