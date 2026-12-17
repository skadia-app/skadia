package handler

// Integration coverage is organized by responsibility in
// fusion_merge_integration_*_test.go. The suite helpers and legacy skipped
// smoke test remain here. Database-backed cases require TEST_DATABASE_URL.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/dbutil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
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

// ─── Test 6: RevertFusion deletes streams ─────────────────────────────────────

// TestFusionMerge_RevertFusion_DeletesStreams verifies that after RevertFusion the
// merged activity's streams are no longer present in activity_streams.
//
// Bug context: RevertFusion calls DeleteActivity which on a normal (uncompressed)
// hypertable works fine via CASCADE.  On compressed TimescaleDB chunks the
// compressed segment must be decompressed before deletion, which can silently fail
// in some TimescaleDB versions.  This test exercises the happy-path (uncompressed)
// to confirm the basic contract: streams must be gone after revert.
//
// If the test DB uses TimescaleDB with compression enabled on activity_streams,
// this test additionally validates that the deletion path handles compressed chunks
// correctly.  If it cannot decompress, the assertion will catch the leftover rows.
func TestFusionMerge_RevertFusion_DeletesStreams(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}

	userID := insertTestUser(t, pool)
	targetID := insertMinimalActivity(t, db, userID)
	sourceID := insertMinimalActivity(t, db, userID)

	base := time.Now().UTC().Truncate(time.Second)
	insertStreams(t, db, targetID, []model.StreamPoint{
		{Time: base, HeartRate: new(int16(130))},
		{Time: base.Add(1 * time.Second), HeartRate: new(int16(132))},
	})
	insertStreams(t, db, sourceID, []model.StreamPoint{
		{Time: base, PowerW: new(int16(200))},
		{Time: base.Add(1 * time.Second), PowerW: new(int16(205))},
	})

	// --- Create a merged activity (replicate the V1 merge path manually) ---
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}

	mergedAct, err := func() (*model.Activity, error) {
		// createMergedActivity copies target metadata and returns the new activity.
		targetAct, dbErr := db.GetActivity(ctx, targetID)
		if dbErr != nil {
			return nil, fmt.Errorf("GetActivity target: %w", dbErr)
		}
		return createMergedActivity(ctx, tx, targetAct)
	}()
	if err != nil {
		tx.Rollback(ctx) //nolint:errcheck
		t.Fatalf("createMergedActivity: %v", err)
	}

	tempName, err := createTempMergedStreams(ctx, tx)
	if err != nil {
		tx.Rollback(ctx) //nolint:errcheck
		t.Fatalf("createTempMergedStreams: %v", err)
	}

	if err := copyTargetStreamsInto(ctx, tx, tempName, mergedAct.ID, targetID); err != nil {
		tx.Rollback(ctx) //nolint:errcheck
		t.Fatalf("copyTargetStreamsInto: %v", err)
	}

	if err := fusionMergeStreamColumn(ctx, tx, tempName, sourceID, "power_w"); err != nil {
		tx.Rollback(ctx) //nolint:errcheck
		t.Fatalf("fusionMergeStreamColumn power_w: %v", err)
	}

	if err := finalizeStreamsMerge(ctx, tx, tempName, mergedAct.ID); err != nil {
		tx.Rollback(ctx) //nolint:errcheck
		t.Fatalf("finalizeStreamsMerge: %v", err)
	}

	// Mark sources as fusion children (V1: hide via parent_id).
	for _, id := range []string{targetID, sourceID} {
		if _, err := tx.Exec(ctx,
			`UPDATE activities SET parent_id = $2 WHERE id = $1`,
			id, mergedAct.ID,
		); err != nil {
			tx.Rollback(ctx) //nolint:errcheck
			t.Fatalf("mark source as fusion child: %v", err)
		}
	}

	// Seed memberships so RevertFusion recognises the activity as a fusion result.
	memberships := []database.FusionMembership{
		{MergedID: mergedAct.ID, SourceID: targetID, FieldKey: "hr", UserID: userID},
		{MergedID: mergedAct.ID, SourceID: sourceID, FieldKey: "power", UserID: userID},
	}
	if err := database.InsertFusionMemberships(ctx, tx, memberships); err != nil {
		tx.Rollback(ctx) //nolint:errcheck
		t.Fatalf("InsertFusionMemberships: %v", err)
	}

	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit merged activity: %v", err)
	}

	// Verify merged streams are present before revert.
	var beforeCount int
	if err := pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM activity_streams WHERE activity_id = $1`, mergedAct.ID,
	).Scan(&beforeCount); err != nil {
		t.Fatalf("count before revert: %v", err)
	}
	if beforeCount == 0 {
		t.Fatal("merged activity has no streams before revert — test setup broken")
	}
	t.Logf("Streams before RevertFusion: %d", beforeCount)

	// --- Execute RevertFusion via DeleteActivity (the path used in production) ---
	// We call db.DeleteActivity directly (which is what RevertFusion calls after
	// restoring the sources) to isolate the stream-deletion behaviour.
	if err := db.DeleteActivity(ctx, userID, mergedAct.ID); err != nil {
		t.Fatalf("DeleteActivity: %v", err)
	}

	// Verify merged streams are gone after delete.
	var afterCount int
	if err := pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM activity_streams WHERE activity_id = $1`, mergedAct.ID,
	).Scan(&afterCount); err != nil {
		t.Fatalf("count after delete: %v", err)
	}

	// Bug state (compressed chunks): afterCount > 0 if DELETE FROM activity_streams
	//   failed silently or was never issued.
	// Fixed state: afterCount == 0.
	if afterCount != 0 {
		t.Errorf("activity_streams still has %d rows for merged activity after DeleteActivity"+
			"\n  Bug state:   streams not deleted (compressed chunk issue)"+
			"\n  Fixed state: all %d rows deleted", afterCount, afterCount)
	}

	// Cleanup: sources were already unlinked by the RevertFusion path that
	// inspects parent_id; we rely on the t.Cleanup in insertTestUser.
}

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

