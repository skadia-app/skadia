package migrations_test

import (
	"math/rand/v2"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// recordingsRuleBeforeView is the condition the view replaced. It stays here
// as the reference for the comparison below only.
const recordingsRuleBeforeView = `NOT a.is_group_secondary
    AND NOT EXISTS (
        SELECT 1 FROM activities source
        JOIN activity_fusion_memberships fm
          ON fm.source_id = source.id AND fm.user_id = source.user_id
        JOIN activities merged ON merged.id = fm.merged_id AND merged.user_id = fm.user_id
        WHERE source.user_id = a.user_id AND source.id IN (a.id, a.parent_id)
          AND (source.parent_id = fm.merged_id
               OR (source.parent_id IS NULL AND NOT (merged.is_group_secondary AND EXISTS (
                   SELECT 1 FROM recording_group_members sm
                   JOIN recording_group_members mm ON mm.group_id = sm.group_id
                   WHERE sm.activity_id = source.id AND mm.activity_id = merged.id
               ))))
    )
    AND NOT EXISTS (
        SELECT 1 FROM activities parent
        WHERE parent.id = a.parent_id AND parent.user_id = a.user_id
          AND parent.is_group_secondary
    )`

func recordingsViewTx(t *testing.T) pgx.Tx {
	t.Helper()
	tx, err := testdb.OpenOwn(t).Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(t.Context()) })
	return tx
}

