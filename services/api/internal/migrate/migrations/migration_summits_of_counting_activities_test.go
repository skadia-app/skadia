package migrations_test

import (
	"strings"
	"testing"
)

// Going down and up again must leave the function secure and the view without
// rights for other roles.
func TestMigration_SummitsOfCountingActivities_RoundTrip(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "summits_of_counting_activities")
	tx := recordingsViewTx(t)
	for _, topic := range []string{"summit_tiles_of_outings", "contribution_outings", "segments_of_counting_activities"} {
		_, later := migrationSQLFilesByTopic(t, topic)
		recordingsViewExec(t, tx, later)
	}
	check := func(step string, wantView bool) {
		t.Helper()
		assertSummitsMvtSecurity(t, tx, step)
		var view bool
		var definition string
		var others int
		if err := tx.QueryRow(t.Context(), `SELECT to_regclass('public.skadia_activity_contributions') IS NOT NULL,
				pg_get_functiondef('public.summits_mvt'::regproc),
				(SELECT count(*) FROM pg_class c CROSS JOIN LATERAL aclexplode(c.relacl) acl
				  WHERE c.oid = to_regclass('public.skadia_activity_contributions') AND acl.grantee <> c.relowner)`,
		).Scan(&view, &definition, &others); err != nil {
			t.Fatal(err)
		}
		if view != wantView || strings.Contains(definition, "skadia_activity_contributions") != wantView || others != 0 {
			t.Errorf("%s: view %t, used by the tiles %t, rights of other roles %d; want %t, %t, 0",
				step, view, strings.Contains(definition, "skadia_activity_contributions"), others, wantView, wantView)
		}
	}
	check("applied", true)
	recordingsViewExec(t, tx, down)
	check("after down", false)
	recordingsViewExec(t, tx, up)
	check("after up", true)
}

// A part of a multisport activity can no longer be in a group, but older groups
// may have one as their primary. An exclusion of its multisport activity then
// applies to all recordings of the group.
func TestMigration_SummitsOfCountingActivities_OldGroupOfPart(t *testing.T) {
	tx := recordingsViewTx(t)
	// Not committed, so the deferred check of the group does not run.
	var user, whole, part, secondary string
	if err := tx.QueryRow(t.Context(), `INSERT INTO users (username) VALUES ('synthetic-contributions-' || gen_random_uuid()) RETURNING id::text`).Scan(&user); err != nil {
		t.Fatal(err)
	}
	for _, id := range []*string{&whole, &part, &secondary} {
		if err := tx.QueryRow(t.Context(), `INSERT INTO activities (user_id, sport_type, started_at)
			VALUES ($1, 'cycling', '2024-01-01 08:00Z') RETURNING id::text`, user).Scan(id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tx.Exec(t.Context(), `WITH grp AS (
			INSERT INTO recording_groups (user_id, primary_activity_id) VALUES ($1, $2) RETURNING id
		) INSERT INTO recording_group_members (group_id, activity_id) SELECT grp.id, m.id FROM grp, unnest(ARRAY[$2, $3]::uuid[]) m(id)`,
		user, part, secondary); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `UPDATE activities SET parent_id = CASE WHEN id = $2 THEN $1::uuid END, is_group_secondary = id = $3
		WHERE id IN ($2, $3)`, whole, part, secondary); err != nil {
		t.Fatal(err)
	}
	for _, excluded := range []bool{false, true} {
		if _, err := tx.Exec(t.Context(), `UPDATE activities SET exclude_from_stats = $2 WHERE id = $1`, whole, excluded); err != nil {
			t.Fatal(err)
		}
		var n int
		if err := tx.QueryRow(t.Context(), `SELECT count(*) FROM skadia_activity_contributions WHERE user_id = $1 AND in_places`, user).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if want := map[bool]int{false: 3, true: 0}[excluded]; n != want {
			t.Errorf("excluded %t: %d recordings add places, want %d", excluded, n, want)
		}
	}
}
