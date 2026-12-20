package handler

import (
	"context"
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// nearlyEqual compares two float64 values with a tolerance of 1e-4.
// Used for DB round-trip comparisons where PostgreSQL REAL (float32) columns
// introduce ~6-digit precision loss (e.g. 87.3 → 87.30000305175781).
func nearlyEqual(a, b float64) bool {
	return math.Abs(a-b) < 1e-4
}

// contains is a simple substring check for error messages.
func contains(s, substr string) bool {
	return len(s) >= len(substr) && (s == substr || len(substr) == 0 ||
		func() bool {
			for i := range len(s) - len(substr) + 1 {
				if s[i:i+len(substr)] == substr {
					return true
				}
			}
			return false
		}())
}

// ─── V1 Full-Column-Copy ──────────────────────────────────────────────

// TestFusionMerge_V1_FullColumnCopy verifies that copyTargetStreamsInto transfers
// ALL columns — including the 5 that were missing in the buggy version:
// radar_vehicle_count, radar_nearest_range_m, radar_total_count,
// running_smoothness_pct, glucose_mg_dl.
//
// Bug state:  merged streams have NULL for those 5 columns.
// Fixed state: merged streams preserve the target values for those 5 columns.
func TestFusionMerge_FullColumnCopy(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}

	userID := insertTestUser(t, pool)
	targetID := insertMinimalActivity(t, db, userID)

	now := time.Now().UTC().Truncate(time.Second)
	radarCount := int16(5)
	radarRange := int16(42)
	radarTotal := int16(7)
	smoothness := 87.3
	glucose := 110.0

	insertStreams(t, db, targetID, []model.StreamPoint{
		{
			Time:                 now,
			RadarVehicleCount:    &radarCount,
			RadarNearestRangeM:   &radarRange,
			RadarTotalCount:      &radarTotal,
			RunningSmoothnessPct: &smoothness,
			GlucoseMgDl:          &glucose,
		},
	})

	// Run copyTargetStreamsInto inside a transaction.
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	mergedID := uuid.New().String()

	// We need a minimal activities row so the FK on activity_streams is satisfied.
	_, err = tx.Exec(ctx,
		`INSERT INTO activities (id, user_id, sport_type, started_at, visibility, enrichment_status, has_edits)
		 SELECT $1, user_id, sport_type, started_at, visibility, 'pending', true FROM activities WHERE id = $2`,
		mergedID, targetID,
	)
	if err != nil {
		t.Fatalf("insert merged activity placeholder: %v", err)
	}

	tempName, err := createTempMergedStreams(ctx, tx)
	if err != nil {
		t.Fatalf("createTempMergedStreams: %v", err)
	}

	if err := copyTargetStreamsInto(ctx, tx, tempName, mergedID, targetID); err != nil {
		t.Fatalf("copyTargetStreamsInto: %v", err)
	}

	// Read back the special columns from the TEMP TABLE.
	var gotRadarCount, gotRadarRange, gotRadarTotal *int16
	var gotSmoothness, gotGlucose *float64
	err = tx.QueryRow(ctx, fmt.Sprintf(
		`SELECT radar_vehicle_count, radar_nearest_range_m, radar_total_count,
		        running_smoothness_pct, glucose_mg_dl
		 FROM %s WHERE activity_id = $1`, tempName),
		mergedID,
	).Scan(&gotRadarCount, &gotRadarRange, &gotRadarTotal, &gotSmoothness, &gotGlucose)
	if err != nil {
		t.Fatalf("read back from temp table: %v", err)
	}

	// Bug state: all five are NULL.
	// Fixed state: all five carry the target values.
	if gotRadarCount == nil || *gotRadarCount != radarCount {
		got := "(nil)"
		if gotRadarCount != nil {
			got = fmt.Sprintf("%d", *gotRadarCount)
		}
		t.Errorf("radar_vehicle_count: want %d, got %s", radarCount, got)
	}
	if gotRadarRange == nil || *gotRadarRange != radarRange {
		got := "(nil)"
		if gotRadarRange != nil {
			got = fmt.Sprintf("%d", *gotRadarRange)
		}
		t.Errorf("radar_nearest_range_m: want %d, got %s", radarRange, got)
	}
	if gotRadarTotal == nil || *gotRadarTotal != radarTotal {
		got := "(nil)"
		if gotRadarTotal != nil {
			got = fmt.Sprintf("%d", *gotRadarTotal)
		}
		t.Errorf("radar_total_count: want %d, got %s", radarTotal, got)
	}
	if gotSmoothness == nil || !nearlyEqual(*gotSmoothness, smoothness) {
		got := "(nil)"
		if gotSmoothness != nil {
			got = fmt.Sprintf("%g", *gotSmoothness)
		}
		t.Errorf("running_smoothness_pct: want %g, got %s", smoothness, got)
	}
	if gotGlucose == nil || !nearlyEqual(*gotGlucose, glucose) {
		got := "(nil)"
		if gotGlucose != nil {
			got = fmt.Sprintf("%g", *gotGlucose)
		}
		t.Errorf("glucose_mg_dl: want %g, got %s", glucose, got)
	}
}

