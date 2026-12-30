package handler

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// ─── RevertFusion deletes streams ─────────────────────────────────────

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

	if err := legacyFusionLinks(t, tx, userID, mergedAct.ID, hrAndPowerFields([]string{targetID, sourceID}), []string{targetID, sourceID}); err != nil {
		tx.Rollback(ctx) //nolint:errcheck
		t.Fatal(err)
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

// ─── RevertFusion atomically clears memberships ───────────────────────

// TestRevertFusionClearsMemberships asserts that RevertFusion atomically removes
// the activity_fusion_memberships rows and restores source parent_id to NULL.
// Memberships are the sole source-of-truth for fusion state.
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
	// No field comes from this recording, like one that only extends the track.
	extraID := insertMinimalActivity(t, db, userID)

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

	sources := []string{targetID, sourceID, extraID}
	if err := legacyFusionLinks(t, tx, userID, mergedAct.ID, hrAndPowerFields(sources), sources); err != nil {
		tx.Rollback(ctx) //nolint:errcheck
		t.Fatal(err)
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
	var unnamed string
	if err := pool.QueryRow(ctx,
		`SELECT field_key FROM activity_fusion_memberships WHERE merged_id = $1 AND source_id = $2`, mergedAct.ID, extraID,
	).Scan(&unnamed); err != nil || unnamed != "_" {
		t.Fatalf("entry of the source without a field = %q, %v, want _", unnamed, err)
	}

	// Pre-condition: sources are hidden via parent_id.
	for _, sid := range sources {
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
	for _, sid := range sources {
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

// ─── Test: RevertFusion wrong-user isolation ──────────────────────────────────

// TestRevertFusionWrongUser verifies that user B cannot revert user A's fusion.
// The pre-check (user-scoped COUNT on activity_fusion_memberships) returns 0 for
// user B → 400 Bad Request (not a fusion result). Even if that were bypassed, the
// GetActivity ownership check at the top of RevertFusion returns 404 for user B.
//
// The pre-check carries a user_id filter so a different user sees no
// memberships for the activity.
func TestRevertFusionWrongUser(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}

	userA := insertTestUser(t, pool)
	userB := insertTestUser(t, pool)

	actA := insertMinimalActivity(t, db, userA)
	actB := insertMinimalActivity(t, db, userA)

	h := &Handler{DB: db}
	mergedID := insertMinimalActivity(t, db, userA)
	seedLegacyFusion(t, db, userA, mergedID, actA, actB)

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
