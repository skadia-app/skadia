package handler

import (
	"context"
	"crypto/rand"
	"math"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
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

// TestBackfillSuuntoColumns_ScaledStreamValues verifies that the backfill
// takes stream values in the scaled format as they are, and skips values
// that may still be raw: rows without the format marker for a field that has
// an integer definition with a Scale.
// Requires TEST_DATABASE_URL to be set.
func TestBackfillSuuntoColumns_ScaledStreamValues(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	userID := insertTestUser(t, pool)
	ctx := context.Background()

	appID := make([]byte, 16)
	if _, err := rand.Read(appID); err != nil {
		t.Fatalf("random application id: %v", err)
	}
	// uint16 (base type 132) with scale 10: stored raw values are 10x too large.
	if _, err := pool.Exec(ctx, `
		INSERT INTO developer_field_definitions
		    (application_id, developer_data_index, field_definition_number, field_name, fit_base_type, scale)
		VALUES ($1, 0, 1, 'estimated_vo2_max', 132, 10)`, appID); err != nil {
		t.Fatalf("insert field definition: %v", err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(),
			`DELETE FROM developer_field_definitions WHERE application_id = $1`, appID); err != nil {
			t.Logf("cleanup field definitions: %v", err)
		}
	})

	start := time.Date(2026, 6, 2, 9, 0, 0, 0, time.UTC)
	scaled := insertTestActivityAt(t, pool, userID, start)
	unknown := insertTestActivityAt(t, pool, userID, start.Add(2*time.Hour))

	marked := func(fields string) string {
		return fields[:len(fields)-1] + `, "` + model.DeveloperFieldsFormatKey + `": 1}`
	}
	for _, row := range []struct {
		activityID string
		at         time.Time
		fields     string
	}{
		{scaled, start.Add(10 * time.Second), marked(`{"estimated_vo2_max": 45.2, "peak_epoc": 12.5}`)},
		// Newer but possibly raw: must not win over the scaled value.
		{scaled, start.Add(20 * time.Second), `{"estimated_vo2_max": 452}`},
		{unknown, start.Add(2*time.Hour + 10*time.Second), `{"estimated_vo2_max": 452, "peak_epoc": 125}`},
	} {
		if _, err := pool.Exec(ctx, `
			INSERT INTO activity_streams (activity_id, time, developer_fields)
			VALUES ($1, $2, $3::jsonb)`, row.activityID, row.at, row.fields); err != nil {
			t.Fatalf("insert stream point: %v", err)
		}
	}

	if _, err := backfillSuuntoColumnsForUser(ctx, h, userID); err != nil {
		t.Fatalf("backfill: %v", err)
	}

	read := func(activityID string) (vo2max, epoc *float64) {
		t.Helper()
		if err := pool.QueryRow(ctx, `
			SELECT suunto_vo2max::double precision, suunto_peak_epoc::double precision
			FROM activities WHERE id = $1`, activityID).Scan(&vo2max, &epoc); err != nil {
			t.Fatalf("read activity %s: %v", activityID, err)
		}
		return vo2max, epoc
	}

	vo2max, epoc := read(scaled)
	if vo2max == nil || math.Abs(*vo2max-45.2) > 1e-3 {
		t.Errorf("scaled activity: suunto_vo2max = %v, want 45.2", vo2max)
	}
	if epoc == nil || math.Abs(*epoc-12.5) > 1e-3 {
		t.Errorf("scaled activity: suunto_peak_epoc = %v, want 12.5", epoc)
	}

	vo2max, epoc = read(unknown)
	if vo2max != nil {
		t.Errorf("possibly raw value written: suunto_vo2max = %v, want NULL", *vo2max)
	}
	// peak_epoc has no scaled integer definition here, so its value is used
	// as stored unless another test registered one.
	if epoc != nil && math.Abs(*epoc-125) > 1e-3 {
		t.Errorf("unknown activity: suunto_peak_epoc = %v, want 125 or NULL", *epoc)
	}
}
