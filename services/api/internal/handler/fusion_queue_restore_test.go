package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

// dismissedFusionPair stores a pair of two new recordings that the user dismissed.
func dismissedFusionPair(t *testing.T, h *Handler, userID string) (string, string) {
	t.Helper()
	a, b := insertMinimalActivity(t, h.DB, userID), insertMinimalActivity(t, h.DB, userID)
	insertFusionPair(t, h.DB, userID, a, b)
	if code := dismissRequest(t, h, userID, a, b); code != http.StatusOK {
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
			if code := dismissRequest(t, h, userID, tc.first, tc.second); code != http.StatusOK {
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
			if code := dismissRequest(t, h, userID, spell(a), spell(b)); code != http.StatusOK {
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

func TestRestoreFusionCandidate_NewerDecision(t *testing.T) {
	for _, action := range []string{"another dismissal", "dissolve group"} {
		t.Run(action, func(t *testing.T) {
			pool := fusionTestPool(t)
			t.Cleanup(shutdown.Reset)
			h := newTestHandler(t, pool)
			user := insertTestUser(t, pool)
			a, b, stamp := dismissWithStamp(t, h, user)
			if action == "another dismissal" {
				restoreRequest(t, h, user, a, b, http.StatusNoContent)
				dismissRequest(t, h, user, a, b)
			} else {
				group, err := h.DB.CreateRecordingGroup(t.Context(), user, []string{a, b}, "", "")
				if err != nil {
					t.Fatal(err)
				}
				if err := h.DB.DissolveRecordingGroup(t.Context(), user, group.ID); err != nil {
					t.Fatal(err)
				}
			}
			body := restoreBody(a, b, stamp)
			if rr := postFusionPair(h.RestoreFusionCandidate, user, body); rr.Code != http.StatusConflict {
				t.Errorf("stale restore: %d %s", rr.Code, rr.Body)
			}
			assertFusionPairDismissed(t, h.DB, user, a, b, true)
		})
	}
}

func TestRestoreFusionCandidate_NegativeComparison(t *testing.T) {
	h, db, user := fusionIncrementalSetup(t)
	pair := fusionDays(t, db, user, 1)[0]
	runFusionJob(t, h, user)
	a, b := pair[0], pair[1]
	dismissRequest(t, h, user, a, b)
	assertFusionPairDismissed(t, db, user, a, b, true)
	if err := db.RequestFusionRescan(t.Context(), user); err != nil {
		t.Fatal(err)
	}
	h.fusionCompare = func(context.Context, string, string) (*importer.FusionCandidate, error) { return nil, nil }
	runFusionJob(t, h, user)
	assertFusionPairDismissed(t, db, user, a, b, true)
	restoreRequest(t, h, user, a, b, http.StatusNoContent)
	if len(openFusionPairs(t, db, user)) != 0 {
		t.Fatal("undo reopened a disproved match")
	}
}

// Without a stored comparison nobody knows whether the pair still matches. It
// must not be open meanwhile, because automatic grouping reads open pairs.
func TestRestoreFusionCandidate_WithoutComparison(t *testing.T) {
	for _, tc := range []struct {
		name    string
		matches bool
		err     error
		open    int
	}{
		{"still matches", true, nil, 1},
		{"no longer matches", false, nil, 0},
		{"cannot be compared", false, &pgconn.PgError{Code: "22003"}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, db, user := fusionIncrementalSetup(t)
			pair := fusionDays(t, db, user, 1)[0]
			runFusionJob(t, h, user)
			stale := func() bool {
				t.Helper()
				state, err := db.GetFusionCacheState(t.Context(), user)
				if err != nil {
					t.Fatal(err)
				}
				return state.Stale
			}
			dismissRequest(t, h, user, pair[0], pair[1])
			restoreRequest(t, h, user, pair[0], pair[1], http.StatusNoContent)
			if stale() || len(openFusionPairs(t, db, user)) != 1 {
				t.Fatal("a confirmed pair was not simply reopened")
			}
			dismissRequest(t, h, user, pair[0], pair[1])
			execFusionTestSQL(t, db, `DELETE FROM fusion_pair_checks WHERE user_id = $1`, user)
			restoreRequest(t, h, user, pair[0], pair[1], http.StatusNoContent)
			if !stale() || len(openFusionPairs(t, db, user)) != 0 {
				t.Fatal("the pair is open without a comparison, or none was requested")
			}
			if !tc.matches {
				h.fusionCompare = func(context.Context, string, string) (*importer.FusionCandidate, error) { return nil, tc.err }
			}
			runFusionJob(t, h, user)
			if got := len(openFusionPairs(t, db, user)); got != tc.open {
				t.Fatalf("open pairs = %d, want %d", got, tc.open)
			}
		})
	}
}

// An undo that meets a locked users row changes nothing and can be repeated.
func TestRestoreFusionCandidate_RetryAfterLockTimeout(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	user := insertTestUser(t, pool)
	a, b, stamp := dismissWithStamp(t, h, user)
	execFusionTestSQL(t, h.DB, `DELETE FROM fusion_pair_checks WHERE user_id = $1`, user)
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background()) //nolint:errcheck
	if _, err := tx.Exec(t.Context(), `SELECT FROM users WHERE id = $1 FOR UPDATE`, user); err != nil {
		t.Fatal(err)
	}
	body := restoreBody(a, b, stamp)
	if rr := postFusionPair(h.RestoreFusionCandidate, user, body); rr.Code != http.StatusInternalServerError {
		t.Fatalf("restore under a lock: %d %s", rr.Code, rr.Body)
	}
	assertFusionPairDismissed(t, h.DB, user, a, b, true)
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if rr := postFusionPair(h.RestoreFusionCandidate, user, body); rr.Code != http.StatusNoContent {
		t.Fatalf("repeated restore: %d %s", rr.Code, rr.Body)
	}
	if state, err := h.DB.GetFusionCacheState(t.Context(), user); err != nil || !state.Stale {
		t.Fatalf("stale = %v, error = %v, want a requested comparison", state.Stale, err)
	}
}

func dismissWithStamp(t *testing.T, h *Handler, user string) (string, string, string) {
	t.Helper()
	a, b := insertMinimalActivity(t, h.DB, user), insertMinimalActivity(t, h.DB, user)
	insertFusionPair(t, h.DB, user, a, b)
	rr := postFusionPair(h.DismissFusionCandidate, user, fusionPairBody(a, b))
	var result struct {
		Stamp string `json:"dismissed_at"`
	}
	if rr.Code != http.StatusOK || json.Unmarshal(rr.Body.Bytes(), &result) != nil || result.Stamp == "" {
		t.Fatalf("dismiss: %d %s", rr.Code, rr.Body)
	}
	return a, b, result.Stamp
}

func restoreBody(a, b, stamp string) string {
	return strings.TrimSuffix(fusionPairBody(a, b), "}") + `,"dismissed_at":"` + stamp + `"}`
}

func TestRestoreFusionCandidate_ExactDecision(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	user, other := insertTestUser(t, pool), insertTestUser(t, pool)
	a, b, stamp := dismissWithStamp(t, h, user)
	if rr := postFusionPair(h.DismissFusionCandidate, user, fusionPairBody(b, a)); rr.Code != http.StatusNoContent || rr.Body.Len() != 0 {
		t.Fatal("a repeated dismissal returned an undo token")
	}
	body := restoreBody(b, a, stamp)
	if rr := postFusionPair(h.RestoreFusionCandidate, other, body); rr.Code != http.StatusNotFound {
		t.Fatalf("other account: %d", rr.Code)
	}
	when, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil {
		t.Fatal(err)
	}
	if rr := postFusionPair(h.RestoreFusionCandidate, user, restoreBody(a, b, when.Add(time.Microsecond).Format(time.RFC3339Nano))); rr.Code != http.StatusConflict {
		t.Fatalf("different microsecond: %d", rr.Code)
	}
	for _, invalid := range []string{`null`, `""`, `"broken"`, `123`} {
		if rr := postFusionPair(h.RestoreFusionCandidate, user, strings.Replace(body, `"`+stamp+`"`, invalid, 1)); rr.Code != http.StatusBadRequest {
			t.Errorf("invalid timestamp %s: %d", invalid, rr.Code)
		}
	}
	assertFusionPairDismissed(t, h.DB, user, a, b, true)
	for range 2 {
		if rr := postFusionPair(h.RestoreFusionCandidate, user, body); rr.Code != http.StatusNoContent {
			t.Fatalf("original decision: %d %s", rr.Code, rr.Body)
		}
	}
	assertFusionPairDismissed(t, h.DB, user, a, b, false)
}
