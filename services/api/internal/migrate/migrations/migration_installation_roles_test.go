package migrations_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestMigration_InstallationRoles_NameParity(t *testing.T) {
	pool := testdb.Open(t)
	for _, name := range []string{"skadia", "staging_12", "_hidden", "QuÖted", strings.Repeat("x", 46), strings.Repeat("x", 63)} {
		for _, base := range []string{dbrole.Readonly, dbrole.Tiles, dbrole.SQLAgent} {
			var got string
			if err := pool.QueryRow(t.Context(), "SELECT public.skadia_db_role($1, $2)", base, name).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if want := dbrole.ForDatabase(base, name); got != want {
				t.Errorf("database %q: role %q, want %q", name, got, want)
			}
		}
	}
}

// Use two new, empty databases with synthetic legacy grants so login tests
// never change a password on an existing role. The shared test database is
// used solely as the administrative connection.
func TestMigration_InstallationRoles_SideBySide(t *testing.T) {
	admin := testdb.Open(t)
	ctx := t.Context()
	up, down := migrationSQLFilesByTopic(t, "installation_roles")
	type installation struct {
		db   *database.DB
		name string
	}
	create := func() installation {
		t.Helper()
		var suffix [6]byte
		if _, err := rand.Read(suffix[:]); err != nil {
			t.Fatal(err)
		}
		name := "skadia_test_" + hex.EncodeToString(suffix[:])
		if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
			t.Fatalf("create synthetic database: %v", err)
		}
		var migrated bool
		t.Cleanup(func() {
			if _, err := admin.Exec(context.Background(), "DROP DATABASE "+name); err != nil {
				t.Errorf("drop synthetic database: %v", err)
				return
			}
			if migrated {
				for _, base := range []string{dbrole.Readonly, dbrole.Tiles, dbrole.SQLAgent} {
					if _, err := admin.Exec(context.Background(), "DROP ROLE "+dbrole.ForDatabase(base, name)); err != nil {
						t.Errorf("drop synthetic role: %v", err)
					}
				}
			}
		})
		owner, err := url.Parse(testdb.RequireSafeDSN(t))
		if err != nil {
			t.Fatal(err)
		}
		owner.Path = "/" + name
		owner.RawPath = ""
		q := owner.Query()
		q.Del("dbname")
		q.Del("database")
		owner.RawQuery = q.Encode()
		db, err := database.New(ctx, owner.String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(db.Close)
		var connected string
		if err := db.Pool.QueryRow(ctx, "SELECT current_database()").Scan(&connected); err != nil || connected != name {
			t.Fatalf("wrong synthetic database %q, err=%v", connected, err)
		}
		if _, err := db.Pool.Exec(ctx, `
			CREATE TABLE public.role_probe (id int);
			INSERT INTO public.role_probe VALUES (42);
			CREATE FUNCTION public.tile_probe() RETURNS int LANGUAGE sql SECURITY DEFINER
			    SET search_path = pg_catalog, public, pg_temp AS 'SELECT id FROM public.role_probe';
			REVOKE ALL ON FUNCTION public.tile_probe() FROM PUBLIC;
			GRANT EXECUTE ON FUNCTION public.tile_probe() TO skadia_tiles;
			GRANT SELECT ON public.role_probe TO skadia_readonly, skadia_sql_agent;
			GRANT CONNECT ON DATABASE `+name+` TO PUBLIC, skadia_tiles, skadia_readonly`); err != nil {
			t.Fatal(err)
		}
		checkLegacy := func(q interface {
			QueryRow(context.Context, string, ...any) pgx.Row
		}, want bool) {
			t.Helper()
			var connect, read, execute bool
			if err := q.QueryRow(ctx, `SELECT
				has_database_privilege('skadia_tiles', current_database(), 'CONNECT'),
				has_table_privilege('skadia_readonly', 'public.role_probe', 'SELECT'),
				has_function_privilege('skadia_tiles', 'public.tile_probe()', 'EXECUTE')`).Scan(&connect, &read, &execute); err != nil {
				t.Fatal(err)
			}
			if connect != want || read != want || execute != want {
				t.Fatalf("legacy CONNECT, SELECT, EXECUTE = %v, %v, %v, want all %v", connect, read, execute, want)
			}
		}
		checkLegacy(db.Pool, true)
		if _, err := db.Pool.Exec(ctx, up); err != nil {
			t.Fatalf("upgrade synthetic database: %v", err)
		}
		migrated = true
		checkLegacy(db.Pool, false)
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, down); err != nil {
			t.Fatalf("rollback: %v", err)
		}
		checkLegacy(tx, true)
		return installation{db, name}
	}

	first, second := create(), create()
	for _, base := range []string{dbrole.Tiles, dbrole.Readonly} {
		credentials := func(inst installation, password string) string {
			return "postgres://" + dbrole.ForDatabase(base, inst.name) + ":" + password + "@localhost/" + inst.name
		}
		apply := func(inst installation, dsn string) error {
			if base == dbrole.Readonly {
				return inst.db.EnsureReadonlyRolePassword(ctx, dsn)
			}
			_, err := inst.db.EnsureTilesRolePassword(ctx, dsn)
			return err
		}
		for _, inst := range []installation{first, second} {
			if err := apply(inst, credentials(inst, rand.Text())); err != nil {
				t.Fatal(err)
			}
		}
		if err := apply(first, credentials(second, rand.Text())); err == nil {
			t.Fatal("password from a different installation was accepted")
		}
		passwordA, passwordB := rand.Text(), rand.Text()
		if err := apply(first, credentials(first, passwordA)); err != nil {
			t.Fatal(err)
		}
		if err := apply(second, credentials(second, passwordB)); err != nil {
			t.Fatal(err)
		}
		login := func(home, target installation, password string) {
			t.Helper()
			cfg := admin.Config().ConnConfig.Copy()
			cfg.Database = target.name
			cfg.User = dbrole.ForDatabase(base, home.name)
			cfg.Password = password
			conn, err := pgx.ConnectConfig(ctx, cfg)
			if err == nil {
				defer conn.Close(ctx)
			}
			if home.name != target.name {
				pgErr, ok := errors.AsType[*pgconn.PgError](err)
				if !ok || pgErr.Code != "42501" {
					t.Fatalf("foreign %s connection returned %v, want CONNECT denied", base, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("local %s connection: %v", base, err)
			}
			stmt := "SELECT id FROM public.role_probe"
			if base == dbrole.Tiles {
				stmt = "SELECT public.tile_probe()"
			}
			var id int
			if err := conn.QueryRow(ctx, stmt).Scan(&id); err != nil || id != 42 {
				t.Fatalf("%s local access: id=%d err=%v", base, id, err)
			}
		}
		login(first, first, passwordA)
		login(second, second, passwordB)
		login(first, second, passwordA)
		login(second, first, passwordB)
	}
}

// A fresh installation uses the legacy names only as temporary grant
// targets. Downgrading one database must never activate cluster-wide logins.
func TestMigration_InstallationRoles_RollbackKeepsClusterAttributes(t *testing.T) {
	pool := testdb.Open(t)
	ctx := t.Context()
	_, down := migrationSQLFilesByTopic(t, "installation_roles")
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	legacyState := func() string {
		t.Helper()
		var state string
		if err := tx.QueryRow(ctx, `
 SELECT jsonb_build_array(
  (SELECT jsonb_object_agg(rolname, rolcanlogin) FROM pg_roles
   WHERE rolname IN ('skadia_readonly','skadia_tiles','skadia_sql_agent')),
  pg_has_role('skadia_readonly','skadia_sql_agent','MEMBER')
 )::text`).Scan(&state); err != nil {
			t.Fatal(err)
		}
		return state
	}
	before := legacyState()
	// Remove later views that use the installation role helper.
	_, measurementDown := migrationSQLFilesByTopic(t, "activity_measurement_reads")
	if _, err := tx.Exec(ctx, measurementDown); err != nil {
		t.Fatalf("apply activity measurement reads down: %v", err)
	}
	if _, err := tx.Exec(ctx, down); err != nil {
		t.Fatal(err)
	}
	if legacyState() != before {
		t.Fatal("rollback changed shared login attributes or membership")
	}
	for _, base := range []string{dbrole.Readonly, dbrole.Tiles, dbrole.SQLAgent} {
		var exists bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT FROM pg_roles WHERE rolname = $1)", dbrole.ForDatabase(base, pool.Config().ConnConfig.Database)).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		if exists {
			t.Errorf("scoped role for %s survived downgrade", base)
		}
	}
}