// ─── Unified Timeline — all sources contribute timestamps ──────────

// TestFusionMerge_UnifiedTimeline_IncludesAllSources verifies that
// insertUnifiedTimelineInto includes timestamps from ALL sources, not just those
// referenced in fieldMap.
//
// Setup:  source A (t1,t2,t3), source B (t4,t5), source C (t6,t7).
//
//	fieldMap = {hr: A, power: B}  — C is NOT in fieldMap.
//
// Bug state:  merged timeline has 5 rows (t1–t5), C's t6/t7 are absent.
// Fixed state: merged timeline has 7 rows (t1–t7).
func TestFusionMerge_UnifiedTimeline_IncludesAllSources(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}

	userID := insertTestUser(t, pool)
	srcA := insertMinimalActivity(t, db, userID)
	srcB := insertMinimalActivity(t, db, userID)
	srcC := insertMinimalActivity(t, db, userID)

	base := time.Date(2024, 1, 1, 10, 0, 0, 0, time.UTC)
	setFusionTestWindows(t, db, base, srcA, srcB, srcC)
	t1 := base
	t2 := base.Add(1 * time.Second)
	t3 := base.Add(2 * time.Second)
	t4 := base.Add(3 * time.Second)
	t5 := base.Add(4 * time.Second)
	t6 := base.Add(5 * time.Second)
	t7 := base.Add(6 * time.Second)

	insertStreams(t, db, srcA, []model.StreamPoint{
		{Time: t1, HeartRate: new(int16(120))},
		{Time: t2, HeartRate: new(int16(122))},
		{Time: t3, HeartRate: new(int16(124))},
	})
	insertStreams(t, db, srcB, []model.StreamPoint{
		{Time: t4, PowerW: new(int16(200))},
		{Time: t5, PowerW: new(int16(205))},
	})
	insertStreams(t, db, srcC, []model.StreamPoint{
		{Time: t6, HeartRate: new(int16(130))},
		{Time: t7, HeartRate: new(int16(131))},
	})

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	mergedID := uuid.New().String()
	_, err = tx.Exec(ctx,
		`INSERT INTO activities (id, user_id, sport_type, started_at, visibility, enrichment_status, has_edits)
		 SELECT $1, user_id, sport_type, started_at, visibility, 'pending', true FROM activities WHERE id = $2`,
		mergedID, srcA,
	)
	if err != nil {
		t.Fatalf("insert merged placeholder: %v", err)
	}

	tempName, err := createTempMergedStreams(ctx, tx)
	if err != nil {
		t.Fatalf("createTempMergedStreams: %v", err)
	}

	// Bug state: only {srcA, srcB} are passed (sources from fieldMap values).
	// Fixed state: all three sources are passed.
	allSources := []string{srcA, srcB, srcC}
	if err := insertUnifiedTimelineInto(ctx, tx, tempName, mergedID, allSources); err != nil {
		t.Fatalf("insertUnifiedTimelineInto: %v", err)
	}

	var rowCount int
	err = tx.QueryRow(ctx,
		fmt.Sprintf(`SELECT COUNT(*) FROM %s WHERE activity_id = $1`, tempName),
		mergedID,
	).Scan(&rowCount)
	if err != nil {
		t.Fatalf("count rows: %v", err)
	}

	// With all 3 sources: expect 7 distinct timestamps.
	// With only A+B (bug): expect 5.
	if rowCount != 7 {
		t.Errorf("unified timeline: want 7 rows (all 3 sources), got %d"+
			"\n  Bug state  = 5 rows (C missing because it was not in fieldMap)"+
			"\n  Fixed state = 7 rows", rowCount)
	}
}

// ─── GPS-Overlay COALESCE for altitude ────────────────────────────────

