package migrations_test

import (
	"strings"
	"testing"
)

func TestMigration_SegmentOpenStart_ReplacementAndRollback(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "segment_open_start")
	previous, _ := migrationSQLFilesByTopic(t, "segment_version_profile_and_import_defaults")
	if !strings.Contains(previous, down) {
		t.Fatal("rollback must restore the complete previous trigger function")
	}
	tx := recordingsViewTx(t)
	user := recordingsViewUser(t, tx)
	for _, step := range []struct {
		sql  string
		open bool
	}{{down, false}, {up, true}} {
		recordingsViewExec(t, tx, step.sql)
		var id string
		if err := tx.QueryRow(t.Context(), `INSERT INTO segments (created_by,name,sport_group,segment_type)
    VALUES ($1,'Test course','bike','standard') RETURNING id`, user).Scan(&id); err != nil {
			t.Fatal(err)
		}
		insert := func(n int, basis string, open bool) {
			t.Helper()
			var got bool
			if err := tx.QueryRow(t.Context(), `WITH g AS (SELECT ST_GeomFromText('LINESTRING(1 1,1 2)',4326) AS line)
    INSERT INTO segment_versions (segment_id, version_number, track, start_point, end_point, valid_from, created_by, validity_basis)
    SELECT $1,$2,line,ST_StartPoint(line),ST_EndPoint(line),CURRENT_DATE,$3,$4 FROM g
    RETURNING valid_from_at IS NULL`, id, n, user, basis).Scan(&got); err != nil || got != open {
				t.Fatalf("version %d open=%v, want %v: %v", n, got, open, err)
			}
		}
		// Restore in reverse order. The following period starts exactly at
		// the end of its predecessor, so it must not close the open start.
		recordingsViewExec(t, tx, "SAVEPOINT reverse_order")
		var open bool
		for _, n := range []int{3, 2} {
			if err := tx.QueryRow(t.Context(), `
				WITH g AS (SELECT ST_GeomFromText('LINESTRING(1 1,1 2)',4326) AS line)
				INSERT INTO segment_versions (segment_id, version_number, track, start_point, end_point,
					valid_from, created_by, valid_from_at, valid_until_at, published_at, validity_basis)
				SELECT $1,$2,line,ST_StartPoint(line),ST_EndPoint(line),CURRENT_DATE,$3,
					CASE WHEN $2=3 THEN NOW() END, CASE WHEN $2=2 THEN NOW() END,
					NOW()-interval '1 day', CASE WHEN $2=3 THEN 'editor_asserted' ELSE 'unknown_start' END FROM g
				RETURNING valid_from_at IS NULL`, id, n, user).Scan(&open); err != nil {
				t.Fatal(err)
			}
			if open != (n == 2 && step.open) {
				t.Fatalf("reverse restore version %d open=%v, migrated=%v", n, open, step.open)
			}
		}
		recordingsViewExec(t, tx, "ROLLBACK TO SAVEPOINT reverse_order")
		insert(1, "rollback_retired", true)
		insert(2, "unknown_start", step.open)
		if step.open {
			insert(3, "unknown_start", false)
		}
	}
}
