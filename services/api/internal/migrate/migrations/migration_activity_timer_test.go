package migrations_test

import (
	"context"
	"slices"
	"testing"
)

func TestMigration_ActivityTimer_RoundTrip(t *testing.T) {
	ctx := context.Background()
	tx, err := migrationTestPool(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var user string
	if err := tx.QueryRow(ctx, `INSERT INTO users (username,email,registration_source) VALUES (gen_random_uuid()::text,gen_random_uuid()::text||'@example.org','test') RETURNING id`).Scan(&user); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO activities(user_id, sport_type,started_at,original_file_format,elapsed_time_s,timer_time_s) SELECT $1,'running',now(),format,4100,0 FROM unnest(ARRAY['fit','tcx.gz','gpx','manual']) format`, user); err != nil {
		t.Fatal(err)
	}
	for _, direction := range []string{"down", "up"} {
		// The revision trigger of a later migration reads the column.
		files := []string{"*_workshop_timer_revisions.", "*_activity_timer."}
		if direction == "up" {
			slices.Reverse(files)
		}
		for _, file := range files {
			if _, err = tx.Exec(ctx, readMigrationSQL(t, file+direction+".sql")); err != nil {
				t.Fatal(err)
			}
		}
		var preserved int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM activities WHERE user_id=$1 AND elapsed_time_s=4100`, user).Scan(&preserved); err != nil || preserved != 4 {
			t.Fatalf("preserved %d: %v", preserved, err)
		}
		if direction == "up" {
			var correct bool
			if err := tx.QueryRow(ctx, `SELECT bool_and(timer_time_s IS NULL) FROM activities WHERE user_id=$1`, user).Scan(&correct); err != nil || !correct {
				t.Fatalf("rollback must require source recovery: %v", err)
			}
		}
		var present bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM information_schema.columns
 WHERE table_schema=current_schema() AND table_name='activities' AND column_name='timer_time_s'
 AND data_type='integer' AND is_nullable='YES' AND column_default IS NULL)`).Scan(&present); err != nil {
			t.Fatal(err)
		}
		if present != (direction == "up") {
			t.Fatalf("%s: nullable source timer present = %v", direction, present)
		}
	}
}
