package migrations_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// Going down and up again must leave rights, options, columns and definitions as
// they are after a first installation.
func TestMigration_ContributionOutings_RoundTrip(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "contribution_outings")
	tx := recordingsViewTx(t)
	_, areas := migrationSQLFilesByTopic(t, "activity_counting_areas")
	recordingsViewExec(t, tx, areas) // Compare the definitions before the per-area flags.
	state := func() []string {
		t.Helper()
		rows, err := tx.Query(t.Context(), `
			SELECT c.relname || ' columns ' || (SELECT string_agg(attname, ',' ORDER BY attnum) FROM pg_attribute WHERE attrelid = c.oid AND attnum > 0)
			  FROM pg_class c WHERE c.relname IN ('skadia_activity_contributions', 'skadia_outing_contributions')
			UNION ALL
			SELECT c.relname || ' options ' || c.reloptions::text
			  FROM pg_class c WHERE c.relname IN ('skadia_activity_contributions', 'skadia_outing_contributions',
			      'activity_fusion_memberships', 'recording_groups', 'recording_group_members') AND c.reloptions IS NOT NULL
			UNION ALL
			SELECT c.relname || ' right ' || COALESCE(regexp_replace(r.rolname, '_' || current_database() || '$', ''), 'PUBLIC') || ' ' || acl.privilege_type
			  FROM pg_class c CROSS JOIN LATERAL aclexplode(c.relacl) acl LEFT JOIN pg_roles r ON r.oid = acl.grantee
			 WHERE c.relname IN ('skadia_activity_contributions', 'skadia_outing_contributions') AND acl.grantee <> c.relowner
			ORDER BY 1`)
		if err != nil {
			t.Fatal(err)
		}
		out, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	definition := func() string {
		t.Helper()
		var sql string
		if err := tx.QueryRow(t.Context(), `SELECT pg_get_viewdef('public.skadia_activity_contributions'::regclass)`).Scan(&sql); err != nil {
			t.Fatal(err)
		}
		return sql
	}
	applied := []string{
		"activity_fusion_memberships options {autovacuum_analyze_scale_factor=0.002}",
		"recording_group_members options {autovacuum_analyze_scale_factor=0.002}",
		"recording_groups options {autovacuum_analyze_scale_factor=0.002}",
		"skadia_activity_contributions columns activity_id,user_id,in_places,in_segments,main_activity_id,top_id,in_totals,outing_id,is_secondary",
		"skadia_activity_contributions options {security_invoker=true}",
		"skadia_activity_contributions right skadia_readonly SELECT",
		"skadia_activity_contributions right skadia_request SELECT",
		"skadia_outing_contributions columns activity_id,user_id,top_id,outing_id,in_totals,in_places,outing_totals,outing_places",
		"skadia_outing_contributions options {security_invoker=true}",
		"skadia_outing_contributions right skadia_readonly SELECT",
		"skadia_outing_contributions right skadia_request SELECT",
	}
	slices.Sort(applied)
	check := func(step string, want []string) {
		t.Helper()
		got := state()
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Fatalf("%s:\n%s\nwant\n%s", step, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
	check("applied", applied)
	before := definition()
	recordingsViewExec(t, tx, down)
	check("after down", []string{
		"skadia_activity_contributions columns activity_id,user_id,in_places,in_segments,main_activity_id,top_id",
		"skadia_activity_contributions options {security_invoker=true}",
		"skadia_activity_contributions right skadia_readonly SELECT",
	})
	// What is left must be what the migration before created.
	restored := definition()
	segmentsUp, segmentsDown := migrationSQLFilesByTopic(t, "segments_of_counting_activities")
	recordingsViewExec(t, tx, segmentsDown)
	recordingsViewExec(t, tx, segmentsUp)
	if want := definition(); restored != want {
		t.Errorf("after down:\n%s\nwant\n%s", restored, want)
	}
	recordingsViewExec(t, tx, up)
	check("after up", applied)
	if got := definition(); got != before {
		t.Errorf("after up:\n%s\nwant\n%s", got, before)
	}
}

// Each restricted role reads the recordings of its account only, and finds the
// outing of each.
func TestMigration_ContributionOutings_RespectsRowPolicies(t *testing.T) {
	for _, base := range []string{"skadia_readonly", "skadia_request"} {
		t.Run(base, func(t *testing.T) {
			tx := recordingsViewTx(t)
			own, other := recordingsViewUser(t, tx), recordingsViewUser(t, tx)
			var whole string
			for _, user := range []string{other, own} {
				whole = recordingsViewActivity(t, tx, user, nil)
				recordingsViewActivity(t, tx, user, &whole)
				second := recordingsViewActivity(t, tx, user, nil)
				recordingsViewExec(t, tx, `WITH grp AS (
						INSERT INTO recording_groups (user_id, primary_activity_id, primary_choice) VALUES ($1, $2, 'user') RETURNING id
					) INSERT INTO recording_group_members (group_id, activity_id) SELECT grp.id, m.id FROM grp, unnest(ARRAY[$2, $3]::uuid[]) m(id)`,
					user, whole, second)
			}
			var role string
			if err := tx.QueryRow(t.Context(), `SELECT public.skadia_db_role($1)`, base).Scan(&role); err != nil {
				t.Fatal(err)
			}
			recordingsViewExec(t, tx, `SELECT set_config('app.current_user_id', $1, true)`, own)
			recordingsViewExec(t, tx, `SET LOCAL ROLE `+pgx.Identifier{role}.Sanitize())
			var rows, others int
			if err := tx.QueryRow(t.Context(), `SELECT count(*) FILTER (WHERE outing_id = $2 AND outing_totals AND outing_places),
				count(*) FILTER (WHERE user_id <> $1) FROM skadia_outing_contributions`, own, whole).Scan(&rows, &others); err != nil {
				t.Fatal(err)
			}
			if rows != 3 || others != 0 {
				t.Errorf("%d recordings of the outing, %d of others; want 3 and 0", rows, others)
			}
		})
	}
}
