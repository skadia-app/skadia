package migrations_test

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

// Every ridden segment is due once after each of these migrations, and after
// going back, however many riders and efforts it has.
func TestMigration_RecountRiddenSegments_QueuesEachOnce(t *testing.T) {
	for _, topic := range []string{"recount_ridden_segments", "recount_outing_segments"} {
		t.Run(topic, func(t *testing.T) { testRecountsRiddenSegments(t, topic) })
	}
}

func testRecountsRiddenSegments(t *testing.T, topic string) {
	up, down := migrationSQLFilesByTopic(t, topic)
	tx := recordingsViewTx(t)
	riders := []string{recordingsViewUser(t, tx), recordingsViewUser(t, tx)}
	var segments []string
	for range 3 {
		var segment, version string
		if err := tx.QueryRow(t.Context(), `INSERT INTO segments (created_by, name, sport_group, segment_type)
			VALUES ($1, 'Synthetic', 'cycling', 'standard') RETURNING id::text`, riders[0]).Scan(&segment); err != nil {
			t.Fatal(err)
		}
		if err := tx.QueryRow(t.Context(), `INSERT INTO segment_versions (segment_id, version_number, track, valid_from, created_by)
			VALUES ($1, 1, ST_GeomFromText('LINESTRING(1 1, 1.01 1.01)', 4326), CURRENT_DATE, $2) RETURNING id::text`, segment, riders[0]).Scan(&version); err != nil {
			t.Fatal(err)
		}
		segments = append(segments, segment)
		if len(segments) == 3 {
			break // not ridden
		}
		for _, rider := range append(riders, riders...) {
			recordingsViewExec(t, tx, `INSERT INTO segment_efforts (segment_id, segment_version_id, activity_id, user_id, started_at, elapsed_time_s, sport_type)
				VALUES ($1, $2, $3, $4, now(), 60, 'cycling')`, segment, version, recordingsViewActivity(t, tx, rider, nil), rider)
		}
	}
	want := slices.Sorted(slices.Values(segments[:2]))
	for _, step := range []struct{ name, sql string }{{"down", down}, {"up", up}} {
		recordingsViewExec(t, tx, `DELETE FROM counting_changes`)
		recordingsViewExec(t, tx, step.sql)
		rows, err := tx.Query(t.Context(), `SELECT segment_ids[1]::text FROM counting_changes
			WHERE activity_id IS NULL AND segment_ids && $1::uuid[]`, segments)
		if err != nil {
			t.Fatal(err)
		}
		got, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s: segments due = %q, want %q", step.name, got, want)
		}
	}
}
