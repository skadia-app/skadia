package migrations_test

import "testing"

// Existing versions take the values of their segment, new ones only if they
// bring none, and going back and up again works with data.
func TestMigration_SegmentVersionTypeMeta_FillsVersions(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "segment_version_type_meta")
	tx := recordingsViewTx(t)
	recordingsViewExec(t, tx, down)
	user := recordingsViewUser(t, tx)
	segment := func(meta *string) string {
		t.Helper()
		var id string
		if err := tx.QueryRow(t.Context(), `INSERT INTO segments (created_by, name, sport_group, segment_type, segment_type_meta)
			VALUES ($1, 'Synthetic', 'cycling', 'trail', $2::jsonb) RETURNING id::text`, user, meta).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	const insert = `INSERT INTO segment_versions (segment_id, version_number, track, valid_from, valid_from_at, created_by)
		VALUES ($1, $2, ST_GeomFromText('LINESTRING(1 1, 1.01 1.01)', 4326), CURRENT_DATE, make_date(2020 + $2, 1, 1), $3)`
	graded, without := segment(new(`{"mtb_scale": "3"}`)), segment(nil)
	for _, id := range []string{graded, without} {
		recordingsViewExec(t, tx, insert, id, 1, user)
		recordingsViewExec(t, tx, insert, id, 2, user)
	}
	recordingsViewExec(t, tx, `SET CONSTRAINTS ALL IMMEDIATE`)
	expect := func(step, id string, want ...string) {
		t.Helper()
		for i, value := range want {
			var got string
			if err := tx.QueryRow(t.Context(), `SELECT segment_type_meta::text FROM segment_versions WHERE segment_id = $1 AND version_number = $2`,
				id, i+1).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != value {
				t.Errorf("%s: version %d has %s, want %s", step, i+1, got, value)
			}
		}
	}

	recordingsViewExec(t, tx, up)
	expect("up", graded, `{"mtb_scale": "3"}`, `{"mtb_scale": "3"}`)
	expect("up", without, `{}`, `{}`)

	recordingsViewExec(t, tx, `UPDATE segments SET segment_type_meta = '{"mtb_scale": "4"}' WHERE id = $1`, graded)
	recordingsViewExec(t, tx, insert, graded, 3, user)
	recordingsViewExec(t, tx, `INSERT INTO segment_versions (segment_id, version_number, track, valid_from, valid_from_at, created_by, segment_type_meta)
		VALUES ($1, 4, ST_GeomFromText('LINESTRING(1 1, 1.01 1.01)', 4326), CURRENT_DATE, '2024-01-01', $2, '{}')`, graded, user)
	recordingsViewExec(t, tx, insert, without, 3, user)
	expect("insert", graded, `{"mtb_scale": "3"}`, `{"mtb_scale": "3"}`, `{"mtb_scale": "4"}`, `{}`)
	expect("insert", without, `{}`, `{}`, `{}`)

	recordingsViewExec(t, tx, down)
	recordingsViewExec(t, tx, up)
	expect("down and up", graded, `{"mtb_scale": "4"}`, `{"mtb_scale": "4"}`, `{"mtb_scale": "4"}`, `{"mtb_scale": "4"}`)
}
