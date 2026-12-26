package migrations_test

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func requestAccountScopeTx(t *testing.T) (tx pgx.Tx, role string) {
	t.Helper()
	pool := testdb.OpenOwn(t)
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := tx.Rollback(ctx); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
			t.Errorf("rollback fixture transaction: %v", err)
		}
	})
	return tx, pgx.Identifier{dbrole.ForDatabase(dbrole.Request, pool.Config().ConnConfig.Database)}.Sanitize()
}

func requestAccountScopeExec(t *testing.T, tx pgx.Tx, sql string, args ...any) {
	t.Helper()
	if _, err := tx.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("%.120s: %v", strings.TrimSpace(sql), err)
	}
}

// requestAccountScopeRollback takes back the account rules and every later
// migration of the request role, so that a test can work on the state before
// them or roll back an earlier migration.
func requestAccountScopeRollback(t *testing.T, tx pgx.Tx) {
	t.Helper()
	rollBackLaterRequestMigrations(t, tx, "request_account_scope")
	_, down := migrationSQLFilesByTopic(t, "request_account_scope")
	requestAccountScopeExec(t, tx, down)
}

// requestAccountScopeState reads the policies, row security settings, grants
// and rule functions of the public tables. With withRequestRole false it
// leaves out what belongs to the request role, so that the rest can be compared.
func requestAccountScopeState(t *testing.T, tx pgx.Tx, withRequestRole bool) string {
	t.Helper()
	var state string
	if err := tx.QueryRow(t.Context(), `
		WITH request AS (
			SELECT oid FROM pg_roles WHERE rolname = public.skadia_db_role('skadia_request')
		)
		SELECT jsonb_build_object(
			'policies', (
				SELECT jsonb_agg(jsonb_build_array(c.relname, p.polname, p.polpermissive, p.polcmd,
					(SELECT jsonb_agg(CASE WHEN applies.role_oid = 0 THEN 'PUBLIC' ELSE pg_get_userbyid(applies.role_oid) END ORDER BY 1)
					 FROM unnest(p.polroles) AS applies(role_oid)),
					pg_get_expr(p.polqual, p.polrelid), pg_get_expr(p.polwithcheck, p.polrelid),
					obj_description(p.oid, 'pg_policy')) ORDER BY c.relname, p.polname)
				FROM pg_policy p JOIN pg_class c ON c.oid = p.polrelid, request
				WHERE c.relnamespace = 'public'::regnamespace AND ($1 OR NOT request.oid = ANY (p.polroles))),
			'tables', (
				SELECT jsonb_agg(jsonb_build_array(c.relname, c.relrowsecurity, c.relforcerowsecurity,
					(SELECT jsonb_agg(jsonb_build_array(pg_get_userbyid(a.grantor), a.grantee::regrole::text, a.privilege_type, a.is_grantable)
					                  ORDER BY a.grantee::regrole::text, a.privilege_type, pg_get_userbyid(a.grantor))
					 FROM aclexplode(c.relacl) a, request WHERE $1 OR a.grantee <> request.oid)) ORDER BY c.relname)
				FROM pg_class c WHERE c.relnamespace = 'public'::regnamespace AND c.relkind IN ('r', 'p', 'v')),
			'columns', (
				SELECT jsonb_agg(jsonb_build_array(c.relname, att.attname, a.grantee::regrole::text, a.privilege_type)
				                 ORDER BY c.relname, att.attname, a.grantee::regrole::text, a.privilege_type)
				FROM pg_class c JOIN pg_attribute att ON att.attrelid = c.oid
				CROSS JOIN LATERAL aclexplode(att.attacl) a, request
				WHERE c.relnamespace = 'public'::regnamespace AND ($1 OR a.grantee <> request.oid)),
			'functions', (
				SELECT jsonb_agg(jsonb_build_array(p.oid::regprocedure::text, p.prosrc, p.proacl::text) ORDER BY p.oid::regprocedure::text)
				FROM pg_proc p WHERE $1 AND p.pronamespace = 'public'::regnamespace AND p.proname LIKE 'skadia\_request\_%')
		)::text`, withRequestRole).Scan(&state); err != nil {
		t.Fatalf("read rule state: %v", err)
	}
	return state
}

