package handler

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
)

func insertReviewActivity(t *testing.T, h *Handler, userID string, data model.ActivityData) string {
	t.Helper()
	if data.StartedAt.IsZero() {
		data.StartedAt = time.Date(2026, 5, 30, 8, 15, 0, 0, time.UTC)
	}
	activity, err := h.DB.InsertActivity(t.Context(), userID, &data)
	if err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	if _, err := h.DB.Pool.Exec(t.Context(), `UPDATE activities SET title = NULLIF($2, '') WHERE id = $1`, activity.ID, data.Title); err != nil {
		t.Fatal(err)
	}
	return activity.ID
}

func queueReviewItem(t *testing.T, h *Handler, userID, queueType string, metadata map[string]any) string {
	t.Helper()
	id, err := h.DB.CreateImportQueueItem(t.Context(), database.ImportQueueItem{
		UserID: userID, QueueType: queueType, OriginalFilename: "synthetic.fit", Metadata: metadata,
	})
	if err != nil {
		t.Fatalf("insert queue item: %v", err)
	}
	return id
}

func listImportQueueReviews(t *testing.T, h *Handler, userID string) (map[string]importQueueReview, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/import-queue", nil)
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID))
	rec := httptest.NewRecorder()
	h.ListImportQueue(rec, req)
	var list []importQueueReview
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("list queue: %d %s (%v)", rec.Code, rec.Body, err)
	}
	reviews := make(map[string]importQueueReview, len(list))
	for _, review := range list {
		reviews[review.ID] = review
	}
	return reviews, rec.Body.String()
}

func TestImportQueueReviewDescribesTheActivity(t *testing.T) {
	h, user := sportConflictTestHandler(t)
	ride := insertReviewActivity(t, h, user, model.ActivityData{Title: "Synthetic ridge ride", SportType: "cycling", SubType: "mountain"})
	gym := insertReviewActivity(t, h, user, model.ActivityData{SportType: "training", IsIndoor: true, StartedAt: time.Date(2026, 5, 29, 17, 0, 0, 0, time.UTC)})
	if _, err := h.DB.Pool.Exec(t.Context(), `UPDATE activities SET has_gps = (id = $1::uuid), distance_m = 42100, avg_heart_rate = 131
		WHERE user_id = $2`, ride, user); err != nil {
		t.Fatal(err)
	}
	// The third point moves the line by less than the picture in the queue can
	// show. The gym activity has a stale track, which must not be shown.
	for _, id := range []string{ride, gym} {
		if _, err := h.DB.Pool.Exec(t.Context(), `INSERT INTO activity_tracks (activity_id, track_full, track_simplified, bbox, point_count)
			SELECT $1, l, l, ST_Envelope(l), 4 FROM ST_GeomFromText('LINESTRING(10 50, 10.1 50.05, 10.15 50.0255, 10.2 50)', 4326) l`, id); err != nil {
			t.Fatal(err)
		}
	}
	conflict := queueReviewItem(t, h, user, "sport_conflict", map[string]any{"activity_id": strings.ToUpper(ride), "platform_sport": "running"})
	duplicate := queueReviewItem(t, h, user, "duplicate", map[string]any{"duplicate_of": gym, "duplicate_of_title": "Gym"})

	reviews, _ := listImportQueueReviews(t, h, user)
	got := reviews[conflict].Activity
	if got == nil || got.ID != ride || got.Title == nil || *got.Title != "Synthetic ridge ride" || got.SportType != "cycling" || got.SubType == nil || *got.SubType != "mountain" ||
		got.DistanceM == nil || *got.DistanceM != 42100 || got.AvgHeartRate == nil || !got.HasGPS ||
		got.TrackGeoJSON == nil || *got.TrackGeoJSON != `{"type":"LineString","coordinates":[[10,50],[10.1,50.05],[10.2,50]]}` {
		t.Fatalf("conflict activity = %+v", got)
	}
	got = reviews[duplicate].Activity
	if got == nil || got.ID != gym || !got.IsIndoor || got.HasGPS || got.TrackGeoJSON != nil {
		t.Fatalf("duplicate activity = %+v", got)
	}
}

