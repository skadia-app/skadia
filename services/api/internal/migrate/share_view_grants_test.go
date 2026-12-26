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

// The runner applies the real embedded topic. A refusal leaves the version
// clean and unchanged and creates nothing; after the cause is gone, the same
// call applies it.
func TestShareViewGrantsRunnerRefusalAndRetry(t *testing.T) {
	ctx := t.Context()
	all, err := embeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	var target, earlier embeddedMigration
	var previous int64
	for i, m := range all {
		if strings.HasSuffix(m.name, "_share_view_grants.up.sql") && i > 0 {
			target, previous = m, all[i-1].version
		}
		if strings.HasSuffix(m.name, "_deleted_account_segments.up.sql") {
			earlier = m
		}
	}
	if target.name == "" || earlier.name == "" {
		t.Fatal("share view grants migration, its predecessor or the migration that wrote the function last not found")
	}
	// The function as the earlier migration creates it, without the parts of
	// that migration that need more of the schema.
	earlierSQL, err := migrationFS.ReadFile("migrations/" + earlier.name)
	if err != nil {
		t.Fatal(err)
	}
	functionSQL, _, found := strings.Cut(string(earlierSQL), "-- The accounts that are not marked as deleted")
	if !found || !strings.Contains(functionSQL, "FUNCTION public.skadia_current_user_can_view_access_scope(") {
		t.Fatal("the earlier migration no longer starts with the function")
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
	// Registered after the DROP, so the pool closes first.
	t.Cleanup(pool.Close)
	var actual string
	if err := pool.QueryRow(ctx, "SELECT current_database()").Scan(&actual); err != nil || actual != name {
		t.Fatalf("unexpected synthetic database %q: %v", actual, err)
	}

	// Only the columns the migration and the function read, and no function yet.
	if _, err := pool.Exec(ctx, fmt.Sprintf(`
		CREATE TABLE public.schema_migrations(version bigint PRIMARY KEY, dirty boolean NOT NULL);
		INSERT INTO public.schema_migrations VALUES (%d, false);
		CREATE TABLE public.users(id uuid PRIMARY KEY, deleted_at timestamptz);
		CREATE TABLE public.object_access_scopes(id uuid PRIMARY KEY, owner_user_id uuid, revoked_at timestamptz);
		CREATE TABLE public.object_access_grants(access_scope_id uuid NOT NULL, principal_kind text NOT NULL,
			principal_user_id uuid, link_token_hash text, permission text NOT NULL, revoked_at timestamptz);
		INSERT INTO public.users VALUES ('00000000-0000-4000-8000-000000000001', NULL);
		INSERT INTO public.object_access_scopes VALUES
			('00000000-0000-4000-8000-000000000011', '00000000-0000-4000-8000-000000000001', NULL),
			('00000000-0000-4000-8000-000000000012', '00000000-0000-4000-8000-000000000001', now());
		INSERT INTO public.object_access_grants VALUES
			('00000000-0000-4000-8000-000000000011', 'user', '00000000-0000-4000-8000-000000000002', NULL, 'view', NULL),
			('00000000-0000-4000-8000-000000000012', 'user', '00000000-0000-4000-8000-000000000002', NULL, 'view', NULL);`, previous)); err != nil {
		t.Fatal(err)
	}
	state := func() (version int64, dirty, view bool) {
		t.Helper()
		var rows int
		if err := pool.QueryRow(ctx, `SELECT count(*), max(version), bool_or(dirty),
			to_regclass('public.skadia_view_grants') IS NOT NULL FROM public.schema_migrations`).Scan(&rows, &version, &dirty, &view); err != nil {
			t.Fatal(err)
		}
		if rows != 1 {
			t.Fatalf("schema_migrations has %d rows, want 1", rows)
		}
		return version, dirty, view
	}

	var pgErr *pgconn.PgError
	if err := applyPendingMigration(ctx, pool, target); !errors.As(err, &pgErr) || pgErr.Code != "P0001" || pgErr.Hint == "" {
		t.Fatalf("migration without the function: %v, want its refusal with a hint", err)
	}
	if version, dirty, view := state(); version != previous || dirty || view {
		t.Fatalf("after the refusal: version %d, dirty %t, view %t; want clean %d and no view", version, dirty, view, previous)
	}

	// A function with another body is not overwritten either.
	if _, err := pool.Exec(ctx, `
		CREATE FUNCTION public.skadia_current_user_can_view_access_scope(p_access_scope_id uuid) RETURNS boolean
		LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$ SELECT false $$`); err != nil {
		t.Fatal(err)
	}
	if err := applyPendingMigration(ctx, pool, target); !errors.As(err, &pgErr) || pgErr.Code != "P0001" || pgErr.Hint == "" {
		t.Fatalf("migration with a changed function: %v, want its refusal with a hint", err)
	}
	if version, dirty, view := state(); version != previous || dirty || view {
		t.Fatalf("after the second refusal: version %d, dirty %t, view %t; want clean %d and no view", version, dirty, view, previous)
	}

	if _, err := pool.Exec(ctx, functionSQL); err != nil {
		t.Fatal(err)
	}
	if err := applyPendingMigration(ctx, pool, target); err != nil {
		t.Fatalf("retry with the function: %v", err)
	}
	if version, dirty, view := state(); version != target.version || dirty || !view {
		t.Fatalf("after the retry: version %d, dirty %t, view %t; want clean %d with the view", version, dirty, view, target.version)
	}
	var open, revoked bool
	if err := pool.QueryRow(ctx, `
		SELECT public.skadia_current_user_can_view_access_scope('00000000-0000-4000-8000-000000000011'),
		       public.skadia_current_user_can_view_access_scope('00000000-0000-4000-8000-000000000012')
		FROM set_config('app.current_user_id', '00000000-0000-4000-8000-000000000002', false)`).Scan(&open, &revoked); err != nil {
		t.Fatal(err)
	}
	if !open || revoked {
		t.Errorf("function after the migration: open scope %t, revoked scope %t; want true and false", open, revoked)
	}

	if err := applyPendingMigration(ctx, pool, target); err != nil {
		t.Fatalf("applying the applied topic again: %v", err)
	}
	if version, dirty, view := state(); version != target.version || dirty || !view {
		t.Fatalf("after applying again: version %d, dirty %t, view %t", version, dirty, view)
	}
}
