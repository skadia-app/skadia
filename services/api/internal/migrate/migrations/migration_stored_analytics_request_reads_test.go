package migrations_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func storedAnalyticsSecurityState(t *testing.T, tx pgx.Tx) string {
	t.Helper()
	var state string
	if err := tx.QueryRow(t.Context(), `
		SELECT jsonb_object_agg(c.relname, jsonb_build_object(
			'owner', pg_catalog.pg_get_userbyid(c.relowner),
			'enabled', c.relrowsecurity,
			'forced', c.relforcerowsecurity,
			'acl', COALESCE((
				SELECT jsonb_agg(jsonb_build_array(
					pg_catalog.pg_get_userbyid(a.grantor),
					CASE WHEN a.grantee = 0 THEN 'PUBLIC' ELSE pg_catalog.pg_get_userbyid(a.grantee) END,
					a.privilege_type, a.is_grantable
				) ORDER BY pg_catalog.pg_get_userbyid(a.grantor),
					CASE WHEN a.grantee = 0 THEN 'PUBLIC' ELSE pg_catalog.pg_get_userbyid(a.grantee) END,
					a.privilege_type, a.is_grantable)
				FROM pg_catalog.aclexplode(COALESCE(c.relacl, pg_catalog.acldefault('r', c.relowner))) a
			), '[]'::jsonb),
			'columns', COALESCE((
				SELECT jsonb_agg(jsonb_build_array(att.attname, COALESCE((
					SELECT jsonb_agg(jsonb_build_array(
						pg_catalog.pg_get_userbyid(a.grantor),
						CASE WHEN a.grantee = 0 THEN 'PUBLIC' ELSE pg_catalog.pg_get_userbyid(a.grantee) END,
						a.privilege_type, a.is_grantable
					) ORDER BY pg_catalog.pg_get_userbyid(a.grantor),
						CASE WHEN a.grantee = 0 THEN 'PUBLIC' ELSE pg_catalog.pg_get_userbyid(a.grantee) END,
						a.privilege_type, a.is_grantable)
					FROM pg_catalog.aclexplode(att.attacl) a
				), '[]'::jsonb)) ORDER BY att.attnum)
				FROM pg_catalog.pg_attribute att
				WHERE att.attrelid = c.oid AND att.attnum > 0 AND NOT att.attisdropped
			), '[]'::jsonb),
			'policies', COALESCE((
				SELECT jsonb_agg(jsonb_build_array(
					p.polname, p.polpermissive, p.polcmd::text,
					(SELECT jsonb_agg(CASE WHEN r = 0 THEN 'PUBLIC' ELSE pg_catalog.pg_get_userbyid(r) END
						ORDER BY CASE WHEN r = 0 THEN 'PUBLIC' ELSE pg_catalog.pg_get_userbyid(r) END)
					 FROM unnest(p.polroles) r),
					pg_catalog.pg_get_expr(p.polqual, p.polrelid),
					pg_catalog.pg_get_expr(p.polwithcheck, p.polrelid)
				) ORDER BY p.polname)
				FROM pg_catalog.pg_policy p WHERE p.polrelid = c.oid
			), '[]'::jsonb)
		))::text
		FROM pg_catalog.pg_class c
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = 'public'
		  AND c.relname IN ('analytics_cache', 'user_daily_features', 'user_readiness_preferences')
	`).Scan(&state); err != nil {
		t.Fatalf("read stored analytics security state: %v", err)
	}
	return state
}

func TestMigration_StoredAnalyticsRequestReads_DownIsOneStatement(t *testing.T) {
	_, down := migrationSQLFilesByTopic(t, "stored_analytics_request_reads")
	header, body, ok := strings.Cut(strings.TrimSpace(down), "\n")
	if !ok {
		t.Fatal("downgrade has no dollar-quoted DO block")
	}
	delimiter, ok := strings.CutPrefix(strings.TrimSpace(header), "DO ")
	if !ok || len(delimiter) < 2 || !strings.HasPrefix(delimiter, "$") || !strings.HasSuffix(delimiter, "$") {
		t.Fatal("downgrade must begin with a dollar-quoted DO block")
	}
	_, tail, ok := strings.Cut(body, delimiter)
	if !ok || strings.TrimSpace(tail) != ";" {
		t.Fatal("downgrade must not contain statements outside the guarded DO block")
	}
}

