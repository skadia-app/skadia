package database

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

// insertRankedEffort stores an activity with one effort of the category
// "dist_5km" in the sport group "running".
func insertRankedEffort(t *testing.T, db *DB, userID, activityID string, achievedAt time.Time, elapsedS int) {
	t.Helper()
	if _, err := db.Pool.Exec(t.Context(),
		`WITH activity AS (
		     INSERT INTO activities (id, user_id, sport_type, title, started_at, file_hash, visibility, enrichment_status)
		     VALUES ($1::uuid, $2, 'running', 'Synthetic run', $3, 'ranked-effort-' || $1::uuid::text, 'private', 'complete')
		     RETURNING id, user_id, started_at
		 )
		 INSERT INTO best_efforts (user_id, activity_id, category, sport_group, elapsed_time_s, value_numeric, achieved_at)
		 SELECT user_id, id, 'dist_5km', 'running', $4, 5000, started_at FROM activity`,
		activityID, userID, achievedAt, elapsedS,
	); err != nil {
		t.Fatalf("insert ranked effort: %v", err)
	}
}

func TestEqualBestEffortsRankInFixedOrder(t *testing.T) {
	db, userID, _ := bestEffortsCleanupDB(t)
	day := time.Date(2020, 5, 1, 8, 0, 0, 0, time.UTC)
	const low, high = "00000000-0000-4000-8000-000000361001", "ffffffff-ffff-4fff-bfff-fffff0361001"
	first := uuid.NewString()

	// Stored in reverse of the expected order.
	insertRankedEffort(t, db, userID, high, day.AddDate(0, 0, 1), 1200)
	insertRankedEffort(t, db, userID, low, day.AddDate(0, 0, 1), 1200)
	insertRankedEffort(t, db, userID, first, day, 1200)

	records, err := db.GetBestEffortPersonalRecords(t.Context(), userID, "running", 3, nil, nil)
	if err != nil {
		t.Fatalf("GetBestEffortPersonalRecords: %v", err)
	}
	want := []string{first, low, high}
	if len(records) != len(want) {
		t.Fatalf("records = %#v, want %d", records, len(want))
	}
	for i, activityID := range want {
		if records[i].ActivityID != activityID || records[i].Rank != i+1 {
			t.Errorf("record %d = %s rank %d, want %s", i+1, records[i].ActivityID, records[i].Rank, activityID)
		}
		ranked, err := db.GetBestEffortsForActivity(t.Context(), activityID, userID)
		if err != nil {
			t.Fatalf("GetBestEffortsForActivity: %v", err)
		}
		if len(ranked) != 1 || ranked[0].Rank != i+1 {
			t.Errorf("activity %s = %#v, want rank %d", activityID, ranked, i+1)
		}
	}
}
