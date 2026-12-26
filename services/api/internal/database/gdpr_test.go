package database

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestDeleteUserDataPreservesReversedVersionsOfOtherOwners(t *testing.T) {
	for _, tc := range []struct {
		name       string
		withEffort bool
	}{
		{"without efforts", false},
		{"with another rider", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			db, owner := segmentPRTestDB(t)
			admin := insertTestUser(t, db)
			rider := insertTestUser(t, db)
			segment, first := insertVersioningTestSegment(t, db, owner, "Reversed course")
			version := reverseVersionForTest(t, db, segment, owner, admin)
			// Earlier reversals recorded the acting admin as version creator.
			var start time.Time
			if err := db.Pool.QueryRow(ctx, `
				UPDATE segment_versions SET created_by = $1 WHERE id = $2
				RETURNING valid_from_at`, admin, version).Scan(&start); err != nil {
				t.Fatal(err)
			}
			var effort string
			if tc.withEffort {
				activity := insertVersioningTestActivity(t, db, rider, start)
				effort = insertSegmentRecalculationEffort(t, db, segment, version, activity, rider, start, "reversed", 90)
			}
			if _, err := db.Pool.Exec(ctx, `UPDATE users SET deleted_at = NOW() - INTERVAL '31 days' WHERE id = $1`, admin); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				_, _ = db.Pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE user_id = $1`, admin)
			})
			if err := db.DeleteUserData(ctx, admin, nil); err != nil {
				t.Fatal(err)
			}
			var intact bool
			if err := db.Pool.QueryRow(ctx, `
				SELECT prev.valid_until_at = curr.valid_from_at AND curr.reversed
				       AND curr.created_by = $3 AND curr.valid_until_at IS NULL
				       AND NOT EXISTS (SELECT 1 FROM users WHERE id = $4)
				FROM segment_versions prev
				JOIN segment_versions curr ON curr.segment_id = prev.segment_id
				WHERE prev.id = $1 AND curr.id = $2`, first, version, owner, admin).Scan(&intact); err != nil || !intact {
				t.Fatalf("timeline after purge intact=%t, err=%v", intact, err)
			}
			if tc.withEffort {
				var id string
				if err := db.Pool.QueryRow(ctx, `
					SELECT id FROM segment_efforts
					WHERE segment_version_id = $1 AND user_id = $2 AND superseded_at IS NULL`, version, rider).Scan(&id); err != nil || id != effort {
					t.Fatalf("effort after purge=%q, want %q, err=%v", id, effort, err)
				}
			}
		})
	}
}

func TestDeleteUserDataRemovesRoutePublicationEventsForPurgedSubjects(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	db := &DB{Pool: pool}

	userID := uuid.NewString()
	routeID := uuid.NewString()
	segmentID := uuid.NewString()
	versionID := uuid.NewString()
	snapshotID := uuid.NewString()
	publicationID := uuid.NewString()
	actorOnlyEventID := uuid.NewString()

	if _, err := pool.Exec(ctx, `
		INSERT INTO users (id, username, email, email_verified, registration_source, deleted_at)
		VALUES ($1, $2, $3, true, 'test', NOW() - INTERVAL '31 days')
	`, userID, "gdpr_route_"+userID[:8], "gdpr_route_"+userID[:8]+"@example.com"); err != nil {
		t.Fatalf("insert user: %v", err)
	}

	if _, err := pool.Exec(ctx, `
		INSERT INTO planned_routes (
			id, user_id, name, sport_type, profile, geometry, waypoints, segments, route_schema_version
		)
		VALUES (
			$1, $2, 'Route publication purge fixture', 'hiking', 'outdoor',
			ST_GeomFromText('LINESTRING(8 49, 8.01 49.01)', 4326),
			'[]'::jsonb, '[]'::jsonb, 1
		)
	`, routeID, userID); err != nil {
		t.Fatalf("insert route: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO segments (id, created_by, name, sport_group, segment_type, visibility, elevation_kind)
		VALUES ($1, $2, 'GDPR route course', 'bike', 'standard', 'private', 'flat')
	`, segmentID, userID); err != nil {
		t.Fatalf("insert segment: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO segment_versions (
			id, segment_id, version_number, track, valid_from, created_by,
			valid_from_at, validity_basis
		)
		VALUES (
			$1, $2, 1, ST_GeomFromText('LINESTRING(8 49, 8.01 49.01)', 4326),
			CURRENT_DATE, $3, NULL, 'unknown_start'
		)
	`, versionID, segmentID, userID); err != nil {
		t.Fatalf("insert segment version: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO planned_route_snapshots (
			id, route_id, user_id, source_route_version, route_name, route_description,
			sport_type, sub_type, profile, route_schema_version, geometry,
			waypoints, segments, geometry_hash, snapshot_hash
		)
		VALUES (
			$1, $2, $3, 1, 'Snapshot fixture', 'Fixture',
			'cycling', 'mountain', 'default', 1,
			ST_GeomFromText('LINESTRING(8 49, 8.01 49.01)', 4326),
			'[]'::jsonb, '[]'::jsonb, 'geometry-hash', 'snapshot-hash'
		)
	`, snapshotID, routeID, userID); err != nil {
		t.Fatalf("insert route snapshot: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO route_course_publications (
			id, route_id, route_snapshot_id, course_segment_id, course_segment_version_id,
			publish_policy, equivalence_decision, visibility_snapshot,
			actor_user_id, operation_id, operation_input_hash, observed_route_version
		)
		VALUES (
			$1, $2, $3, $4, $5,
			'new_course', 'new_group', 'public',
			$6, 'gdpr-publication', 'hash', 1
		)
	`, publicationID, routeID, snapshotID, segmentID, versionID, userID); err != nil {
		t.Fatalf("insert route publication: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO route_publication_events (
			id, actor_user_id, operation, operation_id, operation_input_hash,
			subject_kind, subject_id, after_snapshot_hash
		)
		VALUES
			(gen_random_uuid(), $1, 'snapshot', 'gdpr-route-event', 'hash', 'planned_route', $2, 'after-route'),
			(gen_random_uuid(), $1, 'snapshot', 'gdpr-snapshot-event', 'hash', 'planned_route_snapshot', $3, 'after-snapshot'),
			(gen_random_uuid(), $1, 'publish_course', 'gdpr-publication-event', 'hash', 'route_course_publication', $4, 'after-publication'),
			($5, $1, 'relate_route', 'gdpr-actor-only-event', 'hash', 'route_relationship', gen_random_uuid(), 'after-actor')
	`, userID, routeID, snapshotID, publicationID, actorOnlyEventID); err != nil {
		t.Fatalf("insert route publication events: %v", err)
	}

	if err := db.DeleteUserData(ctx, userID, nil); err != nil {
		t.Fatalf("DeleteUserData: %v", err)
	}

	var subjectEventCount int
	if err := pool.QueryRow(ctx, `
		SELECT COUNT(*)
		FROM route_publication_events
		WHERE subject_id = ANY($1::uuid[])
	`, []string{routeID, snapshotID, publicationID}).Scan(&subjectEventCount); err != nil {
		t.Fatalf("count subject events: %v", err)
	}
	if subjectEventCount != 0 {
		t.Fatalf("subject-bound route publication events remaining = %d, want 0", subjectEventCount)
	}

	var actorUserID *string
	if err := pool.QueryRow(ctx, `
		SELECT actor_user_id::text FROM route_publication_events WHERE id = $1
	`, actorOnlyEventID).Scan(&actorUserID); err != nil {
		t.Fatalf("query actor-only event: %v", err)
	}
	if actorUserID != nil {
		t.Fatalf("actor-only event actor_user_id = %q, want NULL", *actorUserID)
	}
}

func gdprPurgeJobStatus(t *testing.T, ctx context.Context, db *DB, userID string) (string, string) {
	t.Helper()
	var status, errText string
	if err := db.Pool.QueryRow(ctx, `
		SELECT status, COALESCE(error, '') FROM background_jobs
		WHERE job_type = 'gdpr_purge' AND user_id = $1
		ORDER BY started_at DESC LIMIT 1`, userID).Scan(&status, &errText); err != nil {
		t.Fatalf("read purge job: %v", err)
	}
	return status, errText
}

// TestDeleteUserDataRecordsSkippedJobStatus verifies that a purge of a user
// who is no longer marked for deletion leaves its job row completed: the
// status write must not be part of the rolled-back purge transaction.
func TestDeleteUserDataRecordsSkippedJobStatus(t *testing.T) {
	ctx := context.Background()
	db := &DB{Pool: testdb.Open(t)}
	userID := uuid.NewString()
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO users (id, username, email, email_verified, registration_source)
		VALUES ($1, $2, $3, true, 'test')`,
		userID, "gdpr_skip_"+userID[:8], "gdpr_skip_"+userID[:8]+"@example.com"); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE user_id = $1`, userID)
	})

	storageCalled := false
	if err := db.DeleteUserData(ctx, userID, func(context.Context, string) error {
		storageCalled = true
		return nil
	}); !errors.Is(err, ErrPurgeSkipped) {
		t.Fatalf("DeleteUserData = %v, want ErrPurgeSkipped", err)
	}
	if storageCalled {
		t.Fatal("ineligible purge reached external storage cleanup")
	}
	if status, errText := gdprPurgeJobStatus(t, ctx, db, userID); status != "completed" {
		t.Fatalf("purge job status = %q (%q), want completed", status, errText)
	}
}

