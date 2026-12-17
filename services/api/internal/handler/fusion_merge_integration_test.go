package handler

// Integration coverage is organized by responsibility in
// fusion_merge_integration_*_test.go. The suite helpers and legacy skipped
// smoke test remain here. Database-backed cases require TEST_DATABASE_URL.

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// ─── helpers ──────────────────────────────────────────────────────────────────

// insertStreams inserts the given stream rows for activityID.
func insertStreams(t *testing.T, db *database.DB, activityID string, streams []model.StreamPoint) {
	t.Helper()
	if err := db.InsertStreams(context.Background(), activityID, streams); err != nil {
		t.Fatalf("insertStreams(%s): %v", activityID, err)
	}
}

// ptr* helpers — redeclaring locally so this file compiles independently of
// streams_copyfrom_test.go which lives in the database package, not handler.

// ─── Test 8: Production-data smoke test ───────────────────────────────────────

// TestFusionMerge_ProductionDataSmoke is the psql-equivalent smoke test
// that was used to verify the TEMP-TABLE refactor manually.  It requires
// the production-like UUIDs to be present in the test DB; if they are not,
// it skips gracefully.
//
// Expected results when the UUIDs are present:
//   - GPS stream rows in merged = 24722 (from Garmin source)
//   - Total stream rows in merged = 29000+ (Wahoo contributes power/cadence)
func TestFusionMerge_ProductionDataSmoke(t *testing.T) {
	t.Skip("requires production-like data: " +
		"e0e0e0e0-0004-4000-9000-000000000004 (Garmin 24722 GPS) + " +
		"e0e0e0e0-0005-4000-8000-000000000005 (Wahoo 28783 rows). " +
		"Remove t.Skip when the test DB is loaded with these activities.")

	pool := fusionTestPool(t)
	ctx := context.Background()

	garminID := "e0e0e0e0-0004-4000-9000-000000000004"
	wahooID := "e0e0e0e0-0005-4000-8000-000000000005"

	// Verify both activities exist.
	for _, id := range []string{garminID, wahooID} {
		var exists bool
		if err := pool.QueryRow(ctx,
			`SELECT EXISTS(SELECT 1 FROM activities WHERE id = $1)`, id,
		).Scan(&exists); err != nil || !exists {
			t.Skipf("production activity %s not found in test DB — skipping smoke test", id)
		}
	}

	db := &database.DB{Pool: pool}

	garminAct, err := db.GetActivity(ctx, garminID)
	if err != nil || garminAct == nil {
		t.Fatalf("GetActivity garmin: %v", err)
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // Intentional rollback — smoke test only, no persistence

	merged, err := createMergedActivity(ctx, tx, garminAct)
	if err != nil {
		t.Fatalf("createMergedActivity: %v", err)
	}

	tempName, err := createTempMergedStreams(ctx, tx)
	if err != nil {
		t.Fatalf("createTempMergedStreams: %v", err)
	}

	if err := copyTargetStreamsInto(ctx, tx, tempName, merged.ID, garminID); err != nil {
		t.Fatalf("copyTargetStreamsInto: %v", err)
	}

	if err := fusionMergeStreamColumn(ctx, tx, tempName, wahooID, "power_w"); err != nil {
		t.Fatalf("fusionMergeStreamColumn power_w: %v", err)
	}

	if err := finalizeStreamsMerge(ctx, tx, tempName, merged.ID); err != nil {
		t.Fatalf("finalizeStreamsMerge: %v", err)
	}

	var gpsRows, totalRows int
	if err := tx.QueryRow(ctx,
		`SELECT COUNT(*) FROM activity_streams WHERE activity_id = $1 AND lat IS NOT NULL`,
		merged.ID,
	).Scan(&gpsRows); err != nil {
		t.Fatalf("count GPS rows: %v", err)
	}
	if err := tx.QueryRow(ctx,
		`SELECT COUNT(*) FROM activity_streams WHERE activity_id = $1`,
		merged.ID,
	).Scan(&totalRows); err != nil {
		t.Fatalf("count total rows: %v", err)
	}

	t.Logf("smoke: GPS rows=%d (want 24722), total rows=%d (want ≥29000)", gpsRows, totalRows)

	const wantGPS = 24722
	if gpsRows != wantGPS {
		t.Errorf("GPS rows: want %d, got %d", wantGPS, gpsRows)
	}
	if totalRows < 29000 {
		t.Errorf("total rows: want ≥29000, got %d", totalRows)
	}
}

// TestFusionMerge_RecomputesSegmentEffortsAfterFusion covers the
// postCommitFusionCleanup call to RecomputeEffortsForActivity.
//
// Two sub-cases:
//  1. Zero-overlap: activity has a bbox but no segment track intersects it.
//     RecomputeEffortsForActivity must return nil (no crash, no error).
//  2. Overlap: a segment_versions track is inserted inside the bbox.
//     RecomputeEffortsForActivity must return nil — the segment matching
//     loop runs without error (even if no effort is produced, because the
//     activity has no GPS stream for geometric matching).
func TestFusionMerge_RecomputesSegmentEffortsAfterFusion(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	h := &Handler{DB: db}
	userID := insertTestUser(t, pool)

	// Insert a minimal activity.
	actID := insertMinimalActivity(t, db, userID)

	// Insert an activity_tracks row with a small bbox in Vienna (approx).
	// bbox is a Polygon(4326) covering roughly 48.20–48.21 N, 16.36–16.37 E.
	_, err := pool.Exec(ctx, `
		INSERT INTO activity_tracks (activity_id, bbox)
		VALUES ($1, ST_MakeEnvelope(16.36, 48.20, 16.37, 48.21, 4326))
	`, actID)
	if err != nil {
		t.Fatalf("insert activity_tracks: %v", err)
	}
	t.Cleanup(func() {
		pool.Exec(context.Background(), "DELETE FROM activity_tracks WHERE activity_id = $1", actID) //nolint:errcheck
	})

	t.Run("zero_overlap", func(t *testing.T) {
		// No segment_versions exist that intersect the bbox.
		// RecomputeEffortsForActivity must complete without error.
		if err := h.RecomputeEffortsForActivity(ctx, actID, userID); err != nil {
			t.Fatalf("RecomputeEffortsForActivity (zero overlap): %v", err)
		}
	})

	t.Run("overlap_no_crash", func(t *testing.T) {
		// Insert a segment + segment_version whose track lies inside the bbox.
		segID := uuid.New().String()
		_, err := pool.Exec(ctx, `
			INSERT INTO segments (id, created_by, name, sport_group, segment_type)
			VALUES ($1, $2, 'test-seg-fusion', 'cycling', 'standard')
		`, segID, userID)
		if err != nil {
			t.Fatalf("insert segment: %v", err)
		}
		t.Cleanup(func() {
			pool.Exec(context.Background(), "DELETE FROM segments WHERE id = $1", segID) //nolint:errcheck
		})

		// segment_version with a short LineString inside the Vienna bbox.
		_, err = pool.Exec(ctx, `
			INSERT INTO segment_versions (segment_id, version_number, track, valid_from)
			VALUES ($1, 1,
				ST_GeomFromText('LINESTRING(16.361 48.201, 16.362 48.202, 16.363 48.203)', 4326),
				'2000-01-01')
		`, segID)
		if err != nil {
			t.Fatalf("insert segment_version: %v", err)
		}

		// RecomputeEffortsForActivity must return nil even though the activity
		// has no GPS stream (MatchActivitySegments will find no GPS points and
		// exit early — no effort inserted, no error).
		if err := h.RecomputeEffortsForActivity(ctx, actID, userID); err != nil {
			t.Fatalf("RecomputeEffortsForActivity (overlap): %v", err)
		}
	})
}

// TestFusionMerge_SoftRejectedLiftCandidatesCopied verifies F28: soft-rejected
// lift candidates from source activities are propagated to the merged activity
// inside the transaction, so that the async re-enrichment pass cannot resurrect
// lifts the user already rejected on any source.
func TestFusionMerge_SoftRejectedLiftCandidatesCopied(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}

	userID := insertTestUser(t, pool)
	actA := insertMinimalActivity(t, db, userID)
	actB := insertMinimalActivity(t, db, userID)

	base := time.Date(2024, 8, 1, 10, 0, 0, 0, time.UTC)

	// Insert one soft-rejected lift candidate on actA and one on actB.
	// The started_at timestamps are intentionally distinct so both must appear
	// in the merged activity.
	_, err := pool.Exec(ctx, `
		INSERT INTO activity_lift_candidates
			(activity_id, started_at, ended_at, duration_s, ascent_m,
			 confidence, rejected_by_user, source)
		VALUES
			($1, $3::timestamptz,                     $3::timestamptz + interval '5 minutes',        300, 120.0, 'high',   true, 'heuristic'),
			($2, $3::timestamptz + interval '1 hour', $3::timestamptz + interval '1 hour 5 minutes', 300, 80.0,  'medium', true, 'heuristic')
	`, actA, actB, base)
	if err != nil {
		t.Fatalf("insert rejected candidates: %v", err)
	}

	// Create merged activity row so FK constraints on activity_lift_candidates hold.
	mergedID := uuid.New().String()
	if _, err := pool.Exec(ctx, `
		INSERT INTO activities (id, user_id, sport_type, started_at, visibility, enrichment_status, has_edits)
		SELECT $1, user_id, sport_type, started_at, visibility, 'pending', true FROM activities WHERE id = $2
	`, mergedID, actA); err != nil {
		t.Fatalf("insert merged activity row: %v", err)
	}
	t.Cleanup(func() {
		pool.Exec(context.Background(), "DELETE FROM activities WHERE id = $1", mergedID) //nolint:errcheck
	})

	// Load activities map (mirrors what loadAndVerifyActivities produces).
	mergedAct, err := db.GetActivity(ctx, mergedID)
	if err != nil || mergedAct == nil {
		t.Fatalf("get mergedAct: %v", err)
	}
	srcA, err := db.GetActivity(ctx, actA)
	if err != nil || srcA == nil {
		t.Fatalf("get actA: %v", err)
	}
	srcB, err := db.GetActivity(ctx, actB)
	if err != nil || srcB == nil {
		t.Fatalf("get actB: %v", err)
	}

	h := &Handler{DB: db}

	// Run applyFusionTxExtras inside a real transaction.
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	p := fusionFinalizeParams{
		merged:           mergedAct,
		allSourceIDs:     []string{actA, actB},
		activities:       map[string]*model.Activity{actA: srcA, actB: srcB},
		userID:           userID,
		metadataSourceID: actA,
		auditData:        []byte(`{}`),
	}

	warnings, _, applyErr := h.applyFusionTxExtras(ctx, tx, p)
	if applyErr != nil {
		t.Fatalf("applyFusionTxExtras returned fatal error: %v", applyErr)
	}
	// Non-fatal warning about lift candidates is possible on DB error, but should
	// not be present when the copy succeeds.
	for _, w := range warnings {
		if strings.Contains(strings.ToLower(w), "lift") || strings.Contains(strings.ToLower(w), "reject") {
			t.Errorf("unexpected lift/reject warning (indicates copy failed): %q", w)
		}
	}

	// Verify: merged activity has exactly 2 rejected rows, one per source timestamp.
	var count int
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*) FROM activity_lift_candidates
		WHERE activity_id = $1 AND rejected_by_user = true
	`, mergedID).Scan(&count); err != nil {
		t.Fatalf("count rejected candidates on merged: %v", err)
	}
	if count != 2 {
		t.Errorf("merged activity: want 2 soft-rejected lift candidates, got %d", count)
	}

	// Verify that segment_effort_id is NULL on all copied rows (source effort IDs
	// must not bleed into the merged activity's candidate rows).
	var nonNullEfforts int
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*) FROM activity_lift_candidates
		WHERE activity_id = $1 AND rejected_by_user = true AND segment_effort_id IS NOT NULL
	`, mergedID).Scan(&nonNullEfforts); err != nil {
		t.Fatalf("count non-null segment_effort_id on merged: %v", err)
	}
	if nonNullEfforts != 0 {
		t.Errorf("merged rejected candidates should have segment_effort_id=NULL, found %d with non-NULL", nonNullEfforts)
	}

	// Verify: confirmed=false on all copied rows (reject propagates, confirm does not).
	var confirmedCount int
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*) FROM activity_lift_candidates
		WHERE activity_id = $1 AND rejected_by_user = true AND confirmed = true
	`, mergedID).Scan(&confirmedCount); err != nil {
		t.Fatalf("count confirmed+rejected on merged: %v", err)
	}
	if confirmedCount != 0 {
		t.Errorf("copied rejected candidates must not have confirmed=true, found %d", confirmedCount)
	}
}

// TestFusionMerge_SoftRejectedLiftCandidatesSameStartLogsWarning verifies the
// same-started_at silent-drop path (F28 Option D): when two source activities
// each have a soft-rejected candidate at the same started_at, ON CONFLICT DO
// NOTHING silently drops one row. The operation must still succeed (no fatal
// error, no user-visible warning string), but only one row lands in the merged
// activity — the other is lost. The slog.Warn path is exercised by verifying
// that inserted < sourceCount would be detected.
//
// The structural test here confirms: (a) no fatal error, (b) exactly one row
// in the merged activity (the second was dropped by the constraint), (c) no
// lift/reject entry in the warnings slice (the conflict drop is a slog.Warn
// only, not surfaced to the user as a warning response).
func TestFusionMerge_SoftRejectedLiftCandidatesSameStartLogsWarning(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}

	userID := insertTestUser(t, pool)
	actA := insertMinimalActivity(t, db, userID)
	actB := insertMinimalActivity(t, db, userID)

	base := time.Date(2024, 9, 1, 8, 0, 0, 0, time.UTC)

	// Both source activities have a rejected candidate at the SAME started_at
	// but different ended_at — the UNIQUE(activity_id, started_at) constraint on
	// the merged activity will silently drop the second row via ON CONFLICT DO NOTHING.
	_, err := pool.Exec(ctx, `
		INSERT INTO activity_lift_candidates
			(activity_id, started_at, ended_at, duration_s, ascent_m,
			 confidence, rejected_by_user, source)
		VALUES
			($1, $3::timestamptz, $3::timestamptz + interval '5 minutes',  300, 100.0, 'high',   true, 'heuristic'),
			($2, $3::timestamptz, $3::timestamptz + interval '10 minutes', 600, 150.0, 'medium', true, 'heuristic')
	`, actA, actB, base)
	if err != nil {
		t.Fatalf("insert same-start rejected candidates: %v", err)
	}

	mergedID := uuid.New().String()
	if _, err := pool.Exec(ctx, `
		INSERT INTO activities (id, user_id, sport_type, started_at, visibility, enrichment_status, has_edits)
		SELECT $1, user_id, sport_type, started_at, visibility, 'pending', true FROM activities WHERE id = $2
	`, mergedID, actA); err != nil {
		t.Fatalf("insert merged activity row: %v", err)
	}
	t.Cleanup(func() {
		pool.Exec(context.Background(), "DELETE FROM activities WHERE id = $1", mergedID) //nolint:errcheck
	})

	mergedAct, err := db.GetActivity(ctx, mergedID)
	if err != nil || mergedAct == nil {
		t.Fatalf("get mergedAct: %v", err)
	}
	srcA, err := db.GetActivity(ctx, actA)
	if err != nil || srcA == nil {
		t.Fatalf("get actA: %v", err)
	}
	srcB, err := db.GetActivity(ctx, actB)
	if err != nil || srcB == nil {
		t.Fatalf("get actB: %v", err)
	}

	h := &Handler{DB: db}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	p := fusionFinalizeParams{
		merged:           mergedAct,
		allSourceIDs:     []string{actA, actB},
		activities:       map[string]*model.Activity{actA: srcA, actB: srcB},
		userID:           userID,
		metadataSourceID: actA,
		auditData:        []byte(`{}`),
	}

	warnings, _, applyErr := h.applyFusionTxExtras(ctx, tx, p)
	if applyErr != nil {
		t.Fatalf("applyFusionTxExtras returned fatal error: %v", applyErr)
	}

	// The conflict-drop path logs via slog.Warn only — it must NOT emit a
	// user-visible warning string (we don't want the merge result page to show
	// an error for a known-harmless structural constraint).
	for _, w := range warnings {
		if strings.Contains(strings.ToLower(w), "lift") || strings.Contains(strings.ToLower(w), "reject") {
			t.Errorf("unexpected lift/reject warning for same-start conflict drop: %q", w)
		}
	}

	// Exactly one row must survive — the second was dropped by ON CONFLICT DO NOTHING.
	var count int
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*) FROM activity_lift_candidates
		WHERE activity_id = $1 AND rejected_by_user = true
	`, mergedID).Scan(&count); err != nil {
		t.Fatalf("count rejected candidates on merged: %v", err)
	}
	if count != 1 {
		t.Errorf("same-start conflict: want 1 surviving row in merged, got %d", count)
	}
}

