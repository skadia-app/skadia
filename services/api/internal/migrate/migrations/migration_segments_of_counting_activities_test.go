package migrations_test

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

// Going down and up again must leave the rights and the columns as they are
// after a first installation.
func TestMigration_SegmentsOfCountingActivities_RoundTrip(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "segments_of_counting_activities")
	tx := recordingsViewTx(t)
	state := func() []string {
		t.Helper()
		rows, err := tx.Query(t.Context(), `
			SELECT 'column ' || a.attname FROM pg_attribute a
			 WHERE a.attrelid = 'public.skadia_activity_contributions'::regclass AND a.attnum > 0
			UNION ALL
			SELECT 'view ' || c.reloptions::text FROM pg_class c WHERE c.oid = 'public.skadia_activity_contributions'::regclass
			UNION ALL
			SELECT 'right ' || COALESCE(r.rolname, 'PUBLIC') || ' ' || acl.privilege_type
			  FROM pg_class c CROSS JOIN LATERAL aclexplode(c.relacl) acl LEFT JOIN pg_roles r ON r.oid = acl.grantee
			 WHERE c.oid = 'public.skadia_activity_contributions'::regclass AND acl.grantee <> c.relowner
			UNION ALL
			SELECT 'group right ' || a.attname FROM pg_attribute a CROSS JOIN LATERAL aclexplode(a.attacl) acl
			 WHERE a.attrelid = 'public.recording_groups'::regclass AND acl.grantee = public.skadia_db_role('skadia_readonly')::regrole
			UNION ALL
			SELECT 'policy ' || polname FROM pg_policy WHERE polrelid = 'public.recording_groups'::regclass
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
	_, later := migrationSQLFilesByTopic(t, "contribution_outings")
	recordingsViewExec(t, tx, later)
	before := state()
	if !slices.Contains(before, "column in_segments") {
		t.Fatalf("applied: %q", before)
	}
	recordingsViewExec(t, tx, down)
	want := []string{"column activity_id", "column in_places", "column user_id", "policy request_account",
		"policy request_account_scope", "view {security_invoker=true}"}
	if got := state(); !slices.Equal(got, want) {
		t.Fatalf("after down:\n%q\nwant\n%q", got, want)
	}
	recordingsViewExec(t, tx, up)
	if got := state(); !slices.Equal(got, before) {
		t.Errorf("after going down and up:\n%q\nwant\n%q", got, before)
	}
}

// The read-only role sees the groups and contributions of its account only.
func TestMigration_SegmentsOfCountingActivities_RespectsRowPolicies(t *testing.T) {
	tx := recordingsViewTx(t)
	own, other := recordingsViewUser(t, tx), recordingsViewUser(t, tx)
	var primary, secondary string
	for _, user := range []string{own, other} {
		primary, secondary = recordingsViewActivity(t, tx, user, nil), recordingsViewActivity(t, tx, user, nil)
		recordingsViewExec(t, tx, `WITH grp AS (
				INSERT INTO recording_groups (user_id, primary_activity_id, primary_choice) VALUES ($1, $2, 'user') RETURNING id
			) INSERT INTO recording_group_members (group_id, activity_id) SELECT grp.id, m.id FROM grp, unnest(ARRAY[$2, $3]::uuid[]) m(id)`,
			user, primary, secondary)
	}
	var role string
	if err := tx.QueryRow(t.Context(), `SELECT public.skadia_db_role('skadia_readonly')`).Scan(&role); err != nil {
		t.Fatal(err)
	}
	recordingsViewExec(t, tx, `SELECT set_config('app.current_user_id', $1, true)`, own)
	recordingsViewExec(t, tx, `SET LOCAL ROLE `+pgx.Identifier{role}.Sanitize())
	var rows, others, mains, groups int
	if err := tx.QueryRow(t.Context(), `SELECT count(*) FILTER (WHERE in_segments), count(*) FILTER (WHERE user_id <> $1),
		count(DISTINCT main_activity_id), (SELECT count(id) FROM recording_groups) FROM skadia_activity_contributions`, own).Scan(&rows, &others, &mains, &groups); err != nil {
		t.Fatal(err)
	}
	if rows != 2 || others != 0 || mains != 1 || groups != 1 {
		t.Errorf("%d rows, %d of others, %d rides, %d groups; want 2, 0, 1, 1", rows, others, mains, groups)
	}
}
