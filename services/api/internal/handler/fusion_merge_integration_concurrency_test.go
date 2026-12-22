package handler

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
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/dbutil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// ─── Test: Concurrent FusionMerge for the same user ──────────────────────────

// TestFusionMergeConcurrentSameUser verifies that the advisory lock + preflight
// check prevent two parallel FusionMerge calls for the same user from both
// succeeding.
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
	setFusionTestWindows(t, db, base, actA, actB)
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
	setFusionTestWindows(t, db, base, actA, actB, actC)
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
	setFusionTestWindows(t, db, base, actA, actB)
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
	setFusionTestWindows(t, db, base, actA, actB)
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
