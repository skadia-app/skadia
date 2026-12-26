package migrations_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/migrate"
)

func enrichmentErrorsExec(t *testing.T, tx pgx.Tx, sql string, args ...any) {
	t.Helper()
	if _, err := tx.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

// Capture normalized ACLs, owner, flags and policies on both old tables and
// the independent 447 state. Empty ACL arrays and NULL have the same meaning.
func enrichmentErrorsState(t *testing.T, tx pgx.Tx) string {
	t.Helper()
	var state string
	err := tx.QueryRow(t.Context(), `
        SELECT jsonb_build_object(
            'tables', (SELECT jsonb_agg(jsonb_build_object(
                'table', c.relname, 'owner', c.relowner, 'flags', ARRAY[c.relrowsecurity, c.relforcerowsecurity],
                'acl', (SELECT jsonb_agg(to_jsonb(a) ORDER BY a.grantee, a.grantor, a.privilege_type)
                    FROM pg_catalog.aclexplode(COALESCE(c.relacl, pg_catalog.acldefault('r', c.relowner))) AS a),
                'columns', (SELECT jsonb_agg(jsonb_build_array(att.attname, (
                        SELECT jsonb_agg(to_jsonb(a) ORDER BY a.grantee, a.grantor, a.privilege_type)
                        FROM pg_catalog.aclexplode(att.attacl) AS a)) ORDER BY att.attnum)
                    FROM pg_catalog.pg_attribute AS att
                    WHERE att.attrelid=c.oid AND att.attnum>0 AND NOT att.attisdropped),
                'policies', (SELECT jsonb_agg(to_jsonb(p) ORDER BY p.policyname)
                    FROM pg_catalog.pg_policies AS p WHERE p.schemaname='public' AND p.tablename=c.relname)
            ) ORDER BY c.relname) FROM pg_catalog.pg_class AS c
            WHERE c.oid IN ('public.activities'::regclass, 'public.enrichment_errors'::regclass)),
            'request_snapshot', (SELECT jsonb_agg(to_jsonb(s) ORDER BY relation_name)
                FROM public.skadia_previous_request_rls AS s)
        )::text`).Scan(&state)
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func seedEnrichmentError(t *testing.T, tx pgx.Tx, label string) (string, string) {
	t.Helper()
	var account, activity string
	err := tx.QueryRow(t.Context(), `
        WITH u AS (INSERT INTO public.users(username) VALUES(gen_random_uuid()::text) RETURNING id)
        INSERT INTO public.activities(user_id,sport_type,started_at)
        SELECT id,'running',now() FROM u RETURNING user_id,id`).Scan(&account, &activity)
	if err != nil {
		t.Fatal(err)
	}
	enrichmentErrorsExec(t, tx,
		"INSERT INTO public.enrichment_errors(activity_id,module,error_message) VALUES($1,$2,$2)",
		activity, label)
	return account, activity
}

func requireEnrichmentErrorRows(t *testing.T, tx pgx.Tx, account, a, b, want string) {
	t.Helper()
	scope, err := tx.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer scope.Rollback(t.Context())
	testdb.SetRequestAccount(t, scope, account)
	var got string
	err = scope.QueryRow(t.Context(), `
        SELECT COALESCE(string_agg(module, ',' ORDER BY module), '')
        FROM public.enrichment_errors
        WHERE activity_id IN ($1, $2) OR module='ap9-fixture-orphan'`, a, b).Scan(&got)
	if err != nil || got != want {
		t.Fatalf("scope expected %q, got %q: %v", want, got, err)
	}
}

func requireEnrichmentErrorsSearchPath(t *testing.T, tx pgx.Tx, want string) {
	t.Helper()
	var got string
	if err := tx.QueryRow(t.Context(), "SHOW search_path").Scan(&got); err != nil || got != want {
		t.Fatalf("migration changed search_path: got %q, want %q, err=%v", got, want, err)
	}
}

func TestMigration_EnrichmentStatusErrors_RoundTrip(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "enrichment_status_errors")
	pool := testdb.OpenOwn(t)
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	requestAccountScopeRollback(t, tx)
	enrichmentErrorsExec(t, tx, down)
	enrichmentErrorsExec(t, tx, "SET LOCAL search_path TO public, pg_catalog")
	before := enrichmentErrorsState(t, tx)
	accountA, activityA := seedEnrichmentError(t, tx, "ap9-fixture-a")
	accountB, activityB := seedEnrichmentError(t, tx, "ap9-fixture-b")
	enrichmentErrorsExec(t, tx, "INSERT INTO public.enrichment_errors(module) VALUES('ap9-fixture-orphan')")

	enrichmentErrorsExec(t, tx, up)
	requireEnrichmentErrorsSearchPath(t, tx, "public, pg_catalog")
	var narrow bool
	err = tx.QueryRow(t.Context(), `
        WITH r AS (SELECT public.skadia_db_role('skadia_request') AS role)
        SELECT NOT has_table_privilege(role,'public.enrichment_errors','SELECT,INSERT,UPDATE,DELETE,TRUNCATE')
           AND NOT has_any_column_privilege(role,'public.enrichment_errors','INSERT,UPDATE')
           AND has_column_privilege(role,'public.enrichment_errors','activity_id','SELECT')
           AND has_column_privilege(role,'public.enrichment_errors','module','SELECT')
           AND has_column_privilege(role,'public.enrichment_errors','error_message','SELECT')
           AND NOT has_column_privilege(role,'public.enrichment_errors','id','SELECT')
           AND NOT has_column_privilege(role,'public.enrichment_errors','created_at','SELECT')
        FROM r`).Scan(&narrow)
	if err != nil || !narrow {
		t.Fatalf("scoped column ACL = %t: %v", narrow, err)
	}

	requireEnrichmentErrorRows(t, tx, accountA, activityA, activityB, "ap9-fixture-a")
	requireEnrichmentErrorRows(t, tx, accountB, activityA, activityB, "ap9-fixture-b")
	requireEnrichmentErrorRows(t, tx, "", activityA, activityB, "")

	t.Run("parent_policy_is_enforced", func(t *testing.T) {
		scope, err := tx.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer scope.Rollback(t.Context())
		var role string
		if err := scope.QueryRow(t.Context(), "SELECT public.skadia_db_role('skadia_request')").Scan(&role); err != nil {
			t.Fatal(err)
		}
		enrichmentErrorsExec(t, scope,
			"CREATE POLICY test_ap9_parent_visibility ON public.activities AS RESTRICTIVE FOR SELECT TO "+
				pgx.Identifier{role}.Sanitize()+" USING (false)")
		requireEnrichmentErrorRows(t, scope, accountA, activityA, activityB, "")
	})

	// The parent relation is no longer visible by its unqualified name.
	enrichmentErrorsExec(t, tx, "SET LOCAL search_path TO pg_catalog, pg_temp")
	enrichmentErrorsExec(t, tx, down)
	requireEnrichmentErrorsSearchPath(t, tx, "pg_catalog, pg_temp")
	enrichmentErrorsExec(t, tx, "SET LOCAL search_path TO public, pg_catalog")
	if after := enrichmentErrorsState(t, tx); after != before {
		t.Fatal("rollback changed existing security flags, grants, ownership, or the 447 snapshot")
	}
	var dataCount int
	if err := tx.QueryRow(t.Context(), `
        SELECT count(*) FROM public.enrichment_errors WHERE activity_id IN ($1, $2)`,
		activityA, activityB).Scan(&dataCount); err != nil || dataCount != 2 {
		t.Fatalf("rollback altered existing error rows: %d, %v", dataCount, err)
	}
}

func enrichmentErrorsTestRole(t *testing.T, tx pgx.Tx, attributes string) string {
	t.Helper()
	var name string
	if err := tx.QueryRow(t.Context(),
		"SELECT 'skadia_test_enrichment_' || replace(gen_random_uuid()::text,'-','')").Scan(&name); err != nil {
		t.Fatal(err)
	}
	enrichmentErrorsExec(t, tx, "CREATE ROLE "+pgx.Identifier{name}.Sanitize()+" "+attributes)
	return name
}

func TestMigration_EnrichmentStatusErrors_UnrelatedAllDataRoles(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "enrichment_status_errors")
	pool := testdb.OpenOwn(t)
	for _, group := range []string{"pg_read_all_data", "pg_write_all_data"} {
		for _, tc := range []struct {
			name, attributes string
			bypass           bool
		}{
			{"ordinary", "LOGIN NOSUPERUSER NOBYPASSRLS", false},
			{"bypass", "LOGIN NOSUPERUSER BYPASSRLS", true},
		} {
			for _, timing := range []string{"before_upgrade", "after_upgrade"} {
				t.Run(group+"/"+tc.name+"/"+timing, func(t *testing.T) {
					tx, err := pool.Begin(t.Context())
					if err != nil {
						t.Fatal(err)
					}
					defer tx.Rollback(t.Context())
					requestAccountScopeRollback(t, tx)
					enrichmentErrorsExec(t, tx, down)
					before := enrichmentErrorsState(t, tx)
					accountA, activityA := seedEnrichmentError(t, tx, "all-data-fixture-a")
					accountB, activityB := seedEnrichmentError(t, tx, "all-data-fixture-b")

					if timing == "after_upgrade" {
						enrichmentErrorsExec(t, tx, up)
					}
					role := enrichmentErrorsTestRole(t, tx, tc.attributes)
					enrichmentErrorsExec(t, tx, "GRANT "+pgx.Identifier{group}.Sanitize()+
						" TO "+pgx.Identifier{role}.Sanitize()+" WITH INHERIT TRUE")
					if timing == "before_upgrade" {
						enrichmentErrorsExec(t, tx, up)
					}

					var narrow bool
					if err := tx.QueryRow(t.Context(), `
                        SELECT NOT has_table_privilege(public.skadia_db_role('skadia_request'),
                            'public.enrichment_errors','SELECT,INSERT,UPDATE,DELETE')`).Scan(&narrow); err != nil || !narrow {
						t.Fatalf("unrelated role changed Request rights: narrow=%t, err=%v", narrow, err)
					}
					requireEnrichmentErrorRows(t, tx, accountA, activityA, activityB, "all-data-fixture-a")
					requireEnrichmentErrorRows(t, tx, accountB, activityA, activityB, "all-data-fixture-b")
					requireEnrichmentErrorRows(t, tx, "", activityA, activityB, "")

					enrichmentErrorsExec(t, tx, down)
					if after := enrichmentErrorsState(t, tx); after != before {
						t.Fatal("round trip changed the original table security state")
					}
					var untouched bool
					if err := tx.QueryRow(t.Context(), `
                        SELECT rolcanlogin AND NOT rolsuper AND rolbypassrls = $2
                            AND pg_has_role(oid, $3::regrole, 'USAGE')
                        FROM pg_roles WHERE rolname = $1`, role, tc.bypass, group).Scan(&untouched); err != nil || !untouched {
						t.Fatalf("migration changed unrelated role attributes or membership: untouched=%t, err=%v", untouched, err)
					}
				})
			}
		}
	}
}

