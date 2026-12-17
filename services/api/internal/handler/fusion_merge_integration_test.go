package handler

// Integration coverage is organized by responsibility in
// fusion_merge_integration_*_test.go. The suite helpers and legacy skipped
// smoke test remain here. Database-backed cases require TEST_DATABASE_URL.

import (
	"context"
	"testing"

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