func recordingsViewExec(t *testing.T, tx pgx.Tx, sql string, args ...any) {
	t.Helper()
	if _, err := tx.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func recordingsViewUser(t *testing.T, tx pgx.Tx) string {
	t.Helper()
	id := uuid.NewString()
	recordingsViewExec(t, tx, `INSERT INTO users (id, username, email, email_verified, registration_source)
		VALUES ($1, $2, $3, true, 'test')`, id, "recordings-"+id, id+"@example.com")
	return id
}

func recordingsViewActivity(t *testing.T, tx pgx.Tx, userID string, parentID *string) string {
	t.Helper()
	id := uuid.NewString()
	recordingsViewExec(t, tx, `INSERT INTO activities (id, user_id, sport_type, started_at, parent_id)
		VALUES ($1, $2, 'cycling', now(), $3)`, id, userID, parentID)
	return id
}

// The view must select exactly the recordings the previous condition selected,
// also for combinations no current code path writes. Remove this test with the
// first migration that changes the rule on purpose.
func TestMigration_ActivityRecordingsView_KeepsRule(t *testing.T) {
	tx := recordingsViewTx(t)
	// Only rows and flags matter here; the triggers would tidy them up.
	recordingsViewExec(t, tx, `SET LOCAL session_replication_role = replica`)
	random := rand.New(rand.NewPCG(1, 2))
	users := []string{recordingsViewUser(t, tx), recordingsViewUser(t, tx)}
	for range 60 {
		type row struct{ id, user string }
		var rows []row
		for range 6 {
			user := users[0]
			if random.IntN(8) == 0 {
				user = users[1]
			}
			var parent *string
			if len(rows) > 0 && random.IntN(3) == 0 {
				parent = &rows[random.IntN(len(rows))].id
			}
			id := recordingsViewActivity(t, tx, user, parent)
			if random.IntN(3) == 0 {
				recordingsViewExec(t, tx, `UPDATE activities SET is_group_secondary = true WHERE id = $1`, id)
			}
			rows = append(rows, row{id, user})
		}
		for range 3 {
			merged, source := rows[random.IntN(len(rows))], rows[random.IntN(len(rows))]
			if merged.id == source.id {
				continue
			}
			recordingsViewExec(t, tx, `INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id)
				VALUES ($1, $2, 'gps', $3) ON CONFLICT DO NOTHING`, merged.id, source.id, merged.user)
			if random.IntN(3) == 0 {
				recordingsViewExec(t, tx, `UPDATE activities SET parent_id = $1 WHERE id = $2`, merged.id, source.id)
			}
		}
		if random.IntN(2) == 0 {
			group := uuid.NewString()
			recordingsViewExec(t, tx, `INSERT INTO recording_groups (id, user_id, sport_type) VALUES ($1, $2, 'cycling')`, group, users[0])
			for _, member := range rows[:2+random.IntN(4)] {
				recordingsViewExec(t, tx, `INSERT INTO recording_group_members (group_id, activity_id) VALUES ($1, $2)`, group, member.id)
			}
		}
	}

	var total, counted, different int
	if err := tx.QueryRow(t.Context(), `
		WITH compared AS (
			SELECT (`+recordingsRuleBeforeView+`) AS before,
			       EXISTS (SELECT 1 FROM skadia_activity_recordings r
			               WHERE r.activity_id = a.id AND r.user_id = a.user_id AND NOT r.is_secondary) AS now
			FROM activities a WHERE a.user_id = ANY($1::uuid[])
		)
		SELECT count(*), count(*) FILTER (WHERE now), count(*) FILTER (WHERE before IS DISTINCT FROM now) FROM compared`,
		users).Scan(&total, &counted, &different); err != nil {
		t.Fatal(err)
	}
	if total != 360 || counted == 0 || counted == total || different != 0 {
		t.Fatalf("%d activities, %d counted, %d differ from the previous rule", total, counted, different)
	}
}

func TestMigration_ActivityRecordingsView_TopAndSecondary(t *testing.T) {
	tx := recordingsViewTx(t)
	user := recordingsViewUser(t, tx)
	multisport := recordingsViewActivity(t, tx, user, nil)
	leg := recordingsViewActivity(t, tx, user, &multisport)
	single := recordingsViewActivity(t, tx, user, nil)
	recordingsViewExec(t, tx, `UPDATE activities SET is_group_secondary = true WHERE id = $1`, multisport)

	for _, tc := range []struct {
		id, top   string
		secondary bool
	}{{multisport, multisport, true}, {leg, multisport, true}, {single, single, false}} {
		var top string
		var secondary bool
		if err := tx.QueryRow(t.Context(), `SELECT top_id, is_secondary FROM skadia_activity_recordings WHERE activity_id = $1`,
			tc.id).Scan(&top, &secondary); err != nil {
			t.Fatal(err)
		}
		if top != tc.top || secondary != tc.secondary {
			t.Errorf("activity %s: top %s, secondary %t; want %s, %t", tc.id, top, secondary, tc.top, tc.secondary)
		}
	}
}

// Both restricted roles read the view under their own row policies.
func TestMigration_ActivityRecordingsView_RespectsRowPolicies(t *testing.T) {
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
			if err := tx.QueryRow(t.Context(), `SELECT count(*) FILTER (WHERE user_id = $1), count(*) FILTER (WHERE user_id = $2)
				FROM skadia_activity_recordings`, own, other).Scan(&ownRows, &otherRows); err != nil {
				t.Fatal(err)
			}
			if ownRows != 2 || otherRows != 0 {
				t.Errorf("rows of the account = %d, of another account = %d; want 2 and 0", ownRows, otherRows)
			}
		})
	}

	tx := recordingsViewTx(t)
	var public bool
	if err := tx.QueryRow(t.Context(), `SELECT EXISTS (
		SELECT 1 FROM pg_class c CROSS JOIN LATERAL aclexplode(c.relacl) acl
		WHERE c.oid = 'public.skadia_activity_recordings'::regclass AND acl.grantee = 0)`).Scan(&public); err != nil || public {
		t.Errorf("view granted to PUBLIC = %t, err = %v", public, err)
	}
}

func TestMigration_ActivityRecordingsView_RoundTrip(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "activity_recordings_view")
	tx := recordingsViewTx(t)
	for _, topic := range []string{"contribution_outings", "summits_of_counting_activities", "counted_activities_view"} {
		_, later := migrationSQLFilesByTopic(t, topic)
		recordingsViewExec(t, tx, later)
	}
	recordingsViewExec(t, tx, down)
	var left bool
	if err := tx.QueryRow(t.Context(), `SELECT to_regclass('public.skadia_activity_recordings') IS NOT NULL`).Scan(&left); err != nil || left {
		t.Fatalf("objects left after the down migration = %t, err = %v", left, err)
	}
	recordingsViewExec(t, tx, up)
	recordingsViewExec(t, tx, `SELECT count(*) FROM skadia_activity_recordings`)
}
