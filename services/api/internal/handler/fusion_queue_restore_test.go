package handler

import (
	"net/http"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

// dismissedFusionPair stores a pair of two new recordings that the user dismissed.
func dismissedFusionPair(t *testing.T, h *Handler, userID string) (string, string) {
	t.Helper()
	a, b := insertMinimalActivity(t, h.DB, userID), insertMinimalActivity(t, h.DB, userID)
	insertFusionPair(t, h.DB, userID, a, b)
	if code := dismissRequest(t, h, userID, a, b); code != http.StatusNoContent {
		t.Fatalf("dismiss: status = %d", code)
	}
	assertFusionPairDismissed(t, h.DB, userID, a, b, true)
	return a, b
}

func assertFusionPairDismissed(t *testing.T, db *database.DB, userID, a, b string, want bool) {
	t.Helper()
	pair, ok := storedFusionCandidates(t, db, userID)[fusionPairKey(a, b)]
	if !ok || pair.Dismissed != want {
		t.Fatalf("pair stored = %v, dismissed = %v, want dismissed = %v", ok, pair.Dismissed, want)
	}
}

func restoreRequest(t *testing.T, h *Handler, userID, a, b string, want int) {
	t.Helper()
	if rr := postFusionPair(h.RestoreFusionCandidate, userID, fusionPairBody(a, b)); rr.Code != want {
		t.Fatalf("restore: status = %d, want %d; body = %s", rr.Code, want, rr.Body)
	}
}

// openFusionPairs lists what the queue offers.
func openFusionPairs(t *testing.T, db *database.DB, userID string) []database.FusionCandidateRow {
	t.Helper()
	rows, err := db.GetCachedFusionCandidates(t.Context(), userID, 50)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// The pair is in the queue again. A second request, for example from another
// window, changes nothing and succeeds too.
func TestRestoreFusionCandidate(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	userID := insertTestUser(t, pool)
	a, b := dismissedFusionPair(t, h, userID)
	otherA, otherB := dismissedFusionPair(t, h, userID)
	if open := openFusionPairs(t, h.DB, userID); len(open) != 0 {
		t.Fatalf("queue before = %+v, want nothing", open)
	}
	for range 2 {
		restoreRequest(t, h, userID, a, b, http.StatusNoContent)
		open := openFusionPairs(t, h.DB, userID)
		if len(open) != 1 || fusionPairKey(open[0].ActivityIDA, open[0].ActivityIDB) != fusionPairKey(a, b) {
			t.Fatalf("queue = %+v, want the restored pair only", open)
		}
	}
	assertFusionPairDismissed(t, h.DB, userID, otherA, otherB, true)
}

// The IDs name the recordings in any order and case. They first differ in a
// letter, and in the order of text an upper-case B comes before a lower-case a.
func TestRestoreFusionCandidate_AnySpelling(t *testing.T) {
	const smaller, larger = "a0000000-0000-4000-8000-000000000001", "b0000000-0000-4000-8000-000000000001"
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	userID := insertTestUser(t, pool)
	execFusionTestSQL(t, h.DB, `INSERT INTO activities (id, user_id, sport_type, started_at)
		SELECT id, $1, 'cycling', '2026-05-04T09:00:00Z' FROM unnest($2::uuid[]) AS id`, userID, []string{smaller, larger})
	insertFusionPair(t, h.DB, userID, smaller, larger)
	for _, tc := range []struct{ name, first, second string }{
		{"smaller first", smaller, larger},
		{"larger first", larger, smaller},
		{"smaller in upper case first", strings.ToUpper(smaller), larger},
		{"smaller in upper case last", larger, strings.ToUpper(smaller)},
		{"larger in upper case last", smaller, strings.ToUpper(larger)},
		{"larger in upper case first", strings.ToUpper(larger), smaller},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if code := dismissRequest(t, h, userID, tc.first, tc.second); code != http.StatusNoContent {
				t.Fatalf("dismiss: status = %d", code)
			}
			assertFusionPairDismissed(t, h.DB, userID, smaller, larger, true)
			restoreRequest(t, h, userID, tc.first, tc.second, http.StatusNoContent)
			assertFusionPairDismissed(t, h.DB, userID, smaller, larger, false)
		})
	}
}