// requestAccountScopeAccounts adds two accounts with one activity and one
// event each and returns the accounts.
func requestAccountScopeAccounts(t *testing.T, tx pgx.Tx) (a, b string) {
	t.Helper()
	a, b = uuid.NewString(), uuid.NewString()
	for _, account := range []string{a, b} {
		requestAccountScopeExec(t, tx, `
			WITH account AS (INSERT INTO users(id,username) VALUES($1,$1::uuid::text) RETURNING id),
			     activity AS (INSERT INTO activities(user_id,sport_type,started_at) SELECT id,'running',now() FROM account RETURNING id)
			INSERT INTO activity_events(activity_id,timestamp,event,event_type) SELECT id,now(),1,1 FROM activity`, account)
	}
	return a, b
}

// requestAccountScopeReads checks, in a savepoint, that each account reads
// exactly its own activity and event under the request role.
func requestAccountScopeReads(t *testing.T, tx pgx.Tx, accounts ...string) {
	t.Helper()
	sp, err := tx.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer sp.Rollback(t.Context())
	for _, account := range accounts {
		testdb.SetRequestAccount(t, sp, account)
		var own, activities, events int
		if err := sp.QueryRow(t.Context(), `
			SELECT (SELECT count(*) FROM activities WHERE user_id = $1),
			       (SELECT count(*) FROM activities),
			       (SELECT count(*) FROM activity_events)`, account).Scan(&own, &activities, &events); err != nil {
			t.Fatal(err)
		}
		if own != 1 || activities != 1 || events != 1 {
			t.Fatalf("account %s reads %d own of %d activities and %d events, want 1, 1 and 1", account, own, activities, events)
		}
	}
}

// Up, down and up again on the stock schema: each direction leaves the state
// of the other run, the rules and grants of other roles never change, and the
// rollback returns the rule function as it was first installed.
func TestMigration_RequestAccountScope_RoundTrip(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "request_account_scope")
	tx, _ := requestAccountScopeTx(t)
	rollBackLaterRequestMigrations(t, tx, "request_account_scope")
	a, b := requestAccountScopeAccounts(t, tx)
	upgraded, others := requestAccountScopeState(t, tx, true), requestAccountScopeState(t, tx, false)
	requestAccountScopeReads(t, tx, a, b, a)

	requestAccountScopeExec(t, tx, down)
	rolledBack := requestAccountScopeState(t, tx, true)
	var clean bool
	if err := tx.QueryRow(t.Context(), `
		SELECT NOT EXISTS (SELECT FROM pg_policy WHERE polname = 'request_account_scope')
		   AND to_regprocedure('public.skadia_request_conditions(regclass,boolean,boolean)') IS NULL
		   AND to_regprocedure('public.skadia_request_account_scope(regclass,boolean,boolean)') IS NULL
		   AND to_regprocedure('public.skadia_request_rule_gaps()') IS NULL
		   AND to_regprocedure('public.skadia_request_policy(regclass,boolean,boolean)') IS NOT NULL`).Scan(&clean); err != nil || !clean {
		t.Fatalf("rollback left rules or functions behind: %v, %v", clean, err)
	}
	if got := requestAccountScopeState(t, tx, false); got != others {
		t.Fatal("rollback changed rules or grants of other roles")
	}
	requestAccountScopeReads(t, tx, a, b, a)

	requestAccountScopeExec(t, tx, up)
	if got := requestAccountScopeState(t, tx, true); got != upgraded {
		t.Fatal("second upgrade differs from the first")
	}
	if got := requestAccountScopeState(t, tx, false); got != others {
		t.Fatal("upgrade changed rules or grants of other roles")
	}
	var scoped int
	if err := tx.QueryRow(t.Context(), `
		SELECT count(*) FROM pg_policy p
		WHERE p.polname = 'request_account_scope' AND NOT p.polpermissive
		  AND p.polroles = ARRAY[public.skadia_db_role('skadia_request')::regrole::oid]
		  AND (SELECT (pg_get_expr(q.polqual, q.polrelid), pg_get_expr(q.polwithcheck, q.polrelid), q.polcmd) FROM pg_policy q
		       WHERE q.polrelid = p.polrelid AND q.polname IN ('request_account', 'request_enrichment_errors'))
		      = (pg_get_expr(p.polqual, p.polrelid), pg_get_expr(p.polwithcheck, p.polrelid), p.polcmd)`).Scan(&scoped); err != nil || scoped != 48 {
		t.Fatalf("restrictive rules that mirror the permissive account rule: %d, %v; want 48", scoped, err)
	}
	requestAccountScopeReads(t, tx, a, b, a)

	requestAccountScopeExec(t, tx, down)
	if got := requestAccountScopeState(t, tx, true); got != rolledBack {
		t.Fatal("second rollback differs from the first")
	}
	requestAccountScopeExec(t, tx, up)
}