func TestMigration_EnrichmentStatusErrors_RequestAllDataRoles(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "enrichment_status_errors")
	pool := testdb.OpenOwn(t)
	for _, group := range []string{"pg_read_all_data", "pg_write_all_data"} {
		for _, direction := range []string{"upgrade", "rollback"} {
			t.Run(group+"/"+direction, func(t *testing.T) {
				tx, err := pool.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(t.Context())
				requestAccountScopeRollback(t, tx)
				sql, problem := down, "non-owner row access changed"
				if direction == "upgrade" {
					enrichmentErrorsExec(t, tx, down)
					sql, problem = up, "existing non-owner row access"
				}

				// Effective rights also include indirect membership, not just direct grants.
				bridge := enrichmentErrorsTestRole(t, tx, "NOLOGIN NOSUPERUSER NOBYPASSRLS")
				var request string
				if err := tx.QueryRow(t.Context(), "SELECT public.skadia_db_role('skadia_request')").Scan(&request); err != nil {
					t.Fatal(err)
				}
				enrichmentErrorsExec(t, tx, "GRANT "+pgx.Identifier{group}.Sanitize()+
					" TO "+pgx.Identifier{bridge}.Sanitize()+" WITH INHERIT TRUE")
				enrichmentErrorsExec(t, tx, "GRANT "+pgx.Identifier{bridge}.Sanitize()+
					" TO "+pgx.Identifier{request}.Sanitize()+" WITH INHERIT TRUE")
				before := enrichmentErrorsState(t, tx)
				attempt, err := tx.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				_, failure := attempt.Exec(t.Context(), sql)
				if err := attempt.Rollback(t.Context()); err != nil {
					t.Fatal(err)
				}
				var pgErr *pgconn.PgError
				if !errors.As(failure, &pgErr) || pgErr.Code != "0A000" || !strings.Contains(pgErr.Message, problem) {
					t.Fatalf("expected Request rights refusal %q, got %v", problem, failure)
				}
				if after := enrichmentErrorsState(t, tx); after != before {
					t.Fatal("refusal changed existing policies, flags, ACLs or the 447 snapshot")
				}
			})
		}
	}
}