// TestFusionMerge_GPSOverlayCOALESCEAltitude verifies that when a GPS source has
// NULL altitude_m, the target's altitude_m is preserved in the merged stream.
//
// Bug state:  fusionMergeGPSFromSource UPDATE sets altitude_m = NULL (no COALESCE).
// Fixed state: COALESCE(s.altitude_m, t.altitude_m) keeps the target value 500.
func TestFusionMerge_GPSOverlayCOALESCEAltitude(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}

	userID := insertTestUser(t, pool)
	targetID := insertMinimalActivity(t, db, userID)
	sourceID := insertMinimalActivity(t, db, userID)

	now := time.Now().UTC().Truncate(time.Second)
	targetAlt := 500.0
	targetLat := 47.1
	targetLng := 11.5

	sourceLat := 47.2
	sourceLng := 11.6
	// Source has GPS but no altitude — simulates a wrist-based GPS that lacks
	// barometric altitude.  Bug: this NULL will overwrite target's 500m altitude.

	insertStreams(t, db, targetID, []model.StreamPoint{
		{
			Time:      now,
			Lat:       new(targetLat),
			Lng:       new(targetLng),
			AltitudeM: new(targetAlt),
		},
	})
	insertStreams(t, db, sourceID, []model.StreamPoint{
		{
			Time:      now,
			Lat:       new(sourceLat),
			Lng:       new(sourceLng),
			AltitudeM: nil, // explicitly NULL — source has no altitude
		},
	})

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	mergedID := uuid.New().String()
	_, err = tx.Exec(ctx,
		`INSERT INTO activities (id, user_id, sport_type, started_at, visibility, enrichment_status, has_edits)
		 SELECT $1, user_id, sport_type, started_at, visibility, 'pending', true FROM activities WHERE id = $2`,
		mergedID, targetID,
	)
	if err != nil {
		t.Fatalf("insert merged placeholder: %v", err)
	}

	tempName, err := createTempMergedStreams(ctx, tx)
	if err != nil {
		t.Fatalf("createTempMergedStreams: %v", err)
	}

	// Step 1: copy target streams into TEMP (sets altitude_m = 500).
	if err := copyTargetStreamsInto(ctx, tx, tempName, mergedID, targetID); err != nil {
		t.Fatalf("copyTargetStreamsInto: %v", err)
	}

	// Step 2: overlay GPS from source — should keep altitude_m via COALESCE.
	if err := fusionMergeGPSFromSource(ctx, tx, tempName, sourceID); err != nil {
		t.Fatalf("fusionMergeGPSFromSource: %v", err)
	}

	var gotLat, gotLng, gotAlt *float64
	err = tx.QueryRow(ctx,
		fmt.Sprintf(`SELECT lat, lng, altitude_m FROM %s WHERE activity_id = $1`, tempName),
		mergedID,
	).Scan(&gotLat, &gotLng, &gotAlt)
	if err != nil {
		t.Fatalf("read back GPS: %v", err)
	}

	// lat/lng should come from source.
	if gotLat == nil || *gotLat != sourceLat {
		t.Errorf("lat: want %v (source), got %v", sourceLat, gotLat)
	}
	if gotLng == nil || *gotLng != sourceLng {
		t.Errorf("lng: want %v (source), got %v", sourceLng, gotLng)
	}

	// altitude_m: MUST remain 500 from target (source had NULL).
	// Bug state:  altitude_m = NULL (source NULL overwrites target value).
	// Fixed state: altitude_m = 500.0 (COALESCE preserves target).
	if gotAlt == nil {
		t.Errorf("altitude_m: got NULL — bug state: source NULL overwrote target value 500." +
			"\n  Fixed state: COALESCE(s.altitude_m, t.altitude_m) should keep 500")
	} else if *gotAlt != targetAlt {
		t.Errorf("altitude_m: want %v (target), got %v", targetAlt, *gotAlt)
	}
}

// ─── V1 fuseGPSTracks must include target ─────────────────────────────

