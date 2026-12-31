package main

import (
	"bytes"
	"context"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/migrate"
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

// The setup prepares the logins of the server. A server that knows only them
// starts on the result, and a further setup next to it changes nothing.
func TestSetupCommandServerLogins(t *testing.T) {
	dsn := testdb.EmptyDSN(t)
	logins := config.DatabaseLogins{Server: serverLoginURL(t, dsn, dbrole.API), Maps: serverLoginURL(t, dsn, dbrole.MapWork), ML: serverLoginURL(t, dsn, dbrole.ML), Readonly: loginURL(t, dsn, dbrole.Readonly)}
	for key, value := range map[string]string{
		"DATABASE_URL": dsn, "API_DATABASE_URL": logins.Server, "MAPWORK_DATABASE_URL": logins.Maps, "ML_DATABASE_URL": logins.ML, "READONLY_DATABASE_URL": logins.Readonly,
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

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cfg := &config.Config{Database: logins, StorageBackend: "local", LibraryBasePath: t.TempDir()}
	db, _, _, _ := startServerDatabase(ctx, cfg, "synthetic-server", dbaccount.Strict)
	defer db.Close()
	if !prepareDatabase(ctx, db, cfg) {
		t.Fatal("server start on the prepared database")
	}
	setup(0)
	// A server that works as the owner, as every one did before.
	previous := *cfg
	previous.Database = config.DatabaseLogins{Setup: dsn, Server: dsn, Maps: dsn}
	old, _, _, _ := startServerDatabase(ctx, &previous, "synthetic-previous", dbaccount.Off)
	defer old.Close()
	if !prepareDatabase(ctx, old, &previous) {
		t.Fatal("server start as the owner")
	}
	if !slices.Equal(setupState(t, admin), want) {
		t.Error("a further setup or a server changed the installation")
	}
	next, err := pgxpool.New(ctx, logins.Server)
	if err != nil {
		t.Fatal("open the login of the server")
	}
	defer next.Close()
	if err := migrate.CheckServerLogin(ctx, next, false); err != nil {
		t.Error("the next server would not start", err)
	}
	service, err := pgxpool.New(ctx, logins.ML)
	if err != nil {
		t.Fatal("open the login of the ML service")
	}
	defer service.Close()
	if err := service.Ping(ctx); err != nil {
		t.Error("the ML service cannot log in", err)
	}
	var user, assumed, worker string
	for pool, base := range map[*pgxpool.Pool]string{db.Pool: dbrole.API, db.MapPool(): dbrole.MapWork} {
		if err := pool.QueryRow(dbaccount.System(ctx, dbaccount.Maps), "SELECT session_user, current_user, current_setting('skadia.worker_id')").Scan(&user, &assumed, &worker); err != nil ||
			!strings.HasPrefix(user, base+"_") || !strings.HasPrefix(assumed, "sk_task_maps_") || worker != "synthetic-server" {
			t.Errorf("session of %s: %s as %s for %q, %v", base, user, assumed, worker, err)
		}
	}
	if db.ReadonlyPool == nil || db.Accounts.Reports() != 0 {
		t.Error("no reader, or work without an identity", db.Accounts.ReportCounts())
	}
	for _, address := range []string{dsn, logins.Server, logins.Maps, logins.ML, logins.Readonly} {
		u, _ := url.Parse(address)
		if password, _ := u.User.Password(); password != "skadia" && strings.Contains(log.String(), password) {
			t.Error("the log contains a password")
		}
	}
}
