package main

import (
	"bytes"
	"context"
	"log/slog"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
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
		"TILES_DATABASE_URL": "", "DEV_AUTH": "false", "SKADIA_ACCOUNT_MODE": "strict",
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
	t.Setenv("ML_DATABASE_URL", "")
	setup(0)
	const warning = "ML_DATABASE_URL is not set"
	if !strings.Contains(log.String(), warning) {
		t.Error("nothing says that the ML service has no login of its own")
	}
	t.Setenv("ML_DATABASE_URL", logins.ML)
	setup(0)
	if strings.Count(log.String(), warning) != 1 {
		t.Error("a complete setup warns too")
	}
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

// The check before the change to the logins of the server names everything in
// its way with a remedy and changes nothing.
func TestSetupCommandCheck(t *testing.T) {
	dsn := testdb.EmptyDSN(t)
	t.Setenv("DATABASE_URL", dsn)
	t.Setenv("READONLY_DATABASE_URL", loginURL(t, dsn, dbrole.Readonly))
	t.Setenv("TILES_DATABASE_URL", "")
	t.Setenv("DEV_AUTH", "false")
	check := []string{"-check"}
	if out := storageCLIRejection(t, runSetupCLI, check); !strings.Contains(out, "Start the installation once with this version before") {
		t.Errorf("a database without schema: %s", out)
	}
	if code := runSetupCLI(nil); code != 0 {
		t.Fatalf("setup exit code %d", code)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		conn, err := pgx.Connect(t.Context(), dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close(t.Context())
		if _, err := conn.Exec(t.Context(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	if code := runSetupCLI(check); code != 0 {
		t.Fatalf("exit code %d for an installation without problems", code)
	}

	owner, other, scope := uuid.NewString(), uuid.NewString(), uuid.NewString()
	both := []string{owner, other}
	exec(`INSERT INTO users (id,username,registration_source) SELECT id,id::text,'test' FROM unnest($1::uuid[]) id`, both)
	exec(`INSERT INTO object_access_scopes (id,owner_kind,owner_user_id,scope_kind) VALUES ($1,'user',$2,'manual')`, scope, owner)
	exec(`INSERT INTO planned_routes (id,user_id,name,sport_type,profile,geometry,waypoints,segments)
		VALUES ($1,$1,'route','cycling','trekking','SRID=4326;LINESTRING(0 0,1 1)','[]','[]')`, owner)
	exec(`INSERT INTO activities (id,user_id,sport_type,started_at) VALUES ($1,$1,'cycling',now())`, owner)
	exec(`INSERT INTO tags (id,user_id,name) SELECT id,id,'tag' FROM unnest($1::uuid[]) id`, both)
	exec(`INSERT INTO route_tags (route_id,tag_id) SELECT $1,id FROM unnest($2::uuid[]) id`, owner, both)
	exec(`INSERT INTO activity_tag_removals (activity_id,tag_id,removed_at) SELECT $1,id,now() FROM unnest($2::uuid[]) id`, owner, both)
	found := []string{"route_tags: 1 links", "activity_tag_removals: 1 links"}
	// One row of each pair is shared by its own account.
	for table, row := range map[string][2]string{
		"segments":           {"created_by", "id"},
		"target_places":      {"owner_user_id,origin_key,place_kind,geom", "id,'test','custom','SRID=4326;POINT(1 1)'"},
		"target_regions":     {"owner_user_id,origin_key,region_kind,geom", "id,'test','custom',ST_Multi(ST_MakeEnvelope(2,2,3,3,4326))"},
		"target_collections": {"owner_user_id,origin_key,collection_kind", "id,'test','custom'"},
	} {
		exec(`INSERT INTO `+table+` (id,name,visibility,access_scope_id,`+row[0]+`) SELECT id,'shared','shared',$2,`+row[1]+` FROM unnest($1::uuid[]) id`, both, scope)
		found = append(found, table+": 1 ")
	}

	// A setup with logins for the server reports the same, but does its work.
	api := serverLoginURL(t, dsn, dbrole.API)
	t.Setenv("API_DATABASE_URL", api)
	t.Setenv("MAPWORK_DATABASE_URL", serverLoginURL(t, dsn, dbrole.MapWork))
	t.Setenv("ML_DATABASE_URL", serverLoginURL(t, dsn, dbrole.ML))
	t.Setenv("SKADIA_ACCOUNT_MODE", "strict")
	var log bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	t.Cleanup(func() { slog.SetDefault(before) })
	if code := runSetupCLI(nil); code != 0 {
		t.Fatalf("setup exit code %d: %s", code, &log)
	}
	server, err := pgx.Connect(t.Context(), api)
	if err != nil {
		t.Fatal("open the login of the server")
	}
	out := storageCLIRejection(t, runSetupCLI, check)
	for _, want := range append(found, "exec postgres psql -U skadia") {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in %s", want, out)
		}
		if !strings.Contains(log.String(), want) {
			t.Errorf("the setup does not warn with %q", want)
		}
	}
	if !strings.Contains(out, "still works with the database (1 connections)") {
		t.Errorf("no running server in %s", out)
	}
	if err := server.Close(t.Context()); err != nil {
		t.Fatal(err)
	}

	for _, remedy := range regexp.MustCompile(`DELETE FROM [^;]+`).FindAllString(out, -1) {
		exec(remedy)
	}
	for _, remedy := range regexp.MustCompile(`SELECT t\.id FROM (\w+) [^;]+`).FindAllStringSubmatch(out, -1) {
		exec(`UPDATE ` + remedy[1] + ` SET visibility='private',access_scope_id=NULL WHERE id IN (` + remedy[0] + `)`)
	}
	if code := runSetupCLI(check); code != 0 {
		t.Errorf("exit code %d after the remedies", code)
	}
}