// Both routes find the pair in every spelling of an ID that they accept.
func TestFusionPairRequest_UUIDSpellings(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	userID := insertTestUser(t, pool)
	for name, spell := range map[string]func(id string) string{
		"URN":             func(id string) string { return "urn:uuid:" + id },
		"braces":          func(id string) string { return "{" + id + "}" },
		"without hyphens": func(id string) string { return strings.ReplaceAll(id, "-", "") },
	} {
		t.Run(name, func(t *testing.T) {
			a, b := insertMinimalActivity(t, h.DB, userID), insertMinimalActivity(t, h.DB, userID)
			insertFusionPair(t, h.DB, userID, a, b)
			if code := dismissRequest(t, h, userID, spell(a), spell(b)); code != http.StatusNoContent {
				t.Fatalf("dismiss: status = %d", code)
			}
			assertFusionPairDismissed(t, h.DB, userID, a, b, true)
			restoreRequest(t, h, userID, spell(a), spell(b), http.StatusNoContent)
			assertFusionPairDismissed(t, h.DB, userID, a, b, false)
		})
	}
}

func TestRestoreFusionCandidate_DeletedRecording(t *testing.T) {
	pool := fusionTestPool(t)
	t.Cleanup(shutdown.Reset)
	h := newTestHandler(t, pool)
	userID := insertTestUser(t, pool)
	a, b := dismissedFusionPair(t, h, userID)
	if err := h.DB.DeleteActivity(t.Context(), userID, b); err != nil {
		t.Fatal(err)
	}
	restoreRequest(t, h, userID, a, b, http.StatusNotFound)
}

// Both recordings can have got into a group since the pair was dismissed. The
// queue then does not list it, and with only one of them in a group it names
// that group.
func TestRestoreFusionCandidate_GroupedMeanwhile(t *testing.T) {
	pool := fusionTestPool(t)
	t.Cleanup(shutdown.Reset)
	h := newTestHandler(t, pool)
	userID := insertTestUser(t, pool)
	for _, both := range []bool{true, false} {
		a, b := dismissedFusionPair(t, h, userID)
		members := []string{a, insertMinimalActivity(t, h.DB, userID)}
		if both {
			members = append(members, b)
		}
		group, err := h.DB.CreateRecordingGroup(t.Context(), userID, members, "", "")
		if err != nil {
			t.Fatal(err)
		}
		restoreRequest(t, h, userID, a, b, http.StatusNoContent)
		assertFusionPairDismissed(t, h.DB, userID, a, b, false)
		open := openFusionPairs(t, h.DB, userID)
		if both {
			if len(open) != 0 {
				t.Errorf("queue = %+v, want no pair within one group", open)
			}
			continue
		}
		if len(open) != 1 {
			t.Fatalf("queue = %+v, want the pair", open)
		}
		groupOfA, groupOfB := open[0].GroupIDA, open[0].GroupIDB
		if open[0].ActivityIDA != a {
			groupOfA, groupOfB = groupOfB, groupOfA
		}
		if groupOfA == nil || *groupOfA != group.ID || groupOfB != nil {
			t.Errorf("groups of the pair = %v, %v, want only that of the first recording", groupOfA, groupOfB)
		}
	}
}

// A user neither dismisses nor restores a pair of another user, and the answer
// does not tell that it exists.
func TestRestoreFusionCandidate_CrossUser(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	owner, other := insertTestUser(t, pool), insertTestUser(t, pool)
	a, b := dismissedFusionPair(t, h, owner)

	restoreRequest(t, h, other, a, b, http.StatusNotFound)
	assertFusionPairDismissed(t, h.DB, owner, a, b, true)
	restoreRequest(t, h, owner, a, b, http.StatusNoContent)
	assertFusionPairDismissed(t, h.DB, owner, a, b, false)

	if code := dismissRequest(t, h, other, a, b); code != http.StatusNoContent {
		t.Fatalf("dismiss by another user: status = %d", code)
	}
	assertFusionPairDismissed(t, h.DB, owner, a, b, false)
}
