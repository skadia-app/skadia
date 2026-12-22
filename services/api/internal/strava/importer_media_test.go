package strava

import (
	"maps"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestMediaClaimedByDifferentActivitiesIsNotAssigned(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	userID := insertStravaTestUser(t, db)
	ids := map[int]string{}
	for _, stravaID := range []int{601, 602} {
		var id string
		if err := db.Pool.QueryRow(t.Context(), `INSERT INTO activities (user_id, sport_type, started_at, strava_activity_id)
			VALUES ($1, 'cycling', now(), $2) RETURNING id`, userID, stravaID).Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids[stravaID] = id
	}
	src := memorySource{files: map[string][][]string{"activities.csv": {
		{"Activity ID", "Media"},
		{"601", "media/own.jpg|media/shared.jpg|media/twice.jpg"},
		{"601", "media/twice.jpg"},
		{"602", "media/shared.jpg"},
		{"601", "media/shared.jpg|media/skipped.jpg"},
		{"603", "media/skipped.jpg|media/unknown.jpg"},
	}}}
	got := buildMediaActivityMap(t.Context(), ImportParams{Source: src, DB: db, UserID: userID})
	if want := map[string]string{"own": ids[601], "twice": ids[601]}; !maps.Equal(got, want) {
		t.Fatalf("media = %v, want %v", got, want)
	}
}
