package migrations_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/migrate"
)

func titleSettingsExec(t *testing.T, tx pgx.Tx, sql string, args ...any) {
	t.Helper()
	if _, err := tx.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func titleSettingsTx(t *testing.T) pgx.Tx {
	t.Helper()
	tx, err := testdb.OpenOwn(t).Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	_, readerDown := migrationSQLFilesByTopic(t, "assistant_title_preferences")
	titleSettingsExec(t, tx, readerDown)
	_, liftDown := migrationSQLFilesByTopic(t, "activity_lift_reads")
	titleSettingsExec(t, tx, liftDown)
	return tx
}

// Normalize ACL storage while preserving ownership, policy definitions and
// comments, and the independent request-policy rollback snapshot.
func titleSettingsState(t *testing.T, tx pgx.Tx) string {
	t.Helper()
	var state string
	if err := tx.QueryRow(t.Context(), `
        SELECT jsonb_build_object(
            'tables', (SELECT jsonb_agg(jsonb_build_object(
                'table', c.relname, 'owner', c.relowner,
                'flags', ARRAY[c.relrowsecurity, c.relforcerowsecurity],
                'acl', (SELECT jsonb_agg(to_jsonb(a) ORDER BY a.grantee, a.grantor, a.privilege_type)
                    FROM pg_catalog.aclexplode(COALESCE(c.relacl, pg_catalog.acldefault('r', c.relowner))) AS a),
                'columns', (SELECT jsonb_agg(jsonb_build_array(att.attname, (
                        SELECT jsonb_agg(to_jsonb(a) ORDER BY a.grantee, a.grantor, a.privilege_type)
                        FROM pg_catalog.aclexplode(att.attacl) AS a)) ORDER BY att.attnum)
                    FROM pg_catalog.pg_attribute AS att
                    WHERE att.attrelid=c.oid AND att.attnum>0 AND NOT att.attisdropped),
                'policies', (SELECT jsonb_agg(jsonb_build_object(
                    'name', p.polname, 'command', p.polcmd, 'permissive', p.polpermissive,
                    'roles', p.polroles, 'using', pg_catalog.pg_get_expr(p.polqual,p.polrelid),
                    'check', pg_catalog.pg_get_expr(p.polwithcheck,p.polrelid),
                    'comment', pg_catalog.obj_description(p.oid,'pg_policy')) ORDER BY p.polname)
                    FROM pg_catalog.pg_policy AS p WHERE p.polrelid=c.oid)
            ) ORDER BY c.relname) FROM pg_catalog.pg_class AS c
            WHERE c.oid IN ('public.activities'::regclass, 'public.user_enrichment_settings'::regclass)),
            'request_snapshot', (SELECT jsonb_agg(to_jsonb(s) ORDER BY relation_name)
                FROM public.skadia_previous_request_rls AS s)
        )::text`).Scan(&state); err != nil {
		t.Fatal(err)
	}
	return state
}

func titleSettingsAccount(t *testing.T, tx pgx.Tx) string {
	t.Helper()
	var account string
	if err := tx.QueryRow(t.Context(), `
        INSERT INTO public.users(username) VALUES(gen_random_uuid()::text) RETURNING id`).Scan(&account); err != nil {
		t.Fatal(err)
	}
	return account
}

func requireTitleSettingsRows(t *testing.T, tx pgx.Tx, account, want string) {
	t.Helper()
	scope, err := tx.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer scope.Rollback(t.Context())
	testdb.SetRequestAccount(t, scope, account)
	var got string
	if err := scope.QueryRow(t.Context(), `
        SELECT COALESCE(string_agg(user_id::text || ':' || COALESCE(enable_auto_naming::text,'null') ||
            ':' || auto_title_display_policy, ',' ORDER BY user_id), '')
        FROM public.user_enrichment_settings`).Scan(&got); err != nil || got != want {
		t.Fatalf("title settings expected %q, got %q: %v", want, got, err)
	}
}

func requireTitleSettingsSearchPath(t *testing.T, tx pgx.Tx, want string) {
	t.Helper()
	var got string
	if err := tx.QueryRow(t.Context(), "SHOW search_path").Scan(&got); err != nil || got != want {
		t.Fatalf("migration changed search_path: got %q, want %q, err=%v", got, want, err)
	}
}

func TestMigration_ActivityTitleSettings_RoundTrip(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "activity_title_settings")
	tx := titleSettingsTx(t)
	titleSettingsExec(t, tx, down)
	titleSettingsExec(t, tx, "SET LOCAL search_path TO public, pg_catalog")
	before := titleSettingsState(t, tx)
	a := titleSettingsAccount(t, tx)
	b := titleSettingsAccount(t, tx)
	c := titleSettingsAccount(t, tx)
	missing := titleSettingsAccount(t, tx)
	titleSettingsExec(t, tx, `
        INSERT INTO public.user_enrichment_settings(user_id,enable_auto_naming,auto_title_display_policy,ocr_invoice_prompt)
        VALUES ($1,true,'auto_first','fixture-a'), ($2,false,'source_first','fixture-b'),
               ($3,NULL,'source_unless_generic','fixture-c')`, a, b, c)
	titleSettingsExec(t, tx, up)
	requireTitleSettingsSearchPath(t, tx, "public, pg_catalog")

	var narrow bool
	if err := tx.QueryRow(t.Context(), `
        WITH r AS (SELECT public.skadia_db_role('skadia_request') AS role)
        SELECT NOT has_table_privilege(role,'public.user_enrichment_settings','SELECT,INSERT,UPDATE,DELETE,TRUNCATE,TRIGGER,MAINTAIN')
            AND NOT has_any_column_privilege(role,'public.user_enrichment_settings','INSERT,UPDATE')
            AND (SELECT bool_and(has_column_privilege(role,attrelid,attname,'SELECT') =
                    (attname IN ('user_id','enable_auto_naming','auto_title_display_policy')))
                 FROM pg_catalog.pg_attribute
                 WHERE attrelid='public.user_enrichment_settings'::regclass AND attnum>0 AND NOT attisdropped)
        FROM r`).Scan(&narrow); err != nil || !narrow {
		t.Fatalf("expected only three readable columns and no write privileges: %t, %v", narrow, err)
	}
	requireTitleSettingsRows(t, tx, a, a+":true:auto_first")
	requireTitleSettingsRows(t, tx, b, b+":false:source_first")
	requireTitleSettingsRows(t, tx, c, c+":null:source_unless_generic")
	requireTitleSettingsRows(t, tx, missing, "")
	requireTitleSettingsRows(t, tx, uuid.NewString(), "")
	requireTitleSettingsRows(t, tx, "", "")

	for _, tc := range []struct{ name, sql string }{
		{"all_columns", "SELECT * FROM public.user_enrichment_settings"},
		{"unrelated_column", "SELECT ocr_invoice_prompt FROM public.user_enrichment_settings"},
		{"insert", "INSERT INTO public.user_enrichment_settings(user_id) VALUES($1) ON CONFLICT DO NOTHING"},
		{"update", "UPDATE public.user_enrichment_settings SET enable_auto_naming=false WHERE user_id=$1"},
		{"delete", "DELETE FROM public.user_enrichment_settings WHERE user_id=$1"},
		{"truncate", "TRUNCATE public.user_enrichment_settings"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scope, err := tx.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer scope.Rollback(t.Context())
			testdb.SetRequestAccount(t, scope, a)
			var args []any
			if strings.Contains(tc.sql, "$1") {
				args = []any{a}
			}
			_, err = scope.Exec(t.Context(), tc.sql, args...)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
				t.Fatalf("expected permission denial, got %v", err)
			}
		})
	}

	titleSettingsExec(t, tx, "SET LOCAL search_path TO pg_catalog, pg_temp")
	titleSettingsExec(t, tx, down)
	requireTitleSettingsSearchPath(t, tx, "pg_catalog, pg_temp")
	titleSettingsExec(t, tx, "SET LOCAL search_path TO public, pg_catalog")
	if after := titleSettingsState(t, tx); after != before {
		t.Fatal("rollback changed existing security flags, grants, ownership, or request-policy snapshot")
	}
	var rows string
	if err := tx.QueryRow(t.Context(), `
        SELECT string_agg(ocr_invoice_prompt, ',' ORDER BY ocr_invoice_prompt)
        FROM public.user_enrichment_settings WHERE user_id IN ($1,$2,$3)`, a, b, c).Scan(&rows); err != nil || rows != "fixture-a,fixture-b,fixture-c" {
		t.Fatalf("rollback changed settings rows: %q, %v", rows, err)
	}
}

