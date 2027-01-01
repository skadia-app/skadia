package main

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/dbutil"
)

// setupState lists what the setup may write: relations, functions, rights,
// policies, settings, accounts and the logins with their stored passwords.
// Row versions reveal a write that leaves the values as they were.
func setupState(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `
		SELECT 'relation ' || oid::regclass::text || ' ' || xmin::text || ' ' || COALESCE(relacl::text, '') FROM pg_class
		 WHERE relnamespace::regnamespace::text IN ('public', 'skadia_account', 'skadia_rules') AND relkind IN ('r', 'p', 'v')
		UNION ALL SELECT 'function ' || oid::regprocedure::text || ' ' || COALESCE(proacl::text, '') || md5(prosrc) FROM pg_proc
		 WHERE pronamespace::regnamespace::text IN ('public', 'skadia_account', 'skadia_rules') AND prokind = 'f'
		UNION ALL SELECT 'policy ' || polrelid::regclass::text || ' ' || polname || ' ' || xmin::text FROM pg_policy
		UNION ALL SELECT 'migration ' || xmin::text || ' ' || m::text FROM schema_migrations m
		UNION ALL SELECT 'setting ' || xmin::text || ' ' || key FROM server_settings
		UNION ALL SELECT 'account ' || xmin::text || ' ' || id::text FROM users
		UNION ALL SELECT 'worker ' || worker_id FROM task_workers
		UNION ALL SELECT 'login ' || rolname || ' ' || xmin::text || ' ' || md5(COALESCE(rolpassword, '')) FROM pg_authid
		 WHERE right(rolname, length(current_database()) + 1) = '_' || current_database()`)
	if err != nil {
		t.Fatal(err)
	}
	state, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(state)
	return state
}

// loginURL returns dsn for a restricted login with a new password.
func loginURL(t *testing.T, dsn, base string) string {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("invalid test URL")
	}
	u.User = url.UserPassword(base, uuid.NewString())
	return u.String()
}

// The setup prepares an empty database completely, so a server starts on it
// without changing it, and a further run next to that server changes nothing.
func TestSetupCommand(t *testing.T) {
	dsn := testdb.EmptyDSN(t)
	cfg := &config.Config{Database: config.DatabaseLogins{
		Setup: dsn, Server: dsn, Maps: dsn,
		Readonly: loginURL(t, dsn, dbrole.Readonly), Tiles: loginURL(t, dsn, dbrole.Tiles),
	}}
	t.Setenv("DATABASE_URL", cfg.Database.Setup)
	t.Setenv("READONLY_DATABASE_URL", cfg.Database.Readonly)
	t.Setenv("TILES_DATABASE_URL", cfg.Database.Tiles)
	t.Setenv("DEV_AUTH", "false")
	setup := func() {
		t.Helper()
		if code := runSetupCLI(nil); code != 0 {
			t.Fatalf("setup exit code %d", code)
		}
	}

	setup()
	admin, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	want := setupState(t, admin)
	var passwords int
	if err := admin.QueryRow(t.Context(), `SELECT count(*) FROM pg_authid WHERE rolpassword LIKE 'SCRAM-SHA-256$%' AND rolname = ANY($1)`,
		[]string{dbrole.ForDatabase(dbrole.Readonly, admin.Config().ConnConfig.Database), dbrole.ForDatabase(dbrole.Tiles, admin.Config().ConnConfig.Database)}).Scan(&passwords); err != nil || passwords != 2 {
		t.Fatalf("restricted logins with a password: %d, %v", passwords, err)
	}
	unchanged := func(after string) {
		t.Helper()
		got := setupState(t, admin)
		for _, line := range got {
			if !slices.Contains(want, line) {
				t.Errorf("%s added or changed: %s", after, line)
			}
		}
		if len(got) != len(want) {
			t.Errorf("%s: %d entries, want %d", after, len(got), len(want))
		}
	}
	setup()
	unchanged("second setup")

	for name, mode := range map[string]dbaccount.Mode{"off": dbaccount.Off, "strict": dbaccount.Strict} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			cfg := *cfg
			cfg.StorageBackend, cfg.LibraryBasePath = "local", t.TempDir()
			db, _, _, _ := startServerDatabase(ctx, &cfg, "synthetic-server", mode)
			defer db.Close()
			if !prepareDatabase(ctx, db, &cfg) {
				t.Fatal("server start on the prepared database")
			}
			unchanged("server start")
			tx, err := db.Pool.Begin(dbaccount.System(ctx, dbaccount.Settings))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
			if _, err := tx.Exec(ctx, "SELECT key FROM server_settings"); err != nil {
				t.Fatal(err)
			}
			setup()
			unchanged("setup next to the server")
			if err := tx.Commit(ctx); err != nil || db.ReadonlyPool.Ping(dbaccount.FreeSQL(ctx)) != nil {
				t.Fatal("the running server lost its connections", err)
			}
		})
	}
}

