//go:build integration

package database

import (
	"context"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// cleanupHealthDailySummary removes the test user's health_daily_summary rows.
func cleanupHealthDailySummary(t *testing.T, db *DB, userID string) {
	t.Helper()
	_, err := db.Pool.Exec(context.Background(),
		`DELETE FROM health_daily_summary WHERE user_id = $1`, userID)
	if err != nil {
		t.Fatalf("cleanup health_daily_summary: %v", err)
	}
}

// getSourceType reads the source_type for a specific (user, date) row.
func getSourceType(t *testing.T, db *DB, userID, calDate string) string {
	t.Helper()
	var st string
	err := db.Pool.QueryRow(context.Background(),
		`SELECT source_type FROM health_daily_summary WHERE user_id = $1 AND calendar_date = $2::date`,
		userID, calDate).Scan(&st)
	if err != nil {
		t.Fatalf("getSourceType(%q, %q): %v", userID, calDate, err)
	}
	return st
}

// TestSourceTypeRank verifies that the row label follows the best source in
// either import order: manual, then the device file, then the platform export.
func TestSourceTypeRank(t *testing.T) {
	db := newTestDB(t)
	userID := createMonitoringTestUser(t, db)
	t.Cleanup(func() { cleanupHealthDailySummary(t, db, userID) })
	for day, order := range map[string][]struct{ source, want string }{
		"2024-01-15": {{"manual", "manual"}, {"garmin_fit", "garmin_fit"}, {"garmin", "garmin"}},
		"2024-01-16": {{"garmin", "garmin"}, {"garmin_fit", "garmin"}},
	} {
		for _, step := range order {
			if err := db.UpsertHealthDailySummary(t.Context(), &model.HealthDailySummary{
				UserID: userID, CalendarDate: day, TotalSteps: new(8000), SourceType: step.source,
			}); err != nil {
				t.Fatalf("upsert %s: %v", step.source, err)
			}
			if got := getSourceType(t, db, userID, day); got != step.want {
				t.Errorf("%s after %s: got %q, want %q", day, step.source, got, step.want)
			}
		}
	}
}

// TestSourceTypeIdempotency verifies that importing 'garmin_fit' twice is safe
// and leaves the stored source_type unchanged.
func TestSourceTypeIdempotency(t *testing.T) {
	db := newTestDB(t)
	ctx := context.Background()

	userID := createMonitoringTestUser(t, db)
	calDate := "2024-01-17"
	t.Cleanup(func() { cleanupHealthDailySummary(t, db, userID) })

	steps := 10000
	summary := &model.HealthDailySummary{
		UserID:       userID,
		CalendarDate: calDate,
		TotalSteps:   &steps,
		SourceType:   "garmin_fit",
	}

	// First import
	if err := db.UpsertHealthDailySummary(ctx, summary); err != nil {
		t.Fatalf("first upsert: %v", err)
	}

	// Duplicate import with same source_type
	if err := db.UpsertHealthDailySummary(ctx, summary); err != nil {
		t.Fatalf("second upsert: %v", err)
	}

	if got := getSourceType(t, db, userID, calDate); got != "garmin_fit" {
		t.Errorf("after duplicate garmin_fit import: want 'garmin_fit', got %q", got)
	}

	// Verify steps were preserved as well (COALESCE should not overwrite)
	summaries, err := db.GetHealthDailySummaries(ctx, userID, calDate, calDate)
	if err != nil {
		t.Fatalf("GetHealthDailySummaries: %v", err)
	}
	if len(summaries) != 1 {
		t.Fatalf("expected 1 row, got %d", len(summaries))
	}
	if summaries[0].TotalSteps == nil || *summaries[0].TotalSteps != steps {
		t.Errorf("TotalSteps: want %d, got %v", steps, summaries[0].TotalSteps)
	}
}