func titleSettingsTestRole(t *testing.T, tx pgx.Tx, attributes string) string {
	t.Helper()
	name := "skadia_test_title_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	titleSettingsExec(t, tx, "CREATE ROLE "+pgx.Identifier{name}.Sanitize()+" "+attributes)
	return name
}

func TestMigration_ActivityTitleSettings_UnrelatedAllDataRoles(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "activity_title_settings")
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
					tx := titleSettingsTx(t)
					titleSettingsExec(t, tx, down)
					before := titleSettingsState(t, tx)
					accountA := titleSettingsAccount(t, tx)
					accountB := titleSettingsAccount(t, tx)
					titleSettingsExec(t, tx, `
                        INSERT INTO public.user_enrichment_settings(user_id,enable_auto_naming,auto_title_display_policy)
                        VALUES ($1,true,'auto_first'), ($2,false,'source_first')`, accountA, accountB)

					if timing == "after_upgrade" {
						titleSettingsExec(t, tx, up)
					}
					role := titleSettingsTestRole(t, tx, tc.attributes)
					titleSettingsExec(t, tx, "GRANT "+pgx.Identifier{group}.Sanitize()+
						" TO "+pgx.Identifier{role}.Sanitize()+" WITH INHERIT TRUE")
					if timing == "before_upgrade" {
						titleSettingsExec(t, tx, up)
					}

					var narrow bool
					if err := tx.QueryRow(t.Context(), `
                        SELECT NOT has_table_privilege(public.skadia_db_role('skadia_request'),
                            'public.user_enrichment_settings','SELECT,INSERT,UPDATE,DELETE')`).Scan(&narrow); err != nil || !narrow {
						t.Fatalf("unrelated role changed Request rights: narrow=%t, err=%v", narrow, err)
					}
					requireTitleSettingsRows(t, tx, accountA, accountA+":true:auto_first")
					requireTitleSettingsRows(t, tx, accountB, accountB+":false:source_first")
					requireTitleSettingsRows(t, tx, "", "")

					titleSettingsExec(t, tx, down)
					if after := titleSettingsState(t, tx); after != before {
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

func TestMigration_ActivityTitleSettings_RequestAllDataRoles(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "activity_title_settings")
	for _, group := range []string{"pg_read_all_data", "pg_write_all_data"} {
		for _, direction := range []string{"upgrade", "rollback"} {
			t.Run(group+"/"+direction, func(t *testing.T) {
				tx := titleSettingsTx(t)
				sql, problem := down, "non-owner row access changed"
				if direction == "upgrade" {
					titleSettingsExec(t, tx, down)
					sql, problem = up, "existing non-owner row access"
				}

				// Effective rights also include indirect membership, not just direct grants.
				bridge := titleSettingsTestRole(t, tx, "NOLOGIN NOSUPERUSER NOBYPASSRLS")
				var request string
				if err := tx.QueryRow(t.Context(), "SELECT public.skadia_db_role('skadia_request')").Scan(&request); err != nil {
					t.Fatal(err)
				}
				titleSettingsExec(t, tx, "GRANT "+pgx.Identifier{group}.Sanitize()+
					" TO "+pgx.Identifier{bridge}.Sanitize()+" WITH INHERIT TRUE")
				titleSettingsExec(t, tx, "GRANT "+pgx.Identifier{bridge}.Sanitize()+
					" TO "+pgx.Identifier{request}.Sanitize()+" WITH INHERIT TRUE")
				before := titleSettingsState(t, tx)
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
				if after := titleSettingsState(t, tx); after != before {
					t.Fatal("refusal changed policies, flags, ACLs or the request-policy snapshot")
				}
			})
		}
	}
}

