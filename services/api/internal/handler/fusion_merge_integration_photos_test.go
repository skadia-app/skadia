package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// ─── Test: RevertFusion restores photos ───────────────────────────────────────

// TestRevertFusionRestoresPhotos verifies that photos reassigned to the
// merged activity during fusion are
// restored to their original source before DeleteActivity triggers CASCADE.
//
// Pre-fix behaviour: RevertFusion called DeleteActivity(mergedID) → CASCADE on
// activity_photos.activity_id_fkey permanently deleted both source photos.
//
// Fixed behaviour: source_activity_id records the origin during fusion; RevertFusion
// restores activity_id = source_activity_id before the delete.
//
// Setup:
//
//	Source A: 2 photos (hash-revert-a1, hash-revert-a2)
//	Source B: 1 photo  (hash-revert-b1)
//	Fuse A+B → merged M.
//
// Assertions after fusion:
//
//	M.photos == 3, with source_activity_id set for all.
//	A.photos == 0 (reassigned to M).
//	B.photos == 0 (reassigned to M).
//
// Assertions after RevertFusion(M):
//
//	A.photos == 2 (restored from M via source_activity_id).
//	B.photos == 1 (restored from M via source_activity_id).
//	M activity no longer exists.
func TestRevertFusionRestoresPhotos(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}

	userID := insertTestUser(t, pool)
	actA := insertMinimalActivity(t, db, userID)
	actB := insertMinimalActivity(t, db, userID)

	base := time.Date(2024, 10, 1, 8, 0, 0, 0, time.UTC)
	setFusionTestWindows(t, db, base, actA, actB)
	lat, lng := new(47.3), new(11.4)
	insertStreams(t, db, actA, []model.StreamPoint{
		{Time: base, Lat: lat, Lng: lng, HeartRate: new(int16(140))},
		{Time: base.Add(1 * time.Second), Lat: lat, Lng: lng, HeartRate: new(int16(142))},
	})
	insertStreams(t, db, actB, []model.StreamPoint{
		{Time: base, Lat: lat, Lng: lng, PowerW: new(int16(220))},
		{Time: base.Add(1 * time.Second), Lat: lat, Lng: lng, PowerW: new(int16(225))},
	})

	// Insert photos: 2 for A, 1 for B.
	insertPhoto := func(t *testing.T, activityID, fileHash string) {
		t.Helper()
		if _, err := pool.Exec(ctx,
			`INSERT INTO activity_photos
			  (user_id, activity_id, original_filename, content_type, file_size_bytes, file_hash)
			 VALUES ($1, $2, 'test.jpg', 'image/jpeg', 512, $3)`,
			userID, activityID, fileHash,
		); err != nil {
			t.Fatalf("insert photo (%s) for %s: %v", fileHash, activityID, err)
		}
	}
	insertPhoto(t, actA, "hash-revert-a1")
	insertPhoto(t, actA, "hash-revert-a2")
	insertPhoto(t, actB, "hash-revert-b1")

	countPhotos := func(t *testing.T, activityID string) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx,
			`SELECT COUNT(*) FROM activity_photos WHERE activity_id = $1`, activityID,
		).Scan(&n); err != nil {
			t.Fatalf("count photos for %s: %v", activityID, err)
		}
		return n
	}

	// Pre-merge: both sources have their photos.
	if got := countPhotos(t, actA); got != 2 {
		t.Fatalf("pre-merge: actA photos: want 2, got %d", got)
	}
	if got := countPhotos(t, actB); got != 1 {
		t.Fatalf("pre-merge: actB photos: want 1, got %d", got)
	}

	// Fuse A + B → merged M via FusionMerge.
	h := &Handler{DB: db}
	reqBodyStr := fmt.Sprintf(
		`{"group_id":%q,"sources":[%q,%q],"field_map":{"hr":%q,"power":%q},"tags_merge":false}`,
		mergeTestGroup(t, db, userID, []string{actA, actB}), actA, actB, actA, actB,
	)
	httpReq := httptest.NewRequest(http.MethodPost, "/api/v1/fusion-merge",
		strings.NewReader(reqBodyStr))
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq = httpReq.WithContext(
		context.WithValue(httpReq.Context(), middleware.UserIDKey, userID),
	)
	rr := httptest.NewRecorder()
	h.FusionMerge(rr, httpReq)
	if rr.Code != http.StatusCreated {
		t.Fatalf("FusionMerge: expected 201, got %d — body: %s", rr.Code, rr.Body.String())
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
	t.Logf("A+B → M=%s", mergedID)

	// Post-merge assertions: M has 3 photos, source_activity_id populated.
	if got := countPhotos(t, mergedID); got != 3 {
		t.Errorf("post-merge: merged photos: want 3, got %d", got)
	}
	if got := countPhotos(t, actA); got != 0 {
		t.Errorf("post-merge: actA photos: want 0 (reassigned to merged), got %d", got)
	}
	if got := countPhotos(t, actB); got != 0 {
		t.Errorf("post-merge: actB photos: want 0 (reassigned to merged), got %d", got)
	}

	// Verify source_activity_id is set for all merged photos.
	var photosWithSource, photosWithoutSource int
	if err := pool.QueryRow(ctx,
		`SELECT
		    COUNT(*) FILTER (WHERE source_activity_id IS NOT NULL),
		    COUNT(*) FILTER (WHERE source_activity_id IS NULL)
		 FROM activity_photos WHERE activity_id = $1`,
		mergedID,
	).Scan(&photosWithSource, &photosWithoutSource); err != nil {
		t.Fatalf("query source_activity_id counts: %v", err)
	}
	if photosWithSource != 3 {
		t.Errorf("post-merge: photos with source_activity_id: want 3, got %d", photosWithSource)
	}
	if photosWithoutSource != 0 {
		t.Errorf("post-merge: photos without source_activity_id: want 0, got %d", photosWithoutSource)
	}
	t.Logf("post-merge: merged=%d photos, all have source_activity_id — OK", photosWithSource)

	// Verify the source_activity_id values point back to the correct sources.
	var aPhotosInMerged, bPhotosInMerged int
	if err := pool.QueryRow(ctx,
		`SELECT
		    COUNT(*) FILTER (WHERE source_activity_id = $2),
		    COUNT(*) FILTER (WHERE source_activity_id = $3)
		 FROM activity_photos WHERE activity_id = $1`,
		mergedID, actA, actB,
	).Scan(&aPhotosInMerged, &bPhotosInMerged); err != nil {
		t.Fatalf("query per-source counts in merged: %v", err)
	}
	if aPhotosInMerged != 2 {
		t.Errorf("post-merge: photos from actA in merged: want 2, got %d", aPhotosInMerged)
	}
	if bPhotosInMerged != 1 {
		t.Errorf("post-merge: photos from actB in merged: want 1, got %d", bPhotosInMerged)
	}

	// ── Revert M ─────────────────────────────────────────────────────────────

	revertReq := httptest.NewRequest(http.MethodDelete, "/activities/"+mergedID+"/fusion", nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", mergedID)
	revertReq = revertReq.WithContext(
		context.WithValue(
			context.WithValue(revertReq.Context(), chi.RouteCtxKey, rctx),
			middleware.UserIDKey, userID,
		),
	)
	rrRevert := httptest.NewRecorder()
	h.RevertFusion(rrRevert, revertReq)
	if rrRevert.Code != http.StatusNoContent {
		t.Fatalf("RevertFusion: expected 204, got %d — body: %s", rrRevert.Code, rrRevert.Body.String())
	}

	// Post-revert assertions: photos restored to original sources.
	if got := countPhotos(t, actA); got != 2 {
		t.Errorf("post-revert: actA photos: want 2 (restored from merged), got %d", got)
	}
	if got := countPhotos(t, actB); got != 1 {
		t.Errorf("post-revert: actB photos: want 1 (restored from merged), got %d", got)
	}

	// Merged activity is gone.
	var mergedExists bool
	if err := pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM activities WHERE id = $1)`, mergedID,
	).Scan(&mergedExists); err != nil {
		t.Fatalf("check merged exists after revert: %v", err)
	}
	if mergedExists {
		t.Errorf("post-revert: merged activity %s still exists — should have been deleted", mergedID)
	}

	// source_activity_id cleared after restore.
	var withSourceID int
	if err := pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM activity_photos WHERE source_activity_id IS NOT NULL AND activity_id IN ($1, $2)`,
		actA, actB,
	).Scan(&withSourceID); err != nil {
		t.Fatalf("query source_activity_id after revert: %v", err)
	}
	if withSourceID != 0 {
		t.Errorf("post-revert: photos with source_activity_id still set: want 0, got %d", withSourceID)
	}

	t.Logf("RevertFusion restored photos: actA=%d, actB=%d — OK",
		countPhotos(t, actA), countPhotos(t, actB))
}

