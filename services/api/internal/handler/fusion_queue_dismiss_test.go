package handler

// fusion_queue_dismiss_test.go — Integration tests for DismissFusionCandidate.
//
// Requires TEST_DATABASE_URL to be set; the whole suite is skipped otherwise.
//
// Tests:
//   - TestDismissFusionCandidate — basic dismiss flow + DB assertion
//   - TestDismissFusionCandidate_CanonicalOrdering — sending B,A normalises to A,B
//   - TestDismissFusionCandidate_Idempotent — second dismiss → 204, dismissed_at unchanged
//   - TestDismissFusionCandidate_FilteredFromQueue — dismissed pair absent from GetCachedFusionCandidates
//   - TestFusionPairRequest_Invalid — status and text for every broken request
//   - TestDissolveRecordingGroup_DismissesWithTheGroup — a failed dissolve dismisses no pair

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

// postFusionPair sends body to a handler for one pair of recordings.
func postFusionPair(serve http.HandlerFunc, userID, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/fusion-candidates", strings.NewReader(body))
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID))
	rr := httptest.NewRecorder()
	serve(rr, req)
	return rr
}

func fusionPairBody(a, b string) string {
	return `{"activity_id_a":"` + a + `","activity_id_b":"` + b + `"}`
}

// insertFusionPair stores two recordings of a user as an open pair.
func insertFusionPair(t *testing.T, db *database.DB, userID, a, b string) {
	t.Helper()
	execFusionTestSQL(t, db, `INSERT INTO fusion_candidates (user_id, activity_id_a, activity_id_b, overlap_percent)
		VALUES ($1, $2, $3, 85)`, userID, min(a, b), max(a, b))
	execFusionTestSQL(t, db, `INSERT INTO fusion_pair_checks (user_id, activity_id_a, activity_id_b, fingerprint, is_candidate)
		VALUES ($1, $2, $3, 'test', true)`, userID, min(a, b), max(a, b))
}

// dismissRequest calls DismissFusionCandidate with the given IDs and returns the response code.
func dismissRequest(t *testing.T, h *Handler, userID, a, b string) int {
	t.Helper()
	return postFusionPair(h.DismissFusionCandidate, userID, fusionPairBody(a, b)).Code
}

// TestDismissFusionCandidate verifies the happy path: POST with A,B → 200
// and dismissed_at is set in the DB.
func TestDismissFusionCandidate(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}

	userID := insertTestUser(t, pool)
	aID := insertMinimalActivity(t, db, userID)
	bID := insertMinimalActivity(t, db, userID)

	// Canonical ordering: ensure a < b
	cA, cB := aID, bID
	if cA > cB {
		cA, cB = cB, cA
	}

	// Insert fusion_candidates row.
	_, err := pool.Exec(ctx, `
		INSERT INTO fusion_candidates (user_id, activity_id_a, activity_id_b, overlap_percent, field_richness_a, field_richness_b, time_diff_sec)
		VALUES ($1, $2, $3, 85.0, 10, 8, 30.0)
	`, userID, cA, cB)
	if err != nil {
		t.Fatalf("insert fusion_candidates: %v", err)
	}

	h := &Handler{DB: db}
	code := dismissRequest(t, h, userID, cA, cB)
	if code != http.StatusOK {
		t.Fatalf("expected 200, got %d", code)
	}

	// Verify dismissed_at is non-NULL.
	var dismissedAt *time.Time
	err = pool.QueryRow(ctx, `
		SELECT dismissed_at FROM fusion_candidates
		WHERE user_id = $1 AND activity_id_a = $2 AND activity_id_b = $3
	`, userID, cA, cB).Scan(&dismissedAt)
	if err != nil {
		t.Fatalf("query dismissed_at: %v", err)
	}
	if dismissedAt == nil {
		t.Fatal("expected dismissed_at to be set, got NULL")
	}
}

