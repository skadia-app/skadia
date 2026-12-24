package migrations_test

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

// Every recording that counts names its outing. The legs of a multisport
// activity are its units, any other activity is its own.
func TestMigration_CountedOutings_Columns(t *testing.T) {
	tx := recordingsViewTx(t)
	user, other := recordingsViewUser(t, tx), recordingsViewUser(t, tx)
	single := recordingsViewActivity(t, tx, user, nil)
	parent := recordingsViewActivity(t, tx, user, nil)
	first, excluded := recordingsViewActivity(t, tx, user, &parent), recordingsViewActivity(t, tx, user, &parent)
	recordingsViewExec(t, tx, `UPDATE activities SET exclude_from_stats = true WHERE id = $1`, excluded)
	manual := recordingsViewActivity(t, tx, user, nil)
	recordingsViewExec(t, tx, `UPDATE activities SET sport_type = 'multisport' WHERE id = $1`, manual)
	// An old merge hid its source under the result.
	merged := recordingsViewActivity(t, tx, user, nil)
	source := recordingsViewActivity(t, tx, user, &merged)
	recordingsViewExec(t, tx, `INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id) VALUES ($1, $2, 'gps', $3)`, merged, source, user)
	// The link to an activity of another account means nothing.
	foreign := recordingsViewActivity(t, tx, other, &single)

	type row struct {
		Outing      string
		Whole, Unit bool
	}
	want := map[string]row{
		single:   {single, true, true},
		parent:   {parent, true, false},
		first:    {parent, false, true},
		excluded: {parent, false, true},
		manual:   {manual, true, true},
		merged:   {merged, true, true},
		foreign:  {foreign, true, true},
	}
	rows, err := tx.Query(t.Context(), `SELECT activity_id::text, outing_id::text, is_whole, is_unit
		FROM skadia_counted_activities WHERE user_id IN ($1, $2)`, user, other)
	if err != nil {
		t.Fatal(err)
	}
	var id string
	var got row
	n := 0
	if _, err := pgx.ForEachRow(rows, []any{&id, &got.Outing, &got.Whole, &got.Unit}, func() error {
		n++
		if got != want[id] {
			t.Errorf("activity %s = %+v, want %+v", id, got, want[id])
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if n != len(want) {
		t.Errorf("%d rows, want %d", n, len(want))
	}
}

// Both restricted roles see the legs and the merges the new columns depend on.
func TestMigration_CountedOutings_RestrictedRoles(t *testing.T) {
	for _, base := range []string{"skadia_readonly", "skadia_request"} {
		t.Run(base, func(t *testing.T) {
			tx := recordingsViewTx(t)
			own, other := recordingsViewUser(t, tx), recordingsViewUser(t, tx)
			for _, user := range []string{own, other} {
				parent := recordingsViewActivity(t, tx, user, nil)
				recordingsViewActivity(t, tx, user, &parent)
				merged := recordingsViewActivity(t, tx, user, nil)
				source := recordingsViewActivity(t, tx, user, &merged)
				recordingsViewExec(t, tx, `INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id) VALUES ($1, $2, 'gps', $3)`, merged, source, user)
			}
			var role string
			if err := tx.QueryRow(t.Context(), `SELECT public.skadia_db_role($1)`, base).Scan(&role); err != nil {
				t.Fatal(err)
			}
			recordingsViewExec(t, tx, `SELECT set_config('app.current_user_id', $1, true)`, own)
			recordingsViewExec(t, tx, `SET LOCAL ROLE `+pgx.Identifier{role}.Sanitize())
			var rows, units, wholes, outings int
			if err := tx.QueryRow(t.Context(), `SELECT count(*), count(*) FILTER (WHERE is_unit), count(*) FILTER (WHERE is_whole), count(DISTINCT outing_id)
				FROM skadia_counted_activities`).Scan(&rows, &units, &wholes, &outings); err != nil {
				t.Fatal(err)
			}
			if rows != 3 || units != 2 || wholes != 2 || outings != 2 {
				t.Errorf("%d rows, %d units, %d wholes, %d outings; want 3, 2, 2, 2", rows, units, wholes, outings)
			}
		})
	}
}

// Going down and up again must leave rights, options and columns as they are
// after a first installation.
func TestMigration_CountedOutings_RoundTrip(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "counted_outings")
	tx := recordingsViewTx(t)
	state := func() (rights string, columns []string) {
		t.Helper()
		if err := tx.QueryRow(t.Context(), `
			SELECT c.reloptions::text || ' ' || (SELECT string_agg(COALESCE(r.rolname, 'PUBLIC') || '=' || acl.privilege_type, ',' ORDER BY r.rolname, acl.privilege_type)
			        FROM aclexplode(c.relacl) acl LEFT JOIN pg_roles r ON r.oid = acl.grantee WHERE acl.grantee <> c.relowner),
			       (SELECT array_agg(attname::text ORDER BY attnum) FROM pg_attribute WHERE attrelid = c.oid AND attnum > 0)
			FROM pg_class c WHERE c.oid = 'public.skadia_counted_activities'::regclass`).Scan(&rights, &columns); err != nil {
			t.Fatal(err)
		}
		return rights, columns
	}
	added := []string{"outing_id", "is_whole", "is_unit"}
	rights, columns := state()
	if len(columns) < len(added) || !slices.Equal(columns[len(columns)-len(added):], added) {
		t.Fatalf("applied: columns %q", columns)
	}
	recordingsViewExec(t, tx, down)
	if gotRights, got := state(); gotRights != rights || !slices.Equal(got, columns[:len(columns)-len(added)]) {
		t.Errorf("after down: rights %q, columns %q", gotRights, got)
	}
	recordingsViewExec(t, tx, up)
	if gotRights, got := state(); gotRights != rights || !slices.Equal(got, columns) {
		t.Errorf("after up: rights %q, columns %q", gotRights, got)
	}
}
