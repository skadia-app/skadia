package handler

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/garmin"
)

func TestScanExistingGarminActivitiesDoesNotCountSummariesWithoutFiles(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	ctx := context.Background()

	userID := uuid.NewString()
	otherUserID := uuid.NewString()
	for _, u := range []string{userID, otherUserID} {
		if _, err := pool.Exec(ctx,
			`INSERT INTO users (id, username, email, email_verified, registration_source)
			 VALUES ($1, $2, $3, true, 'test')`,
			u, "garmin-scan-"+u[:8], "garmin-scan-"+u[:8]+"@example.com"); err != nil {
			t.Fatalf("insert user: %v", err)
		}
		uid := u
		t.Cleanup(func() {
			_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, uid)
		})
	}

	now := time.Date(2026, 7, 10, 8, 0, 0, 0, time.UTC)
	if _, err := pool.Exec(ctx,
		`INSERT INTO activities (user_id, sport_type, started_at, garmin_activity_id)
		 VALUES ($1, 'cycling', $2, $3)`,
		userID, now, int64(990001)); err != nil {
		t.Fatalf("insert user activity: %v", err)
	}
	// Another user's matching activity ID must not be counted.
	if _, err := pool.Exec(ctx,
		`INSERT INTO activities (user_id, sport_type, started_at, garmin_activity_id)
		 VALUES ($1, 'cycling', $2, $3)`,
		otherUserID, now, int64(990002)); err != nil {
		t.Fatalf("insert other user activity: %v", err)
	}

	dir := t.TempDir()
	summaryPath := filepath.Join(dir, "DI_CONNECT", "DI-Connect-Fitness", "athlete_0_summarizedActivities.json")
	if err := os.MkdirAll(filepath.Dir(summaryPath), 0o755); err != nil {
		t.Fatalf("mkdir summary dir: %v", err)
	}
	summaryJSON := `[{
		"summarizedActivitiesExport": [
			{"activityId": 990001, "startTimeGmt": 1752134400000},
			{"activityId": 990003, "parentId": 990001, "startTimeGmt": 1752134400000},
			{"activityId": 990002, "startTimeGmt": 1752138000000}
		]
	}]`
	if err := os.WriteFile(summaryPath, []byte(summaryJSON), 0o644); err != nil {
		t.Fatalf("write summary: %v", err)
	}

	h := &Handler{DB: db}
	got, err := scanExistingGarminActivities(ctx, h, userID, garmin.NewDirSource(dir))
	if err != nil {
		t.Fatalf("scanExistingGarminActivities: %v", err)
	}
	if got != 0 {
		t.Fatalf("scanExistingGarminActivities = %d, want 0 without archive files", got)
	}
}
