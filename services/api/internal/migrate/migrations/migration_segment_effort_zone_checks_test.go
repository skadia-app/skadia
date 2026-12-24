package migrations_test

import (
	"context"
	"slices"
	"testing"

	"github.com/google/uuid"
)

func TestMigration_SegmentEffortZoneChecks_OnlyTheTableOwnerReads(t *testing.T) {
	checkOnlyTheTableOwnerReads(t, "segment_effort_zone_checks")
}

// Up, down and up again with a hidden segment and a zone that is just being
// checked: accounts with zones are checked again, and nothing is held back.
func TestMigration_SegmentZoneCheckExisting_RoundTrip(t *testing.T) {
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
	withZone, inactive, without := uuid.NewString(), uuid.NewString(), uuid.NewString()
	for _, id := range []string{withZone, inactive, without} {
		exec(`INSERT INTO users (id, username, email, registration_source) VALUES ($1, $2, $3, 'test')`,
			id, "zone-check-"+id[:8], "zone-check-"+id[:8]+"@test.localhost")
	}
	exec(`INSERT INTO user_privacy_zones (user_id, name, zone_type, center, radius_m, is_active)
		SELECT id, 'Zone', 'circle', ST_SetSRID(ST_MakePoint(10, 0), 4326), 50, id = $1 FROM unnest($2::uuid[]) id`, withZone, []string{withZone, inactive})
	segment := func(owner, visibility string) (segmentID, versionID string) {
		segmentID, versionID = uuid.NewString(), uuid.NewString()
		exec(`INSERT INTO segments (id, created_by, name, sport_group, segment_type, visibility, zone_hidden_at)
			VALUES ($1, $2, 'Course', 'bike', 'standard', $3, CASE WHEN $3 = 'private' THEN NOW() END)`, segmentID, owner, visibility)
		exec(`INSERT INTO segment_versions (id, segment_id, version_number, track, valid_from, created_by)
			VALUES ($1, $2, 1, ST_GeomFromText('LINESTRING(10 0, 10.02 0)', 4326), CURRENT_DATE, $3)`, versionID, segmentID, owner)
		return segmentID, versionID
	}
	hidden, _ := segment(withZone, "private")
	visible, _ := segment(withZone, "public")
	ridden, riddenVersion := segment(without, "public")
	for _, rider := range []string{withZone, inactive, without} {
		activityID := uuid.NewString()
		exec(`INSERT INTO activities (id, user_id, sport_type, sub_type, title, started_at, file_hash, visibility, enrichment_status)
			VALUES ($1, $2, 'cycling', 'mountain', 'Ride', '2025-05-01', $3, 'public', 'complete')`, activityID, rider, "zone-check-"+activityID)
		exec(`INSERT INTO segment_efforts (segment_id, segment_version_id, activity_id, user_id, started_at, elapsed_time_s, is_reverse, sport_type, sub_type)
			VALUES ($1, $2, $3, $4, '2025-05-01 08:00:00+00', 60, false, 'cycling', 'mountain')`, ridden, riddenVersion, activityID, rider)
	}
	// A ride with a private and a public recording counts differently now.
	groupID, public, private := uuid.NewString(), uuid.NewString(), uuid.NewString()
	for id, visibility := range map[string]string{public: "public", private: "private"} {
		exec(`INSERT INTO activities (id, user_id, sport_type, sub_type, title, started_at, file_hash, visibility, enrichment_status)
			VALUES ($1, $2, 'cycling', 'mountain', 'Ride', '2025-05-02', $3, $4, 'complete')`, id, without, "zone-check-"+id, visibility)
	}
	exec(`INSERT INTO recording_groups (id, user_id, primary_activity_id, sport_type, sub_type) VALUES ($1, $2, $3, 'cycling', 'mountain')`, groupID, without, private)
	exec(`INSERT INTO recording_group_members (group_id, activity_id) SELECT $1, unnest($2::uuid[])`, groupID, []string{public, private})
	recounted, recountedVersion := segment(inactive, "public")
	exec(`INSERT INTO segment_efforts (segment_id, segment_version_id, activity_id, user_id, started_at, elapsed_time_s, is_reverse, sport_type, sub_type)
		VALUES ($1, $2, $3, $4, '2025-05-02 08:00:00+00', 60, false, 'cycling', 'mountain')`, recounted, recountedVersion, public, without)
	exec(`INSERT INTO segment_effort_zone_checks (user_id, segment_id, hold) VALUES ($1, $2, true)`, withZone, ridden)
	exec(`SET CONSTRAINTS ALL IMMEDIATE`)

	want := []string{visible, ridden}
	slices.Sort(want)
	for range 2 {
		for _, name := range []string{
			"segment_zone_check_existing.down", "segment_effort_zone_checks.down",
			"segment_effort_zone_checks.up", "segment_zone_check_existing.up",
		} {
			exec(zoneMigrationSQL(t, name))
		}
		var queued, own []string
		var held int
		var other []string
		if err := tx.QueryRow(ctx, `
			SELECT array_agg(segment_id::text ORDER BY segment_id) FILTER (WHERE user_id = $1),
			       array_agg(segment_id::text) FILTER (WHERE user_id = $1 AND check_segments),
			       count(*) FILTER (WHERE hold),
			       array_agg(segment_id::text) FILTER (WHERE user_id = $3 AND ranks_due AND NOT check_segments OR user_id = $4)
			FROM segment_effort_zone_checks WHERE user_id = ANY($2::uuid[])`, withZone, []string{withZone, inactive, without}, without, inactive).
			Scan(&queued, &own, &held, &other); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(queued, want) || held != 0 || !slices.Equal(other, []string{recounted}) {
			t.Errorf("queued %v, %d held back, %v of accounts without a zone; want %v and %s", queued, held, other, want, recounted)
		}
		// Only its own segments are checked against the zones of the account.
		if !slices.Equal(own, []string{visible}) {
			t.Errorf("segments checked against the zones: %v, want %s", own, visible)
		}
		var visibility string
		if err := tx.QueryRow(ctx, `SELECT visibility FROM segments WHERE id = $1 AND zone_hidden_at IS NOT NULL`, hidden).Scan(&visibility); err != nil {
			t.Fatal(err)
		}
		if visibility != "private" {
			t.Errorf("the hidden segment is %s", visibility)
		}
	}
}
