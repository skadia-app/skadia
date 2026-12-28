package database

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// requestSharedRules names the rules on tables of the request role that a
// migration installed for other roles as well, as "table/rule", each with the
// reason why the request role may be subject to it. The guard reports every
// other rule that is not limited to the request role.
var requestSharedRules = map[string]string{}

type requestRuleQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// requestRuleGaps reads what the tables of the request role lack of the two
// kinds of rules, as "table: kind (detail)".
func requestRuleGaps(t *testing.T, q requestRuleQuerier) []string {
	t.Helper()
	rows, err := q.Query(t.Context(), `
		SELECT relation::text, kind, detail FROM public.skadia_request_rule_gaps()
		ORDER BY relation::text, kind, detail`)
	if err != nil {
		t.Fatalf("read request rule gaps: %v", err)
	}
	defer rows.Close()
	var gaps []string
	for rows.Next() {
		var relation, kind, detail string
		if err := rows.Scan(&relation, &kind, &detail); err != nil {
			t.Fatal(err)
		}
		if kind == "shared_rule" && requestSharedRules[relation+"/"+detail] != "" {
			continue
		}
		gaps = append(gaps, fmt.Sprintf("%s: %s (%s)", relation, kind, detail))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return gaps
}

// Every table the request role may read or write has row security, a
// restrictive rule of that role for each command it may run and a permissive
// rule that lets it read. A migration that gives the role a table without
// both kinds of rules fails here.
func TestEveryRequestTableHasBothRules(t *testing.T) {
	pool := testdb.Open(t)
	if gaps := requestRuleGaps(t, pool); len(gaps) > 0 {
		t.Fatalf("tables of the request role without both kinds of rules:\n%s\n"+
			"Add a restrictive rule with the account condition and a permissive one, both for the request role only. "+
			"List a rule that a migration shares with other roles in requestSharedRules.", strings.Join(gaps, "\n"))
	}
	var tables int
	if err := pool.QueryRow(t.Context(), `
		SELECT count(*) FROM pg_class c
		WHERE c.relnamespace = 'public'::regnamespace AND c.relkind IN ('r', 'p')
		  AND has_any_column_privilege(public.skadia_db_role('skadia_request'), c.oid, 'SELECT')
		  AND NOT EXISTS (SELECT FROM pg_depend d WHERE d.classid = 'pg_class'::regclass AND d.objid = c.oid AND d.deptype = 'e')
		  AND NOT EXISTS (SELECT FROM pg_inherits i WHERE i.inhrelid = c.oid)`).Scan(&tables); err != nil || tables < 55 {
		t.Fatalf("the request role reads %d tables, %v; the guard would pass without looking at any", tables, err)
	}
}

func TestEveryRequestTableHasBothRulesDetects(t *testing.T) {
	pool := testdb.Open(t)
	ctx := t.Context()
	role := pgx.Identifier{dbrole.ForDatabase(dbrole.Request, pool.Config().ConnConfig.Database)}.Sanitize()
	const probe = "public.synthetic_request_table"
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	for _, step := range []struct {
		name, change string
		want         []string
	}{
		{"new table without row security",
			"CREATE TABLE " + probe + " (id uuid, user_id uuid); GRANT SELECT ON " + probe + " TO " + role,
			[]string{"synthetic_request_table: no_permissive_read_rule (no permissive rule lets the request role read)",
				"synthetic_request_table: no_restrictive_rule (no restrictive rule of the request role for SELECT)",
				"synthetic_request_table: row_security_off (row security is not enabled)"}},
		{"only the permissive rule",
			"ALTER TABLE " + probe + " ENABLE ROW LEVEL SECURITY; CREATE POLICY synthetic_read ON " + probe + " FOR SELECT TO " + role + " USING (true)",
			[]string{"synthetic_request_table: no_restrictive_rule (no restrictive rule of the request role for SELECT)"}},
		{"a restrictive rule without a condition",
			"CREATE POLICY synthetic_scope ON " + probe + " AS RESTRICTIVE FOR SELECT TO " + role + " USING (true)",
			[]string{"synthetic_request_table: no_restrictive_rule (no restrictive rule of the request role for SELECT)"}},
		{"both rules",
			"ALTER POLICY synthetic_scope ON " + probe + " USING (user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid)",
			nil},
		{"a command the restrictive rule leaves out",
			"GRANT UPDATE (id) ON " + probe + " TO " + role,
			[]string{"synthetic_request_table: no_restrictive_rule (no restrictive rule of the request role for UPDATE)"}},
		{"a restrictive rule without a write condition",
			"CREATE POLICY synthetic_write_scope ON " + probe + " AS RESTRICTIVE FOR UPDATE TO " + role +
				" USING (user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid) WITH CHECK (true)",
			[]string{"synthetic_request_table: no_restrictive_rule (no restrictive rule of the request role for UPDATE)"}},
		{"only the restrictive rule",
			"REVOKE UPDATE (id) ON " + probe + " FROM " + role + "; ALTER POLICY synthetic_read ON " + probe + " USING (false)",
			[]string{"synthetic_request_table: no_permissive_read_rule (no permissive rule lets the request role read)"}},
		{"a rule for all roles",
			"ALTER POLICY synthetic_read ON " + probe + " USING (true); CREATE POLICY synthetic_shared ON " + probe + " AS RESTRICTIVE USING (true)",
			[]string{"synthetic_request_table: shared_rule (synthetic_shared)"}},
		{"an existing table that loses its restrictive rule",
			"DROP POLICY synthetic_shared ON " + probe + "; DROP POLICY request_account_scope ON public.devices",
			[]string{"devices: no_restrictive_rule (no restrictive rule of the request role for SELECT)"}},
	} {
		// One transaction: each step builds on the one before.
		t.Run(step.name, func(t *testing.T) {
			if _, err := tx.Exec(ctx, step.change); err != nil {
				t.Fatal(err)
			}
			if got := requestRuleGaps(t, tx); !slices.Equal(got, step.want) {
				t.Fatalf("gaps = %q, want %q", got, step.want)
			}
		})
	}
}

// requestOwnerRightViews names the views the request role reads with the
// rights of their owner, each with what limits their rows. The rule check does
// not look into such views.
var requestOwnerRightViews = map[string]string{
	"public.skadia_accounts":                    "all accounts, limited to id, username, display_name, is_active and deleted_at",
	"public.skadia_account_profile":             "one row, of the account its guard function returns",
	"public.skadia_activity_detail_stream":      "joins the one activity the request role has opened",
	"public.skadia_activity_measurement_stream": "joins the measurement sources the request role sees",
	"public.skadia_activity_measurement_fields": "reads the measurement stream view",
	"public.skadia_activity_zone_profile":       "one row, of the account of the request",
}

// requestRightsOutsideRuleCheck lists what the request role may use that the
// rules of a table do not limit: views with the rights of their owner,
// materialized views and the right to truncate, as "kind name".
func requestRightsOutsideRuleCheck(t *testing.T, q requestRuleQuerier) []string {
	t.Helper()
	rows, err := q.Query(t.Context(), `
		WITH request AS (SELECT oid FROM pg_roles WHERE rolname = public.skadia_db_role('skadia_request'))
		SELECT CASE c.relkind WHEN 'v' THEN 'view' WHEN 'm' THEN 'materialized view' ELSE 'truncate' END
		       || ' ' || n.nspname || '.' || c.relname
		FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace, request
		WHERE n.nspname NOT IN ('pg_catalog', 'information_schema')
		  AND NOT EXISTS (SELECT FROM pg_depend d WHERE d.classid = 'pg_class'::regclass AND d.objid = c.oid AND d.deptype = 'e')
		  AND CASE c.relkind
		        WHEN 'v' THEN has_any_column_privilege(request.oid, c.oid, 'SELECT') AND NOT EXISTS (
		            SELECT FROM pg_options_to_table(c.reloptions) o
		            WHERE o.option_name = 'security_invoker' AND o.option_value::boolean)
		        WHEN 'm' THEN has_any_column_privilege(request.oid, c.oid, 'SELECT')
		        WHEN 'r' THEN has_table_privilege(request.oid, c.oid, 'TRUNCATE')
		        WHEN 'p' THEN has_table_privilege(request.oid, c.oid, 'TRUNCATE')
		        ELSE false END
		ORDER BY 1`)
	if err != nil {
		t.Fatalf("read rights outside the rule check: %v", err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func expectedRequestOwnerRightViews() []string {
	var want []string
	for view := range requestOwnerRightViews {
		want = append(want, "view "+view)
	}
	slices.Sort(want)
	return want
}

// The request role reads the listed views with the rights of their owner. It
// reads no other such view and no materialized view, and it may not truncate
// a table.
func TestRequestRoleRightsOutsideTheRuleCheck(t *testing.T) {
	pool := testdb.Open(t)
	ctx := t.Context()
	want := expectedRequestOwnerRightViews()
	if got := requestRightsOutsideRuleCheck(t, pool); !slices.Equal(got, want) {
		t.Fatalf("rights of the request role outside the rule check:\n%s\nwant:\n%s\n"+
			"Give a new view security_invoker, or list it in requestOwnerRightViews with what limits its rows.",
			strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	// The check sees each kind.
	role := pgx.Identifier{dbrole.ForDatabase(dbrole.Request, pool.Config().ConnConfig.Database)}.Sanitize()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `
		CREATE VIEW public.synthetic_view AS SELECT id FROM public.devices;
		CREATE MATERIALIZED VIEW public.synthetic_copy AS SELECT id FROM public.devices;
		GRANT SELECT ON public.synthetic_view, public.synthetic_copy TO `+role+`;
		GRANT TRUNCATE ON public.devices TO `+role); err != nil {
		t.Fatal(err)
	}
	want = append(want, "materialized view public.synthetic_copy", "truncate public.devices", "view public.synthetic_view")
	slices.Sort(want)
	if got := requestRightsOutsideRuleCheck(t, tx); !slices.Equal(got, want) {
		t.Fatalf("after adding one of each kind: %q, want %q", got, want)
	}
}

// The tables outside the activity stores with account rules of the request
// role, each with a query for the owners that role sees and the key of the
// fixture that must be the only one.
var requestAccountTables = []struct{ table, owners, key string }{
	{"devices", "SELECT DISTINCT user_id::text FROM public.devices", "account"},
	{"gear", "SELECT DISTINCT user_id::text FROM public.gear", "account"},
	{"tags", "SELECT DISTINCT user_id::text FROM public.tags", "account"},
	{"user_files", "SELECT id::text FROM public.user_files", "file"},
	{"user_privacy_zones", "SELECT id::text FROM public.user_privacy_zones", "zone"},
	{"workouts", "SELECT DISTINCT user_id::text FROM public.workouts", "account"},
	{"recording_groups", "SELECT id::text FROM public.recording_groups", "group"},
	{"recording_group_members", "SELECT DISTINCT group_id::text FROM public.recording_group_members", "group"},
	{"enrichment_errors", "SELECT DISTINCT activity_id::text FROM public.enrichment_errors", "activity"},
	{"best_efforts", "SELECT DISTINCT user_id::text FROM public.best_efforts", "account"},
	{"best_effort_exclusions", "SELECT DISTINCT user_id::text FROM public.best_effort_exclusions", "account"},
	{"notifications", "SELECT DISTINCT user_id::text FROM public.notifications", "account"},
	{"segments", "SELECT id::text FROM public.segments", "segment"},
	{"segment_efforts", "SELECT DISTINCT user_id::text FROM public.segment_efforts", "account"},
	{"workout_steps", "SELECT DISTINCT workout_id::text FROM public.workout_steps", "workout"},
	{"user_enrichment_settings", "SELECT user_id::text FROM public.user_enrichment_settings", "account"},
}

func requestAccountFixture(t *testing.T, tx pgx.Tx) pgx.NamedArgs {
	t.Helper()
	args := pgx.NamedArgs{}
	for _, key := range []string{"account", "activity", "source", "device", "gear", "tag", "file", "zone", "workout", "group", "segment", "version", "effort"} {
		args[key] = uuid.NewString()
	}
	for _, sql := range []string{
		"INSERT INTO users (id,username) VALUES (@account,gen_random_uuid()::text)",
		"INSERT INTO activities (id,user_id,sport_type,started_at) VALUES (@activity,@account,'running',now()),(@source,@account,'running',now())",
		"INSERT INTO devices(id,user_id,type) VALUES (@device,@account,'recorder')",
		"INSERT INTO gear (id,user_id,name,type,scope) VALUES (@gear,@account,'Test Bike','bike','bike')",
		"INSERT INTO tags (id,user_id,name) VALUES (@tag,@account,'example')",
		"INSERT INTO user_files(id,user_id,file_type,storage_backend,storage_path,content_type,file_name,size_bytes) VALUES (@file,@account,'media','local',gen_random_uuid()::text,'image/jpeg','synthetic.jpg',4)",
		"INSERT INTO user_privacy_zones (id,user_id,name,center) VALUES (@zone,@account,'test',ST_SetSRID(ST_Point(0,0),4326))",
		"INSERT INTO workouts(id,user_id) VALUES (@workout,@account)",
		"INSERT INTO recording_groups(id,user_id,primary_activity_id) VALUES (@group,@account,@activity)",
		"INSERT INTO recording_group_members(group_id,activity_id) VALUES (@group,@activity),(@group,@source)",
		"INSERT INTO enrichment_errors(activity_id,module,error_message) VALUES (@activity,'synthetic','synthetic')",
		"INSERT INTO best_efforts(user_id,activity_id,category,sport_group,elapsed_time_s,achieved_at) VALUES (@account,@activity,'dist_10km','running',2400,now())",
		"INSERT INTO best_effort_exclusions(user_id,activity_id,category) VALUES (@account,@source,'dist_10km')",
		"INSERT INTO notifications(user_id,category,title) VALUES (@account,'test','Example')",
		"INSERT INTO workout_steps(workout_id,message_index) VALUES (@workout,0)",
		"INSERT INTO user_enrichment_settings(user_id) VALUES (@account) ON CONFLICT DO NOTHING",
		"INSERT INTO segments(id,name,created_by,visibility) VALUES (@segment,'Synthetic lift',@account,'public')",
		"INSERT INTO segment_versions(id,segment_id,version_number,track,valid_from) VALUES (@version,@segment,1,ST_GeomFromText('LINESTRING(1 1,1.01 1.01)',4326),CURRENT_DATE)",
		"INSERT INTO segment_efforts(id,segment_id,segment_version_id,activity_id,user_id,started_at,elapsed_time_s) VALUES (@effort,@segment,@version,@activity,@account,now(),180)",
		"INSERT INTO activity_lift_candidates(activity_id,started_at,ended_at,duration_s,ascent_m,confidence,segment_effort_id) VALUES (@activity,now(),now()+interval '3 minutes',180,120,'high',@effort)",
	} {
		if _, err := tx.Exec(t.Context(), sql, args); err != nil {
			t.Fatalf("%.60s: %v", sql, err)
		}
	}
	flushRequestGroupSync(t, tx)
	return args
}

// Two accounts read in turn under the request role. Each sees its own rows on
// every table with account rules. The account rules also hold next to other
// rules.
func TestRequestAccountRuleOutsideActivityStores(t *testing.T) {
	pool := testdb.Open(t)
	ctx := t.Context()
	for _, otherRule := range []bool{false, true} {
		name := "installed rules"
		if otherRule {
			name = "next to another rule"
		}
		t.Run(name, func(t *testing.T) {
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			a, b := requestAccountFixture(t, tx), requestAccountFixture(t, tx)
			if otherRule {
				for _, target := range append([]string{"activities"}, requestAccountTableNames()...) {
					if _, err := tx.Exec(ctx, "CREATE POLICY synthetic_other_rule ON "+
						pgx.Identifier{"public", target}.Sanitize()+" FOR ALL USING (true) WITH CHECK (true)"); err != nil {
						t.Fatal(err)
					}
				}
			}
			visible := func(sql string) []string {
				t.Helper()
				rows, err := tx.Query(ctx, sql)
				if err != nil {
					t.Fatalf("%s: %v", sql, err)
				}
				got, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil {
					t.Fatalf("%s: %v", sql, err)
				}
				return got
			}
			refused := func(sql string, args pgx.NamedArgs) {
				t.Helper()
				sp, err := tx.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				_, err = sp.Exec(ctx, sql, args)
				if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "42501" {
					t.Fatalf("%s: %v, want a row security refusal", sql, err)
				}
				if err := sp.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
			}
			for _, turn := range [][2]pgx.NamedArgs{{a, b}, {b, a}, {a, b}} {
				own, other := turn[0], turn[1]
				// Segments are read for the one activity that is open. It is set
				// before the role, as the request role may not set it.
				for _, open := range []pgx.NamedArgs{other, own} {
					if _, err := tx.Exec(ctx, "SET LOCAL ROLE NONE"); err != nil {
						t.Fatal(err)
					}
					if _, err := tx.Exec(ctx, "SELECT set_config('skadia.activity_detail_id', $1, true)", open["activity"]); err != nil {
						t.Fatal(err)
					}
					testdb.SetRequestAccount(t, tx, own["account"].(string))
					if open["account"] == own["account"] {
						break
					}
					for _, table := range []string{"segments", "segment_efforts"} {
						if got := visible("SELECT id::text FROM public." + table); len(got) != 0 {
							t.Errorf("%s with the activity of another account open: %v", table, got)
						}
					}
				}
				for _, tc := range requestAccountTables {
					if got := visible(tc.owners); !slices.Equal(got, []string{own[tc.key].(string)}) {
						t.Errorf("%s: visible owners %v, want only %v", tc.table, got, own[tc.key])
					}
				}
				// The role may exclude an activity of its account from the best
				// efforts and take such an exclusion back.
				const exclude = "INSERT INTO public.best_effort_exclusions(user_id,activity_id,category) VALUES (@account,@activity,'dist_10km')"
				refused(exclude, other)
				refused(exclude, pgx.NamedArgs{"account": own["account"], "activity": other["activity"]})
				sp, err := tx.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := sp.Exec(ctx, exclude, own); err != nil {
					t.Fatalf("exclude an activity of the account: %v", err)
				}
				rows, err := sp.Query(ctx, "DELETE FROM public.best_effort_exclusions RETURNING user_id::text")
				if err != nil {
					t.Fatal(err)
				}
				removed, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil || len(removed) != 2 || removed[0] != own["account"] || removed[1] != own["account"] {
					t.Fatalf("removed exclusions %v, %v; want the two of %v", removed, err, own["account"])
				}
				if err := sp.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
				// The role may change and remove groups, and lock gear rows.
				if got := visible("UPDATE public.recording_groups SET primary_choice = primary_choice RETURNING id::text"); !slices.Equal(got, []string{own["group"].(string)}) {
					t.Fatalf("updated groups %v, want only %v", got, own["group"])
				}
				sp, err = tx.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				rows, err = sp.Query(ctx, "DELETE FROM public.recording_group_members RETURNING group_id::text")
				if err != nil {
					t.Fatal(err)
				}
				removed, err = pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil || len(removed) != 2 || removed[0] != own["group"] || removed[1] != own["group"] {
					t.Fatalf("removed members %v, %v; want the two of %v", removed, err, own["group"])
				}
				if err := sp.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
				refused("UPDATE public.gear SET id = id", nil)
			}
			testdb.SetRequestAccount(t, tx, "")
			for _, tc := range requestAccountTables {
				if got := visible(tc.owners); len(got) != 0 {
					t.Fatalf("%s without an account: %v", tc.table, got)
				}
			}
		})
	}
}

func requestAccountTableNames() []string {
	names := make([]string, len(requestAccountTables))
	for i, tc := range requestAccountTables {
		names[i] = tc.table
	}
	return names
}