func TestMigration_EnrichmentStatusErrors_Preflight(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "enrichment_status_errors")
	pool := testdb.OpenOwn(t)
	for _, tc := range []struct {
		name, ddl, problem string
		downgrade          bool
	}{
		{"enabled", "ALTER TABLE public.enrichment_errors ENABLE ROW LEVEL SECURITY", "existing row security or policies", false},
		{"force_while_disabled", "ALTER TABLE public.enrichment_errors FORCE ROW LEVEL SECURITY", "existing row security or policies", false},
		{"dormant_policy", "CREATE POLICY test_ap9_operator_policy ON public.enrichment_errors FOR SELECT USING (false)", "existing row security or policies", false},
		{"external_read", "GRANT SELECT ON public.enrichment_errors TO PUBLIC", "existing non-owner row access", false},
		{"external_column_update", "GRANT UPDATE(error_message) ON public.enrichment_errors TO PUBLIC", "existing non-owner row access", false},
		{"later_policy", "CREATE POLICY test_ap9_operator_policy ON public.enrichment_errors FOR SELECT USING (false)", "row security or policy changed", true},
		{"edited_installed_policy", "ALTER POLICY request_enrichment_errors ON public.enrichment_errors USING (false)", "row security or policy changed", true},
		{"later_grant", "GRANT SELECT ON public.enrichment_errors TO PUBLIC", "non-owner row access changed", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			requestAccountScopeRollback(t, tx)
			sql := down
			if !tc.downgrade {
				enrichmentErrorsExec(t, tx, down)
				sql = up
			}
			enrichmentErrorsExec(t, tx, tc.ddl)
			before := enrichmentErrorsState(t, tx)
			attempt, err := tx.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var pgErr *pgconn.PgError
			_, failure := attempt.Exec(ctx, sql)
			if err := attempt.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if !errors.As(failure, &pgErr) || pgErr.Code != "0A000" || !strings.Contains(pgErr.Message, tc.problem) {
				t.Fatalf("expected migration preflight %q, got %v", tc.problem, failure)
			}
			if after := enrichmentErrorsState(t, tx); after != before {
				t.Fatal("refusal changed existing policies, flags, ACLs or the 447 snapshot")
			}
		})
	}
}