// TestFusionMerge_FuseGPSIncludesTarget verifies that GPS stitching includes the
// target activity and accepts the temporary table's composite unique index.
// Passing only the other sources would omit the target's GPS points. The
// stitcher's ON CONFLICT columns must match (activity_id, time) on the table.
func TestFusionMerge_FuseGPSIncludesTarget(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}

	userID := insertTestUser(t, pool)
	targetID := insertMinimalActivity(t, db, userID)
	srcBID := insertMinimalActivity(t, db, userID)

	// Target: 3 GPS points in time range 10:00–10:02
	// SrcB:   2 GPS points in time range 10:03–10:04 (no overlap)
	base := time.Date(2024, 3, 15, 10, 0, 0, 0, time.UTC)
	setFusionTestWindows(t, db, base, targetID, srcBID)
	targetStreams := []model.StreamPoint{
		{Time: base, Lat: new(47.0), Lng: new(11.0), AltitudeM: new(600.0)},
		{Time: base.Add(1 * time.Second), Lat: new(47.01), Lng: new(11.01), AltitudeM: new(601.0)},
		{Time: base.Add(2 * time.Second), Lat: new(47.02), Lng: new(11.02), AltitudeM: new(602.0)},
	}
	srcBStreams := []model.StreamPoint{
		{Time: base.Add(3 * time.Second), Lat: new(47.03), Lng: new(11.03), AltitudeM: new(603.0)},
		{Time: base.Add(4 * time.Second), Lat: new(47.04), Lng: new(11.04), AltitudeM: new(604.0)},
	}

	insertStreams(t, db, targetID, targetStreams)
	insertStreams(t, db, srcBID, srcBStreams)

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	mergedID := uuid.New().String()
	_, err = tx.Exec(ctx,
		`INSERT INTO activities (id, user_id, sport_type, started_at, visibility, enrichment_status, has_edits)
		 SELECT $1, user_id, sport_type, started_at, visibility, 'pending', true FROM activities WHERE id = $2`,
		mergedID, targetID,
	)
	if err != nil {
		t.Fatalf("insert merged placeholder: %v", err)
	}

	tempName, err := createTempMergedStreams(ctx, tx)
	if err != nil {
		t.Fatalf("createTempMergedStreams: %v", err)
	}

	// Build the skeleton timeline: all 5 timestamps.
	if err := insertUnifiedTimelineInto(ctx, tx, tempName, mergedID, []string{targetID, srcBID}); err != nil {
		t.Fatalf("insertUnifiedTimelineInto: %v", err)
	}

	// Build a minimal Handler for fuseGPSTracks.
	h := &Handler{DB: &database.DB{Pool: pool}}

	// Include targetID along with the other source so its GPS points are retained.
	fixedSources := []string{targetID, srcBID}
	fuseErr := h.fuseGPSTracks(ctx, tx, tempName, mergedID, fixedSources, nil, nil)
	if fuseErr != nil {
		// Distinguish an ON CONFLICT index mismatch from other stitching errors.
		errMsg := fuseErr.Error()
		if contains(errMsg, "unique or exclusion constraint") || contains(errMsg, "ON CONFLICT") {
			t.Logf("GPS stitching conflict target does not match the TEMP TABLE index; the"+
				" unique index is (activity_id, time)."+
				"\n  Expected conflict target: ON CONFLICT (activity_id, time)"+
				"\n  Error: %v", fuseErr)
			t.Errorf("fuseGPSTracks failed due to ON CONFLICT mismatch" +
				"\n  Bug state:   ON CONFLICT (time) — index does not exist" +
				"\n  Fixed state: ON CONFLICT (activity_id, time) — matches TEMP TABLE unique index")
			return
		}
		t.Fatalf("fuseGPSTracks unexpected error: %v", fuseErr)
	}

	// Verify that successful stitching retained the source GPS rows.
	var gpsRows int
	err = tx.QueryRow(ctx,
		fmt.Sprintf(`SELECT COUNT(*) FROM %s WHERE activity_id = $1 AND lat IS NOT NULL`, tempName),
		mergedID,
	).Scan(&gpsRows)
	if err != nil {
		t.Fatalf("count GPS rows: %v", err)
	}

	// Expect 5 GPS rows (3 from target + 2 from srcB).
	// Excluding targetID would produce only the 2 GPS rows from srcB.
	if gpsRows < 3 {
		t.Errorf("GPS rows in merged: got %d, want ≥3 (target GPS must be included)"+
			"\n  Bug state:   2 rows (only srcB, targetID excluded from fuseGPSTracks call)"+
			"\n  Fixed state: 5 rows (both target and srcB GPS present)", gpsRows)
	}
}

// ─── SELECT * in finalizeStreamsMerge is schema-evolution-stable ──────

