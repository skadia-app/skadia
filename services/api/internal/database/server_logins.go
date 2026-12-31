package database

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
)

// CheckServerLogins returns an error unless server and maps name the logins
// that the setup creates in their database, each with a password of its own.
// owner is the login of the setup, empty when it is not known here. The
// addresses also go to other programs, so the short names of the logins are
// not enough. No error contains an address.
func CheckServerLogins(owner, server, maps string) error {
	passwords := map[string]string{}
	var database string
	for _, login := range []struct{ variable, url, base string }{
		{"API_DATABASE_URL", server, dbrole.API}, {"MAPWORK_DATABASE_URL", maps, dbrole.MapWork}, {"DATABASE_URL", owner, ""},
	} {
		if login.url == "" && login.base == "" {
			continue
		}
		config, err := pgxpool.ParseConfig(login.url)
		if err != nil {
			return fmt.Errorf("%s is not a valid database address", login.variable)
		}
		cfg := config.ConnConfig
		if database == "" {
			database = cfg.Database
		}
		if cfg.Database != database {
			return fmt.Errorf("%s names another database than API_DATABASE_URL", login.variable)
		}
		if login.base != "" {
			if want := dbrole.ForDatabase(login.base, database); cfg.User != want {
				return fmt.Errorf("%s has to name the login %s", login.variable, want)
			}
			if explicitPassword(login.url) == "" {
				return fmt.Errorf("%s has no password", login.variable)
			}
		}
		for other, password := range passwords {
			if sameSCRAMPassword(password, cfg.Password) {
				return fmt.Errorf("%s and %s need different passwords", other, login.variable)
			}
		}
		passwords[login.variable] = cfg.Password
	}
	return nil
}

// EnsureServerLoginPasswords gives the logins of the server processes the
// passwords of their addresses. The setup has created them without one.
func (db *DB) EnsureServerLoginPasswords(ctx context.Context, server, maps string) error {
	for _, login := range []struct{ url, base string }{{server, dbrole.API}, {maps, dbrole.MapWork}} {
		applied, err := db.ensureRestrictedPassword(ctx, login.url, login.base)
		if err == nil && !applied {
			err = errors.New("the address does not name this login with a password")
		}
		if err != nil {
			return fmt.Errorf("set the password of %s: %w", login.base, err)
		}
	}
	return nil
}
