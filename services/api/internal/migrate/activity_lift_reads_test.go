package migrate

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// Exercise the real topic dispatcher, including its version bookkeeping. Other
// pending topics do not belong to this minimal synthetic schema.
func TestActivityLiftReadsRunnerRefusalAndRetry(t *testing.T) {
	ctx := t.Context()
	all, err := embeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	var target embeddedMigration
	var previous int64
	for i, m := range all {
		if strings.HasSuffix(m.name, "_activity_lift_reads.up.sql") {
			target = m
			if i > 0 {
				previous = all[i-1].version
			}
			break
		}
	}
	if target.name == "" || previous == 0 {
		t.Fatal("lift migration or predecessor not found")
	}
	if target.version >= provisionalMigrationFloor {
		t.Fatal("finalize lift migration numbering before running database tests")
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
		if _, err := admin.Exec(context.Background(), "DROP DATABASE "+ident); err != nil {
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
	t.Cleanup(pool.Close)
	var actual, role string
	if err := pool.QueryRow(ctx, "SELECT current_database()").Scan(&actual); err != nil || actual != name {
		t.Fatalf("unexpected synthetic database: %q %v", actual, err)
	}
	// Reuse the stock test installation's NOLOGIN request role, without changing
	// cluster membership. All new relation grants disappear with this database.
	if err := admin.QueryRow(ctx, `SELECT public.skadia_db_role('skadia_request')`).Scan(&role); err != nil {
		t.Fatal(err)
	}
	roleLiteral := "'" + strings.ReplaceAll(role, "'", "''") + "'"
	setup := fmt.Sprintf(`
        CREATE EXTENSION postgis;
        CREATE TABLE public.schema_migrations(version bigint PRIMARY KEY,dirty boolean NOT NULL);
        INSERT INTO public.schema_migrations VALUES(%d,false);
        CREATE FUNCTION public.skadia_db_role(text) RETURNS name LANGUAGE sql AS $$ SELECT %s::name $$;
        CREATE FUNCTION public.skadia_current_user_can_view_access_scope(uuid) RETURNS boolean LANGUAGE sql AS $$ SELECT false $$;
        REVOKE ALL ON FUNCTION public.skadia_current_user_can_view_access_scope(uuid) FROM PUBLIC;
        CREATE TABLE public.activities(id uuid PRIMARY KEY,user_id uuid);
        CREATE TABLE public.activity_lift_candidates(id uuid PRIMARY KEY,activity_id uuid,segment_effort_id uuid);
        CREATE TABLE public.segment_efforts(id uuid,activity_id uuid,user_id uuid,segment_id uuid);
        CREATE TABLE public.segments(id uuid PRIMARY KEY,osm_lift_id bigint,visibility text,created_by uuid,access_scope_id uuid);
        CREATE TABLE public.user_enrichment_settings(user_id uuid PRIMARY KEY,enable_lift_detection boolean,
            enable_lift_detection_osm boolean,enable_lift_detection_heuristic boolean);
        ALTER TABLE public.segment_efforts ENABLE ROW LEVEL SECURITY;
        ALTER TABLE public.segments ENABLE ROW LEVEL SECURITY;
        ALTER TABLE public.user_enrichment_settings ENABLE ROW LEVEL SECURITY;
        CREATE POLICY request_activity_title_settings ON public.user_enrichment_settings FOR SELECT TO %s USING
            (user_id=NULLIF(current_setting('app.current_user_id',true),'')::uuid);
        CREATE TABLE public.osm_lifts(osm_id bigint,name text,aerialway text,geom geometry,source_region text);
        ALTER TABLE public.osm_lifts ENABLE ROW LEVEL SECURITY;`, previous, roleLiteral, pgx.Identifier{role}.Sanitize())
	if _, err := pool.Exec(ctx, setup); err != nil {
		t.Fatal(err)
	}
	state := func(want int64, installed bool) {
		t.Helper()
		var rows, version int64
		var dirty, objects bool
		if err := pool.QueryRow(ctx, `SELECT count(*),max(version),bool_or(dirty),
            to_regclass('public.skadia_activity_lift_refs') IS NOT NULL
            AND to_regclass('public.skadia_activity_lift_labels') IS NOT NULL
            AND to_regprocedure('public.skadia_lift_osm_metadata(bigint)') IS NOT NULL
            FROM public.schema_migrations`).Scan(&rows, &version, &dirty, &objects); err != nil {
			t.Fatal(err)
		}
		if rows != 1 || version != want || dirty || objects != installed {
			t.Fatalf("migration state rows=%d version=%d dirty=%v objects=%v", rows, version, dirty, objects)
		}
	}
	var pgErr *pgconn.PgError
	if err := applyPendingMigration(ctx, pool, target); !errors.As(err, &pgErr) || pgErr.Code != "0A000" || !strings.Contains(pgErr.Message, "local row security rules") {
		t.Fatalf("expected protected catalog refusal: %v", err)
	}
	state(previous, false)
	var unchanged bool
	if err := pool.QueryRow(ctx, `SELECT (SELECT relrowsecurity FROM pg_class WHERE oid='public.osm_lifts'::regclass)
        AND NOT EXISTS(SELECT FROM pg_policy WHERE polname IN ('request_lift_scope','request_lift_read'))
        AND NOT EXISTS(SELECT FROM pg_attribute WHERE attrelid IN ('public.segment_efforts'::regclass,'public.segments'::regclass,'public.user_enrichment_settings'::regclass) AND attacl IS NOT NULL)`).Scan(&unchanged); err != nil || !unchanged {
		t.Fatalf("refusal changed policies or grants: %v %v", unchanged, err)
	}
	if _, err := pool.Exec(ctx, `ALTER TABLE public.osm_lifts DISABLE ROW LEVEL SECURITY`); err != nil {
		t.Fatal(err)
	}
	if err := applyPendingMigration(ctx, pool, target); err != nil {
		t.Fatalf("retry after removing synthetic blocker: %v", err)
	}
	state(target.version, true)
}