func TestMigration_StoredAnalyticsRequestReads_StockRoundTripAndExactACL(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "stored_analytics_request_reads")
	ctx := t.Context()
	tx, err := testdb.OpenOwn(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	assert := func(sql string, args ...any) {
		t.Helper()
		var ok bool
		if err := tx.QueryRow(ctx, sql, args...).Scan(&ok); err != nil || !ok {
			t.Fatalf("expected true: %s (%v)", sql, err)
		}
	}

	assert(`SELECT NOT (rolcanlogin OR rolsuper OR rolbypassrls)
		FROM pg_roles WHERE rolname = public.skadia_db_role('skadia_request')`)
	assert(`SELECT NOT has_any_column_privilege(r, 'public.users', 'SELECT')
		AND NOT has_table_privilege(r, 'public.analytics_cache', 'SELECT,INSERT,UPDATE,DELETE')
		AND NOT has_table_privilege(r, 'public.user_daily_features', 'SELECT,INSERT,UPDATE,DELETE')
		AND NOT has_table_privilege(r, 'public.user_readiness_preferences', 'SELECT,INSERT,UPDATE,DELETE')
		AND NOT has_column_privilege(r, 'public.user_daily_features', 'date', 'SELECT')
		AND NOT has_column_privilege(r, 'public.user_daily_features', 'computed_at', 'SELECT')
		FROM public.skadia_db_role('skadia_request') AS role(r)`)

	var grantedCols int
	if err := tx.QueryRow(ctx, `
		SELECT count(*)
		FROM pg_attribute a
		JOIN pg_class c ON c.oid = a.attrelid
		JOIN pg_namespace n ON n.oid = c.relnamespace
		CROSS JOIN LATERAL aclexplode(a.attacl) g
		WHERE n.nspname = 'public'
		  AND c.relname IN ('analytics_cache', 'user_daily_features', 'user_readiness_preferences')
		  AND a.attnum > 0 AND NOT a.attisdropped
		  AND g.grantee = public.skadia_db_role('skadia_request')::regrole::oid
		  AND g.privilege_type = 'SELECT'
		  AND NOT g.is_grantable
	`).Scan(&grantedCols); err != nil || grantedCols != 13 {
		t.Fatalf("expected exactly 13 non-grantable SELECT column grants for request role, got %d (%v)", grantedCols, err)
	}

	// Both policies (restrictive account + permissive read) must exist on all three tables.
	for _, tbl := range []string{"public.analytics_cache", "public.user_daily_features", "public.user_readiness_preferences"} {
		assert(`SELECT count(*) = 2 FROM pg_policy WHERE polrelid = $1::regclass
			AND polname IN ('request_stored_analytics_account', 'request_stored_analytics_read')`, tbl)
	}
	assert(`SELECT EXISTS (SELECT FROM pg_policy WHERE polrelid = 'public.user_daily_features'::regclass
		AND polname = 'sql_agent_area_health' AND NOT polpermissive)`)

	userA, userB := uuid.NewString(), uuid.NewString()
	actA, actB := uuid.NewString(), uuid.NewString()
	for _, u := range []string{userA, userB} {
		exec(`INSERT INTO users (id, username, registration_source) VALUES ($1, $1::uuid::text, 'test')`, u)
	}
	exec(`INSERT INTO activities (id, user_id, sport_type, started_at) VALUES ($1, $2, 'running', now()), ($3, $4, 'running', now())`, actA, userA, actB, userB)
	exec(`INSERT INTO analytics_cache (user_id, cache_key, data, computed_at, expires_at)
		VALUES ($1, 'clusters', '{"owner":"a"}'::jsonb, now(), now() + interval '1 hour'),
		       ($2, 'clusters', '{"owner":"b"}'::jsonb, now(), now() + interval '1 hour')`, userA, userB)
	exec(`INSERT INTO user_daily_features (user_id, date, activity_id, feature_key, value_num, value_json)
		VALUES ($1, '2026-01-02', $2, 'hrv.rmssd', 42.5, '{"a":1}'::jsonb),
		       ($3, '2026-01-02', $4, 'hrv.rmssd', 55.5, '{"b":2}'::jsonb)`, userA, actA, userB, actB)
	exec(`INSERT INTO user_readiness_preferences (user_id, preferred_source)
		VALUES ($1, 'skadia'), ($2, 'manufacturer')`, userA, userB)

	for _, tc := range []struct {
		account string
		source  string
	}{
		{userA, "skadia"},
		{userB, "manufacturer"},
		{userA, "skadia"},
	} {
		testdb.SetRequestAccount(t, tx, tc.account)
		assert(`SELECT count(data) = 1 AND bool_and(user_id = $1) FROM public.analytics_cache WHERE cache_key = 'clusters'`, tc.account)
		assert(`SELECT count(feature_key) = 1 AND bool_and(user_id = $1) FROM public.user_daily_features WHERE feature_key = 'hrv.rmssd'`, tc.account)
		assert(`SELECT count(preferred_source) = 1 AND bool_and(user_id = $1 AND preferred_source = $2) FROM public.user_readiness_preferences`, tc.account, tc.source)

		for _, deniedCol := range []string{"date", "computed_at"} {
			sp, err := tx.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var dummy any
			colErr := sp.QueryRow(ctx, `SELECT `+deniedCol+` FROM public.user_daily_features LIMIT 1`).Scan(&dummy)
			_ = sp.Rollback(ctx)
			var pgErr *pgconn.PgError
			if !errors.As(colErr, &pgErr) || pgErr.Code != "42501" {
				t.Fatalf("expected 42501 on ungranted user_daily_features.%s, got %v", deniedCol, colErr)
			}
		}
		exec(`RESET ROLE`)
	}

	testdb.SetRequestAccount(t, tx, "")
	assert(`SELECT NOT EXISTS (SELECT data FROM public.analytics_cache)
		AND NOT EXISTS (SELECT feature_key FROM public.user_daily_features)
		AND NOT EXISTS (SELECT preferred_source FROM public.user_readiness_preferences)`)
	exec(`RESET ROLE`)

	// Down -> Up -> Down -> Up round-trip must preserve exact security state.
	installedBefore := storedAnalyticsSecurityState(t, tx)
	exec(down)
	assert(`SELECT NOT has_any_column_privilege(r, 'public.analytics_cache', 'SELECT')
		AND NOT has_any_column_privilege(r, 'public.user_daily_features', 'SELECT')
		AND NOT has_any_column_privilege(r, 'public.user_readiness_preferences', 'SELECT')
		AND NOT EXISTS (SELECT FROM pg_policy WHERE polrelid IN (
			'public.analytics_cache'::regclass,
			'public.user_daily_features'::regclass,
			'public.user_readiness_preferences'::regclass
		) AND polname IN ('request_stored_analytics_account', 'request_stored_analytics_read'))
		FROM public.skadia_db_role('skadia_request') AS role(r)`)
	stockBefore := storedAnalyticsSecurityState(t, tx)

	exec(up)
	if got := storedAnalyticsSecurityState(t, tx); got != installedBefore {
		t.Fatalf("re-install security state drifted:\ngot:  %s\nwant: %s", got, installedBefore)
	}
	exec(down)
	if got := storedAnalyticsSecurityState(t, tx); got != stockBefore {
		t.Fatalf("second downgrade security state drifted:\ngot:  %s\nwant: %s", got, stockBefore)
	}
	exec(up)
}