// TestDismissFusionCandidate_CanonicalOrdering verifies that sending IDs in
// reverse order (B, A) dismisses the same row (canonical A < B normalisation).
func TestDismissFusionCandidate_CanonicalOrdering(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}

	userID := insertTestUser(t, pool)
	aID := insertMinimalActivity(t, db, userID)
	bID := insertMinimalActivity(t, db, userID)

	cA, cB := aID, bID
	if cA > cB {
		cA, cB = cB, cA
	}

	_, err := pool.Exec(ctx, `
		INSERT INTO fusion_candidates (user_id, activity_id_a, activity_id_b, overlap_percent, field_richness_a, field_richness_b, time_diff_sec)
		VALUES ($1, $2, $3, 75.0, 5, 6, 60.0)
	`, userID, cA, cB)
	if err != nil {
		t.Fatalf("insert fusion_candidates: %v", err)
	}

	h := &Handler{DB: db}
	// Send in reversed order: B, A — handler must normalise to canonical A, B.
	code := dismissRequest(t, h, userID, cB, cA)
	if code != http.StatusOK {
		t.Fatalf("expected 200, got %d", code)
	}

	var dismissedAt *time.Time
	err = pool.QueryRow(ctx, `
		SELECT dismissed_at FROM fusion_candidates
		WHERE user_id = $1 AND activity_id_a = $2 AND activity_id_b = $3
	`, userID, cA, cB).Scan(&dismissedAt)
	if err != nil {
		t.Fatalf("query dismissed_at: %v", err)
	}
	if dismissedAt == nil {
		t.Fatal("canonical ordering: expected dismissed_at to be set after reversed-order dismiss, got NULL")
	}
}

// TestDismissFusionCandidate_Idempotent verifies that calling dismiss twice
// returns 204 on the second request and keeps the time of the first dismissal.
func TestDismissFusionCandidate_Idempotent(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}

	userID := insertTestUser(t, pool)
	aID := insertMinimalActivity(t, db, userID)
	bID := insertMinimalActivity(t, db, userID)

	cA, cB := aID, bID
	if cA > cB {
		cA, cB = cB, cA
	}

	_, err := pool.Exec(ctx, `
		INSERT INTO fusion_candidates (user_id, activity_id_a, activity_id_b, overlap_percent, field_richness_a, field_richness_b, time_diff_sec)
		VALUES ($1, $2, $3, 90.0, 12, 9, 15.0)
	`, userID, cA, cB)
	if err != nil {
		t.Fatalf("insert fusion_candidates: %v", err)
	}

	h := &Handler{DB: db}

	// First dismiss.
	code1 := dismissRequest(t, h, userID, cA, cB)
	if code1 != http.StatusOK {
		t.Fatalf("first dismiss: expected 200, got %d", code1)
	}

	// Record dismissed_at after first dismiss.
	var firstDismissedAt time.Time
	err = pool.QueryRow(ctx, `
		SELECT dismissed_at FROM fusion_candidates
		WHERE user_id = $1 AND activity_id_a = $2 AND activity_id_b = $3
	`, userID, cA, cB).Scan(&firstDismissedAt)
	if err != nil {
		t.Fatalf("query dismissed_at after first dismiss: %v", err)
	}

	// Second dismiss — returns 204 (idempotent).
	code2 := dismissRequest(t, h, userID, cA, cB)
	if code2 != http.StatusNoContent {
		t.Fatalf("second dismiss (idempotent): expected 204, got %d", code2)
	}

	var secondDismissedAt time.Time
	err = pool.QueryRow(ctx, `
		SELECT dismissed_at FROM fusion_candidates
		WHERE user_id = $1 AND activity_id_a = $2 AND activity_id_b = $3
	`, userID, cA, cB).Scan(&secondDismissedAt)
	if err != nil {
		t.Fatalf("query dismissed_at after second dismiss: %v", err)
	}
	if !secondDismissedAt.Equal(firstDismissedAt) {
		t.Fatalf("second dismiss changed dismissed_at from %v to %v", firstDismissedAt, secondDismissedAt)
	}
}

