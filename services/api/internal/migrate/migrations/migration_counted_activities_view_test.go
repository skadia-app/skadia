package migrations_test

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

// An exclusion applies to the activity and to its legs, in the areas of its
// column only.
func TestMigration_CountedActivitiesView_Areas(t *testing.T) {
	const all = "totals load records segments places heatmap gear"
	for _, tc := range []struct{ name, parent, leg, wantParent, wantLeg string }{
		{"nothing excluded", "", "", all, all},
		{"leg excluded from the statistics", "", "exclude_from_stats", all, "heatmap gear"},
		{"leg excluded from the heatmap", "", "exclude_from_heatmap", all, "totals load records segments places gear"},
		{"parent excluded from the statistics", "exclude_from_stats", "", "heatmap gear", "heatmap gear"},
		{"parent excluded from the heatmap", "exclude_from_heatmap", "", "totals load records segments places gear", "totals load records segments places gear"},
		{"both, each in another area", "exclude_from_stats", "exclude_from_heatmap", "heatmap gear", "gear"},
		// Only the flag keeps the parent out of the heatmap.
		{"virtual parent with an outdoor leg", "exclude_from_heatmap = true, is_virtual", "", "totals load records segments places gear", all},
		{"parent is a secondary", "is_group_secondary", "", "-", "-"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx := recordingsViewTx(t)
			user := recordingsViewUser(t, tx)
			parent := recordingsViewActivity(t, tx, user, nil)
			leg := recordingsViewActivity(t, tx, user, &parent)
			for id, column := range map[string]string{parent: tc.parent, leg: tc.leg} {
				if column != "" {
					recordingsViewExec(t, tx, `UPDATE activities SET `+column+` = true WHERE id = $1`, id)
				}
			}
			for id, want := range map[string]string{parent: tc.wantParent, leg: tc.wantLeg} {
				var got string
				if err := tx.QueryRow(t.Context(), `SELECT COALESCE((SELECT concat_ws(' ',
					CASE WHEN in_totals THEN 'totals' END, CASE WHEN in_load THEN 'load' END,
					CASE WHEN in_records THEN 'records' END, CASE WHEN in_segments THEN 'segments' END,
					CASE WHEN in_places THEN 'places' END, CASE WHEN in_heatmap THEN 'heatmap' END,
					CASE WHEN in_gear THEN 'gear' END)
					FROM skadia_counted_activities WHERE activity_id = $1), '-')`, id).Scan(&got); err != nil {
					t.Fatal(err)
				}
				if got != want {
					t.Errorf("leg = %t: counts in %q, want %q", id == leg, got, want)
				}
			}
		})
	}
}

// Both restricted roles read the view under their own row policies.
func TestMigration_CountedActivitiesView_RespectsRowPolicies(t *testing.T) {
	for _, base := range []string{"skadia_readonly", "skadia_request"} {
		t.Run(base, func(t *testing.T) {
			tx := recordingsViewTx(t)
			own, other := recordingsViewUser(t, tx), recordingsViewUser(t, tx)
			parent := recordingsViewActivity(t, tx, own, nil)
			recordingsViewActivity(t, tx, own, &parent)
			recordingsViewActivity(t, tx, other, nil)
			var role string
			if err := tx.QueryRow(t.Context(), `SELECT public.skadia_db_role($1)`, base).Scan(&role); err != nil {
				t.Fatal(err)
			}
			recordingsViewExec(t, tx, `SELECT set_config('app.current_user_id', $1, true)`, own)
			recordingsViewExec(t, tx, `SET LOCAL ROLE `+pgx.Identifier{role}.Sanitize())
			var ownRows, otherRows int
			if err := tx.QueryRow(t.Context(), `SELECT count(*) FILTER (WHERE user_id = $1 AND in_totals AND in_heatmap),
				count(*) FILTER (WHERE user_id = $2) FROM skadia_counted_activities`, own, other).Scan(&ownRows, &otherRows); err != nil {
				t.Fatal(err)
			}
			if ownRows != 2 || otherRows != 0 {
				t.Errorf("rows of the account = %d, of another account = %d; want 2 and 0", ownRows, otherRows)
			}
		})
	}
}

// Going down and up again must leave rights and options as they are after a
// first installation.
func TestMigration_CountedActivitiesView_RoundTrip(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "counted_activities_view")
	tx := recordingsViewTx(t)
	state := func() []string {
		t.Helper()
		rows, err := tx.Query(t.Context(), `
			SELECT c.relname || ' ' || c.reloptions::text || ' ' ||
			       (SELECT string_agg(COALESCE(r.rolname, 'PUBLIC') || '=' || acl.privilege_type, ',' ORDER BY r.rolname, acl.privilege_type)
			        FROM aclexplode(c.relacl) acl LEFT JOIN pg_roles r ON r.oid = acl.grantee WHERE acl.grantee <> c.relowner) || ' ' ||
			       (SELECT string_agg(attname, ',' ORDER BY attnum) FROM pg_attribute WHERE attrelid = c.oid AND attnum > 0)
			FROM pg_class c WHERE c.relname IN ('skadia_activity_recordings', 'skadia_counted_activities') ORDER BY 1`)
		if err != nil {
			t.Fatal(err)
		}
		out, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	_, outings := migrationSQLFilesByTopic(t, "counted_outings")
	recordingsViewExec(t, tx, outings)
	before := state()
	for _, topic := range []string{"contribution_outings", "summits_of_counting_activities"} {
		_, later := migrationSQLFilesByTopic(t, topic)
		recordingsViewExec(t, tx, later)
	}
	recordingsViewExec(t, tx, down)
	if got := state(); len(before) != 2 || len(got) != 1 {
		t.Fatalf("views before = %q, after the down migration = %q; want two and one", before, got)
	}
	recordingsViewExec(t, tx, up)
	if got := state(); !slices.Equal(got, before) {
		t.Errorf("after going down and up:\n%q\nwant\n%q", got, before)
	}
}