// An installation that was set up before the request role existed and holds
// rows is taken through every later request migration to this one.
func TestMigration_RequestAccountScope_UpgradeWithExistingRows(t *testing.T) {
	tx, _ := requestAccountScopeTx(t)
	chain := requestMigrationsFrom(t, "activity_request_rules")
	rollBackLaterRequestMigrations(t, tx, chain[0])
	_, first := migrationSQLFilesByTopic(t, chain[0])
	requestAccountScopeExec(t, tx, first)
	a, b := requestAccountScopeAccounts(t, tx)
	for _, account := range []string{a, b} {
		testdb.SeedSeries(t, tx, account, "2037-01-03")
	}
	requestAccountScopeExec(t, tx, "SET CONSTRAINTS ALL IMMEDIATE")
	var firstInstalled string
	for _, topic := range chain {
		up, down := migrationSQLFilesByTopic(t, topic)
		if topic == seriesTopic {
			checkSeriesRequestReads(t, tx, a, b, a)
			requestAccountScopeExec(t, tx, up)
			testdb.CheckSeriesGrants(t, tx)
			requestAccountScopeExec(t, tx, down)
			if got := requestChunkRights(t, tx, []string{"segment_efforts"}); len(got) > 0 {
				t.Fatalf("unexpected request grants after rollback: %v", got)
			}
			checkSeriesRequestReads(t, tx, a, b, a)
		}
		requestAccountScopeExec(t, tx, up)
		if topic == chain[0] {
			if err := tx.QueryRow(t.Context(), `SELECT prosrc FROM pg_proc
				WHERE oid = 'public.skadia_request_policy(regclass,boolean,boolean)'::regprocedure`).Scan(&firstInstalled); err != nil {
				t.Fatal(err)
			}
		}
	}
	testdb.CheckSeriesGrants(t, tx)
	checkSeriesRequestReads(t, tx, a, b, a)
	requestAccountScopeReads(t, tx, a, b, a)
	var gaps int
	if err := tx.QueryRow(t.Context(), `SELECT count(*) FROM public.skadia_request_rule_gaps()`).Scan(&gaps); err != nil || gaps != 0 {
		t.Fatalf("tables without both kinds of rules after the upgrade: %d, %v", gaps, err)
	}

	requestAccountScopeRollback(t, tx)
	var restored string
	if err := tx.QueryRow(t.Context(), `SELECT prosrc FROM pg_proc
		WHERE oid = 'public.skadia_request_policy(regclass,boolean,boolean)'::regprocedure`).Scan(&restored); err != nil || restored != firstInstalled {
		t.Fatalf("rollback did not return the rule function as first installed: %v", err)
	}
}

var requestAccountScopeRestore = regexp.MustCompile(`CREATE POLICY [^;]+;`)

