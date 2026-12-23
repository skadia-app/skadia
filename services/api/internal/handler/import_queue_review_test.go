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