// ─── Test 9: RevertFusion atomically clears memberships ───────────────────────

// TestRevertFusionClearsMemberships asserts that RevertFusion atomically removes
// the activity_fusion_memberships rows and restores source parent_id to NULL.
// Memberships are the sole source-of-truth for fusion state (Task 27).
//
// Fixed state:
//   - activity_fusion_memberships rows for mergedID are gone after RevertFusion.
//   - Source activities still exist with parent_id = NULL.
//   - Merged activity no longer exists (DeleteActivity ran post-commit).
func TestRevertFusionClearsMemberships(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}

	userID := insertTestUser(t, pool)
	targetID := insertMinimalActivity(t, db, userID)
	sourceID := insertMinimalActivity(t, db, userID)

	base := time.Now().UTC().Truncate(time.Second)
	insertStreams(t, db, targetID, []model.StreamPoint{
		{Time: base, HeartRate: new(int16(130))},
		{Time: base.Add(1 * time.Second), HeartRate: new(int16(132))},
	})
	insertStreams(t, db, sourceID, []model.StreamPoint{
		{Time: base, PowerW: new(int16(200))},
		{Time: base.Add(1 * time.Second), PowerW: new(int16(205))},
	})

	// Seed merged activity + memberships + legacy flags in one tx.
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin seed tx: %v", err)
	}

	targetAct, err := db.GetActivity(ctx, targetID)
	if err != nil {
		tx.Rollback(ctx) //nolint:errcheck
		t.Fatalf("GetActivity target: %v", err)
	}

	mergedAct, err := createMergedActivity(ctx, tx, targetAct)
	if err != nil {
		tx.Rollback(ctx) //nolint:errcheck
		t.Fatalf("createMergedActivity: %v", err)
	}

	tempName, err := createTempMergedStreams(ctx, tx)
	if err != nil {
		tx.Rollback(ctx) //nolint:errcheck
		t.Fatalf("createTempMergedStreams: %v", err)
	}
	if err := copyTargetStreamsInto(ctx, tx, tempName, mergedAct.ID, targetID); err != nil {
		tx.Rollback(ctx) //nolint:errcheck
		t.Fatalf("copyTargetStreamsInto: %v", err)
	}
	if err := fusionMergeStreamColumn(ctx, tx, tempName, sourceID, "power_w"); err != nil {
		tx.Rollback(ctx) //nolint:errcheck
		t.Fatalf("fusionMergeStreamColumn: %v", err)
	}
	if err := finalizeStreamsMerge(ctx, tx, tempName, mergedAct.ID); err != nil {
		tx.Rollback(ctx) //nolint:errcheck
		t.Fatalf("finalizeStreamsMerge: %v", err)
	}

	// Mark sources as fusion children (V1-style: hide via parent_id).
	for _, sid := range []string{targetID, sourceID} {
		if _, err := tx.Exec(ctx,
			`UPDATE activities SET parent_id = $2 WHERE id = $1`,
			sid, mergedAct.ID,
		); err != nil {
			tx.Rollback(ctx) //nolint:errcheck
			t.Fatalf("mark source as fusion child (%s): %v", sid, err)
		}
	}

	// Write memberships — sole source-of-truth after dual-write removal.
	memberships := []database.FusionMembership{
		{MergedID: mergedAct.ID, SourceID: targetID, FieldKey: "hr", UserID: userID},
		{MergedID: mergedAct.ID, SourceID: sourceID, FieldKey: "power", UserID: userID},
	}
	if err := database.InsertFusionMemberships(ctx, tx, memberships); err != nil {
		tx.Rollback(ctx) //nolint:errcheck
		t.Fatalf("InsertFusionMemberships: %v", err)
	}

	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit seed tx: %v", err)
	}

	// Pre-condition: memberships exist for mergedID.
	var beforeCount int
	if err := pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM activity_fusion_memberships WHERE merged_id = $1`, mergedAct.ID,
	).Scan(&beforeCount); err != nil {
		t.Fatalf("count memberships before revert: %v", err)
	}
	if beforeCount < 2 {
		t.Fatalf("expected ≥2 memberships before revert, got %d — seed broken", beforeCount)
	}
	t.Logf("Memberships before RevertFusion: %d", beforeCount)

	// Pre-condition: sources are hidden via parent_id.
	for _, sid := range []string{targetID, sourceID} {
		var parentID *string
		if err := pool.QueryRow(ctx,
			`SELECT parent_id FROM activities WHERE id = $1`, sid,
		).Scan(&parentID); err != nil {
			t.Fatalf("check parent_id for %s: %v", sid, err)
		}
		if parentID == nil || *parentID != mergedAct.ID {
			t.Fatalf("source %s: expected parent_id=%s before revert, got %v", sid, mergedAct.ID, parentID)
		}
	}

	// Call RevertFusion via its HTTP handler.
	h := &Handler{DB: db}

	req := httptest.NewRequest(http.MethodDelete, "/activities/"+mergedAct.ID+"/fusion", nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", mergedAct.ID)
	req = req.WithContext(
		context.WithValue(
			context.WithValue(req.Context(), chi.RouteCtxKey, rctx),
			middleware.UserIDKey, userID,
		),
	)
	rr := httptest.NewRecorder()
	h.RevertFusion(rr, req)

	if rr.Code != http.StatusNoContent {
		t.Fatalf("RevertFusion: expected 204, got %d — body: %s", rr.Code, rr.Body.String())
	}

	// Post-condition: memberships for mergedID are gone.
	var afterMembershipCount int
	if err := pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM activity_fusion_memberships WHERE merged_id = $1`, mergedAct.ID,
	).Scan(&afterMembershipCount); err != nil {
		t.Fatalf("count memberships after revert: %v", err)
	}
	if afterMembershipCount != 0 {
		t.Errorf("activity_fusion_memberships still has %d rows for merged_id after RevertFusion (want 0)",
			afterMembershipCount)
	}

	// Post-condition: merged activity is gone.
	var mergedExists bool
	if err := pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM activities WHERE id = $1)`, mergedAct.ID,
	).Scan(&mergedExists); err != nil {
		t.Fatalf("check merged activity exists: %v", err)
	}
	if mergedExists {
		t.Errorf("merged activity %s still exists after RevertFusion (want deleted)", mergedAct.ID)
	}

	// Post-condition: source activities still exist with parent_id = NULL (restored).
	for _, sid := range []string{targetID, sourceID} {
		var parentID *string
		if err := pool.QueryRow(ctx,
			`SELECT parent_id FROM activities WHERE id = $1`, sid,
		).Scan(&parentID); err != nil {
			t.Fatalf("check parent_id for %s after revert: %v", sid, err)
		}
		if parentID != nil {
			t.Errorf("source %s: parent_id=%s after RevertFusion (want NULL)", sid, *parentID)
		}
	}
	t.Logf("RevertFusion: memberships=0, merged deleted, sources restored (parent_id=NULL) — OK")
}

// ─── Test: Concurrent FusionMerge for the same user ──────────────────────────

// TestFusionMergeConcurrentSameUser verifies that the advisory lock + preflight
// check prevent two parallel FusionMerge calls for the same user from both
// succeeding. Part of Phase 1 Task 7b.
//
// Scenario: user owns activities A and B (two sources).
// Two goroutines race on FusionMerge([A, B]). The advisory lock serialises
// them. After the first commits its membership rows, the second sees those rows
// in the preflight SELECT EXISTS and returns 409 Conflict.
//
// Assertions:
//   - Exactly one goroutine gets 201 Created.
//   - Exactly one goroutine gets 409 Conflict.
//   - No 500 responses.
//   - Exactly one merged activity exists for the [A, B] pair.
func TestFusionMergeConcurrentSameUser(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}

	userID := insertTestUser(t, pool)
	actA := insertMinimalActivity(t, db, userID)
	actB := insertMinimalActivity(t, db, userID)

	base := time.Date(2024, 7, 1, 9, 0, 0, 0, time.UTC)
	lat, lng := new(47.5), new(11.5)
	insertStreams(t, db, actA, []model.StreamPoint{
		{Time: base, Lat: lat, Lng: lng, HeartRate: new(int16(130))},
		{Time: base.Add(1 * time.Second), Lat: lat, Lng: lng, HeartRate: new(int16(132))},
	})
	insertStreams(t, db, actB, []model.StreamPoint{
		{Time: base, Lat: lat, Lng: lng, PowerW: new(int16(210))},
		{Time: base.Add(1 * time.Second), Lat: lat, Lng: lng, PowerW: new(int16(215))},
	})

	// Build the request body: FusionMerge with sources=[A, B].
	reqBodyStr := fmt.Sprintf(
		`{"sources":[%q,%q],"field_map":{"hr":%q,"power":%q},"tags_merge":false}`,
		actA, actB, actA, actB,
	)

	type result struct {
		code int
		body string
	}
	results := make(chan result, 2)
	start := make(chan struct{})

	h := &Handler{DB: db}

	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {

			httpReq := httptest.NewRequest(http.MethodPost, "/api/v1/fusion-merge",
				strings.NewReader(reqBodyStr))
			httpReq.Header.Set("Content-Type", "application/json")
			httpReq = httpReq.WithContext(
				context.WithValue(httpReq.Context(), middleware.UserIDKey, userID),
			)
			rr := httptest.NewRecorder()

			// Wait until both goroutines are ready to maximise concurrency.
			<-start

			h.FusionMerge(rr, httpReq)
			results <- result{code: rr.Code, body: rr.Body.String()}
		})
	}

	// Release both goroutines simultaneously.
	close(start)
	wg.Wait()
	close(results)

	var codes []int
	for r := range results {
		codes = append(codes, r.code)
		if r.code == http.StatusInternalServerError {
			t.Errorf("unexpected 500 from FusionMerge: body=%s", r.body)
		}
	}

	if len(codes) != 2 {
		t.Fatalf("expected 2 results, got %d", len(codes))
	}

	successCount, conflictCount := 0, 0
	for _, c := range codes {
		switch c {
		case http.StatusCreated:
			successCount++
		case http.StatusConflict:
			conflictCount++
		default:
			t.Errorf("unexpected status code %d", c)
		}
	}
	if successCount != 1 {
		t.Errorf("expected exactly 1 success (201), got %d (codes: %v)", successCount, codes)
	}
	if conflictCount != 1 {
		t.Errorf("expected exactly 1 conflict (409), got %d (codes: %v)", conflictCount, codes)
	}

	// DB invariant: exactly one merged activity created for the [A, B] pair.
	var mergedCount int
	if err := pool.QueryRow(ctx,
		`SELECT COUNT(DISTINCT merged_id) FROM activity_fusion_memberships
		 WHERE source_id IN ($1, $2)`,
		actA, actB,
	).Scan(&mergedCount); err != nil {
		t.Fatalf("count distinct merged_id: %v", err)
	}
	if mergedCount != 1 {
		t.Errorf("expected exactly 1 merged activity in memberships, got %d", mergedCount)
	}

	// DB invariant: exactly one activity row for that merged_id.
	var activityCount int
	if err := pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM activities
		 WHERE id IN (
		     SELECT DISTINCT merged_id FROM activity_fusion_memberships
		     WHERE source_id IN ($1, $2)
		 )`,
		actA, actB,
	).Scan(&activityCount); err != nil {
		t.Fatalf("count merged activity rows: %v", err)
	}
	if activityCount != 1 {
		t.Errorf("expected exactly 1 merged activity row in activities, got %d", activityCount)
	}

	t.Logf("Concurrent FusionMerge: 1×201, 1×409, 1 merged activity — OK")
}