// A starting state that differs from the rules the earlier migrations
// installed is refused with a way out, and nothing is changed.
func TestMigration_RequestAccountScope_RefusesChangedStartingState(t *testing.T) {
	up, _ := migrationSQLFilesByTopic(t, "request_account_scope")
	suffix := strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	other := pgx.Identifier{"synthetic_other_" + suffix}.Sanitize()
	for _, tc := range []struct {
		name, setup, want, hint string
		// remedy runs the statement of the hint, after which the upgrade works.
		remedy string
	}{
		{name: "permissive rule for all roles",
			setup: `CREATE POLICY synthetic_extra ON public.activities FOR SELECT USING (true)`,
			want:  "policy synthetic_extra on public.activities applies to PUBLIC",
			hint:  "A policy for PUBLIC applies to every role, also to %[2]s. Limit the policy to the roles it is meant for (ALTER POLICY synthetic_extra ON public.activities TO <role>)"},
		{name: "restrictive rule for all roles",
			setup: `CREATE POLICY synthetic_limit ON public.best_efforts AS RESTRICTIVE TO PUBLIC USING (true)`,
			want:  "policy synthetic_limit on public.best_efforts applies to PUBLIC",
			hint:  "or drop it"},
		{name: "restrictive rule for all roles in place of the permissive one",
			setup: `DROP POLICY request_workout_read ON public.workout_steps;
				CREATE POLICY synthetic_limit ON public.workout_steps AS RESTRICTIVE FOR SELECT USING (true)`,
			want: "policy synthetic_limit on public.workout_steps applies to PUBLIC",
			hint: "ALTER POLICY synthetic_limit ON public.workout_steps TO <role>"},
		{name: "rule on a table that reads through its parent",
			setup: `CREATE POLICY synthetic_extra ON public.enrichment_errors USING (true)`,
			want:  "policy synthetic_extra on public.enrichment_errors applies to PUBLIC",
			hint:  "PUBLIC"},
		{name: "rule for a role the request role inherits",
			setup: `CREATE ROLE ` + other + ` NOLOGIN; GRANT ` + other + ` TO %[1]s;
				CREATE POLICY synthetic_inherited ON public.devices FOR SELECT TO ` + other + ` USING (true)`,
			want: "policy synthetic_inherited on public.devices applies to role " + strings.Trim(other, `"`) + ", which role %[2]s inherits",
			hint: "Limit the policy to the roles it is meant for"},
		{name: "permissive rule with other conditions",
			setup:  `ALTER POLICY request_account ON public.activity_events USING (true)`,
			want:   "policy request_account on public.activity_events differs from the one Skadia installed",
			hint:   "DROP POLICY request_account ON public.activity_events",
			remedy: `DROP POLICY request_account ON public.activity_events`},
		{name: "restrictive rule with other conditions",
			setup:  `ALTER POLICY request_notification_account ON public.notifications USING (true)`,
			want:   "policy request_notification_account on public.notifications differs from the one Skadia installed",
			hint:   "CREATE POLICY request_notification_account ON public.notifications AS RESTRICTIVE FOR SELECT TO",
			remedy: `DROP POLICY request_notification_account ON public.notifications`},
		{name: "rule widened to all roles",
			setup:  `ALTER POLICY request_lift_read ON public.segments TO PUBLIC`,
			want:   "policy request_lift_read on public.segments differs from the one Skadia installed",
			hint:   "DROP POLICY request_lift_read ON public.segments",
			remedy: `DROP POLICY request_lift_read ON public.segments`},
		{name: "renamed rule with other conditions",
			setup: `ALTER POLICY request_account ON public.gear WITH CHECK (true);
				ALTER POLICY request_account ON public.gear RENAME TO synthetic_renamed`,
			want: "policy synthetic_renamed on public.gear applies to role %[2]s and",
			hint: "If it replaced a policy Skadia installed, restore that one"},
		{name: "no permissive rule on a table with its own read rule",
			setup:  `DROP POLICY request_notification_read ON public.notifications`,
			want:   "public.notifications lacks the policy request_notification_read",
			hint:   "CREATE POLICY request_notification_read ON public.notifications AS PERMISSIVE FOR SELECT TO",
			remedy: `SELECT 1`},
		{name: "no permissive rule on the best effort tables",
			setup:  `DROP POLICY request_best_effort_read ON public.best_effort_exclusions`,
			want:   "public.best_effort_exclusions lacks the policy request_best_effort_read",
			hint:   "Restore it, then start the upgrade again: CREATE POLICY request_best_effort_read",
			remedy: `SELECT 1`},
		{name: "no permissive rule on the segment tables",
			setup:  `DROP POLICY request_lift_read ON public.segment_efforts`,
			want:   "public.segment_efforts lacks the policy request_lift_read",
			hint:   "CREATE POLICY request_lift_read ON public.segment_efforts AS PERMISSIVE FOR SELECT TO",
			remedy: `SELECT 1`},
		{name: "no account rule",
			setup:  `DROP POLICY request_account ON public.activities`,
			want:   "public.activities lacks the policy request_account",
			hint:   "CREATE POLICY request_account ON public.activities AS PERMISSIVE FOR ALL TO",
			remedy: `SELECT 1`},
		{name: "role that inherits the request role and reads through its own rule",
			setup: `CREATE ROLE ` + other + ` NOLOGIN; GRANT %[1]s TO ` + other + `;
				CREATE POLICY synthetic_member ON public.activities FOR SELECT TO ` + other + ` USING (true)`,
			want: "inherits the request role and has a policy of its own on public.activities",
			hint: "REVOKE"},
		{name: "name of the new rule is taken",
			setup: `CREATE ROLE ` + other + ` NOLOGIN;
				CREATE POLICY request_account_scope ON public.tags FOR SELECT TO ` + other + ` USING (true)`,
			want: "public.tags already has a policy named request_account_scope",
			hint: "RENAME TO"},
		{name: "name of the scratch rule is taken",
			setup: `CREATE ROLE ` + other + ` NOLOGIN;
				CREATE POLICY skadia_expected_request_rule ON public.notifications FOR SELECT TO ` + other + ` USING (true)`,
			want: "public.notifications already has a policy named skadia_expected_request_rule",
			hint: "ALTER POLICY skadia_expected_request_rule ON public.notifications RENAME TO"},
		{name: "foreign key to a table without account rules",
			setup: `CREATE TABLE public.synthetic_extra (id uuid PRIMARY KEY);
				ALTER TABLE public.activity_events ADD COLUMN synthetic_ref uuid REFERENCES public.synthetic_extra (id)`,
			want: "no account rule is known for the foreign key public.activity_events.synthetic_ref to public.synthetic_extra",
			hint: "Drop the foreign key or let it reference a table that has account rules. Then start the upgrade again."},
		{name: "another table without rules",
			setup: `CREATE TABLE public.synthetic_extra (id uuid); GRANT SELECT ON public.synthetic_extra TO %[1]s`,
			want:  "synthetic_extra but row security is not enabled",
			hint:  "or revoke the rights of %[2]s on that table"},
		{name: "another table that all roles may read",
			setup: `CREATE TABLE public.synthetic_extra (id uuid); GRANT SELECT ON public.synthetic_extra TO PUBLIC`,
			want:  "synthetic_extra but row security is not enabled",
			hint:  "or revoke the rights of PUBLIC on that table"},
		{name: "another table with a rule for all roles",
			setup: `CREATE TABLE public.synthetic_extra (id uuid); GRANT SELECT ON public.synthetic_extra TO PUBLIC;
				ALTER TABLE public.synthetic_extra ENABLE ROW LEVEL SECURITY;
				CREATE POLICY synthetic_read ON public.synthetic_extra FOR SELECT USING (true)`,
			want: "policy synthetic_read on public.synthetic_extra applies to PUBLIC",
			hint: "ALTER POLICY synthetic_read ON public.synthetic_extra TO <role>"},
		{name: "another table with only a permissive rule",
			setup: `CREATE TABLE public.synthetic_extra (id uuid); GRANT SELECT ON public.synthetic_extra TO %[1]s;
				ALTER TABLE public.synthetic_extra ENABLE ROW LEVEL SECURITY;
				CREATE POLICY synthetic_read ON public.synthetic_extra FOR SELECT TO %[1]s USING (true)`,
			want: "synthetic_extra but no restrictive rule of the request role for SELECT",
			hint: "give the table both kinds of rules for %[2]s"},
		{name: "row security switched off",
			setup: `ALTER TABLE public.activity_laps DISABLE ROW LEVEL SECURITY`,
			want:  "activity_laps but row security is not enabled",
			hint:  "ENABLE ROW LEVEL SECURITY"},
		{name: "request role may bypass row security",
			setup: `ALTER ROLE %[1]s BYPASSRLS`,
			want:  "incompatible request role",
			hint:  "NOBYPASSRLS"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, role := requestAccountScopeTx(t)
			a, b := requestAccountScopeAccounts(t, tx)
			requestAccountScopeRollback(t, tx)
			requestAccountScopeExec(t, tx, strings.ReplaceAll(tc.setup, "%[1]s", role))
			before := requestAccountScopeState(t, tx, true)
			// %[2]s stands for the request role as messages print it.
			bare := strings.Trim(role, `"`)
			want, hint := strings.ReplaceAll(tc.want, "%[2]s", bare), strings.ReplaceAll(tc.hint, "%[2]s", bare)

			attempt, err := tx.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			_, upErr := attempt.Exec(t.Context(), up)
			if err := attempt.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			refused, ok := errors.AsType[*pgconn.PgError](upErr)
			if !ok || refused.Code != "0A000" || !strings.HasPrefix(refused.Message, "Cannot require both request rules: ") ||
				!strings.Contains(refused.Message, want) {
				t.Fatalf("upgrade error = %v, want a refusal with %q", upErr, want)
			}
			if !strings.Contains(refused.Hint, hint) || !strings.HasSuffix(refused.Hint, "Nothing was changed.") {
				t.Fatalf("hint = %q, want %q and the note that nothing was changed", refused.Hint, hint)
			}
			if got := requestAccountScopeState(t, tx, true); got != before {
				t.Fatal("refused upgrade changed rules, grants or functions")
			}
			if tc.remedy == "" {
				return
			}
			restore := requestAccountScopeRestore.FindString(refused.Hint)
			if restore == "" {
				t.Fatalf("hint names no statement that restores the rule: %q", refused.Hint)
			}
			requestAccountScopeExec(t, tx, tc.remedy)
			requestAccountScopeExec(t, tx, restore)
			requestAccountScopeExec(t, tx, up)
			requestAccountScopeReads(t, tx, a, b, a)
		})
	}
}

