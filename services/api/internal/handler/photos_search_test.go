package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/ml"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestSearchPhotosByContent(t *testing.T) {
	enableMLServiceForTest(t)
	pool := fusionTestPool(t)
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)
	activityID := insertMinimalActivity(t, db, userID)
	if _, err := pool.Exec(t.Context(), `UPDATE activities SET title = 'Hut tour' WHERE id = $1`, activityID); err != nil {
		t.Fatalf("set title: %v", err)
	}
	vector := make([]float32, ml.PhotoEmbeddingDim)
	vector[0], vector[1] = 0.6, -0.8
	var photoID string
	if err := pool.QueryRow(t.Context(), `
		INSERT INTO activity_photos (user_id, activity_id, original_filename, content_type, file_size_bytes, clip_embedding)
		VALUES ($1, $2, 'photo.jpg', 'image/jpeg', 123, $3::vector) RETURNING id`,
		userID, activityID, database.VectorLiteral(vector)).Scan(&photoID); err != nil {
		t.Fatalf("insert photo: %v", err)
	}
	working := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"embedding": vector, "dim": len(vector)})
	}))
	t.Cleanup(working.Close)
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "model unavailable", http.StatusServiceUnavailable)
	}))
	t.Cleanup(failing.Close)

	search := func(client *ml.Client, query string) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/photos/search?q="+query, nil)
		rec := httptest.NewRecorder()
		(&Handler{DB: db, ML: client}).SearchPhotos(rec, req.WithContext(withUserAndAdmin(req.Context(), userID, false)))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d; body=%s", rec.Code, rec.Body)
		}
		return strings.TrimSpace(rec.Body.String())
	}
	requirePhoto := func(body, matchType string) {
		t.Helper()
		var results []model.PhotoSearchResult
		if err := json.Unmarshal([]byte(body), &results); err != nil {
			t.Fatal(err)
		}
		if len(results) != 1 || results[0].Photo.ID != photoID || results[0].MatchType != matchType {
			t.Fatalf("results = %s, want the photo as a %s match", body, matchType)
		}
	}

	requirePhoto(search(ml.NewClient(working.URL), "lake"), "clip")
	requirePhoto(search(ml.NewClient(failing.URL), "hut"), "title")
	requirePhoto(search(nil, "hut"), "title")
	if body := search(ml.NewClient(failing.URL), "lake"); body != "[]" {
		t.Fatalf("body without matches = %s, want an empty list", body)
	}
}