// TestFusionMergeConcurrentSameUser_ThreeSources covers concurrency guarantees for
// a 3-source FusionMerge (2-source variant is
// TestFusionMergeConcurrentSameUser above).
func TestFusionMergeConcurrentSameUser_ThreeSources(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}

	userID := insertTestUser(t, pool)
	actA := insertMinimalActivity(t, db, userID)
	actB := insertMinimalActivity(t, db, userID)
	actC := insertMinimalActivity(t, db, userID)

	base := time.Date(2024, 7, 1, 9, 0, 0, 0, time.UTC)
	lat, lng := new(47.5), new(11.5)
	insertStreams(t, db, actA, []model.StreamPoint{
		{Time: base, Lat: lat, Lng: lng, HeartRate: new(int16(130))},
		{Time: base.Add(1 * time.Second), Lat: lat, Lng: lng, HeartRate: new(int16(132))},
	})
	insertStreams(t, db, actB, []model.StreamPoint{
		{Time: base, Lat: lat, Lng: lng, HeartRate: new(int16(135))},
		{Time: base.Add(1 * time.Second), Lat: lat, Lng: lng, HeartRate: new(int16(137))},
	})
	insertStreams(t, db, actC, []model.StreamPoint{
		{Time: base, Lat: lat, Lng: lng, PowerW: new(int16(210))},
		{Time: base.Add(1 * time.Second), Lat: lat, Lng: lng, PowerW: new(int16(215))},
	})

	// Request body: all sources are equal (no target URL param).
	reqBodyStr := fmt.Sprintf(
		`{"sources":[%q,%q,%q],"field_map":{"hr":%q,"power":%q},"tags_merge":false}`,
		actA, actB, actC, actA, actC,
	)

	type result struct {
		code int
		body string
	}
	results := make(chan result, 2)
	start := make(chan struct{})

	h := &Handler{DB: db}

	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {

			httpReq := httptest.NewRequest(http.MethodPost,
				"/api/v1/fusion-merge",
				strings.NewReader(reqBodyStr))
			httpReq.Header.Set("Content-Type", "application/json")
			httpReq = httpReq.WithContext(
				context.WithValue(httpReq.Context(), middleware.UserIDKey, userID),
			)
			rr := httptest.NewRecorder()

			<-start
			h.FusionMerge(rr, httpReq)
			results <- result{code: rr.Code, body: rr.Body.String()}
		})
	}

	close(start)
	wg.Wait()
	close(results)

	var codes []int
	for r := range results {
		codes = append(codes, r.code)
		if r.code == http.StatusInternalServerError {
			t.Errorf("unexpected 500 from FusionMerge: body=%s", r.body)
		}
	}
	if len(codes) != 2 {
		t.Fatalf("expected 2 results, got %d", len(codes))
	}

	successCount, conflictCount := 0, 0
	for _, c := range codes {
		switch c {
		case http.StatusCreated:
			successCount++
		case http.StatusConflict:
			conflictCount++
		default:
			t.Errorf("unexpected status code %d", c)
		}
	}
	if successCount != 1 {
		t.Errorf("expected exactly 1 success (201), got %d (codes: %v)", successCount, codes)
	}
	if conflictCount != 1 {
		t.Errorf("expected exactly 1 conflict (409), got %d (codes: %v)", conflictCount, codes)
	}

	// DB invariant: exactly one merged activity created for the [A, B, C] set.
	var mergedCount int
	if err := pool.QueryRow(ctx,
		`SELECT COUNT(DISTINCT merged_id) FROM activity_fusion_memberships
		 WHERE source_id IN ($1, $2, $3)`,
		actA, actB, actC,
	).Scan(&mergedCount); err != nil {
		t.Fatalf("count distinct merged_id: %v", err)
	}
	if mergedCount != 1 {
		t.Errorf("expected exactly 1 merged activity in memberships, got %d", mergedCount)
	}

	t.Logf("Concurrent FusionMerge: 1×201, 1×409, 1 merged activity — OK")
}

