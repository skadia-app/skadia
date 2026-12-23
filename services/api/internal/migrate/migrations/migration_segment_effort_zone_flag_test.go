package migrations_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

func TestMigration_SegmentEffortZoneFlag_KeepsPublishedShape(t *testing.T) {
	t.Run("up", func(t *testing.T) {
		checkPublishedShape(t, segmentZoneTouchTx(t, "segment_effort_zone_flag.up"))
	})
	t.Run("down", func(t *testing.T) {
		checkPublishedShape(t, segmentZoneTouchTx(t, "segment_effort_zone_flag.up", "segment_effort_zone_flag.down"))
	})
}

// The table is partitioned by time. Column and trigger have to work for rows
// and partitions there were before.
func TestMigration_SegmentEffortZoneFlag_ExistingPartitions(t *testing.T) {
	ctx := t.Context()
	tx, err := migrationTestPool(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background()) //nolint:errcheck
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	userID, activityID, segmentID, versionID := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	exec(zoneMigrationSQL(t, "segment_effort_zone_flag.down"))
	exec(`INSERT INTO users (id, username, email, registration_source) VALUES ($1, $2, $3, 'test')`,
		userID, "zone-flag-"+userID[:8], "zone-flag-"+userID[:8]+"@test.localhost")
	exec(`INSERT INTO user_privacy_zones (user_id, name, zone_type, center, radius_m, is_active)
		VALUES ($1, 'Zone', 'circle', ST_SetSRID(ST_MakePoint(10, 0), 4326), 50, true)`, userID)
	exec(`INSERT INTO activities (id, user_id, sport_type, sub_type, title, started_at, file_hash, visibility, enrichment_status)
		VALUES ($1, $2, 'cycling', 'mountain', 'Ride', '2025-05-01', $3, 'public', 'complete')`, activityID, userID, "zone-flag-"+activityID)
	exec(`INSERT INTO segments (id, created_by, name, sport_group, segment_type) VALUES ($1, $2, 'Course', 'bike', 'standard')`, segmentID, userID)
	exec(`INSERT INTO segment_versions (id, segment_id, version_number, track, valid_from, created_by)
		VALUES ($1, $2, 1, ST_GeomFromText('LINESTRING(10 0, 10.02 0)', 4326), CURRENT_DATE, $3)`, versionID, segmentID, userID)
	const insert = `INSERT INTO segment_efforts (segment_id, segment_version_id, activity_id, user_id, started_at,
			elapsed_time_s, is_reverse, sport_type, sub_type)
		VALUES ($1, $2, $3, $4, $5, 60, false, 'cycling', 'mountain')`
	exec(insert, segmentID, versionID, activityID, userID, "2025-05-01 08:00:00+00")
	exec(`SET CONSTRAINTS ALL IMMEDIATE`)
	marked := func() (n, inside int) {
		t.Helper()
		if err := tx.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE in_privacy_zone) FROM segment_efforts WHERE user_id = $1`, userID).
			Scan(&n, &inside); err != nil {
			t.Fatal(err)
		}
		return n, inside
	}

	exec(zoneMigrationSQL(t, "segment_effort_zone_flag.up"))
	if n, inside := marked(); n != 1 || inside != 0 {
		t.Fatalf("%d of %d earlier efforts are marked by the migration itself", inside, n)
	}
	exec(insert, segmentID, versionID, activityID, userID, "2025-05-01 09:00:00+00")
	exec(`UPDATE segment_efforts SET elapsed_time_s = 61 WHERE user_id = $1 AND started_at < '2025-05-01 08:30:00+00'`, userID)
	if n, inside := marked(); n != 2 || inside != 2 {
		t.Fatalf("%d of %d efforts are marked, want both", inside, n)
	}
	exec(zoneMigrationSQL(t, "segment_effort_zone_flag.down"))
	exec(insert, segmentID, versionID, activityID, userID, "2025-05-01 10:00:00+00")
}
