package database

import (
	"testing"
	"time"
)

// photoVector points mostly along axis; blend adds a share of the next one.
func photoVector(axis int, blend float32) []float32 {
	v := make([]float32, 1152)
	v[axis], v[axis+1] = 1, blend
	return v
}

func embedTitlePhoto(t *testing.T, db *DB, userID, activityID string, vector []float32) string {
	t.Helper()
	id := insertTitlePhoto(t, db, userID, activityID, nil, nil)
	if _, err := db.Pool.Exec(t.Context(), `UPDATE activity_photos SET clip_embedding = $2::vector WHERE id = $1`, id, VectorLiteral(vector)); err != nil {
		t.Fatalf("store embedding: %v", err)
	}
	return id
}

func TestSearchPhotosByContentAndTitle(t *testing.T) {
	db, userID := photoImportTitleTestDB(t)
	start := time.Now().UTC().Truncate(time.Second)
	lake := insertTitleActivity(t, db, userID, "Morning loop", "", true, start)
	hut := insertTitleActivity(t, db, userID, "Lake view hut", "", true, start.Add(-time.Hour))
	near := embedTitlePhoto(t, db, userID, lake, photoVector(0, 0.1))
	exact := embedTitlePhoto(t, db, userID, lake, photoVector(0, 0))
	both := embedTitlePhoto(t, db, userID, hut, photoVector(0, 0.3))
	titled := insertTitlePhoto(t, db, userID, hut, nil, nil)
	_, otherID := photoImportTitleTestDB(t)
	embedTitlePhoto(t, db, otherID, insertTitleActivity(t, db, otherID, "Lake of another user", "", true, start), photoVector(0, 0))

	results, err := db.SearchPhotos(t.Context(), userID, photoVector(0, 0), "lake", 10)
	if err != nil {
		t.Fatalf("SearchPhotos: %v", err)
	}
	if len(results) != 4 {
		t.Fatalf("found %d photos, want 4", len(results))
	}
	for i, want := range []struct{ id, match, title string }{{exact, "clip", "Morning loop"}, {near, "clip", "Morning loop"}, {both, "clip", "Lake view hut"}, {titled, "title", "Lake view hut"}} {
		got := results[i]
		if got.Photo.ID != want.id || got.MatchType != want.match || got.Activity == nil || got.Activity.Title != want.title {
			t.Errorf("result %d = %s %s %+v, want %+v", i, got.Photo.ID, got.MatchType, got.Activity, want)
		}
	}
	if s := results[0].Similarity; s < 0.999 || s > 1.001 {
		t.Errorf("similarity of the same vector = %v, want 1", s)
	}
}