// ─── TODO: TestFitLevelMergeSidecarFileID ─────────────────────────────────────
//
// TODO: add a test that performs a V1 fusion with fit_level=true and asserts that
// the sidecar's MetaFile carries the file_id written by fitLevelMerge (not the
// stale pre-merge file_id).
//
// This requires a ShadowFS stub plus paired FIT fixtures; neither is available in
// the integration test harness today. The fix (reload freshMerged after
// fitLevelMerge) needs targeted coverage once a ShadowFS mock is added.

// ─── Transitive Fusion Photo Restore ─────────────────────────────────────────

// TestTransitiveFusionPhotoRestore covers the multi-step photo restore path.
// When A+B→M1 (first fusion) and M1+C→M2 (second fusion), then:
//
//   - During fuse(A,B)→M1: P_A.source_activity_id = A, P_B.source_activity_id = B.
//   - During fuse(M1,C)→M2: the COALESCE on source_activity_id preserves
//     P_A.source_activity_id = A (not M1) and P_B.source_activity_id = B.
//     P_C.source_activity_id = C.
//
// Revert M2:
//   - P_A → activity_id = A  (note: A is still hidden under M1)
//   - P_B → activity_id = B
//   - P_C → activity_id = C
//
// This test documents the INCONSISTENCY: after reverting M2, P_A is restored to A
// which remains hidden (parent_id = M1).  A is visible only when M1 is later
// reverted.  The photo is not lost, but the visibility state is surprising — the
// the inconsistency remains documented.
//
// Revert M1:
//   - A and B become visible (parent_id = NULL).
//   - P_A is already on A; P_B is already on B.  Photos are intact.
//
// This test documents current behaviour.  If COALESCE were ever removed and
// source_activity_id were overwritten with M1 during the second fusion, the
// assertion at "P_A.source_activity_id = A after M2 merge" would fail — which
// is the regression the test is guarding against.
func TestTransitiveFusionPhotoRestore(t *testing.T) {
	forBothFusionKinds(t, testTransitiveFusionPhotoRestore)
}