func TestImportQueueReviewIgnoresUnusableActivityIDs(t *testing.T) {
	h, user := sportConflictTestHandler(t)
	_, other := sportConflictTestHandler(t)
	const private = "Synthetic private title"
	foreign := insertReviewActivity(t, h, other, model.ActivityData{Title: private, SportType: "hiking"})

	ids := []string{
		queueReviewItem(t, h, user, "sport_conflict", map[string]any{"activity_id": foreign, "platform_sport": "running"}),
		queueReviewItem(t, h, user, "duplicate", map[string]any{"duplicate_of": foreign}),
		queueReviewItem(t, h, user, "duplicate", map[string]any{"duplicate_of": "not-a-uuid"}),
		queueReviewItem(t, h, user, "duplicate", map[string]any{"duplicate_of": 7}),
		queueReviewItem(t, h, user, "duplicate", map[string]any{"duplicate_of": uuid.NewString()}),
		queueReviewItem(t, h, user, "import_error", map[string]any{"activity_id": foreign}),
		queueReviewItem(t, h, user, "pdf_untyped", nil),
	}
	reviews, body := listImportQueueReviews(t, h, user)
	if len(reviews) != len(ids) || strings.Contains(body, private) {
		t.Fatalf("queue = %s", body)
	}
	for _, id := range ids {
		if reviews[id].Activity != nil {
			t.Errorf("item %s describes activity %+v", reviews[id].QueueType, reviews[id].Activity)
		}
	}
}

func sportQuestion(activityID, platform, platformSub, file, fileSub string) map[string]any {
	return map[string]any{
		"activity_id": activityID, "platform_source": "strava", "platform_sport": platform, "platform_sub_type": platformSub,
		"file_source": "fit", "file_sport": file, "file_sub_type": fileSub,
	}
}

func resolveSettled(t *testing.T, h *Handler, userID string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/import-queue/resolve-settled", nil)
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID))
	rec := httptest.NewRecorder()
	h.ResolveSettledSportConflicts(rec, req)
	return rec
}

func TestResolveSettledSportConflictsKeepsRealQuestions(t *testing.T) {
	h, user := sportConflictTestHandler(t)
	_, other := sportConflictTestHandler(t)
	ask := func(owner string, questions ...[4]string) string {
		id := insertReviewActivity(t, h, owner, model.ActivityData{SportType: "cycling", SubType: "road", SportConflictPending: true})
		for _, q := range questions {
			queueReviewItem(t, h, owner, "sport_conflict", sportQuestion(id, q[0], q[1], q[2], q[3]))
		}
		return id
	}
	same := [4]string{"cycling", "road", "cycling", "road"}
	conflict := [4]string{"running", "", "cycling", "road"}
	// The first activity was asked twice, so three entries are closed.
	settled := []string{ask(user, same, same), ask(user, [4]string{"cycling", "", "cycling", "road"})}
	contradicted := ask(user, conflict)
	mixed := ask(user, same, conflict)
	foreign := ask(other, same)
	// A question that names the activity of another account.
	orphan := queueReviewItem(t, h, user, "sport_conflict", sportQuestion(foreign, "cycling", "road", "cycling", "road"))

	reviews, _ := listImportQueueReviews(t, h, user)
	marked := 0
	for _, review := range reviews {
		if review.Settled {
			marked++
		}
	}
	if marked != 3 {
		t.Fatalf("%d items are marked as settled, want 3", marked)
	}

	for _, want := range []string{`{"resolved":3}`, `{"resolved":0}`} {
		if rec := resolveSettled(t, h, user); rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != want {
			t.Fatalf("resolve: %d %s, want %s", rec.Code, rec.Body, want)
		}
	}
	for id, wantPending := range map[string]bool{settled[0]: false, settled[1]: false, contradicted: true, mixed: true, foreign: true} {
		activity, err := h.DB.GetActivity(t.Context(), id)
		if err != nil || activity.SportConflictPending != wantPending || activity.SportTypeIsManual ||
			activity.SportType != "cycling" || activity.SubType == nil || *activity.SubType != "road" {
			t.Errorf("activity %+v (%v), want pending %v and an unchanged sport", activity, err, wantPending)
		}
	}
	reviews, _ = listImportQueueReviews(t, h, user)
	if _, ok := reviews[orphan]; !ok || len(reviews) != 4 {
		t.Fatalf("remaining items: %+v", reviews)
	}
}