// TestDismissFusionCandidate_FilteredFromQueue verifies that after dismissal,
// GetCachedFusionCandidates no longer returns the pair.
func TestDismissFusionCandidate_FilteredFromQueue(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}

	userID := insertTestUser(t, pool)
	aID := insertMinimalActivity(t, db, userID)
	bID := insertMinimalActivity(t, db, userID)

	cA, cB := aID, bID
	if cA > cB {
		cA, cB = cB, cA
	}

	_, err := pool.Exec(ctx, `
		INSERT INTO fusion_candidates (user_id, activity_id_a, activity_id_b, overlap_percent, field_richness_a, field_richness_b, time_diff_sec)
		VALUES ($1, $2, $3, 80.0, 7, 7, 45.0)
	`, userID, cA, cB)
	if err != nil {
		t.Fatalf("insert fusion_candidates: %v", err)
	}

	// Before dismiss: pair should appear in the queue.
	before, err := db.GetCachedFusionCandidates(ctx, userID, 50)
	if err != nil {
		t.Fatalf("GetCachedFusionCandidates before dismiss: %v", err)
	}
	found := false
	for _, row := range before {
		if row.ActivityIDA == cA && row.ActivityIDB == cB {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("pair not found in queue before dismiss")
	}

	h := &Handler{DB: db}
	code := dismissRequest(t, h, userID, cA, cB)
	if code != http.StatusOK {
		t.Fatalf("dismiss: expected 200, got %d", code)
	}

	// After dismiss: pair must NOT appear in the queue.
	after, err := db.GetCachedFusionCandidates(ctx, userID, 50)
	if err != nil {
		t.Fatalf("GetCachedFusionCandidates after dismiss: %v", err)
	}
	for _, row := range after {
		if row.ActivityIDA == cA && row.ActivityIDB == cB {
			t.Fatal("dismissed pair still appears in GetCachedFusionCandidates — filter not working")
		}
	}
}

// TestFusionPairRequest_Invalid checks status and text of the answer to every
// broken request. None of them reaches the database.
func TestFusionPairRequest_Invalid(t *testing.T) {
	h := &Handler{}
	id := uuid.NewString()
	for _, tc := range []struct {
		name, body    string
		status        int
		title, detail string
	}{
		{"both IDs empty", fusionPairBody("", ""), http.StatusBadRequest, "Bad Request", "activity_id_a and activity_id_b required"},
		{"one ID missing", `{"activity_id_a":"` + id + `"}`, http.StatusBadRequest, "Bad Request", "activity_id_a and activity_id_b required"},
		{"first ID invalid", fusionPairBody("not-a-uuid", id), http.StatusBadRequest, "Bad Request", "activity_id_a not a valid UUID"},
		{"second ID invalid", fusionPairBody(id, "not-a-uuid"), http.StatusBadRequest, "Bad Request", "activity_id_b not a valid UUID"},
		{"broken JSON", `{"activity_id_a":`, http.StatusBadRequest, "Bad Request", "invalid JSON body"},
		{"too large", fusionPairBody(strings.Repeat("x", 1024), id), http.StatusRequestEntityTooLarge, "Too Large", "body exceeds 1 KiB limit"},
	} {
		for route, serve := range map[string]http.HandlerFunc{"dismiss": h.DismissFusionCandidate, "restore": h.RestoreFusionCandidate} {
			t.Run(route+"/"+tc.name, func(t *testing.T) {
				rr := postFusionPair(serve, uuid.NewString(), tc.body)
				var problem model.ProblemDetail
				if err := json.Unmarshal(rr.Body.Bytes(), &problem); err != nil {
					t.Fatalf("decode answer %q: %v", rr.Body, err)
				}
				if rr.Code != tc.status || problem.Title != tc.title || problem.Detail != tc.detail {
					t.Errorf("answer = %d %q %q, want %d %q %q", rr.Code, problem.Title, problem.Detail, tc.status, tc.title, tc.detail)
				}
			})
		}
	}
}