// What does not concern the request role is no reason to refuse: a rule of
// an earlier migration under another name, and rights and rules of a role
// that has nothing to do with the request role.
func TestMigration_RequestAccountScope_AcceptsRenamedRulesAndOtherRoles(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "request_account_scope")
	suffix := strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	other := pgx.Identifier{"synthetic_other_" + suffix}.Sanitize()
	// A database user whose name needs quoting, once as superuser and once as
	// a member of the role that owns the tables.
	mixed := pgx.Identifier{"Synthetic.Mixed_" + suffix}.Sanitize()
	for name, setup := range map[string]string{
		"stock": `SELECT 1`,
		"renamed rules": `
			ALTER POLICY request_account ON public.activities RENAME TO synthetic_renamed;
			ALTER POLICY request_account ON public.activity_events RENAME TO synthetic_renamed;
			ALTER POLICY request_best_effort_account ON public.best_efforts RENAME TO synthetic_renamed;
			ALTER POLICY request_lift_read ON public.segments RENAME TO synthetic_renamed`,
		"read right and rule of another role": `
			CREATE ROLE ` + other + ` NOLOGIN;
			GRANT SELECT ON public.activities, public.activity_events, public.best_efforts TO ` + other + `;
			CREATE POLICY synthetic_other_read ON public.activities FOR SELECT TO ` + other + ` USING (true);
			CREATE POLICY synthetic_other_read ON public.activity_events FOR SELECT TO ` + other + ` USING (true);
			CREATE POLICY synthetic_other_limit ON public.best_efforts AS RESTRICTIVE FOR SELECT TO ` + other + ` USING (false)`,
		"superuser with a mixed-case name": `CREATE ROLE ` + mixed + ` SUPERUSER; SET LOCAL ROLE ` + mixed,
		"table owner with a mixed-case name": `CREATE ROLE ` + mixed + ` NOSUPERUSER;
			DO $$ BEGIN EXECUTE format('GRANT %I TO ` + mixed + `',
				(SELECT pg_get_userbyid(relowner) FROM pg_class WHERE oid = 'public.activities'::regclass)); END $$;
			SET LOCAL ROLE ` + mixed,
	} {
		t.Run(name, func(t *testing.T) {
			tx, _ := requestAccountScopeTx(t)
			a, b := requestAccountScopeAccounts(t, tx)
			requestAccountScopeRollback(t, tx)
			requestAccountScopeExec(t, tx, setup)
			if strings.Contains(name, "mixed-case") {
				// The reads below switch to the request role and back.
				var user string
				if err := tx.QueryRow(t.Context(), `SELECT current_user::text`).Scan(&user); err != nil || !strings.HasPrefix(user, "Synthetic.Mixed_") {
					t.Fatalf("current user = %q, %v; want the mixed-case user", user, err)
				}
			}
			otherReads := func() (rows int) {
				t.Helper()
				if name != "read right and rule of another role" {
					return 0
				}
				sp, err := tx.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer sp.Rollback(t.Context())
				requestAccountScopeExec(t, sp, "SET LOCAL ROLE "+other)
				if err := sp.QueryRow(t.Context(), `SELECT count(*) FROM public.activity_events e
					JOIN public.activities a ON a.id = e.activity_id WHERE a.user_id IN ($1, $2)`, a, b).Scan(&rows); err != nil {
					t.Fatal(err)
				}
				return rows
			}
			before, others := otherReads(), requestAccountScopeState(t, tx, false)
			requestAccountScopeExec(t, tx, up)
			requestAccountScopeReads(t, tx, a, b, a)
			if got := otherReads(); got != before || (name == "read right and rule of another role" && got != 2) {
				t.Fatalf("the other role reads %d rows after the upgrade, %d before", got, before)
			}
			if got := requestAccountScopeState(t, tx, false); got != others {
				t.Fatal("upgrade changed rules or grants of other roles")
			}
			requestAccountScopeExec(t, tx, down)
			requestAccountScopeExec(t, tx, up)
		})
	}
}

