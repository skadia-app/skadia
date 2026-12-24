package migrations_test

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestMigration_MultisportLoadRefresh(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "multisport_load_refresh")
	tx := recordingsViewTx(t)
	activity := func(user string, load any, parent *string) string {
		id := recordingsViewActivity(t, tx, user, parent)
		recordingsViewExec(t, tx, `UPDATE activities SET computed_tss = $2 WHERE id = $1`, id, load)
		return id
	}
	concerned, unloaded, withoutLegs, excluded, fused := recordingsViewUser(t, tx), recordingsViewUser(t, tx),
		recordingsViewUser(t, tx), recordingsViewUser(t, tx), recordingsViewUser(t, tx)
	for range 2 {
		whole := activity(concerned, 150, nil)
		activity(concerned, 80, &whole)
	}
	whole := activity(unloaded, nil, nil)
	activity(unloaded, 80, &whole)
	activity(withoutLegs, 35, nil)
	whole = activity(excluded, 150, nil)
	activity(excluded, 80, &whole)
	recordingsViewExec(t, tx, `UPDATE activities SET exclude_from_stats = true WHERE id = $1`, whole)
	merged := activity(fused, 50, nil)
	source := activity(fused, 51, &merged)
	recordingsViewExec(t, tx, `INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id) VALUES ($1, $2, 'gps', $3)`, merged, source, fused)
	users := []string{concerned, unloaded, withoutLegs, excluded, fused}
	// Too many to read all of them for each one, which the planner does as long as
	// it expects a single activity.
	recordingsViewExec(t, tx, `INSERT INTO activities (user_id, sport_type, started_at, computed_tss)
		SELECT $1, 'cycling', timestamptz '2010-01-01 08:00+00' + n * interval '1 hour', 50 FROM generate_series(1, 8500) n`, concerned)
	recordingsViewExec(t, tx, `INSERT INTO activities (user_id, sport_type, started_at, computed_tss, parent_id)
		SELECT user_id, sport_type, started_at, 50, id FROM activities, generate_series(1, 5)
		WHERE user_id = $1 AND started_at < '2010-01-14'`, concerned)
	recordingsViewExec(t, tx, `DELETE FROM counting_changes WHERE user_id = ANY($1::uuid[])`, users)

	recordingsViewExec(t, tx, `UPDATE pg_class SET reltuples = 1, relpages = 1000 WHERE oid = 'public.activities'::regclass`)
	recordingsViewExec(t, tx, `SET LOCAL statement_timeout = '5s'`)
	recordingsViewExec(t, tx, up)
	recordingsViewExec(t, tx, down)
	rows, err := tx.Query(t.Context(), `SELECT c.user_id::text FROM counting_changes c
		JOIN activities a ON a.id = c.activity_id AND a.user_id = c.user_id
		WHERE c.user_id = ANY($1::uuid[])`, users)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{concerned}; !slices.Equal(got, want) {
		t.Errorf("queued accounts = %v, want one change of %v; not %s (no load), %s (no legs), %s (excluded) or %s (merged)",
			got, want, unloaded, withoutLegs, excluded, fused)
	}
}