func TestMigration_StoredAnalyticsRequestReads_ThirdPartyAndRefusalRules(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "stored_analytics_request_reads")
	pool := testdb.OpenOwn(t)

	t.Run("third-party SELECT grants and unrelated policies do not block install or rollback", func(t *testing.T) {
		ctx := t.Context()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, down); err != nil {
			t.Fatal(err)
		}
		thirdParty := "skadia_test_ro3_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
		thirdIdent := pgx.Identifier{thirdParty}.Sanitize()
		if _, err := tx.Exec(ctx, `CREATE ROLE `+thirdIdent+` NOLOGIN NOSUPERUSER NOBYPASSRLS`); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `GRANT SELECT ON public.analytics_cache, public.user_daily_features, public.user_readiness_preferences TO `+thirdIdent); err != nil {
			t.Fatal(err)
		}
		// Unrelated third-party policy and renamed reader policy must not block Request install.
		if _, err := tx.Exec(ctx, `CREATE POLICY thirdparty_read ON public.analytics_cache FOR SELECT TO `+thirdIdent+` USING (true)`); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `ALTER POLICY user_isolation_direct ON public.user_readiness_preferences RENAME TO custom_reader_name`); err != nil {
			t.Fatal(err)
		}
		before := storedAnalyticsSecurityState(t, tx)
		userA, userB := uuid.NewString(), uuid.NewString()
		actA, actB := uuid.NewString(), uuid.NewString()
		for _, u := range []string{userA, userB} {
			if _, err := tx.Exec(ctx, `INSERT INTO users (id, username, registration_source) VALUES ($1, $1::uuid::text, 'test')`, u); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO activities (id, user_id, sport_type, started_at) VALUES ($1, $2, 'running', now()), ($3, $4, 'running', now())`, actA, userA, actB, userB); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO analytics_cache (user_id, cache_key, data) VALUES ($1, 'clusters', '{"u":"a"}'::jsonb), ($2, 'clusters', '{"u":"b"}'::jsonb)`, userA, userB); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO user_daily_features (user_id, date, activity_id, feature_key, value_num) VALUES ($1, '2026-01-04', $2, 'hrv.rmssd', 48.0), ($3, '2026-01-04', $4, 'hrv.rmssd', 59.0)`, userA, actA, userB, actB); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO user_readiness_preferences (user_id, preferred_source) VALUES ($1, 'skadia'), ($2, 'manufacturer')`, userA, userB); err != nil {
			t.Fatal(err)
		}

		if _, err := tx.Exec(ctx, up); err != nil {
			t.Fatalf("up with third-party grant and policy: %v", err)
		}
		for _, account := range []string{userA, userB, userA} {
			testdb.SetRequestAccount(t, tx, account)
			var cacheN, featN, prefN int
			if err := tx.QueryRow(ctx, `SELECT count(data) FROM public.analytics_cache WHERE cache_key = 'clusters'`).Scan(&cacheN); err != nil || cacheN != 1 {
				t.Fatalf("analytics_cache visible rows for %s = %d, want 1 (%v)", account, cacheN, err)
			}
			if err := tx.QueryRow(ctx, `SELECT count(feature_key) FROM public.user_daily_features WHERE feature_key = 'hrv.rmssd'`).Scan(&featN); err != nil || featN != 1 {
				t.Fatalf("user_daily_features visible rows for %s = %d, want 1 (%v)", account, featN, err)
			}
			if err := tx.QueryRow(ctx, `SELECT count(preferred_source) FROM public.user_readiness_preferences`).Scan(&prefN); err != nil || prefN != 1 {
				t.Fatalf("user_readiness_preferences visible rows for %s = %d, want 1 (%v)", account, prefN, err)
			}
			if _, err := tx.Exec(ctx, `RESET ROLE`); err != nil {
				t.Fatal(err)
			}
		}
		var thirdPartyIntact bool
		if err := tx.QueryRow(ctx, `SELECT has_table_privilege($1::name, 'public.analytics_cache', 'SELECT')
			AND has_table_privilege($1::name, 'public.user_daily_features', 'SELECT')
			AND has_table_privilege($1::name, 'public.user_readiness_preferences', 'SELECT')
			AND EXISTS (SELECT FROM pg_policy WHERE polrelid = 'public.analytics_cache'::regclass AND polname = 'thirdparty_read')`, thirdParty).Scan(&thirdPartyIntact); err != nil || !thirdPartyIntact {
			t.Fatalf("third-party grants/policies were altered: %v (%v)", thirdPartyIntact, err)
		}
		if _, err := tx.Exec(ctx, down); err != nil {
			t.Fatalf("down with third-party grant: %v", err)
		}
		if got := storedAnalyticsSecurityState(t, tx); got != before {
			t.Fatal("down did not restore exact state with third-party grant")
		}
		if _, err := tx.Exec(ctx, up); err != nil {
			t.Fatalf("re-up with third-party grant: %v", err)
		}
	})

	t.Run("refuses incompatible policies, grants, RLS, FORCE and request role with HINT", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			setup    func(reqIdent string) string
			want     string
			wantHint string
		}{
			{
				name: "permissive PUBLIC policy",
				setup: func(string) string {
					return `CREATE POLICY synthetic_public_perm ON public.analytics_cache FOR SELECT TO PUBLIC USING (true)`
				},
				want: "existing policy for the request role",
			},
			{
				name: "restrictive PUBLIC policy",
				setup: func(string) string {
					return `CREATE POLICY synthetic_public_restr ON public.user_daily_features AS RESTRICTIVE FOR SELECT TO PUBLIC USING (true)`
				},
				want: "existing policy for the request role",
			},
			{
				name: "direct custom permissive policy for request role",
				setup: func(req string) string {
					return `CREATE POLICY synthetic_req_perm ON public.user_readiness_preferences FOR SELECT TO ` + req + ` USING (preferred_source = 'skadia')`
				},
				want: "existing policy for the request role",
			},
			{
				name: "direct custom restrictive policy for request role",
				setup: func(req string) string {
					return `CREATE POLICY synthetic_req_restr ON public.analytics_cache AS RESTRICTIVE FOR SELECT TO ` + req + ` USING (false)`
				},
				want: "existing policy for the request role",
			},
			{
				name: "pre-existing PUBLIC SELECT grant",
				setup: func(string) string {
					return `GRANT SELECT ON public.analytics_cache TO PUBLIC`
				},
				want:     "existing request grant",
				wantHint: "PUBLIC",
			},
			{
				name: "pre-existing request column grant with grant option",
				setup: func(req string) string {
					return `GRANT SELECT (data) ON public.analytics_cache TO ` + req + ` WITH GRANT OPTION`
				},
				want: "existing request grant",
			},
			{
				name: "disabled RLS with dormant policy",
				setup: func(string) string {
					return `ALTER TABLE public.user_readiness_preferences DISABLE ROW LEVEL SECURITY`
				},
				want: "unexpected row security state",
			},
			{
				name: "disabled RLS with no policies and no non-owner grants",
				setup: func(string) string {
					return `DROP POLICY user_isolation_direct ON public.user_readiness_preferences;
						ALTER TABLE public.user_readiness_preferences DISABLE ROW LEVEL SECURITY;`
				},
				want: "unexpected row security state",
			},
			{
				name: "FORCE ROW LEVEL SECURITY enabled",
				setup: func(string) string {
					return `ALTER TABLE public.analytics_cache FORCE ROW LEVEL SECURITY`
				},
				want: "unexpected row security state",
			},
			{
				name: "incompatible LOGIN request role",
				setup: func(req string) string {
					return `ALTER ROLE ` + req + ` LOGIN`
				},
				want: "incompatible request role",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				ctx := t.Context()
				tx, err := pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = tx.Rollback(ctx) }()
				if _, err := tx.Exec(ctx, down); err != nil {
					t.Fatal(err)
				}
				var requestRole string
				if err := tx.QueryRow(ctx, `SELECT public.skadia_db_role('skadia_request')`).Scan(&requestRole); err != nil {
					t.Fatal(err)
				}
				if _, err := tx.Exec(ctx, tc.setup(pgx.Identifier{requestRole}.Sanitize())); err != nil {
					t.Fatal(err)
				}
				before := storedAnalyticsSecurityState(t, tx)
				sp, err := tx.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				_, upErr := sp.Exec(ctx, up)
				_ = sp.Rollback(ctx)
				var pgErr *pgconn.PgError
				if !errors.As(upErr, &pgErr) || pgErr.Code != "P0001" || !strings.Contains(pgErr.Message, tc.want) || pgErr.Hint == "" || (tc.wantHint != "" && !strings.Contains(pgErr.Hint, tc.wantHint)) {
					t.Fatalf("expected P0001 containing %q with HINT (%q), got %v (hint=%q)", tc.want, tc.wantHint, upErr, func() string {
						if pgErr != nil {
							return pgErr.Hint
						}
						return ""
					}())
				}
				if got := storedAnalyticsSecurityState(t, tx); got != before {
					t.Fatal("refused install mutated table state")
				}
			})
		}
	})
}

