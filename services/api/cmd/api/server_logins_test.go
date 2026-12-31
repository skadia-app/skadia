package main

import (
	"bytes"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// serverLoginURL is the address of a login of the server, with its full name.
func serverLoginURL(t *testing.T, dsn, base string) string {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("invalid test URL")
	}
	u.User = url.UserPassword(dbrole.ForDatabase(base, strings.TrimPrefix(u.Path, "/")), uuid.NewString())
	return u.String()
}

// The setup prepares the logins of the server, and a further one changes
// nothing.
func TestSetupCommandServerLogins(t *testing.T) {
	dsn := testdb.EmptyDSN(t)
	logins := config.DatabaseLogins{Server: serverLoginURL(t, dsn, dbrole.API), Maps: serverLoginURL(t, dsn, dbrole.MapWork), Readonly: loginURL(t, dsn, dbrole.Readonly)}
	for key, value := range map[string]string{
		"DATABASE_URL": dsn, "API_DATABASE_URL": logins.Server, "MAPWORK_DATABASE_URL": logins.Maps, "READONLY_DATABASE_URL": logins.Readonly,
		"TILES_DATABASE_URL": "", "DEV_AUTH": "false", "SKADIA_ACCOUNT_MODE": "strict", "SKADIA_TEST_DATABASE_LOGINS": "1",
	} {
		t.Setenv(key, value)
	}
	var log bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&log, nil)))
	t.Cleanup(func() { slog.SetDefault(before) })
	setup := func(want int) {
		t.Helper()
		if code := runSetupCLI(nil); code != want {
			t.Fatalf("setup exit code %d: %s", code, &log)
		}
	}

	t.Setenv("API_DATABASE_URL", loginURL(t, dsn, dbrole.API))
	setup(1)
	if !strings.Contains(log.String(), "API_DATABASE_URL has to name the login skadia_api_") {
		t.Errorf("no advice for a short name: %s", &log)
	}
	t.Setenv("API_DATABASE_URL", logins.Server)
	setup(0)
	admin, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	want := setupState(t, admin)
	setup(0)
	if !slices.Equal(setupState(t, admin), want) {
		t.Error("a further setup changed the installation")
	}
	for _, address := range []string{dsn, logins.Server, logins.Maps, logins.Readonly} {
		u, _ := url.Parse(address)
		if password, _ := u.User.Password(); password != "skadia" && strings.Contains(log.String(), password) {
			t.Error("the log contains a password")
		}
	}
}