func TestMigration_EnrichmentStatusErrors_NonSuperuserOwner(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "enrichment_status_errors")
	pool := testdb.OpenOwn(t)
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	requestAccountScopeRollback(t, tx)
	enrichmentErrorsExec(t, tx, down)
	var name string
	if err := tx.QueryRow(t.Context(), "SELECT 'skadia_test_ap9_owner_' || replace(gen_random_uuid()::text,'-','')").Scan(&name); err != nil {
		t.Fatal(err)
	}
	owner := pgx.Identifier{name}.Sanitize()
	enrichmentErrorsExec(t, tx, "CREATE ROLE "+owner+" NOLOGIN NOSUPERUSER NOBYPASSRLS")
	enrichmentErrorsExec(t, tx, "GRANT USAGE,CREATE ON SCHEMA public TO "+owner)
	enrichmentErrorsExec(t, tx, "ALTER TABLE public.enrichment_errors OWNER TO "+owner)
	enrichmentErrorsExec(t, tx, "SET LOCAL ROLE "+owner)
	enrichmentErrorsExec(t, tx, up)
	enrichmentErrorsExec(t, tx, "INSERT INTO public.enrichment_errors(module) VALUES ('ap9-owner-write')")
	var count int
	if err := tx.QueryRow(t.Context(),
		"SELECT count(*) FROM public.enrichment_errors WHERE module='ap9-owner-write'").Scan(&count); err != nil || count != 1 {
		t.Fatalf("existing table-owner path failed: count=%d, err=%v", count, err)
	}
	enrichmentErrorsExec(t, tx, down)
}