func TestMigration_StoredAnalyticsRequestReads_ProducerInheritance(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "stored_analytics_request_reads")
	pool := testdb.OpenOwn(t)

	t.Run("refuses inheriting non-owner producer with read policy", func(t *testing.T) {
		ctx := t.Context()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, down); err != nil {
			t.Fatal(err)
		}
		var requestRole string
		if err := tx.QueryRow(ctx, `SELECT public.skadia_db_role('skadia_request')`).Scan(&requestRole); err != nil {
			t.Fatal(err)
		}
		prodRole := "skadia_test_prod_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
		prodIdent := pgx.Identifier{prodRole}.Sanitize()
		reqIdent := pgx.Identifier{requestRole}.Sanitize()
		if _, err := tx.Exec(ctx, `CREATE ROLE `+prodIdent+` NOLOGIN INHERIT NOSUPERUSER NOBYPASSRLS;
			GRANT `+reqIdent+` TO `+prodIdent+`;
			GRANT SELECT ON public.analytics_cache TO `+prodIdent+`;
			CREATE POLICY synthetic_prod_read ON public.analytics_cache FOR SELECT TO `+prodIdent+` USING (true);`); err != nil {
			t.Fatal(err)
		}
		before := storedAnalyticsSecurityState(t, tx)
		sp, err := tx.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		_, upErr := sp.Exec(ctx, up)
		_ = sp.Rollback(ctx)
		var pgErr *pgconn.PgError
		if !errors.As(upErr, &pgErr) || pgErr.Code != "P0001" || !strings.Contains(pgErr.Message, "inherits the request role") || pgErr.Hint == "" {
			t.Fatalf("expected P0001 producer inheritance refusal with HINT, got %v", upErr)
		}
		if got := storedAnalyticsSecurityState(t, tx); got != before {
			t.Fatal("refused producer check modified security state")
		}
	})

	t.Run("allows non-inheriting, insert-only, and bypassrls producers", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			setup func(prodIdent, reqIdent string) string
		}{
			{
				name: "NOINHERIT producer",
				setup: func(prod, req string) string {
					return `CREATE ROLE ` + prod + ` NOLOGIN NOINHERIT NOSUPERUSER NOBYPASSRLS;
						GRANT ` + req + ` TO ` + prod + `;
						GRANT SELECT ON public.analytics_cache TO ` + prod + `;
						CREATE POLICY synthetic_prod_read ON public.analytics_cache FOR SELECT TO ` + prod + ` USING (true);`
				},
			},
			{
				name: "INSERT-only inheriting producer",
				setup: func(prod, req string) string {
					return `CREATE ROLE ` + prod + ` NOLOGIN INHERIT NOSUPERUSER NOBYPASSRLS;
						GRANT ` + req + ` TO ` + prod + `;
						GRANT INSERT ON public.analytics_cache TO ` + prod + `;
						CREATE POLICY synthetic_prod_insert ON public.analytics_cache FOR INSERT TO ` + prod + ` WITH CHECK (true);`
				},
			},
			{
				name: "BYPASSRLS inheriting producer",
				setup: func(prod, req string) string {
					return `CREATE ROLE ` + prod + ` NOLOGIN INHERIT NOSUPERUSER BYPASSRLS;
						GRANT ` + req + ` TO ` + prod + `;
						GRANT SELECT ON public.analytics_cache TO ` + prod + `;
						CREATE POLICY synthetic_prod_read ON public.analytics_cache FOR SELECT TO ` + prod + ` USING (true);`
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				ctx := t.Context()
				tx, err := pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = tx.Rollback(ctx) }()
				if _, err := tx.Exec(ctx, down); err != nil {
					t.Fatal(err)
				}
				var requestRole string
				if err := tx.QueryRow(ctx, `SELECT public.skadia_db_role('skadia_request')`).Scan(&requestRole); err != nil {
					t.Fatal(err)
				}
				prodRole := "skadia_test_ok_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
				if _, err := tx.Exec(ctx, tc.setup(pgx.Identifier{prodRole}.Sanitize(), pgx.Identifier{requestRole}.Sanitize())); err != nil {
					t.Fatal(err)
				}
				if _, err := tx.Exec(ctx, up); err != nil {
					t.Fatalf("allowed producer %s failed install: %v", tc.name, err)
				}
			})
		}
	})
}