// TestDeleteUserDataRecordsPhase2FailureJobStatus verifies that a failure
// inside the purge transaction marks the job row failed instead of leaving
// it running. The storage cleanup removes the user row, so the transaction's
// user lookup fails.
func TestDeleteUserDataRecordsPhase2FailureJobStatus(t *testing.T) {
	ctx := context.Background()
	db := &DB{Pool: testdb.Open(t)}
	userID := uuid.NewString()
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO users (id, username, email, email_verified, registration_source, deleted_at)
		VALUES ($1, $2, $3, true, 'test', NOW() - INTERVAL '31 days')`,
		userID, "gdpr_fail_"+userID[:8], "gdpr_fail_"+userID[:8]+"@example.com"); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE user_id = $1`, userID)
	})
	removeUser := func(ctx context.Context, id string) error {
		_, err := db.Pool.Exec(ctx, `DELETE FROM users WHERE id = $1`, id)
		return err
	}

	if err := db.DeleteUserData(ctx, userID, removeUser); err == nil {
		t.Fatal("DeleteUserData succeeded although the user row vanished")
	}
	if status, errText := gdprPurgeJobStatus(t, ctx, db, userID); status != "failed" {
		t.Fatalf("purge job status = %q (%q), want failed", status, errText)
	}
}

// If the activities or segments of the account cannot be read, the purge stops
// before it removes files or the user, and a later one can finish it.
func TestDeleteUserDataStopsWhenItsTargetsAreUnreadable(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	for _, query := range []string{"FROM activities WHERE user_id = $1", "FROM segments WHERE created_by = $1"} {
		userID := uuid.NewString()
		if _, err := db.Pool.Exec(t.Context(), `
			INSERT INTO users (id, username, email, email_verified, registration_source, deleted_at)
			VALUES ($1::uuid, 'gdpr_unread_' || $1::text, $1::text || '@example.com', true, 'test', NOW() - INTERVAL '31 days')`, userID); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_, _ = db.Pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
			_, _ = db.Pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE user_id = $1`, userID)
		})
		filesRemoved := false
		removeFiles := func(context.Context, string) error { filesRemoved = true; return nil }

		failing := &DB{Pool: testdb.OpenFailing(t, query)}
		if err := failing.DeleteUserData(t.Context(), userID, removeFiles); err == nil || filesRemoved {
			t.Fatalf("%s: error %v, files removed = %v; want an error before", query, err, filesRemoved)
		}
		if status, errText := gdprPurgeJobStatus(t, t.Context(), db, userID); status != "failed" {
			t.Errorf("%s: purge job status = %q (%q), want failed", query, status, errText)
		}
		if err := db.DeleteUserData(t.Context(), userID, removeFiles); err != nil || !filesRemoved {
			t.Errorf("%s: later purge: error %v, files removed = %v", query, err, filesRemoved)
		}
	}
}

// TestDeleteUserDataRemovesJobsThatCanNeverRun verifies that a completed purge
// deletes the user's queued and running jobs, including a crashed earlier
// purge attempt left in a non-terminal state, and keeps the purge's own
// tracking row plus finished gdpr_purge history.
func TestDeleteUserDataRemovesJobsThatCanNeverRun(t *testing.T) {
	ctx := context.Background()
	db := &DB{Pool: testdb.Open(t)}
	userID := uuid.NewString()
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO users (id, username, email, email_verified, registration_source, deleted_at)
		VALUES ($1, $2, $3, true, 'test', NOW() - INTERVAL '31 days')`,
		userID, "gdpr_jobs_"+userID[:8], "gdpr_jobs_"+userID[:8]+"@example.com"); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE user_id = $1`, userID)
	})

	insertJob := func(jobType, status string) string {
		t.Helper()
		var id string
		if err := db.Pool.QueryRow(ctx, `
			INSERT INTO background_jobs (id, user_id, job_type, status, finished_at)
			VALUES (gen_random_uuid(), $1, $2, $3,
			        CASE WHEN $3 IN ('completed', 'failed') THEN NOW() END)
			RETURNING id::text`, userID, jobType, status).Scan(&id); err != nil {
			t.Fatalf("insert %s job (%s): %v", jobType, status, err)
		}
		return id
	}
	removed := map[string]string{
		"queued export":        insertJob("gdpr_export", "queued"),
		"running backfill":     insertJob("geocoding_backfill", "running"),
		"pending recompute":    insertJob("lift_recompute", "pending"),
		"completed other job":  insertJob("tile_build", "completed"),
		"queued purge attempt": insertJob("gdpr_purge", "queued"),
	}
	keptHistory := insertJob("gdpr_purge", "failed")

	if err := db.DeleteUserData(ctx, userID, nil); err != nil {
		t.Fatalf("DeleteUserData: %v", err)
	}

	for name, id := range removed {
		var exists bool
		if err := db.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM background_jobs WHERE id = $1)`, id).Scan(&exists); err != nil {
			t.Fatalf("check %s: %v", name, err)
		}
		if exists {
			t.Errorf("%s survived the purge", name)
		}
	}

	rows, err := db.Pool.Query(ctx, `
		SELECT id::text, job_type, status FROM background_jobs WHERE user_id = $1`, userID)
	if err != nil {
		t.Fatalf("list remaining jobs: %v", err)
	}
	defer rows.Close()
	var completedPurges int
	var historyKept bool
	for rows.Next() {
		var id, jobType, status string
		if err := rows.Scan(&id, &jobType, &status); err != nil {
			t.Fatalf("scan job: %v", err)
		}
		if jobType != "gdpr_purge" {
			t.Errorf("job %s of type %s (%s) survived the purge", id, jobType, status)
			continue
		}
		switch {
		case id == keptHistory:
			historyKept = true
		case status == "completed":
			completedPurges++
		default:
			t.Errorf("unexpected gdpr_purge row %s with status %s", id, status)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate jobs: %v", err)
	}
	if completedPurges != 1 {
		t.Errorf("completed purge tracking rows = %d, want 1", completedPurges)
	}
	if !historyKept {
		t.Error("finished gdpr_purge history row was deleted")
	}
}