// ─── Test: RevertFusion concurrent same-user serializes ───────────────────────

// TestRevertFusionConcurrentSameUser verifies that two concurrent RevertFusion
// calls for the same merged activity serialize cleanly:
//   - One call succeeds (204 No Content).
//   - The other returns a clean rejection depending on scheduling:
//     409 Conflict (advisory lock contention / empty memberships under lock),
//     400 Bad Request (winner committed flipTx clearing memberships before the
//     loser's READ COMMITTED pre-check), or 404 Not Found (winner already
//     deleted the merged activity before the loser's GetActivity).
//   - No 500 Internal Server Error from either request.
//   - The merged activity is deleted exactly once (no dangling state).
//
// This test covers the race window between GetFusionMembershipsForMerged
// (outside lock) and
// the lock acquisition that caused the second concurrent request to see non-empty
// memberships and then fail on DeleteActivity (already deleted by the first).
func TestRevertFusionConcurrentSameUser(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}

	userID := insertTestUser(t, pool)
	actA := insertMinimalActivity(t, db, userID)
	actB := insertMinimalActivity(t, db, userID)

	base := time.Date(2024, 11, 1, 9, 0, 0, 0, time.UTC)
	lat, lng := new(47.6), new(11.6)
	insertStreams(t, db, actA, []model.StreamPoint{
		{Time: base, Lat: lat, Lng: lng, HeartRate: new(int16(135))},
		{Time: base.Add(1 * time.Second), Lat: lat, Lng: lng, HeartRate: new(int16(137))},
	})
	insertStreams(t, db, actB, []model.StreamPoint{
		{Time: base, Lat: lat, Lng: lng, PowerW: new(int16(215))},
		{Time: base.Add(1 * time.Second), Lat: lat, Lng: lng, PowerW: new(int16(220))},
	})

	// Fuse A + B → merged M.
	h := &Handler{DB: db}
	reqBodyStr := fmt.Sprintf(
		`{"sources":[%q,%q],"field_map":{"hr":%q,"power":%q},"tags_merge":false}`,
		actA, actB, actA, actB,
	)
	mergeReq := httptest.NewRequest(http.MethodPost, "/api/v1/fusion-merge",
		strings.NewReader(reqBodyStr))
	mergeReq.Header.Set("Content-Type", "application/json")
	mergeReq = mergeReq.WithContext(
		context.WithValue(mergeReq.Context(), middleware.UserIDKey, userID),
	)
	mergeRR := httptest.NewRecorder()
	h.FusionMerge(mergeRR, mergeReq)
	if mergeRR.Code != http.StatusCreated {
		t.Fatalf("FusionMerge: expected 201, got %d — body: %s", mergeRR.Code, mergeRR.Body.String())
	}
	var mergeResp struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(mergeRR.Body).Decode(&mergeResp); err != nil {
		t.Fatalf("decode merge response: %v", err)
	}
	mergedID := mergeResp.ID
	if mergedID == "" {
		t.Fatal("merge response did not include an id")
	}
	t.Logf("Fused A+B → M=%s", mergedID)

	// Build identical revert requests.
	buildRevertReq := func() *http.Request {
		req := httptest.NewRequest(http.MethodDelete, "/activities/"+mergedID+"/fusion", nil)
		rctx := chi.NewRouteContext()
		rctx.URLParams.Add("id", mergedID)
		return req.WithContext(
			context.WithValue(
				context.WithValue(req.Context(), chi.RouteCtxKey, rctx),
				middleware.UserIDKey, userID,
			),
		)
	}

	type result struct {
		code int
		body string
	}
	results := make(chan result, 2)
	start := make(chan struct{})

	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			rr := httptest.NewRecorder()
			<-start
			h.RevertFusion(rr, buildRevertReq())
			results <- result{code: rr.Code, body: rr.Body.String()}
		})
	}

	// Release both goroutines simultaneously.
	close(start)
	wg.Wait()
	close(results)

	var codes []int
	for res := range results {
		codes = append(codes, res.code)
		if res.code == http.StatusInternalServerError {
			t.Errorf("unexpected 500 from RevertFusion: body=%s", res.body)
		}
	}

	if len(codes) != 2 {
		t.Fatalf("expected 2 results, got %d", len(codes))
	}

	successCount, rejectedCount := 0, 0
	for _, c := range codes {
		switch c {
		case http.StatusNoContent:
			successCount++
		case http.StatusConflict, http.StatusBadRequest, http.StatusNotFound:
			rejectedCount++
		default:
			t.Errorf("unexpected status code %d (codes: %v)", c, codes)
		}
	}
	if successCount != 1 {
		t.Errorf("expected exactly 1 success (204), got %d (codes: %v)", successCount, codes)
	}
	if rejectedCount != 1 {
		t.Errorf("expected exactly 1 clean rejection (409/400/404), got %d (codes: %v)", rejectedCount, codes)
	}

	// DB invariants: merged activity deleted, no dangling memberships.
	var mergedExists bool
	if err := pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM activities WHERE id = $1)`, mergedID,
	).Scan(&mergedExists); err != nil {
		t.Fatalf("check merged exists after concurrent revert: %v", err)
	}
	if mergedExists {
		t.Errorf("merged activity %s still exists after concurrent RevertFusion", mergedID)
	}

	var membershipCount int
	if err := pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM activity_fusion_memberships WHERE merged_id = $1`, mergedID,
	).Scan(&membershipCount); err != nil {
		t.Fatalf("count memberships after concurrent revert: %v", err)
	}
	if membershipCount != 0 {
		t.Errorf("dangling memberships after concurrent RevertFusion: got %d, want 0", membershipCount)
	}

	// Sources are restored.
	for lbl, sid := range map[string]string{"A": actA, "B": actB} {
		var exists bool
		if err := pool.QueryRow(ctx,
			`SELECT EXISTS(SELECT 1 FROM activities WHERE id = $1 AND parent_id IS NULL)`, sid,
		).Scan(&exists); err != nil {
			t.Fatalf("check source %s exists: %v", lbl, err)
		}
		if !exists {
			t.Errorf("source %s (%s) missing or has non-NULL parent_id after concurrent revert", lbl, sid)
		}
	}

	t.Logf("Concurrent RevertFusion: codes=%v, merged deleted, sources intact — OK", codes)
}