// TestDismissFusionCandidate_CrossUser verifies that a dismiss request from user B
// does not affect user A's fusion_candidates row.
//
// dismiss is idempotent: if the row doesn't match (wrong user_id), the UPDATE
// simply hits 0 rows and returns 204. The key assertion is that user A's row
// still has dismissed_at = NULL afterwards.
func TestDismissFusionCandidate_CrossUser(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}

	// User A owns the candidate pair.
	userA := insertTestUser(t, pool)
	a1 := insertMinimalActivity(t, db, userA)
	a2 := insertMinimalActivity(t, db, userA)

	cA, cB := a1, a2
	if cA > cB {
		cA, cB = cB, cA
	}

	_, err := pool.Exec(ctx, `
		INSERT INTO fusion_candidates (user_id, activity_id_a, activity_id_b, overlap_percent, field_richness_a, field_richness_b, time_diff_sec)
		VALUES ($1, $2, $3, 88.0, 9, 7, 20.0)
	`, userA, cA, cB)
	if err != nil {
		t.Fatalf("insert fusion_candidates for userA: %v", err)
	}

	// User B attempts to dismiss user A's pair.
	userB := insertTestUser(t, pool)
	h := &Handler{DB: db}
	code := dismissRequest(t, h, userB, cA, cB)
	// Must return 204 (idempotent from B's perspective — no matching row).
	if code != http.StatusNoContent {
		t.Fatalf("cross-user dismiss: expected 204, got %d", code)
	}

	// User A's row must still have dismissed_at = NULL.
	var dismissedAt *time.Time
	err = pool.QueryRow(ctx, `
		SELECT dismissed_at FROM fusion_candidates
		WHERE user_id = $1 AND activity_id_a = $2 AND activity_id_b = $3
	`, userA, cA, cB).Scan(&dismissedAt)
	if err != nil {
		t.Fatalf("cross-user check: query dismissed_at: %v", err)
	}
	if dismissedAt != nil {
		t.Fatal("cross-user isolation violated: user A's row was dismissed by user B")
	}
}

// Dissolving a group dismisses the pairs of its members in the transaction that
// deletes the group: when that fails, the pairs stay open.
func TestDissolveRecordingGroup_DismissesWithTheGroup(t *testing.T) {
	pool := fusionTestPool(t)
	t.Cleanup(shutdown.Reset)
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)
	members := []string{insertMinimalActivity(t, db, userID), insertMinimalActivity(t, db, userID), insertMinimalActivity(t, db, userID)}
	insertFusionPair(t, db, userID, members[0], members[1])
	insertFusionPair(t, db, userID, members[1], members[2])
	group, err := db.CreateRecordingGroup(t.Context(), userID, members, members[0], "")
	if err != nil {
		t.Fatal(err)
	}
	failing := &database.DB{Pool: hookedTestPool(t, queryHook{
		text: "DELETE FROM recording_groups",
		fail: func(string) bool { return true },
	})}

	for _, tc := range []struct {
		name      string
		db        *database.DB
		dismissed bool
	}{{"failed", failing, false}, {"done", db, true}} {
		if err := tc.db.DissolveRecordingGroup(t.Context(), userID, group.ID); (err == nil) != tc.dismissed {
			t.Fatalf("%s: err = %v", tc.name, err)
		}
		pairs := storedFusionCandidates(t, db, userID)
		if len(pairs) != 2 {
			t.Fatalf("%s: pairs = %v, want both", tc.name, pairs)
		}
		for key, pair := range pairs {
			if pair.Dismissed != tc.dismissed {
				t.Errorf("%s: pair %s dismissed = %v", tc.name, key, pair.Dismissed)
			}
		}
	}
}