// Exercise the actual runner, since rollback of the SQL alone does not prove
// that the preflight refusal leaves the prior migration version clean.
func TestMigration_EnrichmentStatusErrors_RefusalKeepsVersionClean(t *testing.T) {
	ctx := t.Context()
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
	var actual string
	if err := pool.QueryRow(ctx, "SELECT current_database()").Scan(&actual); err != nil || actual != name {
		t.Fatalf("unexpected synthetic migration database %q: %v", actual, err)
	}

	// Only the declarations and guarded table are needed for this refusal.
	// No request role is created: the guard must stop before using it.
	const previous int64 = 449
	if _, err := pool.Exec(ctx, `
        CREATE TABLE public.schema_migrations (version BIGINT PRIMARY KEY, dirty BOOLEAN NOT NULL);
        INSERT INTO public.schema_migrations VALUES (449, false);
        CREATE FUNCTION public.skadia_db_role(text) RETURNS name
            LANGUAGE sql AS $$ SELECT 'unused_for_guard'::name $$;
        CREATE TABLE public.enrichment_errors (activity_id uuid, module text, error_message text);
        ALTER TABLE public.enrichment_errors ENABLE ROW LEVEL SECURITY;
    `); err != nil {
		t.Fatal(err)
	}
	var pgErr *pgconn.PgError
	if err := migrate.Run(ctx, pool); !errors.As(err, &pgErr) || pgErr.Code != "0A000" ||
		pgErr.Message != "Cannot scope enrichment errors: existing row security or policies" {
		t.Fatalf("expected enrichment errors migration refusal, got %v", err)
	}

	var rows, version int64
	var dirty, unchanged bool
	if err := pool.QueryRow(ctx, `
        SELECT count(*), max(version), bool_or(dirty),
            (SELECT relrowsecurity AND NOT relforcerowsecurity AND relacl IS NULL
             FROM pg_catalog.pg_class WHERE oid = 'public.enrichment_errors'::regclass)
            AND NOT EXISTS (SELECT FROM pg_catalog.pg_policy
                            WHERE polrelid = 'public.enrichment_errors'::regclass)
            AND NOT EXISTS (SELECT FROM pg_catalog.pg_attribute
                            WHERE attrelid = 'public.enrichment_errors'::regclass AND attacl IS NOT NULL)
        FROM public.schema_migrations
    `).Scan(&rows, &version, &dirty, &unchanged); err != nil {
		t.Fatal(err)
	}
	if rows != 1 || version != previous || dirty || !unchanged {
		t.Fatalf("refusal changed schema or version: rows=%d version=%d dirty=%v unchanged=%v", rows, version, dirty, unchanged)
	}
}