func TestMigration_ActivityTitleSettings_Preflight(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "activity_title_settings")
	for _, tc := range []struct {
		name, ddl, problem string
		downgrade          bool
	}{
		{"enabled", "ALTER TABLE public.user_enrichment_settings ENABLE ROW LEVEL SECURITY", "existing row security or policies", false},
		{"force_while_disabled", "ALTER TABLE public.user_enrichment_settings FORCE ROW LEVEL SECURITY", "existing row security or policies", false},
		{"dormant_policy", "CREATE POLICY test_title_operator_policy ON public.user_enrichment_settings FOR SELECT USING (false)", "existing row security or policies", false},
		{"external_read", "GRANT SELECT ON public.user_enrichment_settings TO PUBLIC", "existing non-owner row access", false},
		{"external_column_update", "GRANT UPDATE(ocr_invoice_prompt) ON public.user_enrichment_settings TO PUBLIC", "existing non-owner row access", false},
		{"request_prior_column_read", "GRANT SELECT(user_id) ON public.user_enrichment_settings TO $REQUEST", "existing non-owner row access", false},
		{"request_login", "ALTER ROLE $REQUEST LOGIN", "request role has incompatible rights", false},
		{"request_bypass", "ALTER ROLE $REQUEST BYPASSRLS", "request role has incompatible rights", false},
		{"request_truncate", "GRANT TRUNCATE ON public.user_enrichment_settings TO $REQUEST", "request role has incompatible rights", false},
		{"all_data_membership", "GRANT pg_read_all_data TO $REQUEST", "existing non-owner row access", false},
		{"later_policy", "CREATE POLICY test_title_operator_policy ON public.user_enrichment_settings FOR SELECT USING (false)", "row security or policy changed", true},
		{"edited_installed_policy", "ALTER POLICY request_activity_title_settings ON public.user_enrichment_settings USING (false)", "row security or policy changed", true},
		{"edited_policy_roles", "ALTER POLICY request_activity_title_settings ON public.user_enrichment_settings TO PUBLIC", "row security or policy changed", true},
		{"removed_marker", "COMMENT ON POLICY request_activity_title_settings ON public.user_enrichment_settings IS NULL", "row security or policy changed", true},
		{"later_force", "ALTER TABLE public.user_enrichment_settings FORCE ROW LEVEL SECURITY", "row security or policy changed", true},
		{"disabled", "ALTER TABLE public.user_enrichment_settings DISABLE ROW LEVEL SECURITY", "row security or policy changed", true},
		{"later_read", "GRANT SELECT ON public.user_enrichment_settings TO PUBLIC", "non-owner row access changed", true},
		{"later_column_update", "GRANT UPDATE(enable_auto_naming) ON public.user_enrichment_settings TO $REQUEST", "non-owner row access changed", true},
		{"later_unrelated_column", "GRANT SELECT(ocr_invoice_prompt) ON public.user_enrichment_settings TO $REQUEST", "non-owner row access changed", true},
		{"later_grant_option", "GRANT SELECT(user_id) ON public.user_enrichment_settings TO $REQUEST WITH GRANT OPTION", "non-owner row access changed", true},
		{"later_all_data_membership", "GRANT pg_write_all_data TO $REQUEST", "non-owner row access changed", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx := titleSettingsTx(t)
			statement := down
			if !tc.downgrade {
				titleSettingsExec(t, tx, down)
				statement = up
			}
			var requestRole string
			if err := tx.QueryRow(t.Context(), "SELECT public.skadia_db_role('skadia_request')").Scan(&requestRole); err != nil {
				t.Fatal(err)
			}
			titleSettingsExec(t, tx, strings.ReplaceAll(tc.ddl, "$REQUEST", pgx.Identifier{requestRole}.Sanitize()))
			before := titleSettingsState(t, tx)
			attempt, err := tx.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			_, failure := attempt.Exec(t.Context(), statement)
			if err := attempt.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			var pgErr *pgconn.PgError
			if !errors.As(failure, &pgErr) || pgErr.Code != "0A000" || !strings.Contains(pgErr.Message, tc.problem) {
				t.Fatalf("expected migration preflight %q, got %v", tc.problem, failure)
			}
			if after := titleSettingsState(t, tx); after != before {
				t.Fatal("refusal changed policies, flags, ACLs or the request-policy snapshot")
			}
		})
	}
}

