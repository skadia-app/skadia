package auth

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Every way to delete and to restore an account changes the leaderboard at once
// and makes the segments of the account due for new ranks and counts, as well as
// the numbers of what it wrote about.
func TestDeletingAndRestoringAnAccountRefreshesSegments(t *testing.T) {
	h, db := apiKeyTestHandler(t, nil)
	adminID, _ := insertAPIKeyTestUser(t, db, true)
	ownerID, _ := insertAPIKeyTestUser(t, db, false)
	userID, username := insertAPIKeyTestUser(t, db, false)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Pool.Exec(context.Background(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	segmentID, versionID, activityID := uuid.NewString(), uuid.NewString(), uuid.NewString()
	t.Cleanup(func() {
		exec(`DELETE FROM target_user_content WHERE user_id = $1`, userID)
		exec(`DELETE FROM segment_efforts WHERE segment_id = $1`, segmentID)
		exec(`DELETE FROM segments WHERE id = $1`, segmentID)
		exec(`DELETE FROM counting_changes WHERE user_id = $1`, userID)
	})
	exec(`INSERT INTO segments (id, created_by, name, sport_group, segment_type, visibility)
		VALUES ($1, $2, 'Test course', 'bike', 'standard', 'public')`, segmentID, ownerID)
	exec(`INSERT INTO segment_versions (id, segment_id, version_number, track, valid_from, valid_from_at, created_by)
		VALUES ($1, $2, 1, ST_GeomFromText('LINESTRING(10 0, 10.02 0)', 4326), CURRENT_DATE, NULL, $3)`, versionID, segmentID, ownerID)
	exec(`INSERT INTO activities (id, user_id, sport_type, sub_type, started_at, file_hash, visibility)
		VALUES ($1::uuid, $2, 'cycling', 'mountain', '2026-05-14 09:30Z', $1::text, 'public')`, activityID, userID)
	exec(`INSERT INTO segment_efforts (segment_id, segment_version_id, activity_id, user_id, started_at, elapsed_time_s, sport_type, sub_type)
		VALUES ($1, $2, $3, $4, '2026-05-14 09:31Z', 60, 'cycling', 'mountain')`, segmentID, versionID, activityID, userID)
	exec(`INSERT INTO target_user_content (overlay_subject_kind, subject_id, target_version_id, user_id, content_kind, payload, visibility)
		VALUES ('course', $1, $2, $3, 'comment', '{"text":"Test"}', 'public')`, segmentID, versionID, userID)
	wantSummary := "course " + segmentID + " " + versionID

	token := "synthetic-cancel-token-" + userID
	if err := db.CreateEmailToken(t.Context(), uuid.MustParse(userID), HashToken(token), "cancel_deletion", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		name    string
		handler http.HandlerFunc
		actor   string
		admin   bool
		body    string
		shown   int
	}{
		{"delete own account", h.DeleteAccount, userID, false, `{"confirmation":"ACCOUNT LÖSCHEN"}`, 0},
		{"cancel deletion", h.CancelDeletion, "", false, `{"token":"` + token + `"}`, 1},
		{"admin deletes", h.AdminDeleteUser, adminID, true, fmt.Sprintf(`{"confirm":%q}`, username), 0},
		{"admin restores", h.AdminRestoreUser, adminID, true, ``, 1},
	} {
		exec(`DELETE FROM counting_changes WHERE user_id = $1`, userID)
		request := withChiParams(withSessionUser(httptest.NewRequest(http.MethodPost, "/", strings.NewReader(step.body)), step.actor, step.admin), "id", userID)
		response := httptest.NewRecorder()
		step.handler(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", step.name, response.Code, response.Body.String())
		}
		batch, err := db.LoadCountingBatch(t.Context(), userID, 10)
		if err != nil {
			t.Fatal(err)
		}
		efforts, err := db.GetSegmentLeaderboardWithQuery(t.Context(), model.SegmentLeaderboardQuery{SegmentID: segmentID})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(batch.SegmentIDs, []string{segmentID}) || len(efforts) != step.shown {
			t.Errorf("%s: segments %v are due, %d efforts shown; want %s and %d", step.name, batch.SegmentIDs, len(efforts), segmentID, step.shown)
		}
		if len(batch.Summaries) != 1 || batch.Summaries[0].String() != wantSummary {
			t.Errorf("%s: summaries %v are due, want %s", step.name, batch.Summaries, wantSummary)
		}
	}
}