// TestRevertFusionReturnsConflictWhenFusionLockHeld deterministically verifies
// that RevertFusion returns 409 Conflict and leaves DB state untouched when
// another fusion operation holds the per-user advisory lock.
func TestRevertFusionReturnsConflictWhenFusionLockHeld(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}

	userID := insertTestUser(t, pool)
	actA := insertMinimalActivity(t, db, userID)
	actB := insertMinimalActivity(t, db, userID)

	base := time.Date(2024, 11, 2, 9, 0, 0, 0, time.UTC)
	lat, lng := new(47.6), new(11.6)
	insertStreams(t, db, actA, []model.StreamPoint{
		{Time: base, Lat: lat, Lng: lng, HeartRate: new(int16(135))},
		{Time: base.Add(1 * time.Second), Lat: lat, Lng: lng, HeartRate: new(int16(137))},
	})
	insertStreams(t, db, actB, []model.StreamPoint{
		{Time: base, Lat: lat, Lng: lng, PowerW: new(int16(215))},
		{Time: base.Add(1 * time.Second), Lat: lat, Lng: lng, PowerW: new(int16(220))},
	})

	h := &Handler{DB: db}
	reqBodyStr := fmt.Sprintf(
		`{"sources":[%q,%q],"field_map":{"hr":%q,"power":%q},"tags_merge":false}`,
		actA, actB, actA, actB,
	)
	mergeReq := httptest.NewRequest(http.MethodPost, "/api/v1/fusion-merge", strings.NewReader(reqBodyStr))
	mergeReq = mergeReq.WithContext(context.WithValue(mergeReq.Context(), middleware.UserIDKey, userID))
	mergeRR := httptest.NewRecorder()
	h.FusionMerge(mergeRR, mergeReq)
	if mergeRR.Code != http.StatusCreated {
		t.Fatalf("FusionMerge: expected 201, got %d — body: %s", mergeRR.Code, mergeRR.Body.String())
	}
	var mergeResp struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(mergeRR.Body).Decode(&mergeResp); err != nil {
		t.Fatalf("decode merge response: %v", err)
	}
	mergedID := mergeResp.ID

	// Hold the per-user fusion advisory lock on a dedicated session connection.
	lockConn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire lock conn: %v", err)
	}
	lockKey := dbutil.AdvisoryLockKey("fusion:" + userID)
	if _, err := lockConn.Exec(ctx, `SELECT pg_advisory_lock($1)`, lockKey); err != nil {
		lockConn.Release()
		t.Fatalf("pg_advisory_lock: %v", err)
	}
	t.Cleanup(func() {
		_, _ = lockConn.Exec(context.Background(), `SELECT pg_advisory_unlock($1)`, lockKey)
		lockConn.Release()
	})

	req := httptest.NewRequest(http.MethodDelete, "/activities/"+mergedID+"/fusion", nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", mergedID)
	req = req.WithContext(context.WithValue(
		context.WithValue(req.Context(), chi.RouteCtxKey, rctx),
		middleware.UserIDKey, userID,
	))
	rr := httptest.NewRecorder()
	h.RevertFusion(rr, req)
	if rr.Code != http.StatusConflict {
		t.Fatalf("RevertFusion while fusion lock held: status = %d, want 409 (body=%s)", rr.Code, rr.Body.String())
	}

	var membershipCount int
	if err := pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM activity_fusion_memberships WHERE merged_id = $1`, mergedID,
	).Scan(&membershipCount); err != nil {
		t.Fatalf("count memberships after 409: %v", err)
	}
	if membershipCount != 2 {
		t.Fatalf("memberships after 409 = %d, want 2 (untouched)", membershipCount)
	}
}

// ─── Test: RevertFusion wrong-user isolation ──────────────────────────────────

// TestRevertFusionWrongUser verifies that user B cannot revert user A's fusion.
// The pre-check (user-scoped COUNT on activity_fusion_memberships) returns 0 for
// user B → 400 Bad Request (not a fusion result). Even if that were bypassed, the
// GetActivity ownership check at the top of RevertFusion returns 404 for user B.
//
// This test specifically exercises the BLOCKER #3 fix: the pre-check now carries
// a user_id filter so a different user sees no memberships for the activity.
func TestRevertFusionWrongUser(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}

	userA := insertTestUser(t, pool)
	userB := insertTestUser(t, pool)

	actA := insertMinimalActivity(t, db, userA)
	actB := insertMinimalActivity(t, db, userA)

	base := time.Date(2025, 1, 1, 10, 0, 0, 0, time.UTC)
	lat, lng := new(47.5), new(11.5)
	insertStreams(t, db, actA, []model.StreamPoint{
		{Time: base, Lat: lat, Lng: lng, HeartRate: new(int16(130))},
		{Time: base.Add(1 * time.Second), Lat: lat, Lng: lng, HeartRate: new(int16(132))},
	})
	insertStreams(t, db, actB, []model.StreamPoint{
		{Time: base, Lat: lat, Lng: lng, PowerW: new(int16(200))},
		{Time: base.Add(1 * time.Second), Lat: lat, Lng: lng, PowerW: new(int16(205))},
	})

	// User A fuses A+B → M.
	h := &Handler{DB: db}
	reqBodyStr := fmt.Sprintf(
		`{"sources":[%q,%q],"field_map":{"hr":%q,"power":%q},"tags_merge":false}`,
		actA, actB, actA, actB,
	)
	httpReq := httptest.NewRequest(http.MethodPost, "/api/v1/fusion-merge",
		strings.NewReader(reqBodyStr))
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq = httpReq.WithContext(context.WithValue(httpReq.Context(), middleware.UserIDKey, userA))
	rr := httptest.NewRecorder()
	h.FusionMerge(rr, httpReq)
	if rr.Code != http.StatusCreated {
		t.Fatalf("FusionMerge as userA: expected 201, got %d — body: %s", rr.Code, rr.Body.String())
	}
	var mergeResp struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(rr.Body).Decode(&mergeResp); err != nil {
		t.Fatalf("decode merge response: %v", err)
	}
	mergedID := mergeResp.ID
	if mergedID == "" {
		t.Fatal("merge response did not include an id")
	}
	t.Logf("userA: A+B → M=%s", mergedID)

	// Sanity: merged activity belongs to userA.
	var ownerID string
	if err := pool.QueryRow(ctx,
		`SELECT user_id FROM activities WHERE id = $1`, mergedID,
	).Scan(&ownerID); err != nil {
		t.Fatalf("query owner of merged: %v", err)
	}
	if ownerID != userA {
		t.Fatalf("merged activity owner: want userA=%s, got %s", userA, ownerID)
	}

	// User B tries to revert the merged activity owned by user A → should get 404
	// (GetActivity ownership check returns 404 before the pre-check runs).
	revertReq := httptest.NewRequest(http.MethodDelete, "/activities/"+mergedID+"/fusion", nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", mergedID)
	revertReq = revertReq.WithContext(
		context.WithValue(
			context.WithValue(revertReq.Context(), chi.RouteCtxKey, rctx),
			middleware.UserIDKey, userB,
		),
	)
	rrRevert := httptest.NewRecorder()
	h.RevertFusion(rrRevert, revertReq)

	// Must be 404 (activity not found for this user) — NOT 204.
	if rrRevert.Code != http.StatusNotFound {
		t.Errorf("userB revert of userA fusion: want 404, got %d — body: %s",
			rrRevert.Code, rrRevert.Body.String())
	}

	// Verify merged activity still exists — revert must have been a no-op.
	var mergedExists bool
	if err := pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM activities WHERE id = $1)`, mergedID,
	).Scan(&mergedExists); err != nil {
		t.Fatalf("check merged exists after wrong-user revert: %v", err)
	}
	if !mergedExists {
		t.Errorf("merged activity %s was deleted by wrong-user revert — isolation violated", mergedID)
	}

	// Verify memberships still intact.
	var memberCount int
	if err := pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM activity_fusion_memberships WHERE merged_id = $1`, mergedID,
	).Scan(&memberCount); err != nil {
		t.Fatalf("count memberships after wrong-user revert: %v", err)
	}
	if memberCount == 0 {
		t.Errorf("memberships for merged %s were removed by wrong-user revert — isolation violated", mergedID)
	}

	t.Logf("RevertFusion wrong-user: 404, merged intact, memberships=%d — OK", memberCount)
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

// TestRevertFusionSerializesWithPostProcessLock verifies both halves of the
// post-process lock contract between RevertFusion and postCommitFusionCleanup:
//  1. While activity_postprocess:<id> is held, RevertFusion waits BEFORE
//     flipping memberships/sources or deleting rows, then succeeds once released.
//  2. Running postCommitFusionCleanup after RevertFusion deleted the merged
//     activity is a clean no-op with zero recreated child rows.
func TestRevertFusionSerializesWithPostProcessLock(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	h := &Handler{DB: db}

	userID := insertTestUser(t, pool)
	srcID := insertMinimalActivity(t, db, userID)
	mergedID := insertMinimalActivity(t, db, userID)
	if _, err := pool.Exec(ctx,
		`INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id)
		 VALUES ($1, $2, 'gps', $3)`,
		mergedID, srcID, userID,
	); err != nil {
		t.Fatalf("insert fusion membership: %v", err)
	}

	unlock, err := db.AcquireActivityPostProcessLock(ctx, mergedID)
	if err != nil {
		t.Fatalf("AcquireActivityPostProcessLock: %v", err)
	}

	done := make(chan int, 1)
	finished := make(chan struct{})
	t.Cleanup(func() {
		unlock()
		select {
		case <-finished:
		case <-time.After(5 * time.Second):
		}
	})

	go func() {
		defer close(finished)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/activities/"+mergedID+"/revert-fusion", nil)
		rctx := chi.NewRouteContext()
		rctx.URLParams.Add("id", mergedID)
		req = req.WithContext(context.WithValue(
			context.WithValue(req.Context(), chi.RouteCtxKey, rctx),
			middleware.UserIDKey, userID,
		))
		rr := httptest.NewRecorder()
		h.RevertFusion(rr, req)
		done <- rr.Code
	}()

	select {
	case code := <-done:
		t.Fatalf("RevertFusion finished with status %d while postprocess lock was held", code)
	case <-time.After(150 * time.Millisecond):
	}

	// Both the merged activity and its fusion memberships must remain intact
	// while activity_postprocess:<mergedID> is held (flipTx runs inside the lock).
	var existsWhileLocked bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM activities WHERE id = $1)`, mergedID).Scan(&existsWhileLocked); err != nil {
		t.Fatalf("check merged exists while locked: %v", err)
	}
	if !existsWhileLocked {
		t.Fatal("merged activity was deleted while postprocess lock was still held")
	}
	var membershipsWhileLocked int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM activity_fusion_memberships WHERE merged_id = $1`, mergedID).Scan(&membershipsWhileLocked); err != nil {
		t.Fatalf("count memberships while locked: %v", err)
	}
	if membershipsWhileLocked != 1 {
		t.Fatalf("memberships count while locked = %d, want 1 (flipTx must not commit before lock)", membershipsWhileLocked)
	}

	unlock()

	select {
	case code := <-done:
		if code != http.StatusNoContent {
			t.Fatalf("RevertFusion status = %d, want 204", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("RevertFusion did not complete after releasing postprocess lock")
	}

	var existsAfter bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM activities WHERE id = $1)`, mergedID).Scan(&existsAfter); err != nil {
		t.Fatalf("check merged exists after revert: %v", err)
	}
	if existsAfter {
		t.Fatal("merged activity still exists after RevertFusion")
	}

	// Late postCommitFusionCleanup after deletion must be a clean no-op with
	// zero recreated child rows.
	h.postCommitFusionCleanup(ctx, fusionFinalizeParams{
		merged:       &model.Activity{ID: mergedID, HasGPS: true},
		userID:       userID,
		allSourceIDs: []string{srcID},
	})
	for _, table := range []string{"activity_tracks", "heatmap_lines", "heatmap_points", "activity_enrichments"} {
		var count int
		if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM `+table+` WHERE activity_id = $1`, mergedID).Scan(&count); err != nil {
			t.Fatalf("count %s after late cleanup: %v", table, err)
		}
		if count != 0 {
			t.Fatalf("%s has %d rows after late cleanup of deleted activity, want 0", table, count)
		}
	}
}

// TestDeleteActivitySerializesWithPostProcessLock verifies that DELETE
// /api/v1/activities/{id} waits for an in-flight activity_postprocess:<id>
// lock holder before removing files and deleting the row.
func TestDeleteActivitySerializesWithPostProcessLock(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	h := &Handler{DB: db}

	userID := insertTestUser(t, pool)
	actID := insertMinimalActivity(t, db, userID)

	unlock, err := db.AcquireActivityPostProcessLock(ctx, actID)
	if err != nil {
		t.Fatalf("AcquireActivityPostProcessLock: %v", err)
	}

	done := make(chan int, 1)
	finished := make(chan struct{})
	t.Cleanup(func() {
		unlock()
		select {
		case <-finished:
		case <-time.After(5 * time.Second):
		}
	})

	go func() {
		defer close(finished)
		req := httptest.NewRequest(http.MethodDelete, "/api/v1/activities/"+actID, nil)
		rctx := chi.NewRouteContext()
		rctx.URLParams.Add("id", actID)
		req = req.WithContext(context.WithValue(
			context.WithValue(req.Context(), chi.RouteCtxKey, rctx),
			middleware.UserIDKey, userID,
		))
		rr := httptest.NewRecorder()
		h.DeleteActivity(rr, req)
		done <- rr.Code
	}()

	select {
	case code := <-done:
		t.Fatalf("DeleteActivity finished with status %d while postprocess lock was held", code)
	case <-time.After(150 * time.Millisecond):
	}

	unlock()

	select {
	case code := <-done:
		if code != http.StatusNoContent {
			t.Fatalf("DeleteActivity status = %d, want 204", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("DeleteActivity did not complete after releasing postprocess lock")
	}

	var existsAfter bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM activities WHERE id = $1)`, actID).Scan(&existsAfter); err != nil {
		t.Fatalf("check activity exists after delete: %v", err)
	}
	if existsAfter {
		t.Fatal("activity still exists after DeleteActivity")
	}
}