func TestResolveSettledSportConflictsKeepsAQuestionThatArrivesMeanwhile(t *testing.T) {
	h, user := sportConflictTestHandler(t)
	ctx := t.Context()
	id := insertReviewActivity(t, h, user, model.ActivityData{SportType: "cycling", SubType: "road", SportConflictPending: true})
	queueReviewItem(t, h, user, "sport_conflict", sportQuestion(id, "cycling", "road", "cycling", "road"))

	// Hold the activity until a sync and then the request wait for it.
	tx, err := h.DB.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if _, err := tx.Exec(ctx, `SELECT 1 FROM activities WHERE id = $1 FOR UPDATE`, id); err != nil {
		t.Fatal(err)
	}
	waitForLocks := func(want int) {
		t.Helper()
		waiting := 0
		for deadline := time.Now().Add(10 * time.Second); waiting < want && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			if err := h.DB.Pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
				WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
		}
		if waiting < want {
			t.Fatalf("%d of %d transactions wait for a lock", waiting, want)
		}
	}
	synced := make(chan error, 1)
	go func() {
		_, err := h.DB.ReportSportConflict(ctx, user, id, sportQuestion(id, "running", "", "cycling", "road"), &database.SportCorrection{SportType: "running"})
		synced <- err
	}()
	waitForLocks(1)
	answer := make(chan *httptest.ResponseRecorder, 1)
	go func() { answer <- resolveSettled(t, h, user) }()
	waitForLocks(2)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	if err := <-synced; err != nil {
		t.Fatal(err)
	}
	if rec := <-answer; rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"resolved":0}` {
		t.Errorf("resolve: %d %s", rec.Code, rec.Body)
	}
	activity, err := h.DB.GetActivity(ctx, id)
	if err != nil || activity.SportType != "running" || !activity.SportConflictPending || activity.SportConflictMeta == nil || activity.SportConflictMeta.PlatformSport != "running" {
		t.Errorf("the new question is gone: %+v (%v)", activity, err)
	}
}

func TestResolveSettledSportConflictsReachesBeyondTheList(t *testing.T) {
	h, user := sportConflictTestHandler(t)
	id := insertReviewActivity(t, h, user, model.ActivityData{SportType: "cycling", SportConflictPending: true})
	queueReviewItem(t, h, user, "sport_conflict", sportQuestion(id, "cycling", "", "cycling", ""))
	if _, err := h.DB.Pool.Exec(t.Context(), `INSERT INTO import_queue (user_id, queue_type, original_filename, content_type, metadata, created_at)
		SELECT $1, 'import_error', 'synthetic.fit', '', '{}', NOW() + INTERVAL '1 minute' FROM generate_series(1, 1000)`, user); err != nil {
		t.Fatal(err)
	}
	if rec := resolveSettled(t, h, user); rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"resolved":1}` {
		t.Fatalf("resolve: %d %s", rec.Code, rec.Body)
	}
}

func TestIgnoredImportPhotosBelongToTheAccount(t *testing.T) {
	h, userID := sportConflictTestHandler(t)
	_, otherID := sportConflictTestHandler(t)
	call := func(method, user string, handle http.HandlerFunc) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "/api/v1/import-queue/ignored-photos", nil)
		rec := httptest.NewRecorder()
		handle(rec, req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, user)))
		return rec
	}
	count := func(user, want string) {
		t.Helper()
		if rec := call(http.MethodGet, user, h.CountIgnoredImportPhotos); rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != want {
			t.Fatalf("count = %d %s, want %s", rec.Code, rec.Body, want)
		}
	}
	for user, hashes := range map[string][]string{userID: {"a1", "b2", "a1"}, otherID: {"a1"}} {
		for _, hash := range hashes {
			if err := h.DB.IgnoreImportPhoto(t.Context(), user, hash); err != nil {
				t.Fatal(err)
			}
		}
	}
	count(userID, `{"count":2}`)
	if rec := call(http.MethodDelete, userID, h.ClearIgnoredImportPhotos); rec.Code != http.StatusNoContent {
		t.Fatalf("clear = %d %s", rec.Code, rec.Body)
	}
	count(userID, `{"count":0}`)
	count(otherID, `{"count":1}`)
}