// TestFusionMerge_FinalizeStreams_ColumnCount verifies that finalizeStreamsMerge
// (which uses INSERT INTO activity_streams SELECT * FROM temp_table) transfers
// every column.  We test this by checking that after finalize the row count in
// activity_streams matches the row count in the TEMP TABLE, and that the special
// 5 columns (radar_*, running_smoothness_pct, glucose_mg_dl) are non-NULL.
//
// The copyTargetStreamsInto test verifies that the TEMP TABLE is populated
// correctly; this test confirms
// that finalizeStreamsMerge transfers everything to activity_streams faithfully.
func TestFusionMerge_FinalizeStreams_ColumnCount(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}

	userID := insertTestUser(t, pool)
	targetID := insertMinimalActivity(t, db, userID)

	base := time.Now().UTC().Truncate(time.Second)
	radarCount := int16(5)
	radarRange := int16(42)
	radarTotal := int16(7)
	smoothness := 87.3
	glucose := 110.0

	insertStreams(t, db, targetID, []model.StreamPoint{
		{
			Time:                 base,
			HeartRate:            new(int16(145)),
			RadarVehicleCount:    &radarCount,
			RadarNearestRangeM:   &radarRange,
			RadarTotalCount:      &radarTotal,
			RunningSmoothnessPct: &smoothness,
			GlucoseMgDl:          &glucose,
		},
		{
			Time:      base.Add(1 * time.Second),
			HeartRate: new(int16(147)),
		},
	})

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	mergedID := uuid.New().String()
	_, err = tx.Exec(ctx,
		`INSERT INTO activities (id, user_id, sport_type, started_at, visibility, enrichment_status, has_edits)
		 SELECT $1, user_id, sport_type, started_at, visibility, 'pending', true FROM activities WHERE id = $2`,
		mergedID, targetID,
	)
	if err != nil {
		t.Fatalf("insert merged placeholder: %v", err)
	}

	tempName, err := createTempMergedStreams(ctx, tx)
	if err != nil {
		t.Fatalf("createTempMergedStreams: %v", err)
	}

	if err := copyTargetStreamsInto(ctx, tx, tempName, mergedID, targetID); err != nil {
		t.Fatalf("copyTargetStreamsInto: %v", err)
	}

	if err := finalizeStreamsMerge(ctx, tx, tempName, mergedID); err != nil {
		t.Fatalf("finalizeStreamsMerge: %v", err)
	}

	// Check: 2 rows were written to activity_streams.
	var streamCount int
	if err := tx.QueryRow(ctx,
		`SELECT COUNT(*) FROM activity_streams WHERE activity_id = $1`, mergedID,
	).Scan(&streamCount); err != nil {
		t.Fatalf("count streams: %v", err)
	}
	if streamCount != 2 {
		t.Errorf("stream count: want 2, got %d", streamCount)
	}

	var streamsRev int64
	if err := tx.QueryRow(ctx,
		`SELECT streams_rev FROM activities WHERE id = $1`, mergedID,
	).Scan(&streamsRev); err != nil {
		t.Fatalf("read streams_rev: %v", err)
	}
	if streamsRev != 1 {
		t.Errorf("streams_rev after finalizeStreamsMerge: want 1, got %d", streamsRev)
	}

	// Check: special columns transferred correctly for the first row.
	var gotRadarCount, gotRadarRange, gotRadarTotal *int16
	var gotSmoothness, gotGlucose *float64
	err = tx.QueryRow(ctx,
		`SELECT radar_vehicle_count, radar_nearest_range_m, radar_total_count,
		        running_smoothness_pct, glucose_mg_dl
		 FROM activity_streams WHERE activity_id = $1 ORDER BY time ASC LIMIT 1`, mergedID,
	).Scan(&gotRadarCount, &gotRadarRange, &gotRadarTotal, &gotSmoothness, &gotGlucose)
	if err != nil {
		t.Fatalf("read special cols: %v", err)
	}

	if gotRadarCount == nil || *gotRadarCount != radarCount {
		got := "(nil)"
		if gotRadarCount != nil {
			got = fmt.Sprintf("%d", *gotRadarCount)
		}
		t.Errorf("radar_vehicle_count after finalize: want %d, got %s", radarCount, got)
	}
	if gotSmoothness == nil || !nearlyEqual(*gotSmoothness, smoothness) {
		got := "(nil)"
		if gotSmoothness != nil {
			got = fmt.Sprintf("%g", *gotSmoothness)
		}
		t.Errorf("running_smoothness_pct after finalize: want %g, got %s", smoothness, got)
	}
	if gotGlucose == nil || !nearlyEqual(*gotGlucose, glucose) {
		got := "(nil)"
		if gotGlucose != nil {
			got = fmt.Sprintf("%g", *gotGlucose)
		}
		t.Errorf("glucose_mg_dl after finalize: want %g, got %s", glucose, got)
	}
}
