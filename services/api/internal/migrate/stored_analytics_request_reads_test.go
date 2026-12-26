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

func TestStoredAnalyticsRequestReadsRunnerRefusalAndRetry(t *testing.T) {
	ctx := t.Context()
	all, err := embeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	var target embeddedMigration
	var previous int64
	var targets int
	for i, m := range all {
		if strings.HasSuffix(m.name, "_stored_analytics_request_reads.up.sql") {
			target = m
			targets++
			if i > 0 {
				previous = all[i-1].version
			}
		}
	}
	if targets != 1 || previous == 0 {
		t.Fatal("stored analytics request reads topic or predecessor is missing/ambiguous")
	}
	if target.version >= provisionalMigrationFloor {
		t.Fatal("finalize stored analytics migration numbering before running database tests")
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
	t.Cleanup(pool.Close)

	var requestRole, readerRole, agentRole string
	if err := admin.QueryRow(ctx, `SELECT public.skadia_db_role('skadia_request'),
		public.skadia_db_role('skadia_readonly'),
		public.skadia_db_role('skadia_sql_agent')`).Scan(&requestRole, &readerRole, &agentRole); err != nil {
		t.Fatal(err)
	}
	quoteLit := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
	readerIdent := pgx.Identifier{readerRole}.Sanitize()
	agentIdent := pgx.Identifier{agentRole}.Sanitize()

	setup := fmt.Sprintf(`
		CREATE TABLE public.schema_migrations(version bigint PRIMARY KEY, dirty boolean NOT NULL);
		INSERT INTO public.schema_migrations VALUES(%d, false);
		CREATE FUNCTION public.skadia_db_role(base text) RETURNS name
			LANGUAGE sql IMMUTABLE STRICT AS $$
				SELECT CASE base
					WHEN 'skadia_request' THEN %s::name
					WHEN 'skadia_readonly' THEN %s::name
					WHEN 'skadia_sql_agent' THEN %s::name
				END
			$$;
		CREATE TABLE public.users(id uuid PRIMARY KEY);
		INSERT INTO public.users VALUES
			('00000000-0000-4000-8000-000000000001'),
			('00000000-0000-4000-8000-000000000002');
		CREATE TABLE public.analytics_cache (
			user_id     UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			cache_key   TEXT NOT NULL,
			computed_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
			expires_at  TIMESTAMPTZ,
			data        JSONB NOT NULL,
			PRIMARY KEY (user_id, cache_key)
		);
		GRANT SELECT ON public.analytics_cache TO %s;
		ALTER TABLE public.analytics_cache ENABLE ROW LEVEL SECURITY;
		CREATE POLICY user_isolation_direct ON public.analytics_cache FOR SELECT TO %s
			USING (user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid);

		CREATE TABLE public.user_daily_features (
			user_id     UUID NOT NULL,
			date        DATE NOT NULL,
			activity_id UUID DEFAULT '00000000-0000-0000-0000-000000000000',
			feature_key TEXT NOT NULL,
			value_num   DOUBLE PRECISION,
			value_json  JSONB,
			computed_at TIMESTAMPTZ DEFAULT NOW(),
			PRIMARY KEY (user_id, date, feature_key, activity_id)
		);
		GRANT SELECT ON public.user_daily_features TO %s, %s;
		ALTER TABLE public.user_daily_features ENABLE ROW LEVEL SECURITY;
		CREATE POLICY user_isolation_direct ON public.user_daily_features FOR SELECT TO %s
			USING (user_id = current_setting('app.current_user_id')::uuid);
		CREATE POLICY sql_agent_isolation ON public.user_daily_features FOR SELECT TO %s
			USING (user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid);
		CREATE POLICY sql_agent_area_health ON public.user_daily_features AS RESTRICTIVE FOR SELECT TO %s
			USING (CASE WHEN (SELECT current_user <> public.skadia_db_role('skadia_sql_agent')
				OR 'health' = ANY (string_to_array(current_setting('app.sql_agent_areas', true), ',')))
				THEN user_id IS NOT NULL ELSE false END);

		CREATE TABLE public.user_readiness_preferences (
			user_id          UUID PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
			preferred_source TEXT CHECK (preferred_source IS NULL OR preferred_source IN ('manufacturer','skadia')),
			updated_at       TIMESTAMPTZ NOT NULL DEFAULT NOW()
		);
		ALTER TABLE public.user_readiness_preferences ENABLE ROW LEVEL SECURITY;
		CREATE POLICY user_isolation_direct ON public.user_readiness_preferences FOR SELECT TO %s
			USING (user_id = current_setting('app.current_user_id', true)::uuid);
		-- Introduce a synthetic blocker: disabled RLS with dormant policy.
		ALTER TABLE public.user_readiness_preferences DISABLE ROW LEVEL SECURITY;
		INSERT INTO public.analytics_cache (user_id, cache_key, data)
			VALUES ('00000000-0000-4000-8000-000000000001', 'clusters', '{"synthetic":1}'::jsonb);
	`, previous, quoteLit(requestRole), quoteLit(readerRole), quoteLit(agentRole),
		readerIdent, readerIdent, readerIdent, agentIdent, readerIdent, agentIdent, agentIdent, readerIdent)
	if _, err := pool.Exec(ctx, setup); err != nil {
		t.Fatal(err)
	}

	checkVersion := func(want int64) {
		t.Helper()
		var count, version int64
		var dirty bool
		if err := pool.QueryRow(ctx, `SELECT count(*), max(version), bool_or(dirty) FROM public.schema_migrations`).Scan(&count, &version, &dirty); err != nil {
			t.Fatal(err)
		}
		if count != 1 || version != want || dirty {
			t.Fatalf("version rows=%d version=%d dirty=%v; want one clean %d", count, version, dirty, want)
		}
	}

	checkVersion(previous)
	var pgErr *pgconn.PgError
	if err := applyPendingMigration(ctx, pool, target); !errors.As(err, &pgErr) ||
		pgErr.Code != "P0001" ||
		!strings.Contains(pgErr.Message, "unexpected row security state") ||
		pgErr.Hint == "" {
		t.Fatalf("expected P0001 unexpected row-security refusal with HINT, got %v", err)
	}
	checkVersion(previous)
	var managedPolicyCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_policy
		WHERE polrelid IN ('public.analytics_cache'::regclass, 'public.user_daily_features'::regclass, 'public.user_readiness_preferences'::regclass)
		  AND polname IN ('request_stored_analytics_account', 'request_stored_analytics_read')`).Scan(&managedPolicyCount); err != nil || managedPolicyCount != 0 {
		t.Fatalf("refused migration left managed policies behind: %d (%v)", managedPolicyCount, err)
	}

	// Remove blocker and retry via the real runner.
	if _, err := pool.Exec(ctx, `ALTER TABLE public.user_readiness_preferences ENABLE ROW LEVEL SECURITY`); err != nil {
		t.Fatal(err)
	}
	if err := applyPendingMigration(ctx, pool, target); err != nil {
		t.Fatalf("retry after removing blocker: %v", err)
	}
	checkVersion(target.version)
	var granted int
	if err := pool.QueryRow(ctx, `
		SELECT count(*)
		FROM pg_attribute a
		JOIN pg_class c ON c.oid = a.attrelid
		CROSS JOIN LATERAL aclexplode(a.attacl) g
		WHERE c.oid IN ('public.analytics_cache'::regclass, 'public.user_daily_features'::regclass, 'public.user_readiness_preferences'::regclass)
		  AND a.attnum > 0 AND NOT a.attisdropped
		  AND g.grantee = $1::name::regrole::oid
		  AND g.privilege_type = 'SELECT'
		  AND NOT g.is_grantable
	`, requestRole).Scan(&granted); err != nil || granted != 13 {
		t.Fatalf("expected 13 granted columns after retry, got %d (%v)", granted, err)
	}
	// Idempotent re-application.
	if err := applyPendingMigration(ctx, pool, target); err != nil {
		t.Fatalf("idempotent re-apply failed: %v", err)
	}
	checkVersion(target.version)
}
