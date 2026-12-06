package handler

import (
	"context"
	"crypto/rand"
	"math"
	"testing"
	"time"
)

// TestBackfillSuuntoColumns_RecoveryTimeUnits verifies that the backfill
// converts recovery_time to hours using the units of the activity's developer
// field definition, and keeps the raw value when no definition is known.
// Requires TEST_DATABASE_URL to be set.
func TestBackfillSuuntoColumns_RecoveryTimeUnits(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	userID := insertTestUser(t, pool)
	ctx := context.Background()

	appID := make([]byte, 16)
	if _, err := rand.Read(appID); err != nil {
		t.Fatalf("random application id: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO developer_field_definitions
		    (application_id, developer_data_index, field_definition_number, field_name, units)
		VALUES ($1, 0, 1, 'recovery_time', 's')`, appID); err != nil {
		t.Fatalf("insert field definition: %v", err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(),
			`DELETE FROM developer_field_definitions WHERE application_id = $1`, appID); err != nil {
			t.Logf("cleanup field definitions: %v", err)
		}
	})

	start := time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC)
	withUnits := insertTestActivityAt(t, pool, userID, start)
	withoutUnits := insertTestActivityAt(t, pool, userID, start.Add(2*time.Hour))

	if _, err := pool.Exec(ctx, `
		INSERT INTO activity_developer_apps (activity_id, application_id)
		VALUES ($1, $2)`, withUnits, appID); err != nil {
		t.Fatalf("insert developer app: %v", err)
	}
	for _, row := range []struct {
		activityID string
		at         time.Time
		fields     string
	}{
		{withUnits, start.Add(10 * time.Second), `{"recovery_time": 3600}`},
		{withUnits, start.Add(20 * time.Second), `{"recovery_time": 86400}`},
		{withoutUnits, start.Add(2*time.Hour + 10*time.Second), `{"recovery_time": 12}`},
	} {
		if _, err := pool.Exec(ctx, `
			INSERT INTO activity_streams (activity_id, time, developer_fields)
			VALUES ($1, $2, $3::jsonb)`, row.activityID, row.at, row.fields); err != nil {
			t.Fatalf("insert stream point: %v", err)
		}
	}

	updated, err := backfillSuuntoColumnsForUser(ctx, h, userID)
	if err != nil {
		t.Fatalf("backfill: %v", err)
	}
	if updated != 2 {
		t.Errorf("updated = %d, want 2", updated)
	}

	for _, tc := range []struct {
		activityID string
		want       float64
	}{
		{withUnits, 24},    // last value 86400 s → 24 h
		{withoutUnits, 12}, // no definition → taken as hours
	} {
		var got *float64
		if err := pool.QueryRow(ctx,
			`SELECT suunto_recovery_time_h::double precision FROM activities WHERE id = $1`,
			tc.activityID).Scan(&got); err != nil {
			t.Fatalf("read recovery time: %v", err)
		}
		if got == nil || math.Abs(*got-tc.want) > 1e-3 {
			t.Errorf("activity %s: suunto_recovery_time_h = %v, want %v", tc.activityID, got, tc.want)
		}
	}
}