func TestMigration_ActivityTitleSettings_NonSuperuserOwner(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "activity_title_settings")
	tx := titleSettingsTx(t)
	titleSettingsExec(t, tx, down)
	a := titleSettingsAccount(t, tx)
	b := titleSettingsAccount(t, tx)
	owner := pgx.Identifier{"skadia_test_title_owner_" + strings.ReplaceAll(uuid.NewString(), "-", "")}.Sanitize()
	titleSettingsExec(t, tx, "CREATE ROLE "+owner+" NOLOGIN NOSUPERUSER NOBYPASSRLS")
	titleSettingsExec(t, tx, "GRANT USAGE,CREATE ON SCHEMA public TO "+owner)
	titleSettingsExec(t, tx, "ALTER TABLE public.user_enrichment_settings OWNER TO "+owner)
	titleSettingsExec(t, tx, "SET LOCAL search_path TO public, pg_catalog")
	before := titleSettingsState(t, tx)
	titleSettingsExec(t, tx, "SET LOCAL ROLE "+owner)
	titleSettingsExec(t, tx, up)
	requireTitleSettingsSearchPath(t, tx, "public, pg_catalog")

	// The legacy default-loading path writes even for an existing row. Exercise
	// both INSERT and ON CONFLICT UPDATE, returning a non-request-readable field.
	const loadDefaults = `
        INSERT INTO public.user_enrichment_settings(user_id) VALUES($1)
        ON CONFLICT(user_id) DO UPDATE SET user_id=$1
        RETURNING user_id, enable_auto_naming, auto_title_display_policy, COALESCE(ocr_invoice_prompt,'')`
	for _, account := range []string{a, b} {
		for attempt := range 2 {
			var gotID, policy, prompt string
			var enabled bool
			if err := tx.QueryRow(t.Context(), loadDefaults, account).Scan(&gotID, &enabled, &policy, &prompt); err != nil {
				t.Fatal(err)
			}
			if gotID != account || !enabled || policy != "source_unless_generic" || prompt != "" {
				t.Fatalf("owner default load attempt %d changed values: %q %v %q %q", attempt, gotID, enabled, policy, prompt)
			}
		}
	}
	var updated string
	if err := tx.QueryRow(t.Context(), `
        UPDATE public.user_enrichment_settings SET ocr_invoice_prompt='owner-updated',enable_auto_naming=false
        WHERE user_id=$1 RETURNING ocr_invoice_prompt`, b).Scan(&updated); err != nil || updated != "owner-updated" {
		t.Fatalf("owner update/return path failed: %q, %v", updated, err)
	}
	titleSettingsExec(t, tx, down)
	titleSettingsExec(t, tx, "RESET ROLE")
	if after := titleSettingsState(t, tx); after != before {
		t.Fatal("owner migration round trip changed the original security state")
	}
	var count int
	if err := tx.QueryRow(t.Context(), "SELECT count(*) FROM public.user_enrichment_settings WHERE user_id IN ($1,$2)", a, b).Scan(&count); err != nil || count != 2 {
		t.Fatalf("owner path lost rows during rollback: count=%d, err=%v", count, err)
	}
}