func TestMigration_StoredAnalyticsRequestReads_RollbackRefusesTampering(t *testing.T) {
	_, down := migrationSQLFilesByTopic(t, "stored_analytics_request_reads")
	pool := testdb.OpenOwn(t)

	for _, tc := range []struct {
		name  string
		setup func(requestIdent string) string
		want  string
	}{
		{
			name: "missing policy receipt comment",
			setup: func(string) string {
				return `COMMENT ON POLICY request_stored_analytics_account ON public.analytics_cache IS NULL`
			},
			want: "missing policy receipt",
		},
		{
			name: "later grant option added",
			setup: func(req string) string {
				return `GRANT SELECT (data) ON public.analytics_cache TO ` + req + ` WITH GRANT OPTION`
			},
			want: "installed column grants changed",
		},
		{
			name: "later managed policy modified",
			setup: func(string) string {
				return `ALTER POLICY request_stored_analytics_read ON public.user_readiness_preferences USING (user_id IS NOT NULL)`
			},
			want: "managed policies changed",
		},
		{
			name: "later FORCE flag changed",
			setup: func(string) string {
				return `ALTER TABLE public.user_daily_features FORCE ROW LEVEL SECURITY`
			},
			want: "row security changed",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			var requestRole string
			if err := tx.QueryRow(ctx, `SELECT public.skadia_db_role('skadia_request')`).Scan(&requestRole); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(ctx, tc.setup(pgx.Identifier{requestRole}.Sanitize())); err != nil {
				t.Fatal(err)
			}
			before := storedAnalyticsSecurityState(t, tx)
			sp, err := tx.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			_, downErr := sp.Exec(ctx, down)
			_ = sp.Rollback(ctx)
			var pgErr *pgconn.PgError
			if !errors.As(downErr, &pgErr) || pgErr.Code != "P0001" || !strings.Contains(pgErr.Message, tc.want) || pgErr.Hint == "" {
				t.Fatalf("expected P0001 containing %q with HINT, got %v (hint=%q)", tc.want, downErr, func() string {
					if pgErr != nil {
						return pgErr.Hint
					}
					return ""
				}())
			}
			if got := storedAnalyticsSecurityState(t, tx); got != before {
				t.Fatal("refused rollback changed security state")
			}
		})
	}

	t.Run("later unrelated third-party grant survives rollback", func(t *testing.T) {
		ctx := t.Context()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		other := "skadia_test_post_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
		otherIdent := pgx.Identifier{other}.Sanitize()
		if _, err := tx.Exec(ctx, `CREATE ROLE `+otherIdent+` NOLOGIN NOSUPERUSER NOBYPASSRLS;
			GRANT SELECT ON public.analytics_cache TO `+otherIdent); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, down); err != nil {
			t.Fatalf("rollback with unrelated post-install grant failed: %v", err)
		}
		var stillHas bool
		if err := tx.QueryRow(ctx, `SELECT has_table_privilege($1::name, 'public.analytics_cache', 'SELECT')`, other).Scan(&stillHas); err != nil || !stillHas {
			t.Fatalf("unrelated third-party grant lost on rollback: %v (%v)", stillHas, err)
		}
	})
}