// The rollback removes only what the upgrade added, as the upgrade left it.
func TestMigration_RequestAccountScope_RollbackRefusesChangedRules(t *testing.T) {
	_, down := migrationSQLFilesByTopic(t, "request_account_scope")
	for name, tc := range map[string]struct{ setup, want string }{
		"changed": {`ALTER POLICY request_account_scope ON public.tags USING (true)`,
			"policy request_account_scope on public.tags was changed"},
		"dropped": {`DROP POLICY request_account_scope ON public.devices`,
			"found 47 of the 48 policies named request_account_scope"},
		"renamed": {`ALTER POLICY request_account_scope ON public.activities RENAME TO synthetic_renamed`,
			"found 47 of the 48 policies named request_account_scope"},
	} {
		t.Run(name, func(t *testing.T) {
			tx, _ := requestAccountScopeTx(t)
			rollBackLaterRequestMigrations(t, tx, "request_account_scope")
			requestAccountScopeExec(t, tx, tc.setup)
			before := requestAccountScopeState(t, tx, true)
			attempt, err := tx.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			_, downErr := attempt.Exec(t.Context(), down)
			if err := attempt.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			refused, ok := errors.AsType[*pgconn.PgError](downErr)
			if !ok || refused.Code != "0A000" || !strings.Contains(refused.Message, tc.want) ||
				!strings.HasSuffix(refused.Hint, "Nothing was changed.") {
				t.Fatalf("rollback error = %v, want a refusal with %q and a hint", downErr, tc.want)
			}
			if got := requestAccountScopeState(t, tx, true); got != before {
				t.Fatal("refused rollback changed rules, grants or functions")
			}
		})
	}
}

// A manual client may go on to the next statement after an error. Every
// change of the rollback stays inside the block that checks first.
func TestMigration_RequestAccountScope_DownIsOneStatement(t *testing.T) {
	_, down := migrationSQLFilesByTopic(t, "request_account_scope")
	var code []string
	for line := range strings.SplitSeq(down, "\n") {
		if !strings.HasPrefix(line, "--") {
			code = append(code, line)
		}
	}
	block, ok := strings.CutPrefix(strings.TrimSpace(strings.Join(code, "\n")), "DO $rollback$")
	if !ok {
		t.Fatal("rollback must begin with its guarded block")
	}
	if _, tail, ok := strings.Cut(block, "$rollback$"); !ok || strings.TrimSpace(tail) != ";" {
		t.Fatal("rollback must not contain statements outside the guarded block")
	}
}
