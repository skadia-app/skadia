package database

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestCreateNewSegmentVersionClosesPreviousValidity(t *testing.T) {
	db, userID := segmentPRTestDB(t)
	ctx := context.Background()
	segmentID := uuid.NewString()
	insertCandidateSegment(t, db, userID, segmentID, "Version Closure", "bike", "standard", "")

	t.Run("writer without validity trigger", func(t *testing.T) {
		ctx := t.Context()
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.Background()) //nolint:errcheck
		// Supply the fixture's required settings but leave the writer solely
		// responsible for closing v1. Roll back the DDL with the test insert.
		if _, err := tx.Exec(ctx, `
			ALTER TABLE segment_versions
				DISABLE TRIGGER trg_segment_versions_validity_defaults,
				ALTER COLUMN eligibility_segment_type SET DEFAULT 'standard',
				ALTER COLUMN eligibility_sport_group SET DEFAULT 'bike',
				ALTER COLUMN eligibility_allowed_predicates_set SET DEFAULT false,
				ALTER COLUMN eligibility_bidirectional SET DEFAULT true,
				ALTER COLUMN eligibility_visibility SET DEFAULT 'public',
				ALTER COLUMN eligibility_elevation_kind SET DEFAULT 'flat',
				ALTER COLUMN climb_type SET DEFAULT 'standard',
				ALTER COLUMN terrain_type SET DEFAULT 'standard'`); err != nil {
			t.Fatal(err)
		}
		before, err := LoadSegmentVersionSnapshotTx(ctx, tx, segmentID)
		if err != nil {
			t.Fatal(err)
		}
		now, err := currentDBTimeTx(ctx, tx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.createSegmentFollowUpVersionTx(ctx, tx, segmentFollowUpVersionInput{
			SegmentID: segmentID, ActorUserID: userID, Now: now, ValidFromAt: now,
			Before: before, Operation: "manual_new_version", Reason: "manual_new_version",
			EquivalenceDecision: "version_specific",
		}); err != nil {
			t.Fatal(err)
		}
		var until time.Time
		if err := tx.QueryRow(ctx, `SELECT valid_until_at FROM segment_versions WHERE segment_id=$1 AND version_number=1`, segmentID).Scan(&until); err != nil || !until.Equal(now) {
			t.Fatalf("v1 end = %v, want %v: %v", until, now, err)
		}
	})

	if _, err := updateSegmentWithState(t, db, segmentID, userID, false, model.SegmentUpdate{VersionChange: changedSinceDaysAgo(0, false)}); err != nil {
		t.Fatal(err)
	}

	rows, err := db.Pool.Query(ctx, `
		SELECT version_number, valid_from_at, valid_until_at, climb_type, terrain_type
		FROM segment_versions
		WHERE segment_id = $1
		ORDER BY version_number`, segmentID)
	if err != nil {
		t.Fatalf("query versions: %v", err)
	}
	defer rows.Close()

	var v1Until, v2From *time.Time
	var v2Climb, v2Terrain string
	for rows.Next() {
		var version int
		var from, until *time.Time
		var climb, terrain string
		if err := rows.Scan(&version, &from, &until, &climb, &terrain); err != nil {
			t.Fatalf("scan version: %v", err)
		}
		if version == 1 {
			v1Until = until
		}
		if version == 2 {
			v2From = from
			v2Climb = climb
			v2Terrain = terrain
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("versions rows: %v", err)
	}
	if v1Until == nil || v2From == nil || !v1Until.Equal(*v2From) {
		t.Fatalf("v1 until = %v, v2 from = %v, want same non-nil boundary", v1Until, v2From)
	}
	if v2Climb != "standard" || v2Terrain != "standard" {
		t.Fatalf("v2 profile = (%q, %q), want (standard, standard)", v2Climb, v2Terrain)
	}
}

func TestCreateNewSegmentVersionUsesActiveVersionBeforeFutureVersion(t *testing.T) {
	db, userID := segmentPRTestDB(t)
	ctx := context.Background()
	segmentID := uuid.NewString()
	insertCandidateSegment(t, db, userID, segmentID, "Future Scheduled Version", "bike", "standard", "")

	futureAt := time.Now().UTC().Add(24 * time.Hour).Truncate(time.Microsecond)
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO segment_versions (
			id, segment_id, version_number, track, start_point, end_point, valid_from, created_by,
			valid_from_at, validity_basis, matching_contract_key, matching_contract_version, published_at
		)
		SELECT gen_random_uuid(), $1, 2,
		       ST_GeomFromText('LINESTRING(9 49, 9.01 49.01)', 4326),
		       ST_StartPoint(ST_GeomFromText('LINESTRING(9 49, 9.01 49.01)', 4326)),
		       ST_EndPoint(ST_GeomFromText('LINESTRING(9 49, 9.01 49.01)', 4326)),
		       CURRENT_DATE, $2, $3, 'editor_asserted', 'course_gps_v1', 1, NOW()`,
		segmentID, userID, futureAt); err != nil {
		t.Fatalf("insert future version: %v", err)
	}

	// A segment with a future version is read-only for dated follow-up versions.
	if _, err := updateSegmentWithState(t, db, segmentID, userID, false, model.SegmentUpdate{VersionChange: changedSinceDaysAgo(0, false)}); !errors.Is(err, ErrSegmentVersionsReadOnly) {
		t.Fatalf("UpdateSegment(changed_since) with future version = %v, want ErrSegmentVersionsReadOnly", err)
	}

	// Internal follow-up writer (used by route publication) still closes the
	// currently active version up to the future boundary.
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := authorizeSegmentOwnerTx(ctx, tx, segmentID, userID, false); err != nil {
		t.Fatal(err)
	}
	now, err := currentDBTimeTx(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	before, err := LoadSegmentVersionSnapshotTx(ctx, tx, segmentID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.createSegmentFollowUpVersionTx(ctx, tx, segmentFollowUpVersionInput{
		SegmentID:           segmentID,
		ActorUserID:         userID,
		Operation:           "route_publication",
		Reason:              "route_publication",
		Now:                 now,
		ValidFromAt:         now,
		Before:              before,
		EquivalenceDecision: "version_specific",
	}); err != nil {
		t.Fatalf("createSegmentFollowUpVersionTx: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	var versionNumber int
	var validUntil time.Time
	var track string
	if err := db.Pool.QueryRow(ctx, `
		SELECT version_number, valid_until_at, ST_AsText(track)
		FROM segment_versions
		WHERE segment_id = $1
		ORDER BY version_number DESC
		LIMIT 1`, segmentID).Scan(&versionNumber, &validUntil, &track); err != nil {
		t.Fatalf("query new version: %v", err)
	}
	if versionNumber != 3 {
		t.Fatalf("new version_number = %d, want 3", versionNumber)
	}
	if !validUntil.Equal(futureAt) {
		t.Fatalf("new valid_until_at = %v, want future boundary %v", validUntil, futureAt)
	}
	if track != "LINESTRING(8 49,8.01 49.01)" {
		t.Fatalf("new track = %q, want copy of currently active v1 track", track)
	}
}

func TestListActivityIDsForSegmentBackfillUsesActivityTimeVersion(t *testing.T) {
	db, userID := segmentPRTestDB(t)
	ctx := context.Background()
	segmentID := uuid.NewString()
	insertCandidateSegment(t, db, userID, segmentID, "Historical Backfill Version", "bike", "standard", "")

	historicalAt := time.Date(2024, 1, 2, 8, 0, 0, 0, time.UTC)
	futureAt := historicalAt.Add(24 * time.Hour)
	var v1ID string
	if err := db.Pool.QueryRow(ctx, `
		SELECT id FROM segment_versions
		WHERE segment_id = $1 AND version_number = 1`, segmentID).Scan(&v1ID); err != nil {
		t.Fatalf("lookup v1: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `
		UPDATE segment_versions
		SET valid_from_at = NULL,
		    valid_until_at = $2,
		    validity_basis = 'unknown_start'
		WHERE id = $1`, v1ID, futureAt); err != nil {
		t.Fatalf("bound v1: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO segment_versions (
			id, segment_id, version_number, track, start_point, end_point, valid_from, created_by,
			valid_from_at, validity_basis, matching_contract_key, matching_contract_version, published_at
		)
		SELECT gen_random_uuid(), $1, 2,
		       ST_GeomFromText('LINESTRING(9 49, 9.01 49.01)', 4326),
		       ST_StartPoint(ST_GeomFromText('LINESTRING(9 49, 9.01 49.01)', 4326)),
		       ST_EndPoint(ST_GeomFromText('LINESTRING(9 49, 9.01 49.01)', 4326)),
		       CURRENT_DATE, $2, $3, 'editor_asserted', 'course_gps_v1', 1, $3`,
		segmentID, userID, futureAt); err != nil {
		t.Fatalf("insert v2: %v", err)
	}

	activityID := uuid.NewString()
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO activities (id, user_id, sport_type, started_at)
		VALUES ($1, $2, 'cycling', $3)`, activityID, userID, historicalAt); err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM activities WHERE id = $1`, activityID)
	})
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO activity_tracks (activity_id, track_full, track_simplified, bbox, point_count)
		VALUES (
			$1,
			ST_GeomFromText('LINESTRING(8 49,8.01 49.01)', 4326),
			ST_GeomFromText('LINESTRING(8 49,8.01 49.01)', 4326),
			ST_Envelope(ST_GeomFromText('LINESTRING(8 49,8.01 49.01)', 4326)),
			2
		)`, activityID); err != nil {
		t.Fatalf("insert activity track: %v", err)
	}

	ids, err := db.ListActivityIDsForSegmentBackfill(ctx, userID, segmentID)
	if err != nil {
		t.Fatalf("ListActivityIDsForSegmentBackfill: %v", err)
	}
	if len(ids) != 1 || ids[0] != activityID {
		t.Fatalf("backfill ids = %v, want historical activity %s", ids, activityID)
	}
}

func TestUpdateSegmentPreservesPredicateStatesAcrossVersions(t *testing.T) {
	db, owner := segmentPRTestDB(t)
	segment := createCompletedFilterSegment(t, db, owner, "predicate updates")
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), "DELETE FROM segments WHERE id = $1", segment.ID)
	})
	update := func(change model.SegmentUpdate) *model.UpdatedSegment {
		t.Helper()
		got, err := updateSegmentWithState(t, db, segment.ID, owner, false, change)
		if err != nil || got == nil {
			t.Fatalf("update %+v: segment=%v err=%v", change, got, err)
		}
		return got
	}
	got := update(model.SegmentUpdate{VersionChange: changedSinceDaysAgo(3, true), AllowedPredicates: []byte("[]")})
	if got.AllowedPredicates == nil || len(got.AllowedPredicates) != 0 {
		t.Fatalf("empty predicates = %#v", got.AllowedPredicates)
	}
	got = update(model.SegmentUpdate{Name: new("renamed"), Description: new("description")})
	if got.Name != "renamed" || got.Description == nil || *got.Description != "description" ||
		got.AllowedPredicates == nil || len(got.AllowedPredicates) != 0 {
		t.Fatalf("metadata update lost values: %+v", got)
	}
	got = update(model.SegmentUpdate{VersionChange: changedSinceDaysAgo(2, true), AllowedPredicates: []byte("null")})
	if got.AllowedPredicates != nil {
		t.Fatalf("cleared predicates = %#v", got.AllowedPredicates)
	}
	got = update(model.SegmentUpdate{VersionChange: changedSinceDaysAgo(1, true), SegmentType: new("wintersport"), Bidirectional: new(false)})
	if got.SegmentType != "wintersport" || got.Bidirectional || len(got.AllowedPredicates) == 0 {
		t.Fatalf("specialized type defaults: %+v", got)
	}
}
