package migrations_test

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestMigration_HeatmapCountingRows(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "heatmap_counting_rows")
	tx := recordingsViewTx(t)
	user := recordingsViewUser(t, tx)
	activity := func(parent *string, rows bool) string {
		id := recordingsViewActivity(t, tx, user, parent)
		if rows {
			recordingsViewExec(t, tx, `INSERT INTO heatmap_points (user_id, activity_id, sport_type, activity_date, geom)
				VALUES ($1, $2, 'running', now(), ST_SetSRID(ST_MakePoint(11, 47), 4326))`, user, id)
		}
		return id
	}
	shown, excluded := activity(nil, true), activity(nil, true)
	leg, legWithoutRows := activity(&excluded, true), activity(&excluded, false)
	merged, source := activity(nil, true), activity(nil, true)
	primary, secondary := activity(nil, true), activity(nil, true)
	recordingsViewExec(t, tx, `UPDATE activities SET exclude_from_heatmap = true WHERE id = $1`, excluded)
	recordingsViewExec(t, tx, `UPDATE activities SET is_group_secondary = true WHERE id = $1`, secondary)
	recordingsViewExec(t, tx, `INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id) VALUES ($1, $2, 'gps', $3)`, merged, source, user)
	recordingsViewExec(t, tx, `DELETE FROM counting_changes WHERE user_id = $1`, user)

	recordingsViewExec(t, tx, up)
	recordingsViewExec(t, tx, down)
	rows, err := tx.Query(t.Context(), `SELECT activity_id::text FROM counting_changes WHERE user_id = $1`, user)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	want := []string{excluded, leg, source}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("changes = %v, want %v; not %s (shown), %s (no rows), %s (fused), %s or %s (group)",
			got, want, shown, legWithoutRows, merged, primary, secondary)
	}
}