// TestFusionMerge_SoftRejectedLiftCandidateCopyFailureIsNonFatal verifies the
// SAVEPOINT semantics of step 7d (N10 fix): when the INSERT into
// activity_lift_candidates fails (injected via mockTx), the outer transaction
// must remain valid and the mandatory audit-log INSERT (step 7e) must still
// succeed. The merge must return a user-visible warning but no fatal error.
func TestFusionMerge_SoftRejectedLiftCandidateCopyFailureIsNonFatal(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}

	userID := insertTestUser(t, pool)
	actA := insertMinimalActivity(t, db, userID)
	actB := insertMinimalActivity(t, db, userID)

	base := time.Date(2024, 9, 2, 9, 0, 0, 0, time.UTC)

	_, err := pool.Exec(ctx, `
		INSERT INTO activity_lift_candidates
			(activity_id, started_at, ended_at, duration_s, ascent_m,
			 confidence, rejected_by_user, source)
		VALUES ($1, $2::timestamptz, $2::timestamptz + interval '5 minutes', 300, 90.0, 'high', true, 'heuristic')
	`, actA, base)
	if err != nil {
		t.Fatalf("insert rejected candidate: %v", err)
	}

	mergedID := uuid.New().String()
	if _, err := pool.Exec(ctx, `
		INSERT INTO activities (id, user_id, sport_type, started_at, visibility, enrichment_status, has_edits)
		SELECT $1, user_id, sport_type, started_at, visibility, 'pending', true FROM activities WHERE id = $2
	`, mergedID, actA); err != nil {
		t.Fatalf("insert merged activity row: %v", err)
	}
	t.Cleanup(func() {
		pool.Exec(context.Background(), "DELETE FROM activities WHERE id = $1", mergedID) //nolint:errcheck
	})

	mergedAct, err := db.GetActivity(ctx, mergedID)
	if err != nil || mergedAct == nil {
		t.Fatalf("get mergedAct: %v", err)
	}
	srcA, err := db.GetActivity(ctx, actA)
	if err != nil || srcA == nil {
		t.Fatalf("get actA: %v", err)
	}
	srcB, err := db.GetActivity(ctx, actB)
	if err != nil || srcB == nil {
		t.Fatalf("get actB: %v", err)
	}

	h := &Handler{DB: db}

	realTx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer realTx.Rollback(ctx) //nolint:errcheck

	injectedErr := fmt.Errorf("simulated lift_candidates INSERT failure")

	// Inject a failure only on the INSERT INTO activity_lift_candidates statement.
	// The SAVEPOINT and ROLLBACK TO SAVEPOINT statements must pass through unchanged
	// so the outer Tx recovers cleanly.
	mt := &mockTx{
		Tx:          realTx,
		shouldFail:  sqlContains("insert into activity_lift_candidates"),
		injectedErr: injectedErr,
	}

	p := fusionFinalizeParams{
		merged:           mergedAct,
		allSourceIDs:     []string{actA, actB},
		activities:       map[string]*model.Activity{actA: srcA, actB: srcB},
		userID:           userID,
		metadataSourceID: actA,
		auditData:        []byte(`{}`),
	}

	warnings, _, applyErr := h.applyFusionTxExtras(ctx, mt, p)
	// Must be non-fatal — the merge must complete despite the copy failure.
	if applyErr != nil {
		t.Fatalf("applyFusionTxExtras returned fatal error after injected lift copy failure: %v", applyErr)
	}

	// A user-visible warning must be present to indicate the copy failed.
	found := false
	for _, w := range warnings {
		if strings.Contains(strings.ToLower(w), "lift") || strings.Contains(strings.ToLower(w), "reject") {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected a lift/reject warning after copy failure, got: %v", warnings)
	}

	// The SAVEPOINT isolated the failure — the audit-log INSERT (step 7e, which
	// runs after the lift copy) must have succeeded, proving the outer Tx is alive.
	var auditCount int
	if err := realTx.QueryRow(ctx, `
		SELECT COUNT(*) FROM activity_edits
		WHERE activity_id = $1 AND edit_type = 'fusion_merge'
	`, mergedID).Scan(&auditCount); err != nil {
		t.Fatalf("count audit records for merged activity: %v", err)
	}
	if auditCount != 1 {
		t.Errorf("audit log must be present after non-fatal lift copy failure; want 1, got %d", auditCount)
	}
}