// TestDeleteActivitySourcesDeleteLocksAllBeforeMutating verifies that
// DELETE /api/v1/activities/{id}?sources=delete acquires locks for parent and
// all children before mutating anything, so a cancelled/timed-out lock wait on
// one child leaves both parent and sibling children intact (no partial delete).
func TestDeleteActivitySourcesDeleteLocksAllBeforeMutating(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	h := &Handler{DB: db}

	userID := insertTestUser(t, pool)
	parentID := insertMinimalActivity(t, db, userID)
	child1 := insertMinimalActivity(t, db, userID)
	child2 := insertMinimalActivity(t, db, userID)
	if _, err := pool.Exec(ctx,
		`UPDATE activities SET parent_id = $1 WHERE id = ANY($2::uuid[])`,
		parentID, []string{child1, child2},
	); err != nil {
		t.Fatalf("link children to parent: %v", err)
	}

	unlockChild2, err := db.AcquireActivityPostProcessLock(ctx, child2)
	if err != nil {
		t.Fatalf("AcquireActivityPostProcessLock(child2): %v", err)
	}
	defer unlockChild2()

	reqCtx, cancel := context.WithTimeout(ctx, 120*time.Millisecond)
	defer cancel()
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/activities/"+parentID+"?sources=delete", nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", parentID)
	req = req.WithContext(context.WithValue(
		context.WithValue(reqCtx, chi.RouteCtxKey, rctx),
		middleware.UserIDKey, userID,
	))
	rr := httptest.NewRecorder()
	h.DeleteActivity(rr, req)

	if rr.Code != http.StatusInternalServerError {
		t.Fatalf("DeleteActivity(?sources=delete) with locked child = %d, want 500", rr.Code)
	}

	// All three activities must still exist (no partial delete of parent or child1).
	for name, actID := range map[string]string{"parent": parentID, "child1": child1, "child2": child2} {
		var exists bool
		if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM activities WHERE id = $1)`, actID).Scan(&exists); err != nil {
			t.Fatalf("check %s exists: %v", name, err)
		}
		if !exists {
			t.Fatalf("%s (%s) was partially deleted despite failed child lock", name, actID)
		}
	}
}
