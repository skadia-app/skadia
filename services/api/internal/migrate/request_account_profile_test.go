package migrate

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// The real embedded topic runs through the real dispatcher: a refused
// installation must leave a clean version row, so the next start tries again.
func TestRequestAccountProfileRunnerRefusalAndRetry(t *testing.T) {
	ctx := t.Context()
	all, err := embeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	var target embeddedMigration
	var previous int64
	var targets int
	for i, m := range all {
		if strings.HasSuffix(m.name, "_request_account_profile.up.sql") {
			target = m
			targets++
			if i > 0 {
				previous = all[i-1].version
			}
		}
	}
	if targets != 1 || previous == 0 {
		t.Fatal("account profile topic or its predecessor is missing or ambiguous")
	}
	if target.version >= provisionalMigrationFloor {
		t.Fatal("finalize the account profile migration number before running database tests")
	}

	admin := testdb.OpenOwn(t)
	var suffix [6]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	name := "skadia_test_" + hex.EncodeToString(suffix[:])
	ident := pgx.Identifier{name}.Sanitize()
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+ident); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if _, err := admin.Exec(cleanup, "DROP DATABASE "+ident); err != nil {
			t.Errorf("drop synthetic migration database: %v", err)
		}
	})
	cfg, err := pgxpool.ParseConfig(testdb.RequireSafeDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.Database = name
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	// Registered after the DROP cleanup, so the pool closes first.
	t.Cleanup(pool.Close)

	// Reuse only the stock NOLOGIN role of the test database; nothing about
	// the role itself is changed here.
	var requestRole string
	var restricted bool
	if err := admin.QueryRow(ctx, `SELECT r.rolname, NOT (r.rolcanlogin OR r.rolsuper OR r.rolbypassrls)
		FROM pg_roles r WHERE r.rolname = public.skadia_db_role('skadia_request')`).Scan(&requestRole, &restricted); err != nil || !restricted {
		t.Fatalf("stock request role is not restricted: %v (%v)", restricted, err)
	}
	roleLiteral := "'" + strings.ReplaceAll(requestRole, "'", "''") + "'"
	setup := fmt.Sprintf(`
		CREATE TABLE public.schema_migrations(version bigint PRIMARY KEY, dirty boolean NOT NULL);
		INSERT INTO public.schema_migrations VALUES (%d, false);
		CREATE FUNCTION public.skadia_db_role(base text, dbname text DEFAULT current_database()) RETURNS name
			LANGUAGE sql IMMUTABLE AS $$ SELECT %s::name $$;
		CREATE TABLE public.users(id uuid PRIMARY KEY, timezone text NOT NULL DEFAULT 'UTC', height_cm integer);
		INSERT INTO public.users VALUES
			('00000000-0000-4000-8000-000000000001', 'Pacific/Kiritimati', 171),
			('00000000-0000-4000-8000-000000000002', 'Etc/GMT+12', NULL);
		ALTER TABLE public.users ENABLE ROW LEVEL SECURITY;`, previous, roleLiteral)
	if _, err := pool.Exec(ctx, setup); err != nil {
		t.Fatal(err)
	}
	state := func() string {
		t.Helper()
		var value string
		if err := pool.QueryRow(ctx, `SELECT jsonb_build_object(
			'versions', (SELECT jsonb_agg(to_jsonb(s) ORDER BY s.version) FROM public.schema_migrations s),
			'users', jsonb_build_array(c.relowner, c.relacl, c.relrowsecurity, c.relforcerowsecurity),
			'rows', (SELECT jsonb_agg(to_jsonb(u) ORDER BY u.id) FROM public.users u),
			'relations', (SELECT jsonb_agg(relname ORDER BY relname) FROM pg_class WHERE relnamespace = 'public'::regnamespace),
			'functions', (SELECT jsonb_agg(proname ORDER BY proname) FROM pg_proc WHERE pronamespace = 'public'::regnamespace)
			)::text FROM pg_class c WHERE c.oid = 'public.users'::regclass`).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	wantVersion := func(want int64) {
		t.Helper()
		var count, version int64
		var dirty bool
		if err := pool.QueryRow(ctx, `SELECT count(*), max(version), bool_or(dirty)
			FROM public.schema_migrations`).Scan(&count, &version, &dirty); err != nil {
			t.Fatal(err)
		}
		if count != 1 || version != want || dirty {
			t.Fatalf("version rows=%d version=%d dirty=%v; want one clean %d", count, version, dirty, want)
		}
	}

	before := state()
	err = applyPendingMigration(ctx, pool, target)
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "0A000" || pgErr.Hint == "" ||
		pgErr.Message != "Cannot install account profile: public.users has row-level security" {
		t.Fatalf("expected the refusal of the migration itself, got %v", err)
	}
	wantVersion(previous)
	if after := state(); after != before {
		t.Fatalf("refusal changed the database:\n got %s\nwant %s", after, before)
	}

	// Remove only the synthetic blocker. The retry installs both objects and
	// records its clean version in the same transaction.
	if _, err := pool.Exec(ctx, `ALTER TABLE public.users DISABLE ROW LEVEL SECURITY`); err != nil {
		t.Fatal(err)
	}
	if err := applyPendingMigration(ctx, pool, target); err != nil {
		t.Fatalf("retry after removing the blocker: %v", err)
	}
	wantVersion(target.version)
	var zone string
	var height *int
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT set_config('app.current_user_id', '00000000-0000-4000-8000-000000000002', true)`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "SET LOCAL ROLE "+pgx.Identifier{requestRole}.Sanitize()); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT timezone, height_cm FROM public.skadia_account_profile`).Scan(&zone, &height)
	})
	if err != nil || zone != "Etc/GMT+12" || height != nil {
		t.Fatalf("installed profile as request role = %q, %v (%v)", zone, height, err)
	}

	installed := state()
	if err := applyPendingMigration(ctx, pool, target); err != nil {
		t.Fatalf("applied topic was not skipped: %v", err)
	}
	if state() != installed {
		t.Fatal("applying the installed topic again changed the database")
	}
}
