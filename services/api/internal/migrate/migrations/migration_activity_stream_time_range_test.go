package migrations_test

// Integration tests for the activity_stream_time_range migration.
//
// Requires TEST_DATABASE_URL pointing at a fully migrated test database.
// Every test runs inside one transaction that is rolled back.

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
)

func readMigrationStreamTimeRangeSQL(t *testing.T) (upSQL, downSQL string) {
	t.Helper()
	read := func(pattern string) string {
		t.Helper()
		m, err := filepath.Glob(pattern)
		if err != nil || len(m) != 1 {
			t.Fatalf("locate %s: %v (matches %v)", pattern, err, m)
		}
		b, err := os.ReadFile(m[0])
		if err != nil {
			t.Fatalf("read %s: %v", m[0], err)
		}
		return string(b)
	}
	return read("*_activity_stream_time_range.up.sql"), read("*_activity_stream_time_range.down.sql")
}

// The migration adds the range columns without a backfill: every existing
// activity keeps an invalid range (stream_time_rev NULL, so readers load
// without it), whether it stores rows or not, and updated_at stays. Down
// drops the columns; up is idempotent.
func TestMigration_ActivityStreamTimeRange_NoBackfill(t *testing.T) {
	upSQL, downSQL := readMigrationStreamTimeRangeSQL(t)
	pool := migrationTestPool(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	user := uuid.NewString()
	if _, err := tx.Exec(ctx, `
		INSERT INTO users (id, username, email, email_verified, registration_source, is_admin)
		VALUES ($1, $2, $3, true, 'test', false)`, user, "astr_"+user[:8], "astr_"+user[:8]+"@example.com"); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	start := time.Date(2026, 2, 3, 10, 0, 0, 0, time.UTC)
	withRows, without := uuid.NewString(), uuid.NewString()
	for _, id := range []string{withRows, without} {
		if _, err := tx.Exec(ctx, `
			INSERT INTO activities (id, user_id, sport_type, started_at, ended_at, streams_rev, updated_at)
			VALUES ($1, $2, 'cycling', $3, $3::timestamptz + interval '1 hour', 7, '2026-01-01T00:00:00Z')`,
			id, user, start); err != nil {
			t.Fatalf("insert activity: %v", err)
		}
	}
	for _, at := range []time.Time{start.Add(-20 * 24 * time.Hour), start, start.Add(time.Minute)} {
		if _, err := tx.Exec(ctx, `INSERT INTO activity_streams (activity_id, time) VALUES ($1, $2)`, withRows, at); err != nil {
			t.Fatalf("insert stream row: %v", err)
		}
	}

	columns := func() int {
		t.Helper()
		var n int
		if err := tx.QueryRow(ctx, `
			SELECT count(*) FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = 'activities'
			  AND column_name IN ('stream_time_min', 'stream_time_max', 'stream_time_rev')`).Scan(&n); err != nil {
			t.Fatalf("count range columns: %v", err)
		}
		return n
	}
	// Remove the later views before dropping their stream range columns.
	_, zoneProfileDown := migrationSQLFilesByTopic(t, "activity_zone_profile")
	if _, err := tx.Exec(ctx, zoneProfileDown); err != nil {
		t.Fatalf("apply activity zone profile down: %v", err)
	}
	_, measurementDown := migrationSQLFilesByTopic(t, "activity_measurement_reads")
	if _, err := tx.Exec(ctx, measurementDown); err != nil {
		t.Fatalf("apply activity measurement reads down: %v", err)
	}
	if _, err := tx.Exec(ctx, downSQL); err != nil {
		t.Fatalf("down: %v", err)
	}
	if n := columns(); n != 0 {
		t.Fatalf("range columns after down: %d, want 0", n)
	}
	for range 2 { // idempotent re-run
		if _, err := tx.Exec(ctx, upSQL); err != nil {
			t.Fatalf("up: %v", err)
		}
	}
	if n := columns(); n != 3 {
		t.Fatalf("range columns after up: %d, want 3", n)
	}

	for _, id := range []string{withRows, without} {
		var lo, hi *time.Time
		var rev *int64
		var updated time.Time
		if err := tx.QueryRow(ctx, `SELECT stream_time_min, stream_time_max, stream_time_rev, updated_at FROM activities WHERE id = $1`, id).
			Scan(&lo, &hi, &rev, &updated); err != nil {
			t.Fatalf("read range: %v", err)
		}
		if lo != nil || hi != nil || rev != nil {
			t.Errorf("activity %s: range %v..%v rev %v, want none (invalid)", id, lo, hi, rev)
		}
		if !updated.Equal(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)) {
			t.Errorf("activity %s: updated_at changed to %v", id, updated)
		}
	}
}