// Within a group the sources are not hidden: they stay members of it, so only
// their memberships say that they are part of a result.
func testTransitiveFusionPhotoRestore(t *testing.T, grouped bool) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}

	userID := insertTestUser(t, pool)
	actA := insertMinimalActivity(t, db, userID)
	actB := insertMinimalActivity(t, db, userID)
	actC := insertMinimalActivity(t, db, userID)

	base := time.Date(2025, 3, 1, 10, 0, 0, 0, time.UTC)
	setFusionTestWindows(t, db, base, actA, actB, actC)
	lat, lng := new(47.1), new(11.1)

	// Seed minimal streams so FusionMerge does not reject empty-stream sources.
	insertStreams(t, db, actA, []model.StreamPoint{
		{Time: base, Lat: lat, Lng: lng, HeartRate: new(int16(130))},
		{Time: base.Add(1 * time.Second), Lat: lat, Lng: lng, HeartRate: new(int16(132))},
	})
	insertStreams(t, db, actB, []model.StreamPoint{
		{Time: base, Lat: lat, Lng: lng, PowerW: new(int16(200))},
		{Time: base.Add(1 * time.Second), Lat: lat, Lng: lng, PowerW: new(int16(205))},
	})
	insertStreams(t, db, actC, []model.StreamPoint{
		{Time: base.Add(2 * time.Second), Lat: lat, Lng: lng, HeartRate: new(int16(135))},
		{Time: base.Add(3 * time.Second), Lat: lat, Lng: lng, HeartRate: new(int16(137))},
	})

	// Each source gets exactly one photo with a unique file_hash so the
	// (user_id, file_hash) unique constraint cannot fire.
	insertPhotoFor := func(t *testing.T, activityID, fileHash string) {
		t.Helper()
		if _, err := pool.Exec(ctx,
			`INSERT INTO activity_photos
			  (user_id, activity_id, original_filename, content_type, file_size_bytes, file_hash)
			 VALUES ($1, $2, 'test.jpg', 'image/jpeg', 1024, $3)`,
			userID, activityID, fileHash,
		); err != nil {
			t.Fatalf("insert photo (%s) for %s: %v", fileHash, activityID, err)
		}
	}

	insertPhotoFor(t, actA, "transitive-photo-a")
	insertPhotoFor(t, actB, "transitive-photo-b")
	insertPhotoFor(t, actC, "transitive-photo-c")

	// photoSourceOf returns the source_activity_id of the photo currently owned by
	// the given activity.  Returns "" if the activity has no photos or source_activity_id
	// is NULL.
	photoSourceOf := func(t *testing.T, activityID string) string {
		t.Helper()
		var sourceID *string
		err := pool.QueryRow(ctx,
			`SELECT source_activity_id FROM activity_photos WHERE activity_id = $1 LIMIT 1`,
			activityID,
		).Scan(&sourceID)
		if err != nil {
			t.Fatalf("query source_activity_id for %s: %v", activityID, err)
		}
		if sourceID == nil {
			return ""
		}
		return *sourceID
	}

	countPhotosOf := func(t *testing.T, activityID string) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx,
			`SELECT COUNT(*) FROM activity_photos WHERE activity_id = $1`, activityID,
		).Scan(&n); err != nil {
			t.Fatalf("count photos for %s: %v", activityID, err)
		}
		return n
	}

	// ── Step 1: Fuse A + B → M1 ───────────────────────────────────────────────

	h := &Handler{DB: db}
	var group string
	if grouped {
		group = mergeTestGroup(t, db, userID, []string{actA, actB, actC})
	}

	fuse := func(first, second string) string {
		t.Helper()
		if grouped {
			return mergeWithinGroup(t, h, userID, group, first, second)
		}
		id := insertMinimalActivity(t, db, userID)
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx) //nolint:errcheck
		sources := []string{first, second}
		if err := copyRelatedTablesUnion(ctx, tx, id, sources, first, userID); err != nil {
			t.Fatal(err)
		}
		if err := legacyFusionLinks(t, tx, userID, id, hrAndPowerFields(sources), sources); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		return id
	}

	revertActivity := func(t *testing.T, mergedID string) {
		t.Helper()
		revertReq := httptest.NewRequest(http.MethodDelete, "/activities/"+mergedID+"/fusion", nil)
		rctx := chi.NewRouteContext()
		rctx.URLParams.Add("id", mergedID)
		revertReq = revertReq.WithContext(
			context.WithValue(
				context.WithValue(revertReq.Context(), chi.RouteCtxKey, rctx),
				middleware.UserIDKey, userID,
			),
		)
		rr := httptest.NewRecorder()
		h.RevertFusion(rr, revertReq)
		if rr.Code != http.StatusNoContent {
			t.Fatalf("RevertFusion(%s): expected 204, got %d — body: %s",
				mergedID, rr.Code, rr.Body.String())
		}
	}

	// Fuse A + B using hr from A and power from B.
	m1ID := fuse(actA, actB)
	t.Logf("A+B → M1=%s", m1ID)

	// Assertions after M1 creation:
	// — M1 owns all 2 photos (P_A, P_B).
	if got := countPhotosOf(t, m1ID); got != 2 {
		t.Errorf("after fuse(A,B): M1 photos: want 2, got %d", got)
	}
	// — A and B have no photos (reassigned to M1).
	if got := countPhotosOf(t, actA); got != 0 {
		t.Errorf("after fuse(A,B): A photos: want 0 (reassigned to M1), got %d", got)
	}
	if got := countPhotosOf(t, actB); got != 0 {
		t.Errorf("after fuse(A,B): B photos: want 0 (reassigned to M1), got %d", got)
	}

	// — source_activity_id of P_A = A (COALESCE: was NULL → set to A's activity_id).
	// — source_activity_id of P_B = B.
	// Query per source_activity_id within M1's photo set.
	var paSourceID, pbSourceID *string
	if err := pool.QueryRow(ctx,
		`SELECT source_activity_id FROM activity_photos
		 WHERE activity_id = $1 AND file_hash = 'transitive-photo-a'`,
		m1ID,
	).Scan(&paSourceID); err != nil {
		t.Fatalf("query P_A source_activity_id: %v", err)
	}
	if err := pool.QueryRow(ctx,
		`SELECT source_activity_id FROM activity_photos
		 WHERE activity_id = $1 AND file_hash = 'transitive-photo-b'`,
		m1ID,
	).Scan(&pbSourceID); err != nil {
		t.Fatalf("query P_B source_activity_id: %v", err)
	}

	if paSourceID == nil || *paSourceID != actA {
		t.Errorf("after fuse(A,B): P_A.source_activity_id: want %s (A), got %v", actA, paSourceID)
	}
	if pbSourceID == nil || *pbSourceID != actB {
		t.Errorf("after fuse(A,B): P_B.source_activity_id: want %s (B), got %v", actB, pbSourceID)
	}
	t.Logf("after fuse(A,B): P_A.source=%s (A), P_B.source=%s (B) — COALESCE OK", actA, actB)

	// ── Step 2: Fuse M1 + C → M2 ──────────────────────────────────────────────

	m2ID := fuse(m1ID, actC)
	t.Logf("M1+C → M2=%s", m2ID)

	// Assertions after M2 creation:
	// — M2 owns all 3 photos (P_A, P_B from M1, P_C from C).
	if got := countPhotosOf(t, m2ID); got != 3 {
		t.Errorf("after fuse(M1,C): M2 photos: want 3, got %d", got)
	}
	// — M1 has no photos (reassigned to M2).
	if got := countPhotosOf(t, m1ID); got != 0 {
		t.Errorf("after fuse(M1,C): M1 photos: want 0 (reassigned to M2), got %d", got)
	}
	// — C has no photos (reassigned to M2).
	if got := countPhotosOf(t, actC); got != 0 {
		t.Errorf("after fuse(M1,C): C photos: want 0 (reassigned to M2), got %d", got)
	}

	// Transitive COALESCE check: P_A must still point to A (not M1) after second fusion.
	// This is the key assertion for regression case.
	var paSource2ID *string
	if err := pool.QueryRow(ctx,
		`SELECT source_activity_id FROM activity_photos
		 WHERE activity_id = $1 AND file_hash = 'transitive-photo-a'`,
		m2ID,
	).Scan(&paSource2ID); err != nil {
		t.Fatalf("query P_A source_activity_id after second fusion: %v", err)
	}

	if paSource2ID == nil {
		t.Errorf("after fuse(M1,C): P_A.source_activity_id is NULL — COALESCE did not preserve A; " +
			"this breaks RevertFusion(M2) which would have nowhere to restore P_A")
	} else if *paSource2ID == m1ID {
		// This is what would happen if COALESCE were removed: the second fusion overwrites
		// source_activity_id with M1 instead of preserving A.
		t.Errorf("after fuse(M1,C): P_A.source_activity_id = M1 (%s), want A (%s) — "+
			"COALESCE did not preserve original source; transitive-restore bug confirmed",
			m1ID, actA)
	} else if *paSource2ID != actA {
		t.Errorf("after fuse(M1,C): P_A.source_activity_id = %s, want %s (A)", *paSource2ID, actA)
	} else {
		t.Logf("after fuse(M1,C): P_A.source_activity_id=%s (A) — transitive COALESCE preserved correctly", actA)
	}

	// P_B and P_C: verify source_activity_id correct.
	var pbSource2ID, pcSourceID *string
	if err := pool.QueryRow(ctx,
		`SELECT source_activity_id FROM activity_photos
		 WHERE activity_id = $1 AND file_hash = 'transitive-photo-b'`,
		m2ID,
	).Scan(&pbSource2ID); err != nil {
		t.Fatalf("query P_B source_activity_id after second fusion: %v", err)
	}
	if err := pool.QueryRow(ctx,
		`SELECT source_activity_id FROM activity_photos
		 WHERE activity_id = $1 AND file_hash = 'transitive-photo-c'`,
		m2ID,
	).Scan(&pcSourceID); err != nil {
		t.Fatalf("query P_C source_activity_id after second fusion: %v", err)
	}
	if pbSource2ID == nil || *pbSource2ID != actB {
		t.Errorf("after fuse(M1,C): P_B.source_activity_id: want %s (B), got %v", actB, pbSource2ID)
	}
	if pcSourceID == nil || *pcSourceID != actC {
		t.Errorf("after fuse(M1,C): P_C.source_activity_id: want %s (C), got %v", actC, pcSourceID)
	}

	// ── Step 3: Revert M2 ─────────────────────────────────────────────────────

	revertActivity(t, m2ID)
	t.Logf("Reverted M2=%s", m2ID)

	// After reverting M2:
	// — P_A is restored to A (activity_id = A).
	//   INCONSISTENCY NOTE (regression case): A still has parent_id = M1 (A is hidden under M1).
	//   The photo is not lost but it is attached to a hidden activity.
	//   This test DOCUMENTS the inconsistency — it is not an error in the current codebase.
	if got := countPhotosOf(t, actA); got != 1 {
		t.Errorf("after revert(M2): A photos: want 1 (P_A restored), got %d — "+
			"photo restore via source_activity_id failed", got)
	}
	// — P_B restored to B.
	if got := countPhotosOf(t, actB); got != 1 {
		t.Errorf("after revert(M2): B photos: want 1 (P_B restored), got %d", got)
	}
	// — P_C restored to C.
	if got := countPhotosOf(t, actC); got != 1 {
		t.Errorf("after revert(M2): C photos: want 1 (P_C restored), got %d", got)
	}
	// — source_activity_id cleared on restored photos.
	if got := photoSourceOf(t, actA); got != "" {
		t.Errorf("after revert(M2): P_A.source_activity_id: want NULL (cleared), got %s", got)
	}
	if got := photoSourceOf(t, actB); got != "" {
		t.Errorf("after revert(M2): P_B.source_activity_id: want NULL (cleared), got %s", got)
	}
	if got := photoSourceOf(t, actC); got != "" {
		t.Errorf("after revert(M2): P_C.source_activity_id: want NULL (cleared), got %s", got)
	}
	// — M2 no longer exists.
	var m2Exists bool
	if err := pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM activities WHERE id = $1)`, m2ID,
	).Scan(&m2Exists); err != nil {
		t.Fatalf("check M2 exists after revert: %v", err)
	}
	if m2Exists {
		t.Errorf("after revert(M2): M2 activity still exists — should have been deleted")
	}

	// — M1 STILL EXISTS with memberships intact.
	//   (Reverting M2 must not touch M1.)
	var m1MembershipCount int
	if err := pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM activity_fusion_memberships WHERE merged_id = $1`, m1ID,
	).Scan(&m1MembershipCount); err != nil {
		t.Fatalf("count M1 memberships after revert(M2): %v", err)
	}
	if m1MembershipCount == 0 {
		t.Errorf("after revert(M2): M1 memberships gone — reverting M2 must not affect M1")
	}
	t.Logf("after revert(M2): M1 memberships=%d (intact) — OK", m1MembershipCount)

	// — A is still hidden (parent_id = M1) because M1 was not reverted.
	//   This documents the regression case inconsistency: photo P_A is on A but A is hidden.
	var aParentID *string
	if err := pool.QueryRow(ctx,
		`SELECT parent_id FROM activities WHERE id = $1`, actA,
	).Scan(&aParentID); err != nil {
		t.Fatalf("check A parent_id after revert(M2): %v", err)
	}
	if !grouped && (aParentID == nil || *aParentID != m1ID) {
		t.Fatalf("after revert(M2): A should still be hidden under M1, got %v", aParentID)
	}
	var aStillSource bool
	if err := pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM activity_fusion_memberships WHERE merged_id = $1 AND source_id = $2)`, m1ID, actA,
	).Scan(&aStillSource); err != nil || !aStillSource || grouped && aParentID != nil {
		t.Fatalf("after revert(M2): A source of M1 = %v, parent %v, %v", aStillSource, aParentID, err)
	}

	// ── Step 4: Revert M1 ─────────────────────────────────────────────────────

	revertActivity(t, m1ID)
	t.Logf("Reverted M1=%s", m1ID)

	// After reverting M1:
	// — A visible (parent_id = NULL).
	var aParentAfterM1 *string
	if err := pool.QueryRow(ctx,
		`SELECT parent_id FROM activities WHERE id = $1`, actA,
	).Scan(&aParentAfterM1); err != nil {
		t.Fatalf("check A parent_id after revert(M1): %v", err)
	}
	if aParentAfterM1 != nil {
		t.Errorf("after revert(M1): A.parent_id: want NULL (visible), got %s", *aParentAfterM1)
	}
	// — B visible (parent_id = NULL).
	var bParentAfterM1 *string
	if err := pool.QueryRow(ctx,
		`SELECT parent_id FROM activities WHERE id = $1`, actB,
	).Scan(&bParentAfterM1); err != nil {
		t.Fatalf("check B parent_id after revert(M1): %v", err)
	}
	if bParentAfterM1 != nil {
		t.Errorf("after revert(M1): B.parent_id: want NULL (visible), got %s", *bParentAfterM1)
	}
	// — Photos stay on A and B (not re-hidden).
	if got := countPhotosOf(t, actA); got != 1 {
		t.Errorf("after revert(M1): A photos: want 1 (P_A, not moved), got %d", got)
	}
	if got := countPhotosOf(t, actB); got != 1 {
		t.Errorf("after revert(M1): B photos: want 1 (P_B, not moved), got %d", got)
	}
	// — M1 deleted.
	var m1Exists bool
	if err := pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM activities WHERE id = $1)`, m1ID,
	).Scan(&m1Exists); err != nil {
		t.Fatalf("check M1 exists after revert(M1): %v", err)
	}
	if m1Exists {
		t.Errorf("after revert(M1): M1 still exists — should have been deleted")
	}

	if grouped {
		expectPlainGroup(t, pool, group, actA, actB, actC)
	}

	t.Logf("Transitive fusion photo restore: A=%d photos, B=%d photos, C=%d photos — OK",
		countPhotosOf(t, actA), countPhotosOf(t, actB), countPhotosOf(t, actC))
}