func TestMigration_StoredAnalyticsRequestReads_MixedCaseAndDottedDBUser(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "stored_analytics_request_reads")
	pool := testdb.OpenOwn(t)

	for _, tc := range []struct {
		name   string
		prefix string
	}{
		{name: "mixed-case DB user", prefix: "SkadiaMixedUser_"},
		{name: "dotted DB user", prefix: "skadia.dot.user_"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()

			if _, err := tx.Exec(ctx, down); err != nil {
				t.Fatal(err)
			}
			roleName := tc.prefix + strings.ReplaceAll(uuid.NewString(), "-", "")[:8]
			roleIdent := pgx.Identifier{roleName}.Sanitize()
			if _, err := tx.Exec(ctx, `CREATE ROLE `+roleIdent+` LOGIN SUPERUSER;
				ALTER TABLE public.analytics_cache OWNER TO `+roleIdent+`;
				ALTER TABLE public.user_daily_features OWNER TO `+roleIdent+`;
				ALTER TABLE public.user_readiness_preferences OWNER TO `+roleIdent+`;
				SET LOCAL ROLE `+roleIdent); err != nil {
				t.Fatal(err)
			}
			var gotUser string
			if err := tx.QueryRow(ctx, `SELECT current_user::text`).Scan(&gotUser); err != nil || gotUser != roleName {
				t.Fatalf("current_user = %q, want %q (%v)", gotUser, roleName, err)
			}
			if _, err := tx.Exec(ctx, up); err != nil {
				t.Fatalf("up as %q failed: %v", roleName, err)
			}
			if _, err := tx.Exec(ctx, down); err != nil {
				t.Fatalf("down as %q failed: %v", roleName, err)
			}
			if _, err := tx.Exec(ctx, up); err != nil {
				t.Fatalf("re-up as %q failed: %v", roleName, err)
			}
			// Negative control: granting membership in the mixed-case/dotted DB user
			// to the request role must be refused cleanly with HINT.
			if _, err := tx.Exec(ctx, down); err != nil {
				t.Fatalf("down before membership refusal as %q failed: %v", roleName, err)
			}
			var requestRole string
			if err := tx.QueryRow(ctx, `SELECT public.skadia_db_role('skadia_request')`).Scan(&requestRole); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(ctx, `GRANT `+roleIdent+` TO `+pgx.Identifier{requestRole}.Sanitize()); err != nil {
				t.Fatal(err)
			}
			sp, err := tx.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			_, memberErr := sp.Exec(ctx, up)
			_ = sp.Rollback(ctx)
			var pgErr *pgconn.PgError
			if !errors.As(memberErr, &pgErr) || pgErr.Code != "P0001" || !strings.Contains(pgErr.Message, "incompatible request role") || pgErr.Hint == "" {
				t.Fatalf("expected P0001 incompatible request role with HINT for %q, got %v", roleName, memberErr)
			}
			if _, err := tx.Exec(ctx, `RESET ROLE`); err != nil {
				t.Fatal(err)
			}
		})
	}
}