// The actual runner must keep the previous version clean when preflight refuses.
func TestMigration_ActivityTitleSettings_RefusalKeepsVersionClean(t *testing.T) {
	ctx := t.Context()
	admin := testdb.OpenOwn(t)
	name := "skadia_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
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

	// Only preflight dependencies are needed; refusal must precede request-role use.
	const previous int64 = 450
	if _, err := pool.Exec(ctx, `
        CREATE TABLE public.schema_migrations (version BIGINT PRIMARY KEY, dirty BOOLEAN NOT NULL);
        INSERT INTO public.schema_migrations VALUES (450, false);
        CREATE FUNCTION public.skadia_db_role(text) RETURNS name
            LANGUAGE sql AS $$ SELECT 'unused_for_guard'::name $$;
        CREATE TABLE public.user_enrichment_settings (user_id uuid,enable_auto_naming boolean,auto_title_display_policy text);
        ALTER TABLE public.user_enrichment_settings ENABLE ROW LEVEL SECURITY;
    `); err != nil {
		t.Fatal(err)
	}
	var pgErr *pgconn.PgError
	if err := migrate.Run(ctx, pool); !errors.As(err, &pgErr) || pgErr.Code != "0A000" ||
		pgErr.Message != "Cannot scope activity title settings: existing row security or policies" {
		t.Fatalf("expected title settings migration refusal, got %v", err)
	}
	var rows, version int64
	var dirty, unchanged bool
	if err := pool.QueryRow(ctx, `
        SELECT count(*), max(version), bool_or(dirty),
            (SELECT relrowsecurity AND NOT relforcerowsecurity AND relacl IS NULL
             FROM pg_catalog.pg_class WHERE oid='public.user_enrichment_settings'::regclass)
            AND NOT EXISTS (SELECT FROM pg_catalog.pg_policy WHERE polrelid='public.user_enrichment_settings'::regclass)
            AND NOT EXISTS (SELECT FROM pg_catalog.pg_attribute WHERE attrelid='public.user_enrichment_settings'::regclass AND attacl IS NOT NULL)
        FROM public.schema_migrations`).Scan(&rows, &version, &dirty, &unchanged); err != nil {
		t.Fatal(err)
	}
	if rows != 1 || version != previous || dirty || !unchanged {
		t.Fatalf("refusal changed schema or version: rows=%d version=%d dirty=%v unchanged=%v", rows, version, dirty, unchanged)
	}
}