// A backup holds neither the access rights to the database nor the passwords
// of the logins. The setup works where a server would start, and otherwise
// names the way back.
func TestSetupCommandAfterRestore(t *testing.T) {
	dsn := testdb.EmptyDSN(t)
	t.Setenv("DATABASE_URL", dsn)
	t.Setenv("READONLY_DATABASE_URL", loginURL(t, dsn, dbrole.Readonly))
	t.Setenv("TILES_DATABASE_URL", loginURL(t, dsn, dbrole.Tiles))
	t.Setenv("DEV_AUTH", "false")
	if code := runSetupCLI(nil); code != 0 {
		t.Fatalf("setup exit code %d", code)
	}
	admin, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	name := admin.Config().ConnConfig.Database
	database := pgx.Identifier{name}.Sanitize()
	reader := pgx.Identifier{dbrole.ForDatabase(dbrole.Readonly, name)}.Sanitize()
	tiles := pgx.Identifier{dbrole.ForDatabase(dbrole.Tiles, name)}.Sanitize()
	exec := func(sql string) {
		t.Helper()
		if _, err := admin.Exec(t.Context(), sql); err != nil {
			t.Fatal(err)
		}
	}

	exec("REVOKE CONNECT ON DATABASE " + database + " FROM " + reader + "; GRANT CONNECT ON DATABASE " + database + " TO PUBLIC")
	want := setupState(t, admin)
	if code := runSetupCLI(nil); code != 0 {
		t.Fatalf("exit code %d for a reader that connects through PUBLIC", code)
	}
	if !slices.Equal(want, setupState(t, admin)) {
		t.Error("the setup changed a working installation")
	}

	exec("ALTER ROLE " + reader + " PASSWORD NULL; ALTER ROLE " + tiles + " PASSWORD NULL")
	t.Setenv("DEV_AUTH", "true")
	var log bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&log, nil)))
	code := runSetupCLI(nil)
	slog.SetDefault(before)
	_, remedy, found := strings.Cut(log.String(), "as the database owner run: ")
	remedy, _, _ = strings.Cut(strings.ReplaceAll(remedy, `\"`, "'"), `"`)
	if code != 1 || !found {
		t.Fatalf("exit code %d without a way back for a reader that cannot log in", code)
	}
	var accounts, passwords int
	if err := admin.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM users), (SELECT count(*) FROM pg_authid WHERE rolname = $1 AND rolpassword IS NOT NULL)`,
		dbrole.ForDatabase(dbrole.Tiles, name)).Scan(&accounts, &passwords); err != nil || accounts != 1 || passwords != 1 {
		t.Errorf("development accounts %d, tile server passwords %d, %v", accounts, passwords, err)
	}
	exec(strings.ReplaceAll(remedy, "'", `"`))
	if code := runSetupCLI(nil); code != 0 {
		t.Fatalf("exit code %d after %s", code, remedy)
	}
}

// The setup refuses a database in maintenance and leaves it alone.
func TestSetupCommandRespectsMaintenance(t *testing.T) {
	dsn := testdb.EmptyDSN(t)
	db, err := database.New(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	cfg := &config.Config{Database: config.DatabaseLogins{Setup: dsn, Server: dsn, Maps: dsn}}
	if !setUpInstallation(t.Context(), db, cfg) {
		t.Fatal("setup")
	}
	if _, err := db.Pool.Exec(t.Context(), `INSERT INTO system_flags (key, value, expires_at) VALUES ('maintenance_mode', 'synthetic', 'infinity')`); err != nil {
		t.Fatal(err)
	}
	before := setupState(t, db.Pool)
	if setUpInstallation(t.Context(), db, cfg) {
		t.Fatal("setup ran during maintenance")
	}
	if !slices.Equal(before, setupState(t, db.Pool)) {
		t.Fatal("setup changed a database in maintenance")
	}

	// Maintenance that begins while the setup waits for the migration lock.
	if _, err := db.Pool.Exec(t.Context(), "DELETE FROM system_flags"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	other, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close(context.WithoutCancel(ctx))
	if _, err := other.Exec(ctx, "SELECT pg_advisory_lock($1)", dbutil.SchemaMigrationsLockKey); err != nil {
		t.Fatal(err)
	}
	done := make(chan bool, 1)
	go func() { done <- setUpInstallation(ctx, db, cfg) }()
	for waiting := false; !waiting; time.Sleep(10 * time.Millisecond) {
		if err := other.QueryRow(ctx, `SELECT EXISTS (SELECT FROM pg_stat_activity
			WHERE datname = current_database() AND pid <> pg_backend_pid() AND query LIKE '%advisory_lock%')`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := other.Exec(ctx, `INSERT INTO system_flags (key, value, expires_at) VALUES ('maintenance_mode', 'synthetic', 'infinity')`); err != nil {
		t.Fatal(err)
	}
	if _, err := other.Exec(ctx, "SELECT pg_advisory_unlock($1)", dbutil.SchemaMigrationsLockKey); err != nil {
		t.Fatal(err)
	}
	if <-done {
		t.Fatal("setup went on during maintenance")
	}
}

// A new database accepts no connections for a moment after it was ready.
func TestSetupWaitsForAStartingDatabase(t *testing.T) {
	dsn, err := url.Parse(testdb.EmptyDSN(t))
	if err != nil {
		t.Fatal("invalid test URL")
	}
	target := dsn.Host
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dsn.Host = listener.Addr().String()
	listener.Close()
	started := make(chan net.Listener, 1)
	time.AfterFunc(1500*time.Millisecond, func() {
		listener, err := net.Listen("tcp", dsn.Host)
		started <- listener
		if err != nil {
			return
		}
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			server, err := net.Dial("tcp", target)
			if err != nil {
				client.Close()
				return
			}
			go func() { _, _ = io.Copy(server, client); server.Close() }()
			go func() { _, _ = io.Copy(client, server); client.Close() }()
		}
	})
	db, err := openForSetup(t.Context(), dsn.String())
	if listener := <-started; listener != nil {
		defer listener.Close()
	}
	if err != nil {
		t.Fatalf("setup did not wait: %v", err)
	}
	db.Close()

	// Another answer is final.
	dsn.Host, dsn.User = target, url.UserPassword("nobody", "wrong")
	begin := time.Now()
	if _, err := openForSetup(t.Context(), dsn.String()); err == nil || time.Since(begin) > 5*time.Second {
		t.Errorf("a refused login: %v after %v", err, time.Since(begin))
	}
}
