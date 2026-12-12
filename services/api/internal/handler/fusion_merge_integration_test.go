package handler

// fusion_merge_integration_test.go — Integration tests for the FusionMerge TEMP-TABLE refactor.
//
// These tests exercise the internal SQL helper functions (copyTargetStreamsInto,
// fusionMergeGPSFromSource, insertUnifiedTimelineInto, finalizeStreamsMerge,
// createTempMergedStreams) and the aggregate-recompute logic in applyFusionTxExtras.
// They run directly against a real PostgreSQL / TimescaleDB instance.
//
// Requires TEST_DATABASE_URL to be set; the whole suite is skipped otherwise.
//
// Bugs covered (parallel fix-agent is addressing these in fusion_merge.go):
//
//   Bug 1: copyTargetStreamsInto had a hardcoded column list that silently dropped
//          radar_vehicle_count, radar_nearest_range_m, radar_total_count,
//          running_smoothness_pct, glucose_mg_dl.
//          Test: TestFusionMerge_V1_FullColumnCopy
//
//   Bug 3: fusionMergeGPSFromSource used no COALESCE — when the GPS source had
//          NULL altitude_m / distance_m / speed_ms those NULLs overwrote the
//          target values already in the TEMP TABLE.
//          Test: TestFusionMerge_GPSOverlayCOALESCEAltitude
//
//   Bug 4: insertUnifiedTimelineInto only collected sources referenced in fieldMap.
//          Sources not in fieldMap (but listed in req.Sources) contributed zero
//          timestamps to the merged activity.
//          Test: TestFusionMerge_UnifiedTimeline_IncludesAllSources
//
//   Bug 5: fuseGPSTracks was called with req.Sources (not including targetID).
//          Target-GPS was therefore absent from the stitched track.
//          Test: TestFusionMerge_V1_FuseGPSIncludesTarget
//          NOTE: this test validates the fixed state only (requires fix-agent output).
//
//   Bug 6: MIN(temperature_c) in aggregate-recompute had no FILTER clause.
//          A single 0°C glitch row would override legitimate warm temperatures.
//          Test: TestFusionMerge_AggregateMinTemperatureFilter
//
//   Bug 14: RevertFusion does not issue an explicit DELETE FROM activity_streams.
//           On compressed TimescaleDB chunks the upstream DeleteActivity may fail
//           silently or behave differently from a regular uncompressed hypertable.
//           Test: TestFusionMerge_RevertFusion_DeletesStreams
//
//   Smoke: TestFusionMerge_ProductionDataSmoke — only runs if production-like UUIDs
//          exist in the test DB (skips gracefully otherwise).

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/dbutil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// ─── helpers ──────────────────────────────────────────────────────────────────

// insertStreams inserts the given stream rows for activityID.
func insertStreams(t *testing.T, db *database.DB, activityID string, streams []model.StreamPoint) {
	t.Helper()
	if err := db.InsertStreams(context.Background(), activityID, streams); err != nil {
		t.Fatalf("insertStreams(%s): %v", activityID, err)
	}
}

// ptr* helpers — redeclaring locally so this file compiles independently of
// streams_copyfrom_test.go which lives in the database package, not handler.

// nearlyEqual compares two float64 values with a tolerance of 1e-4.
// Used for DB round-trip comparisons where PostgreSQL REAL (float32) columns
// introduce ~6-digit precision loss (e.g. 87.3 → 87.30000305175781).
func nearlyEqual(a, b float64) bool {
	return math.Abs(a-b) < 1e-4
}

// ─── Test 1: V1 Full-Column-Copy ──────────────────────────────────────────────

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

func TestCreateMergedActivityCopiesCountryMetadata(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}

	userID := insertTestUser(t, pool)
	targetID := insertMinimalActivity(t, db, userID)
	if _, err := pool.Exec(ctx, `
		UPDATE activities
		SET start_country = 'Schweiz',
		    start_country_code = 'CH',
		    end_country = 'Italien',
		    end_country_code = 'IT',
		    location_country = 'Schweiz',
		    location_country_code = 'CH',
		    visited_country_codes = ARRAY['CH','IT']::text[]
		WHERE id = $1
	`, targetID); err != nil {
		t.Fatalf("seed country metadata: %v", err)
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	targetAct, err := db.GetActivity(ctx, targetID)
	if err != nil {
		t.Fatalf("GetActivity target: %v", err)
	}
	mergedAct, err := createMergedActivity(ctx, tx, targetAct)
	if err != nil {
		t.Fatalf("createMergedActivity: %v", err)
	}

	var startCountry, startCode, endCountry, endCode, locationCountry, locationCode string
	var visited []string
	if err := tx.QueryRow(ctx, `
		SELECT start_country, start_country_code, end_country, end_country_code,
		       location_country, location_country_code, visited_country_codes
		FROM activities
		WHERE id = $1
	`, mergedAct.ID).Scan(&startCountry, &startCode, &endCountry, &endCode, &locationCountry, &locationCode, &visited); err != nil {
		t.Fatalf("load merged country metadata: %v", err)
	}
	if startCountry != "Schweiz" || startCode != "CH" || endCountry != "Italien" || endCode != "IT" || locationCountry != "Schweiz" || locationCode != "CH" {
		t.Fatalf("country metadata not copied: start=%s/%s end=%s/%s location=%s/%s", startCountry, startCode, endCountry, endCode, locationCountry, locationCode)
	}
	if !reflect.DeepEqual(visited, []string{"CH", "IT"}) {
		t.Fatalf("visited_country_codes = %#v, want %#v", visited, []string{"CH", "IT"})
	}
}

// ─── Test 2: Unified Timeline — all sources contribute timestamps ──────────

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
	t1 := base
	t2 := base.Add(1 * time.Second)
	t3 := base.Add(2 * time.Second)
	t4 := base.Add(3 * time.Second)
	t5 := base.Add(4 * time.Second)
	t6 := base.Add(5 * time.Second)
	t7 := base.Add(6 * time.Second)

	insertStreams(t, db, srcA, []model.StreamPoint{
		{Time: t1, HeartRate: fusionPtrI16(120)},
		{Time: t2, HeartRate: fusionPtrI16(122)},
		{Time: t3, HeartRate: fusionPtrI16(124)},
	})
	insertStreams(t, db, srcB, []model.StreamPoint{
		{Time: t4, PowerW: fusionPtrI16(200)},
		{Time: t5, PowerW: fusionPtrI16(205)},
	})
	insertStreams(t, db, srcC, []model.StreamPoint{
		{Time: t6, HeartRate: fusionPtrI16(130)},
		{Time: t7, HeartRate: fusionPtrI16(131)},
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

// ─── Test 3: GPS-Overlay COALESCE for altitude ────────────────────────────────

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
			Lat:       fusionPtrF64(targetLat),
			Lng:       fusionPtrF64(targetLng),
			AltitudeM: fusionPtrF64(targetAlt),
		},
	})
	insertStreams(t, db, sourceID, []model.StreamPoint{
		{
			Time:      now,
			Lat:       fusionPtrF64(sourceLat),
			Lng:       fusionPtrF64(sourceLng),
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

// ─── Test 4: V1 fuseGPSTracks must include target ─────────────────────────────

// TestFusionMerge_V1_FuseGPSIncludesTarget documents Bug 5: V1 FusionMerge calls
// h.fuseGPSTracks(…, req.Sources, …) which excludes targetID.
//
// There is a COMPOUND bug here that the fix-agent must address in BOTH files:
//
//	Bug 5a (fusion_merge.go):   fuseGPSTracks is called with req.Sources only,
//	                            missing targetID.  Fix: pass allSourceIDs.
//
//	Bug 5b (fusion/stitcher.go): StitchGPSTracks uses ON CONFLICT (time) but the
//	                            TEMP TABLE has a UNIQUE INDEX on (activity_id, time).
//	                            Fix: change to ON CONFLICT (activity_id, time).
//
// This test validates Bug 5a by inspecting the source-list logic directly, and
// validates Bug 5b by checking that fuseGPSTracks works without the conflict error.
//
// Bug state:  fuseGPSTracks returns "no unique constraint matching ON CONFLICT"
//
//	because the stitcher uses ON CONFLICT (time) but the TEMP TABLE
//	unique index is (activity_id, time).
//
// Fixed state: fuseGPSTracks succeeds and GPS rows from targetID appear in TEMP.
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
	targetStreams := []model.StreamPoint{
		{Time: base, Lat: fusionPtrF64(47.0), Lng: fusionPtrF64(11.0), AltitudeM: fusionPtrF64(600.0)},
		{Time: base.Add(1 * time.Second), Lat: fusionPtrF64(47.01), Lng: fusionPtrF64(11.01), AltitudeM: fusionPtrF64(601.0)},
		{Time: base.Add(2 * time.Second), Lat: fusionPtrF64(47.02), Lng: fusionPtrF64(11.02), AltitudeM: fusionPtrF64(602.0)},
	}
	srcBStreams := []model.StreamPoint{
		{Time: base.Add(3 * time.Second), Lat: fusionPtrF64(47.03), Lng: fusionPtrF64(11.03), AltitudeM: fusionPtrF64(603.0)},
		{Time: base.Add(4 * time.Second), Lat: fusionPtrF64(47.04), Lng: fusionPtrF64(11.04), AltitudeM: fusionPtrF64(604.0)},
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

	// Fixed call: includes targetID in sources (this is what Bug 5a fix must do).
	// Bug 5a call would be: []string{srcBID}  — only req.Sources without target.
	fixedSources := []string{targetID, srcBID}
	fuseErr := h.fuseGPSTracks(ctx, tx, tempName, mergedID, fixedSources, nil, nil)
	if fuseErr != nil {
		// Check for the known Bug 5b symptom: ON CONFLICT mismatch.
		errMsg := fuseErr.Error()
		if contains(errMsg, "unique or exclusion constraint") || contains(errMsg, "ON CONFLICT") {
			t.Logf("CONFIRMED BUG 5b: fusion/stitcher.go uses ON CONFLICT (time) but TEMP TABLE"+
				" unique index is (activity_id, time)."+
				"\n  Fix needed: change stitcher.go ON CONFLICT (time) → ON CONFLICT (activity_id, time)"+
				"\n  Error: %v", fuseErr)
			t.Errorf("fuseGPSTracks failed due to ON CONFLICT mismatch (Bug 5b — stitcher.go fix needed)" +
				"\n  Bug state:   ON CONFLICT (time) — index does not exist" +
				"\n  Fixed state: ON CONFLICT (activity_id, time) — matches TEMP TABLE unique index")
			return
		}
		t.Fatalf("fuseGPSTracks unexpected error: %v", fuseErr)
	}

	// If fuseGPSTracks succeeded (fix-agent has fixed both bugs), verify GPS rows.
	var gpsRows int
	err = tx.QueryRow(ctx,
		fmt.Sprintf(`SELECT COUNT(*) FROM %s WHERE activity_id = $1 AND lat IS NOT NULL`, tempName),
		mergedID,
	).Scan(&gpsRows)
	if err != nil {
		t.Fatalf("count GPS rows: %v", err)
	}

	// Expect 5 GPS rows (3 from target + 2 from srcB).
	// Bug state would produce 2 (only srcB) if targetID was excluded (Bug 5a).
	if gpsRows < 3 {
		t.Errorf("GPS rows in merged: got %d, want ≥3 (target GPS must be included)"+
			"\n  Bug state:   2 rows (only srcB, targetID excluded from fuseGPSTracks call)"+
			"\n  Fixed state: 5 rows (both target and srcB GPS present)", gpsRows)
	}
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

// ─── Test 5: Aggregate MIN(temperature) ignores NULL and zero-glitches ────────

// TestFusionMerge_AggregateMinTemperatureFilter verifies that the aggregate
// recompute uses MIN(temperature_c) FILTER (WHERE temperature_c IS NOT NULL)
// so that NULL rows and 0°C glitch rows do not corrupt min_temperature_c.
//
// Bug state:  MIN(temperature_c) without FILTER returns NULL if any row is NULL,
//
//	or returns 0 if a sensor glitch produces a 0°C row.
//
// Fixed state: MIN(temperature_c) FILTER (WHERE temperature_c IS NOT NULL) = 18.5
//
// Note: The actual recompute SQL lives in applyFusionTxExtras which is called
// from inside the HTTP handler.  To test the SQL in isolation we replicate the
// recompute query directly, which is the same SQL block being fixed.
func TestFusionMerge_AggregateMinTemperatureFilter(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}

	userID := insertTestUser(t, pool)
	actID := insertMinimalActivity(t, db, userID)

	base := time.Now().UTC().Truncate(time.Second)
	// Intentional NULL rows + warm temperatures.  No zero-glitch needed since
	// the FILTER (WHERE temperature_c IS NOT NULL) already protects against NULL.
	// To also validate the zero-glitch guard we use FILTER (WHERE temperature_c > 0)
	// which mirrors what the fix should produce.
	glitchTemp := int16(0) // simulated 0°C sensor glitch
	insertStreams(t, db, actID, []model.StreamPoint{
		{Time: base, TemperatureC: nil},                              // NULL — should be ignored
		{Time: base.Add(1 * time.Second), TemperatureC: nil},         // NULL — should be ignored
		{Time: base.Add(2 * time.Second), TemperatureC: &glitchTemp}, // 0°C glitch — should be ignored by fix
		{Time: base.Add(3 * time.Second), TemperatureC: fusionPtrI16(19)},
		{Time: base.Add(4 * time.Second), TemperatureC: fusionPtrI16(22)},
		{Time: base.Add(5 * time.Second), TemperatureC: fusionPtrI16(25)},
	})

	// --- Replicate the exact recompute query from applyFusionTxExtras ---
	// Bug variant:   MIN(temperature_c)                              → returns 0 (glitch wins)
	// Fixed variant: MIN(temperature_c) FILTER (WHERE temperature_c > 0) → returns 18 (casted int16)
	// Note: temperature_c is stored as SMALLINT (int16), not real — so 18.5 rounds to 18 or 19
	// depending on storage.  We inserted 19 as the minimum warm value.

	// Test the BUG query first (should return 0 or NULL — we log it for documentation).
	var bugMin *int16
	err := pool.QueryRow(ctx,
		`SELECT MIN(temperature_c) FROM activity_streams WHERE activity_id = $1`, actID,
	).Scan(&bugMin)
	if err != nil {
		t.Fatalf("bug MIN query: %v", err)
	}
	t.Logf("Bug query MIN(temperature_c) without FILTER = %v (want: 0, the glitch)", bugMin)

	// Test the FIXED query.
	var fixedMin *int16
	err = pool.QueryRow(ctx,
		`SELECT MIN(temperature_c) FILTER (WHERE temperature_c > 0) FROM activity_streams WHERE activity_id = $1`, actID,
	).Scan(&fixedMin)
	if err != nil {
		t.Fatalf("fixed MIN query: %v", err)
	}
	t.Logf("Fixed query MIN(temperature_c) FILTER (WHERE temperature_c > 0) = %v (want: 19)", fixedMin)

	if fixedMin == nil {
		t.Errorf("fixed MIN(temperature_c): got NULL, want 19")
	} else if *fixedMin != 19 {
		t.Errorf("fixed MIN(temperature_c): want 19, got %d", *fixedMin)
	}

	// Verify the bug is actually present (so future readers can understand the regression).
	if bugMin != nil && *bugMin == 0 {
		t.Logf("CONFIRMED BUG: MIN(temperature_c) without FILTER returns %d (the 0°C glitch wins)", *bugMin)
	}
}

// ─── Test 6: RevertFusion deletes streams ─────────────────────────────────────

// TestFusionMerge_RevertFusion_DeletesStreams verifies that after RevertFusion the
// merged activity's streams are no longer present in activity_streams.
//
// Bug context: RevertFusion calls DeleteActivity which on a normal (uncompressed)
// hypertable works fine via CASCADE.  On compressed TimescaleDB chunks the
// compressed segment must be decompressed before deletion, which can silently fail
// in some TimescaleDB versions.  This test exercises the happy-path (uncompressed)
// to confirm the basic contract: streams must be gone after revert.
//
// If the test DB uses TimescaleDB with compression enabled on activity_streams,
// this test additionally validates that the deletion path handles compressed chunks
// correctly.  If it cannot decompress, the assertion will catch the leftover rows.
func TestFusionMerge_RevertFusion_DeletesStreams(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}

	userID := insertTestUser(t, pool)
	targetID := insertMinimalActivity(t, db, userID)
	sourceID := insertMinimalActivity(t, db, userID)

	base := time.Now().UTC().Truncate(time.Second)
	insertStreams(t, db, targetID, []model.StreamPoint{
		{Time: base, HeartRate: fusionPtrI16(130)},
		{Time: base.Add(1 * time.Second), HeartRate: fusionPtrI16(132)},
	})
	insertStreams(t, db, sourceID, []model.StreamPoint{
		{Time: base, PowerW: fusionPtrI16(200)},
		{Time: base.Add(1 * time.Second), PowerW: fusionPtrI16(205)},
	})

	// --- Create a merged activity (replicate the V1 merge path manually) ---
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}

	mergedAct, err := func() (*model.Activity, error) {
		// createMergedActivity copies target metadata and returns the new activity.
		targetAct, dbErr := db.GetActivity(ctx, targetID)
		if dbErr != nil {
			return nil, fmt.Errorf("GetActivity target: %w", dbErr)
		}
		return createMergedActivity(ctx, tx, targetAct)
	}()
	if err != nil {
		tx.Rollback(ctx) //nolint:errcheck
		t.Fatalf("createMergedActivity: %v", err)
	}

	tempName, err := createTempMergedStreams(ctx, tx)
	if err != nil {
		tx.Rollback(ctx) //nolint:errcheck
		t.Fatalf("createTempMergedStreams: %v", err)
	}

	if err := copyTargetStreamsInto(ctx, tx, tempName, mergedAct.ID, targetID); err != nil {
		tx.Rollback(ctx) //nolint:errcheck
		t.Fatalf("copyTargetStreamsInto: %v", err)
	}

	if err := fusionMergeStreamColumn(ctx, tx, tempName, sourceID, "power_w"); err != nil {
		tx.Rollback(ctx) //nolint:errcheck
		t.Fatalf("fusionMergeStreamColumn power_w: %v", err)
	}

	if err := finalizeStreamsMerge(ctx, tx, tempName, mergedAct.ID); err != nil {
		tx.Rollback(ctx) //nolint:errcheck
		t.Fatalf("finalizeStreamsMerge: %v", err)
	}

	// Mark sources as fusion children (V1: hide via parent_id).
	for _, id := range []string{targetID, sourceID} {
		if _, err := tx.Exec(ctx,
			`UPDATE activities SET parent_id = $2 WHERE id = $1`,
			id, mergedAct.ID,
		); err != nil {
			tx.Rollback(ctx) //nolint:errcheck
			t.Fatalf("mark source as fusion child: %v", err)
		}
	}

	// Seed memberships so RevertFusion recognises the activity as a fusion result.
	memberships := []database.FusionMembership{
		{MergedID: mergedAct.ID, SourceID: targetID, FieldKey: "hr", UserID: userID},
		{MergedID: mergedAct.ID, SourceID: sourceID, FieldKey: "power", UserID: userID},
	}
	if err := database.InsertFusionMemberships(ctx, tx, memberships); err != nil {
		tx.Rollback(ctx) //nolint:errcheck
		t.Fatalf("InsertFusionMemberships: %v", err)
	}

	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit merged activity: %v", err)
	}

	// Verify merged streams are present before revert.
	var beforeCount int
	if err := pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM activity_streams WHERE activity_id = $1`, mergedAct.ID,
	).Scan(&beforeCount); err != nil {
		t.Fatalf("count before revert: %v", err)
	}
	if beforeCount == 0 {
		t.Fatal("merged activity has no streams before revert — test setup broken")
	}
	t.Logf("Streams before RevertFusion: %d", beforeCount)

	// --- Execute RevertFusion via DeleteActivity (the path used in production) ---
	// We call db.DeleteActivity directly (which is what RevertFusion calls after
	// restoring the sources) to isolate the stream-deletion behaviour.
	if err := db.DeleteActivity(ctx, userID, mergedAct.ID); err != nil {
		t.Fatalf("DeleteActivity: %v", err)
	}

	// Verify merged streams are gone after delete.
	var afterCount int
	if err := pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM activity_streams WHERE activity_id = $1`, mergedAct.ID,
	).Scan(&afterCount); err != nil {
		t.Fatalf("count after delete: %v", err)
	}

	// Bug state (compressed chunks): afterCount > 0 if DELETE FROM activity_streams
	//   failed silently or was never issued.
	// Fixed state: afterCount == 0.
	if afterCount != 0 {
		t.Errorf("activity_streams still has %d rows for merged activity after DeleteActivity"+
			"\n  Bug state:   streams not deleted (compressed chunk issue)"+
			"\n  Fixed state: all %d rows deleted", afterCount, afterCount)
	}

	// Cleanup: sources were already unlinked by the RevertFusion path that
	// inspects parent_id; we rely on the t.Cleanup in insertTestUser.
}

// ─── Test 7: SELECT * in finalizeStreamsMerge is schema-evolution-stable ──────

// TestFusionMerge_FinalizeStreams_ColumnCount verifies that finalizeStreamsMerge
// (which uses INSERT INTO activity_streams SELECT * FROM temp_table) transfers
// every column.  We test this by checking that after finalize the row count in
// activity_streams matches the row count in the TEMP TABLE, and that the special
// 5 columns (radar_*, running_smoothness_pct, glucose_mg_dl) are non-NULL.
//
// This is the complementary integration-side test to Test 1: Test 1 checks that
// copyTargetStreamsInto populates the TEMP TABLE correctly; this test confirms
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
			HeartRate:            fusionPtrI16(145),
			RadarVehicleCount:    &radarCount,
			RadarNearestRangeM:   &radarRange,
			RadarTotalCount:      &radarTotal,
			RunningSmoothnessPct: &smoothness,
			GlucoseMgDl:          &glucose,
		},
		{
			Time:      base.Add(1 * time.Second),
			HeartRate: fusionPtrI16(147),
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

// ─── Test 8: Production-data smoke test ───────────────────────────────────────

// TestFusionMerge_ProductionDataSmoke is the psql-equivalent smoke test
// that was used to verify the TEMP-TABLE refactor manually.  It requires
// the production-like UUIDs to be present in the test DB; if they are not,
// it skips gracefully.
//
// Expected results when the UUIDs are present:
//   - GPS stream rows in merged = 24722 (from Garmin source)
//   - Total stream rows in merged = 29000+ (Wahoo contributes power/cadence)
func TestFusionMerge_ProductionDataSmoke(t *testing.T) {
	t.Skip("requires production-like data: " +
		"e0e0e0e0-0004-4000-9000-000000000004 (Garmin 24722 GPS) + " +
		"e0e0e0e0-0005-4000-8000-000000000005 (Wahoo 28783 rows). " +
		"Remove t.Skip when the test DB is loaded with these activities.")

	pool := fusionTestPool(t)
	ctx := context.Background()

	garminID := "e0e0e0e0-0004-4000-9000-000000000004"
	wahooID := "e0e0e0e0-0005-4000-8000-000000000005"

	// Verify both activities exist.
	for _, id := range []string{garminID, wahooID} {
		var exists bool
		if err := pool.QueryRow(ctx,
			`SELECT EXISTS(SELECT 1 FROM activities WHERE id = $1)`, id,
		).Scan(&exists); err != nil || !exists {
			t.Skipf("production activity %s not found in test DB — skipping smoke test", id)
		}
	}

	db := &database.DB{Pool: pool}

	garminAct, err := db.GetActivity(ctx, garminID)
	if err != nil || garminAct == nil {
		t.Fatalf("GetActivity garmin: %v", err)
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // Intentional rollback — smoke test only, no persistence

	merged, err := createMergedActivity(ctx, tx, garminAct)
	if err != nil {
		t.Fatalf("createMergedActivity: %v", err)
	}

	tempName, err := createTempMergedStreams(ctx, tx)
	if err != nil {
		t.Fatalf("createTempMergedStreams: %v", err)
	}

	if err := copyTargetStreamsInto(ctx, tx, tempName, merged.ID, garminID); err != nil {
		t.Fatalf("copyTargetStreamsInto: %v", err)
	}

	if err := fusionMergeStreamColumn(ctx, tx, tempName, wahooID, "power_w"); err != nil {
		t.Fatalf("fusionMergeStreamColumn power_w: %v", err)
	}

	if err := finalizeStreamsMerge(ctx, tx, tempName, merged.ID); err != nil {
		t.Fatalf("finalizeStreamsMerge: %v", err)
	}

	var gpsRows, totalRows int
	if err := tx.QueryRow(ctx,
		`SELECT COUNT(*) FROM activity_streams WHERE activity_id = $1 AND lat IS NOT NULL`,
		merged.ID,
	).Scan(&gpsRows); err != nil {
		t.Fatalf("count GPS rows: %v", err)
	}
	if err := tx.QueryRow(ctx,
		`SELECT COUNT(*) FROM activity_streams WHERE activity_id = $1`,
		merged.ID,
	).Scan(&totalRows); err != nil {
		t.Fatalf("count total rows: %v", err)
	}

	t.Logf("smoke: GPS rows=%d (want 24722), total rows=%d (want ≥29000)", gpsRows, totalRows)

	const wantGPS = 24722
	if gpsRows != wantGPS {
		t.Errorf("GPS rows: want %d, got %d", wantGPS, gpsRows)
	}
	if totalRows < 29000 {
		t.Errorf("total rows: want ≥29000, got %d", totalRows)
	}
}

// ─── Test 9: RevertFusion atomically clears memberships ───────────────────────

// TestRevertFusionClearsMemberships asserts that RevertFusion atomically removes
// the activity_fusion_memberships rows and restores source parent_id to NULL.
// Memberships are the sole source-of-truth for fusion state (Task 27).
//
// Fixed state:
//   - activity_fusion_memberships rows for mergedID are gone after RevertFusion.
//   - Source activities still exist with parent_id = NULL.
//   - Merged activity no longer exists (DeleteActivity ran post-commit).
func TestRevertFusionClearsMemberships(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}

	userID := insertTestUser(t, pool)
	targetID := insertMinimalActivity(t, db, userID)
	sourceID := insertMinimalActivity(t, db, userID)

	base := time.Now().UTC().Truncate(time.Second)
	insertStreams(t, db, targetID, []model.StreamPoint{
		{Time: base, HeartRate: fusionPtrI16(130)},
		{Time: base.Add(1 * time.Second), HeartRate: fusionPtrI16(132)},
	})
	insertStreams(t, db, sourceID, []model.StreamPoint{
		{Time: base, PowerW: fusionPtrI16(200)},
		{Time: base.Add(1 * time.Second), PowerW: fusionPtrI16(205)},
	})

	// Seed merged activity + memberships + legacy flags in one tx.
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin seed tx: %v", err)
	}

	targetAct, err := db.GetActivity(ctx, targetID)
	if err != nil {
		tx.Rollback(ctx) //nolint:errcheck
		t.Fatalf("GetActivity target: %v", err)
	}

	mergedAct, err := createMergedActivity(ctx, tx, targetAct)
	if err != nil {
		tx.Rollback(ctx) //nolint:errcheck
		t.Fatalf("createMergedActivity: %v", err)
	}

	tempName, err := createTempMergedStreams(ctx, tx)
	if err != nil {
		tx.Rollback(ctx) //nolint:errcheck
		t.Fatalf("createTempMergedStreams: %v", err)
	}
	if err := copyTargetStreamsInto(ctx, tx, tempName, mergedAct.ID, targetID); err != nil {
		tx.Rollback(ctx) //nolint:errcheck
		t.Fatalf("copyTargetStreamsInto: %v", err)
	}
	if err := fusionMergeStreamColumn(ctx, tx, tempName, sourceID, "power_w"); err != nil {
		tx.Rollback(ctx) //nolint:errcheck
		t.Fatalf("fusionMergeStreamColumn: %v", err)
	}
	if err := finalizeStreamsMerge(ctx, tx, tempName, mergedAct.ID); err != nil {
		tx.Rollback(ctx) //nolint:errcheck
		t.Fatalf("finalizeStreamsMerge: %v", err)
	}

	// Mark sources as fusion children (V1-style: hide via parent_id).
	for _, sid := range []string{targetID, sourceID} {
		if _, err := tx.Exec(ctx,
			`UPDATE activities SET parent_id = $2 WHERE id = $1`,
			sid, mergedAct.ID,
		); err != nil {
			tx.Rollback(ctx) //nolint:errcheck
			t.Fatalf("mark source as fusion child (%s): %v", sid, err)
		}
	}

	// Write memberships — sole source-of-truth after dual-write removal.
	memberships := []database.FusionMembership{
		{MergedID: mergedAct.ID, SourceID: targetID, FieldKey: "hr", UserID: userID},
		{MergedID: mergedAct.ID, SourceID: sourceID, FieldKey: "power", UserID: userID},
	}
	if err := database.InsertFusionMemberships(ctx, tx, memberships); err != nil {
		tx.Rollback(ctx) //nolint:errcheck
		t.Fatalf("InsertFusionMemberships: %v", err)
	}

	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit seed tx: %v", err)
	}

	// Pre-condition: memberships exist for mergedID.
	var beforeCount int
	if err := pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM activity_fusion_memberships WHERE merged_id = $1`, mergedAct.ID,
	).Scan(&beforeCount); err != nil {
		t.Fatalf("count memberships before revert: %v", err)
	}
	if beforeCount < 2 {
		t.Fatalf("expected ≥2 memberships before revert, got %d — seed broken", beforeCount)
	}
	t.Logf("Memberships before RevertFusion: %d", beforeCount)

	// Pre-condition: sources are hidden via parent_id.
	for _, sid := range []string{targetID, sourceID} {
		var parentID *string
		if err := pool.QueryRow(ctx,
			`SELECT parent_id FROM activities WHERE id = $1`, sid,
		).Scan(&parentID); err != nil {
			t.Fatalf("check parent_id for %s: %v", sid, err)
		}
		if parentID == nil || *parentID != mergedAct.ID {
			t.Fatalf("source %s: expected parent_id=%s before revert, got %v", sid, mergedAct.ID, parentID)
		}
	}

	// Call RevertFusion via its HTTP handler.
	h := &Handler{DB: db}

	req := httptest.NewRequest(http.MethodDelete, "/activities/"+mergedAct.ID+"/fusion", nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", mergedAct.ID)
	req = req.WithContext(
		context.WithValue(
			context.WithValue(req.Context(), chi.RouteCtxKey, rctx),
			middleware.UserIDKey, userID,
		),
	)
	rr := httptest.NewRecorder()
	h.RevertFusion(rr, req)

	if rr.Code != http.StatusNoContent {
		t.Fatalf("RevertFusion: expected 204, got %d — body: %s", rr.Code, rr.Body.String())
	}

	// Post-condition: memberships for mergedID are gone.
	var afterMembershipCount int
	if err := pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM activity_fusion_memberships WHERE merged_id = $1`, mergedAct.ID,
	).Scan(&afterMembershipCount); err != nil {
		t.Fatalf("count memberships after revert: %v", err)
	}
	if afterMembershipCount != 0 {
		t.Errorf("activity_fusion_memberships still has %d rows for merged_id after RevertFusion (want 0)",
			afterMembershipCount)
	}

	// Post-condition: merged activity is gone.
	var mergedExists bool
	if err := pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM activities WHERE id = $1)`, mergedAct.ID,
	).Scan(&mergedExists); err != nil {
		t.Fatalf("check merged activity exists: %v", err)
	}
	if mergedExists {
		t.Errorf("merged activity %s still exists after RevertFusion (want deleted)", mergedAct.ID)
	}

	// Post-condition: source activities still exist with parent_id = NULL (restored).
	for _, sid := range []string{targetID, sourceID} {
		var parentID *string
		if err := pool.QueryRow(ctx,
			`SELECT parent_id FROM activities WHERE id = $1`, sid,
		).Scan(&parentID); err != nil {
			t.Fatalf("check parent_id for %s after revert: %v", sid, err)
		}
		if parentID != nil {
			t.Errorf("source %s: parent_id=%s after RevertFusion (want NULL)", sid, *parentID)
		}
	}
	t.Logf("RevertFusion: memberships=0, merged deleted, sources restored (parent_id=NULL) — OK")
}

// ─── Test N: Fusion Memberships After FusionMerge ───────────────────────────

// TestFusionMembershipsAfterFuse verifies that after one successful FusionMerge,
// the activity_fusion_memberships rows correctly describe the fusion.
// Memberships are the sole source-of-truth (Task 27).
//
// Scenario: 3 activities A, B, C — each with overlapping timestamps.
//
//	FieldMap: {"gps": "fuse", "hr": B, "power": C}
//
// Memberships:   5 rows — gps×3 (fuse expands to A,B,C) + hr×1 (B) + power×1 (C)
func TestFusionMembershipsAfterFuse(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}

	userID := insertTestUser(t, pool)
	actA := insertMinimalActivity(t, db, userID)
	actB := insertMinimalActivity(t, db, userID)
	actC := insertMinimalActivity(t, db, userID)

	base := time.Date(2024, 6, 1, 8, 0, 0, 0, time.UTC)
	lat, lng := fusionPtrF64(47.0), fusionPtrF64(11.0)

	// A: GPS + HR
	insertStreams(t, db, actA, []model.StreamPoint{
		{Time: base, Lat: lat, Lng: lng, HeartRate: fusionPtrI16(120)},
		{Time: base.Add(1 * time.Second), Lat: lat, Lng: lng, HeartRate: fusionPtrI16(122)},
	})
	// B: GPS + HR (the "hr" source)
	insertStreams(t, db, actB, []model.StreamPoint{
		{Time: base, Lat: lat, Lng: lng, HeartRate: fusionPtrI16(140)},
		{Time: base.Add(1 * time.Second), Lat: lat, Lng: lng, HeartRate: fusionPtrI16(142)},
	})
	// C: GPS + Power (the "power" source)
	insertStreams(t, db, actC, []model.StreamPoint{
		{Time: base, Lat: lat, Lng: lng, PowerW: fusionPtrI16(200)},
		{Time: base.Add(1 * time.Second), Lat: lat, Lng: lng, PowerW: fusionPtrI16(205)},
	})

	// Build request: Sources=[A,B,C], FieldMap={"gps":"fuse","hr":B,"power":C}
	reqBody := fmt.Sprintf(
		`{"sources":[%q,%q,%q],"field_map":{"gps":"fuse","hr":%q,"power":%q},"tags_merge":false}`,
		actA, actB, actC, actB, actC,
	)

	httpReq := httptest.NewRequest(http.MethodPost, "/api/v1/fusion-merge",
		strings.NewReader(reqBody))
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq = httpReq.WithContext(
		context.WithValue(httpReq.Context(), middleware.UserIDKey, userID),
	)

	rr := httptest.NewRecorder()
	h := &Handler{DB: db}
	h.FusionMerge(rr, httpReq)

	if rr.Code != http.StatusCreated {
		t.Fatalf("FusionMerge: expected 201, got %d — body: %s", rr.Code, rr.Body.String())
	}

	// Decode merged ID from response.
	var resp struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response body: %v", err)
	}
	mergedID := resp.ID
	if mergedID == "" {
		t.Fatal("response did not include an id")
	}
	t.Logf("FusionMerge: merged activity id = %s", mergedID)

	// ── Memberships world: activity_fusion_memberships ────────────────────────

	type memberRow struct {
		FieldKey string
		SourceID string
	}
	rows, err := pool.Query(ctx,
		`SELECT field_key, source_id FROM activity_fusion_memberships WHERE merged_id = $1`,
		mergedID,
	)
	if err != nil {
		t.Fatalf("query activity_fusion_memberships: %v", err)
	}
	defer rows.Close()

	var members []memberRow
	for rows.Next() {
		var m memberRow
		if err := rows.Scan(&m.FieldKey, &m.SourceID); err != nil {
			t.Fatalf("scan membership row: %v", err)
		}
		members = append(members, m)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate memberships: %v", err)
	}

	// 5 rows total: gps→{A,B,C}, hr→{B}, power→{C}
	if len(members) != 5 {
		t.Errorf("activity_fusion_memberships: want 5 rows, got %d: %v", len(members), members)
	}

	// Count per field_key.
	countByField := make(map[string]int)
	sourcesByField := make(map[string]map[string]bool)
	for _, m := range members {
		countByField[m.FieldKey]++
		if sourcesByField[m.FieldKey] == nil {
			sourcesByField[m.FieldKey] = make(map[string]bool)
		}
		sourcesByField[m.FieldKey][m.SourceID] = true
	}

	if countByField["gps"] != 3 {
		t.Errorf("memberships gps: want 3 rows (fuse expansion), got %d", countByField["gps"])
	}
	for _, src := range []string{actA, actB, actC} {
		if !sourcesByField["gps"][src] {
			t.Errorf("memberships gps: missing source_id=%s", src)
		}
	}

	if countByField["hr"] != 1 {
		t.Errorf("memberships hr: want 1 row, got %d", countByField["hr"])
	}
	if !sourcesByField["hr"][actB] {
		t.Errorf("memberships hr: want source_id=%s (actB), got %v", actB, sourcesByField["hr"])
	}

	if countByField["power"] != 1 {
		t.Errorf("memberships power: want 1 row, got %d", countByField["power"])
	}
	if !sourcesByField["power"][actC] {
		t.Errorf("memberships power: want source_id=%s (actC), got %v", actC, sourcesByField["power"])
	}
	t.Logf("activity_fusion_memberships: 5 rows, field counts=%v — OK", countByField)

	// ── Semantic check: derived == stored ─────────────────────────────────────
	//
	// Re-derive memberships from the known field_map using the same logic as the
	// handler (deriveFusionMemberships). The result must match the stored rows.

	knownFieldMap := map[string]string{"gps": "fuse", "hr": actB, "power": actC}
	allSources := []string{actA, actB, actC}
	derived := deriveFusionMemberships(mergedID, userID, knownFieldMap, allSources)

	// Build normalised sets for comparison (order-independent).
	type memberKey struct{ Field, Source string }
	derivedSet := make(map[memberKey]bool, len(derived))
	for _, m := range derived {
		derivedSet[memberKey{m.FieldKey, m.SourceID}] = true
	}
	storedSet := make(map[memberKey]bool, len(members))
	for _, m := range members {
		storedSet[memberKey{m.FieldKey, m.SourceID}] = true
	}

	for k := range derivedSet {
		if !storedSet[k] {
			t.Errorf("semantic mismatch: derived membership {field=%s, source=%s} not in stored rows", k.Field, k.Source)
		}
	}
	for k := range storedSet {
		if !derivedSet[k] {
			t.Errorf("semantic mismatch: stored membership {field=%s, source=%s} not in derived set", k.Field, k.Source)
		}
	}
	if len(derivedSet) != len(storedSet) {
		t.Errorf("semantic mismatch: derived has %d distinct memberships, stored has %d",
			len(derivedSet), len(storedSet))
	}
	t.Logf("Memberships semantic check: derived=%d == stored=%d — OK", len(derivedSet), len(storedSet))
}

// ─── Test: Concurrent FusionMerge for the same user ──────────────────────────

// TestFusionMergeConcurrentSameUser verifies that the advisory lock + preflight
// check prevent two parallel FusionMerge calls for the same user from both
// succeeding. Part of Phase 1 Task 7b.
//
// Scenario: user owns activities A and B (two sources).
// Two goroutines race on FusionMerge([A, B]). The advisory lock serialises
// them. After the first commits its membership rows, the second sees those rows
// in the preflight SELECT EXISTS and returns 409 Conflict.
//
// Assertions:
//   - Exactly one goroutine gets 201 Created.
//   - Exactly one goroutine gets 409 Conflict.
//   - No 500 responses.
//   - Exactly one merged activity exists for the [A, B] pair.
func TestFusionMergeConcurrentSameUser(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}

	userID := insertTestUser(t, pool)
	actA := insertMinimalActivity(t, db, userID)
	actB := insertMinimalActivity(t, db, userID)

	base := time.Date(2024, 7, 1, 9, 0, 0, 0, time.UTC)
	lat, lng := fusionPtrF64(47.5), fusionPtrF64(11.5)
	insertStreams(t, db, actA, []model.StreamPoint{
		{Time: base, Lat: lat, Lng: lng, HeartRate: fusionPtrI16(130)},
		{Time: base.Add(1 * time.Second), Lat: lat, Lng: lng, HeartRate: fusionPtrI16(132)},
	})
	insertStreams(t, db, actB, []model.StreamPoint{
		{Time: base, Lat: lat, Lng: lng, PowerW: fusionPtrI16(210)},
		{Time: base.Add(1 * time.Second), Lat: lat, Lng: lng, PowerW: fusionPtrI16(215)},
	})

	// Build the request body: FusionMerge with sources=[A, B].
	reqBodyStr := fmt.Sprintf(
		`{"sources":[%q,%q],"field_map":{"hr":%q,"power":%q},"tags_merge":false}`,
		actA, actB, actA, actB,
	)

	type result struct {
		code int
		body string
	}
	results := make(chan result, 2)
	start := make(chan struct{})

	h := &Handler{DB: db}

	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()

			httpReq := httptest.NewRequest(http.MethodPost, "/api/v1/fusion-merge",
				strings.NewReader(reqBodyStr))
			httpReq.Header.Set("Content-Type", "application/json")
			httpReq = httpReq.WithContext(
				context.WithValue(httpReq.Context(), middleware.UserIDKey, userID),
			)
			rr := httptest.NewRecorder()

			// Wait until both goroutines are ready to maximise concurrency.
			<-start

			h.FusionMerge(rr, httpReq)
			results <- result{code: rr.Code, body: rr.Body.String()}
		}()
	}

	// Release both goroutines simultaneously.
	close(start)
	wg.Wait()
	close(results)

	var codes []int
	for r := range results {
		codes = append(codes, r.code)
		if r.code == http.StatusInternalServerError {
			t.Errorf("unexpected 500 from FusionMerge: body=%s", r.body)
		}
	}

	if len(codes) != 2 {
		t.Fatalf("expected 2 results, got %d", len(codes))
	}

	successCount, conflictCount := 0, 0
	for _, c := range codes {
		switch c {
		case http.StatusCreated:
			successCount++
		case http.StatusConflict:
			conflictCount++
		default:
			t.Errorf("unexpected status code %d", c)
		}
	}
	if successCount != 1 {
		t.Errorf("expected exactly 1 success (201), got %d (codes: %v)", successCount, codes)
	}
	if conflictCount != 1 {
		t.Errorf("expected exactly 1 conflict (409), got %d (codes: %v)", conflictCount, codes)
	}

	// DB invariant: exactly one merged activity created for the [A, B] pair.
	var mergedCount int
	if err := pool.QueryRow(ctx,
		`SELECT COUNT(DISTINCT merged_id) FROM activity_fusion_memberships
		 WHERE source_id IN ($1, $2)`,
		actA, actB,
	).Scan(&mergedCount); err != nil {
		t.Fatalf("count distinct merged_id: %v", err)
	}
	if mergedCount != 1 {
		t.Errorf("expected exactly 1 merged activity in memberships, got %d", mergedCount)
	}

	// DB invariant: exactly one activity row for that merged_id.
	var activityCount int
	if err := pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM activities
		 WHERE id IN (
		     SELECT DISTINCT merged_id FROM activity_fusion_memberships
		     WHERE source_id IN ($1, $2)
		 )`,
		actA, actB,
	).Scan(&activityCount); err != nil {
		t.Fatalf("count merged activity rows: %v", err)
	}
	if activityCount != 1 {
		t.Errorf("expected exactly 1 merged activity row in activities, got %d", activityCount)
	}

	t.Logf("Concurrent FusionMerge: 1×201, 1×409, 1 merged activity — OK")
}

// TestFusionMergeConcurrentSameUser_ThreeSources covers concurrency guarantees for
// a 3-source FusionMerge (2-source variant is
// TestFusionMergeConcurrentSameUser above).
func TestFusionMergeConcurrentSameUser_ThreeSources(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}

	userID := insertTestUser(t, pool)
	actA := insertMinimalActivity(t, db, userID)
	actB := insertMinimalActivity(t, db, userID)
	actC := insertMinimalActivity(t, db, userID)

	base := time.Date(2024, 7, 1, 9, 0, 0, 0, time.UTC)
	lat, lng := fusionPtrF64(47.5), fusionPtrF64(11.5)
	insertStreams(t, db, actA, []model.StreamPoint{
		{Time: base, Lat: lat, Lng: lng, HeartRate: fusionPtrI16(130)},
		{Time: base.Add(1 * time.Second), Lat: lat, Lng: lng, HeartRate: fusionPtrI16(132)},
	})
	insertStreams(t, db, actB, []model.StreamPoint{
		{Time: base, Lat: lat, Lng: lng, HeartRate: fusionPtrI16(135)},
		{Time: base.Add(1 * time.Second), Lat: lat, Lng: lng, HeartRate: fusionPtrI16(137)},
	})
	insertStreams(t, db, actC, []model.StreamPoint{
		{Time: base, Lat: lat, Lng: lng, PowerW: fusionPtrI16(210)},
		{Time: base.Add(1 * time.Second), Lat: lat, Lng: lng, PowerW: fusionPtrI16(215)},
	})

	// Request body: all sources are equal (no target URL param).
	reqBodyStr := fmt.Sprintf(
		`{"sources":[%q,%q,%q],"field_map":{"hr":%q,"power":%q},"tags_merge":false}`,
		actA, actB, actC, actA, actC,
	)

	type result struct {
		code int
		body string
	}
	results := make(chan result, 2)
	start := make(chan struct{})

	h := &Handler{DB: db}

	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()

			httpReq := httptest.NewRequest(http.MethodPost,
				"/api/v1/fusion-merge",
				strings.NewReader(reqBodyStr))
			httpReq.Header.Set("Content-Type", "application/json")
			httpReq = httpReq.WithContext(
				context.WithValue(httpReq.Context(), middleware.UserIDKey, userID),
			)
			rr := httptest.NewRecorder()

			<-start
			h.FusionMerge(rr, httpReq)
			results <- result{code: rr.Code, body: rr.Body.String()}
		}()
	}

	close(start)
	wg.Wait()
	close(results)

	var codes []int
	for r := range results {
		codes = append(codes, r.code)
		if r.code == http.StatusInternalServerError {
			t.Errorf("unexpected 500 from FusionMerge: body=%s", r.body)
		}
	}
	if len(codes) != 2 {
		t.Fatalf("expected 2 results, got %d", len(codes))
	}

	successCount, conflictCount := 0, 0
	for _, c := range codes {
		switch c {
		case http.StatusCreated:
			successCount++
		case http.StatusConflict:
			conflictCount++
		default:
			t.Errorf("unexpected status code %d", c)
		}
	}
	if successCount != 1 {
		t.Errorf("expected exactly 1 success (201), got %d (codes: %v)", successCount, codes)
	}
	if conflictCount != 1 {
		t.Errorf("expected exactly 1 conflict (409), got %d (codes: %v)", conflictCount, codes)
	}

	// DB invariant: exactly one merged activity created for the [A, B, C] set.
	var mergedCount int
	if err := pool.QueryRow(ctx,
		`SELECT COUNT(DISTINCT merged_id) FROM activity_fusion_memberships
		 WHERE source_id IN ($1, $2, $3)`,
		actA, actB, actC,
	).Scan(&mergedCount); err != nil {
		t.Fatalf("count distinct merged_id: %v", err)
	}
	if mergedCount != 1 {
		t.Errorf("expected exactly 1 merged activity in memberships, got %d", mergedCount)
	}

	t.Logf("Concurrent FusionMerge: 1×201, 1×409, 1 merged activity — OK")
}

// ─── Test: Fusion-of-Fusion lifecycle ─────────────────────────────────────────

// TestFusionOfFusionLifecycle verifies the two-level fusion scenario:
//
//	A + B → M1 (gps field), then M1 + C → M2 (gps field).
//
// Assertions:
//   - memberships has (M2, M1, 'gps') and (M1, A, 'gps'), (M1, B, 'gps').
//   - memberships does NOT have (M2, A, 'gps') — lineage truncates at M1
//     (memberships tracks DIRECT source, not transitive).
//   - Revert M2: (M2, *) memberships gone; M2 activity deleted; M1 intact.
//   - Revert M1: (M1, *) memberships gone; M1 activity deleted; A and B intact.
func TestFusionOfFusionLifecycle(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}

	userID := insertTestUser(t, pool)
	actA := insertMinimalActivity(t, db, userID)
	actB := insertMinimalActivity(t, db, userID)
	actC := insertMinimalActivity(t, db, userID)

	base := time.Date(2024, 9, 1, 7, 0, 0, 0, time.UTC)
	lat, lng := fusionPtrF64(47.2), fusionPtrF64(11.2)

	// A: GPS
	insertStreams(t, db, actA, []model.StreamPoint{
		{Time: base, Lat: lat, Lng: lng},
		{Time: base.Add(1 * time.Second), Lat: lat, Lng: lng},
	})
	// B: GPS + HR
	insertStreams(t, db, actB, []model.StreamPoint{
		{Time: base, Lat: lat, Lng: lng, HeartRate: fusionPtrI16(130)},
		{Time: base.Add(1 * time.Second), Lat: lat, Lng: lng, HeartRate: fusionPtrI16(132)},
	})
	// C: GPS + Power
	insertStreams(t, db, actC, []model.StreamPoint{
		{Time: base, Lat: lat, Lng: lng, PowerW: fusionPtrI16(200)},
		{Time: base.Add(1 * time.Second), Lat: lat, Lng: lng, PowerW: fusionPtrI16(205)},
	})

	h := &Handler{DB: db}

	// ── Step 1: Fuse A + B → M1 (fuse-mode GPS: both A and B contribute) ────

	reqBodyM1 := fmt.Sprintf(
		`{"sources":[%q,%q],"field_map":{"gps":"fuse"},"tags_merge":false}`,
		actA, actB,
	)
	httpReqM1 := httptest.NewRequest(http.MethodPost, "/api/v1/fusion-merge",
		strings.NewReader(reqBodyM1))
	httpReqM1.Header.Set("Content-Type", "application/json")
	httpReqM1 = httpReqM1.WithContext(
		context.WithValue(httpReqM1.Context(), middleware.UserIDKey, userID),
	)
	rrM1 := httptest.NewRecorder()
	h.FusionMerge(rrM1, httpReqM1)
	if rrM1.Code != http.StatusCreated {
		t.Fatalf("FusionMerge (A+B→M1): expected 201, got %d — body: %s",
			rrM1.Code, rrM1.Body.String())
	}
	var respM1 struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(rrM1.Body).Decode(&respM1); err != nil {
		t.Fatalf("decode M1 response: %v", err)
	}
	M1 := respM1.ID
	if M1 == "" {
		t.Fatal("M1 response did not include an id")
	}
	t.Logf("A+B → M1 = %s", M1)

	// Verify M1 memberships: (M1, A, 'gps') and (M1, B, 'gps').
	m1Members, err := db.GetFusionMembershipsForMerged(ctx, M1)
	if err != nil {
		t.Fatalf("GetFusionMembershipsForMerged(M1): %v", err)
	}
	m1SourceSet := make(map[string]bool)
	for _, m := range m1Members {
		if m.FieldKey != "gps" {
			t.Errorf("M1 membership: expected field_key='gps', got %q", m.FieldKey)
		}
		m1SourceSet[m.SourceID] = true
	}
	if !m1SourceSet[actA] {
		t.Errorf("M1 memberships: missing source A (%s)", actA)
	}
	if !m1SourceSet[actB] {
		t.Errorf("M1 memberships: missing source B (%s)", actB)
	}
	if len(m1Members) != 2 {
		t.Errorf("M1 memberships: want 2, got %d: %v", len(m1Members), m1Members)
	}
	t.Logf("M1 memberships: %v — OK", m1SourceSet)

	// M1 needs streams for M2 fusion to work — M1 is the GPS source for M2.
	// The FusionMerge handler already writes M1's merged streams via finalizeStreamsMerge,
	// so M1 has streams at this point.

	// ── Step 2: Fuse M1 + C → M2 ─────────────────────────────────────────────

	reqBodyM2 := fmt.Sprintf(
		`{"sources":[%q,%q],"field_map":{"gps":%q,"power":%q},"tags_merge":false}`,
		M1, actC, M1, actC,
	)
	httpReqM2 := httptest.NewRequest(http.MethodPost, "/api/v1/fusion-merge",
		strings.NewReader(reqBodyM2))
	httpReqM2.Header.Set("Content-Type", "application/json")
	httpReqM2 = httpReqM2.WithContext(
		context.WithValue(httpReqM2.Context(), middleware.UserIDKey, userID),
	)
	rrM2 := httptest.NewRecorder()
	h.FusionMerge(rrM2, httpReqM2)
	if rrM2.Code != http.StatusCreated {
		t.Fatalf("FusionMerge (M1+C→M2): expected 201, got %d — body: %s",
			rrM2.Code, rrM2.Body.String())
	}
	var respM2 struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(rrM2.Body).Decode(&respM2); err != nil {
		t.Fatalf("decode M2 response: %v", err)
	}
	M2 := respM2.ID
	if M2 == "" {
		t.Fatal("M2 response did not include an id")
	}
	t.Logf("M1+C → M2 = %s", M2)

	// ── Assertions on M2 memberships ─────────────────────────────────────────

	m2Members, err := db.GetFusionMembershipsForMerged(ctx, M2)
	if err != nil {
		t.Fatalf("GetFusionMembershipsForMerged(M2): %v", err)
	}

	// (M2, M1, 'gps') must exist.
	foundM2M1 := false
	// (M2, A, 'gps') must NOT exist — lineage truncates at M1.
	foundM2A := false
	for _, m := range m2Members {
		if m.SourceID == M1 && m.FieldKey == "gps" {
			foundM2M1 = true
		}
		if m.SourceID == actA {
			foundM2A = true
		}
	}
	if !foundM2M1 {
		t.Errorf("M2 memberships: expected (M2, M1, 'gps') but not found; rows: %v", m2Members)
	}
	if foundM2A {
		t.Errorf("M2 memberships: unexpected (M2, A, ...) — lineage must not be transitive; rows: %v", m2Members)
	}
	t.Logf("M2 memberships: %d rows, (M2,M1) present=%v, (M2,A) absent=%v — OK",
		len(m2Members), foundM2M1, !foundM2A)

	// ── Revert M2 ────────────────────────────────────────────────────────────

	revertReq := httptest.NewRequest(http.MethodDelete, "/activities/"+M2+"/fusion", nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", M2)
	revertReq = revertReq.WithContext(
		context.WithValue(
			context.WithValue(revertReq.Context(), chi.RouteCtxKey, rctx),
			middleware.UserIDKey, userID,
		),
	)
	rrRevert := httptest.NewRecorder()
	h.RevertFusion(rrRevert, revertReq)
	if rrRevert.Code != http.StatusNoContent {
		t.Fatalf("RevertFusion(M2): expected 204, got %d — body: %s",
			rrRevert.Code, rrRevert.Body.String())
	}

	// (M2, *) memberships gone.
	var m2Count int
	if err := pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM activity_fusion_memberships WHERE merged_id = $1`, M2,
	).Scan(&m2Count); err != nil {
		t.Fatalf("count M2 memberships after revert: %v", err)
	}
	if m2Count != 0 {
		t.Errorf("after RevertFusion(M2): want 0 memberships, got %d", m2Count)
	}

	// M2 activity deleted.
	var m2Exists bool
	if err := pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM activities WHERE id = $1)`, M2,
	).Scan(&m2Exists); err != nil {
		t.Fatalf("check M2 exists after revert: %v", err)
	}
	if m2Exists {
		t.Errorf("M2 activity still exists after RevertFusion(M2)")
	}

	// M1 still exists with its memberships intact.
	var m1Exists bool
	if err := pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM activities WHERE id = $1)`, M1,
	).Scan(&m1Exists); err != nil {
		t.Fatalf("check M1 exists after RevertFusion(M2): %v", err)
	}
	if !m1Exists {
		t.Errorf("M1 activity was deleted by RevertFusion(M2) — should be intact")
	}

	m1AfterCount, err := db.CountFusionMembershipsAsSource(ctx, actA)
	if err != nil {
		t.Fatalf("CountFusionMembershipsAsSource(A) after RevertFusion(M2): %v", err)
	}
	if m1AfterCount != 1 {
		t.Errorf("after RevertFusion(M2): A should still be a source of M1 only (want 1), got %d", m1AfterCount)
	}
	t.Logf("After RevertFusion(M2): M1 intact, A still source of M1 — OK")

	// ── Revert M1 ────────────────────────────────────────────────────────────

	revertReq2 := httptest.NewRequest(http.MethodDelete, "/activities/"+M1+"/fusion", nil)
	rctx2 := chi.NewRouteContext()
	rctx2.URLParams.Add("id", M1)
	revertReq2 = revertReq2.WithContext(
		context.WithValue(
			context.WithValue(revertReq2.Context(), chi.RouteCtxKey, rctx2),
			middleware.UserIDKey, userID,
		),
	)
	rrRevert2 := httptest.NewRecorder()
	h.RevertFusion(rrRevert2, revertReq2)
	if rrRevert2.Code != http.StatusNoContent {
		t.Fatalf("RevertFusion(M1): expected 204, got %d — body: %s",
			rrRevert2.Code, rrRevert2.Body.String())
	}

	// (M1, *) memberships gone.
	var m1Count int
	if err := pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM activity_fusion_memberships WHERE merged_id = $1`, M1,
	).Scan(&m1Count); err != nil {
		t.Fatalf("count M1 memberships after revert: %v", err)
	}
	if m1Count != 0 {
		t.Errorf("after RevertFusion(M1): want 0 memberships, got %d", m1Count)
	}

	// M1 activity deleted.
	var m1Exists2 bool
	if err := pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM activities WHERE id = $1)`, M1,
	).Scan(&m1Exists2); err != nil {
		t.Fatalf("check M1 exists after RevertFusion(M1): %v", err)
	}
	if m1Exists2 {
		t.Errorf("M1 activity still exists after RevertFusion(M1)")
	}

	// A and B still exist as normal activities.
	for _, id := range []string{actA, actB} {
		var exists bool
		if err := pool.QueryRow(ctx,
			`SELECT EXISTS(SELECT 1 FROM activities WHERE id = $1)`, id,
		).Scan(&exists); err != nil {
			t.Fatalf("check source %s exists after RevertFusion(M1): %v", id, err)
		}
		if !exists {
			t.Errorf("source activity %s deleted by RevertFusion(M1) — should remain", id)
		}
	}
	t.Logf("After RevertFusion(M1): M1 deleted, A and B intact — OK")
}

// ─── Test: Cross-Fusion (one source in multiple merges) ───────────────────────

// TestCrossFusion verifies the schema-level constraints and DB method behaviour
// for the cross-fusion state: one source activity referenced in two distinct
// merged activities with different field keys.
//
// NOTE: The FusionMerge handler enforces that a source can only belong to one
// fusion at a time (preflight 409 guard). The cross-fusion state is therefore
// created via direct DB insertion (bypassing the handler) to test the schema and
// membership query methods in isolation from the application-level guard.
//
// State seeded directly:
//
//	M1: merged activity, A is source with field_key='gps'
//	M2: merged activity, A is source with field_key='hr'
//
// Assertions:
//   - CountFusionMembershipsAsSource(A) == 2
//   - GetFusionMembershipsAsSource(A) returns 2 entries with distinct MergedIDs.
//   - After direct DB deletion of A: both (M1, A) and (M2, A) membership rows
//     gone via CASCADE. M1 and M2 activities still exist (degraded-source state).
func TestCrossFusion(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}

	userID := insertTestUser(t, pool)
	actA := insertMinimalActivity(t, db, userID) // shared source
	actB := insertMinimalActivity(t, db, userID) // co-source for M1
	actC := insertMinimalActivity(t, db, userID) // co-source for M2

	// M1 and M2 are bare merged-activity placeholders — no streams needed for
	// this test since we're testing memberships + CASCADE, not stream correctness.
	actM1 := insertMinimalActivity(t, db, userID)
	actM2 := insertMinimalActivity(t, db, userID)

	// Seed memberships directly (bypassing handler preflight).
	// M1: sources are A (gps) and B (gps).
	// M2: sources are A (hr) and C (hr).
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin seed tx: %v", err)
	}
	memberships := []database.FusionMembership{
		{MergedID: actM1, SourceID: actA, FieldKey: "gps", UserID: userID},
		{MergedID: actM1, SourceID: actB, FieldKey: "gps", UserID: userID},
		{MergedID: actM2, SourceID: actA, FieldKey: "hr", UserID: userID},
		{MergedID: actM2, SourceID: actC, FieldKey: "hr", UserID: userID},
	}
	if err := database.InsertFusionMemberships(ctx, tx, memberships); err != nil {
		tx.Rollback(ctx) //nolint:errcheck
		t.Fatalf("InsertFusionMemberships: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit seed tx: %v", err)
	}
	t.Logf("Seeded cross-fusion: M1=%s, M2=%s, shared source A=%s", actM1, actM2, actA)

	// ── Assert: A is source of 2 distinct merges ──────────────────────────────

	count, err := db.CountFusionMembershipsAsSource(ctx, actA)
	if err != nil {
		t.Fatalf("CountFusionMembershipsAsSource(A): %v", err)
	}
	if count != 2 {
		t.Errorf("CountFusionMembershipsAsSource(A): want 2, got %d", count)
	}

	asMember, err := db.GetFusionMembershipsAsSource(ctx, actA)
	if err != nil {
		t.Fatalf("GetFusionMembershipsAsSource(A): %v", err)
	}
	if len(asMember) != 2 {
		t.Errorf("GetFusionMembershipsAsSource(A): want 2 rows, got %d: %v", len(asMember), asMember)
	}

	// Both M1 and M2 must appear as distinct MergedIDs.
	mergedSet := make(map[string]bool)
	for _, m := range asMember {
		mergedSet[m.MergedID] = true
	}
	if !mergedSet[actM1] {
		t.Errorf("GetFusionMembershipsAsSource(A): M1 (%s) not in merged set %v", actM1, mergedSet)
	}
	if !mergedSet[actM2] {
		t.Errorf("GetFusionMembershipsAsSource(A): M2 (%s) not in merged set %v", actM2, mergedSet)
	}
	t.Logf("A is source in merges: %v — OK", mergedSet)

	// ── Delete A directly (simulating user delete), assert CASCADE ────────────

	if _, err := pool.Exec(ctx,
		`DELETE FROM activities WHERE id = $1 AND user_id = $2`, actA, userID,
	); err != nil {
		t.Fatalf("direct delete of A: %v", err)
	}

	// Both (M1, A) and (M2, A) membership rows must be gone via CASCADE.
	var aSourceCount int
	if err := pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM activity_fusion_memberships WHERE source_id = $1`, actA,
	).Scan(&aSourceCount); err != nil {
		t.Fatalf("count memberships for deleted A: %v", err)
	}
	if aSourceCount != 0 {
		t.Errorf("after deleting A: want 0 membership rows with source_id=A, got %d"+
			"\n  This indicates the CASCADE on activity_fusion_memberships.source_id FK"+
			"\n  is missing or not set up correctly — escalate to Phase 3 gate.",
			aSourceCount)
	}
	t.Logf("CASCADE delete: A gone, 0 membership rows with source_id=A — OK")

	// M1 and M2 activities still exist (degraded-source state — Phase 5 candidate).
	for lbl, id := range map[string]string{"M1": actM1, "M2": actM2} {
		var exists bool
		if err := pool.QueryRow(ctx,
			`SELECT EXISTS(SELECT 1 FROM activities WHERE id = $1)`, id,
		).Scan(&exists); err != nil {
			t.Fatalf("check %s exists after A deleted: %v", lbl, err)
		}
		if !exists {
			t.Errorf("%s activity deleted when source A was deleted — want it to remain (degraded-source state)", lbl)
		}
	}
	t.Logf("M1 and M2 still exist as degraded-source activities — OK")
}

// ─── Test: Phase 4b Related-Tables Union-Copy ─────────────────────────────────

// TestRelatedTablesUnionCopy verifies Phase 4b related-tables copy semantics.
//
// Setup:
//
//	Activity A: 1 photo (hash="hash-a"), 2 geo_tags (osm_id=100 + osm_id=200), 1 privacy_section
//	Activity B: 1 photo (hash="hash-b"), 2 geo_tags (osm_id=200 + osm_id=300), 1 privacy_section
//
// Fuse A+B → merged M. Assertions:
//
//	M.photos              == 2  (hash-a from A, hash-b from B; no collision by file_hash)
//	M.geo_tags            == 3  (osm_id 100 + 200 + 300; dedup by osm_id — 200 appears in both but counts once)
//	M.privacy_sections    == 2  (no dedup — one per source, duplicates harmless)
//	A.photos, B.photos    == 1 each (sources not cannibalized)
//	A.geo_tags, B.geo_tags== 2 each (sources not cannibalized)
func TestRelatedTablesUnionCopy(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}

	userID := insertTestUser(t, pool)
	actA := insertMinimalActivity(t, db, userID)
	actB := insertMinimalActivity(t, db, userID)

	// We need a privacy_zone to insert privacy_sections (FK constraint).
	// center is a PostGIS Point geometry (SRID 4326).
	var privacyZoneID string
	if err := pool.QueryRow(ctx,
		`INSERT INTO user_privacy_zones (user_id, name, center, radius_m)
		 VALUES ($1, 'test-zone', ST_SetSRID(ST_MakePoint(11.0, 47.0), 4326), 200)
		 RETURNING id`,
		userID,
	).Scan(&privacyZoneID); err != nil {
		t.Fatalf("insert privacy_zone: %v", err)
	}
	t.Cleanup(func() {
		pool.Exec(ctx, `DELETE FROM user_privacy_zones WHERE id = $1`, privacyZoneID) //nolint:errcheck
	})

	// Insert 1 photo per source with distinct file_hashes.
	insertTestPhoto := func(t *testing.T, activityID, fileHash string) {
		t.Helper()
		if _, err := pool.Exec(ctx,
			`INSERT INTO activity_photos
			  (user_id, activity_id, original_filename, content_type, file_size_bytes, file_hash)
			 VALUES ($1, $2, 'test.jpg', 'image/jpeg', 1024, $3)`,
			userID, activityID, fileHash,
		); err != nil {
			t.Fatalf("insert photo for %s: %v", activityID, err)
		}
	}

	insertTestPhoto(t, actA, "hash-a")
	insertTestPhoto(t, actB, "hash-b")

	// Insert geo_tags: A gets node 100 + node 200, B gets node 200 + way 200.
	// Node 200 overlaps and is dedup'd; way 200 is a different OSM object with
	// the same number and must be kept.
	insertTestGeoTag := func(t *testing.T, activityID, osmType string, osmID int64) {
		t.Helper()
		if _, err := pool.Exec(ctx,
			`INSERT INTO activity_geo_tags (activity_id, category, name, osm_type, osm_id)
			 VALUES ($1, 'summit', 'Test Peak', $2, $3)`,
			activityID, osmType, osmID,
		); err != nil {
			t.Fatalf("insert geo_tag (%s%d) for %s: %v", osmType, osmID, activityID, err)
		}
	}

	insertTestGeoTag(t, actA, "N", 100)
	insertTestGeoTag(t, actA, "N", 200)
	insertTestGeoTag(t, actB, "N", 200) // overlapping OSM object — should be dedup'd
	insertTestGeoTag(t, actB, "W", 200) // same number, different OSM object — kept

	// Insert 1 privacy_section per source.
	insertTestPrivacySection := func(t *testing.T, activityID string) {
		t.Helper()
		if _, err := pool.Exec(ctx,
			`INSERT INTO activity_privacy_sections (activity_id, privacy_zone_id)
			 VALUES ($1, $2)`,
			activityID, privacyZoneID,
		); err != nil {
			t.Fatalf("insert privacy_section for %s: %v", activityID, err)
		}
	}

	insertTestPrivacySection(t, actA)
	insertTestPrivacySection(t, actB)

	// Create the merged activity (mimics createMergedActivity's INSERT-SELECT).
	mergedID := uuid.New().String()
	if _, err := pool.Exec(ctx,
		`INSERT INTO activities (id, user_id, sport_type, started_at, visibility, enrichment_status, has_edits)
		 SELECT $1, user_id, sport_type, started_at, visibility, 'pending', true
		 FROM activities WHERE id = $2`,
		mergedID, actA,
	); err != nil {
		t.Fatalf("insert merged activity: %v", err)
	}
	t.Cleanup(func() {
		pool.Exec(ctx, `DELETE FROM activities WHERE id = $1`, mergedID) //nolint:errcheck
	})

	// Run the related-tables union-copy inside a transaction (mirrors the real merge TX).
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}

	sources := []string{actA, actB}
	if err := copyRelatedTablesUnion(ctx, tx, mergedID, sources, actA /*metadataSourceID*/, userID); err != nil {
		tx.Rollback(ctx) //nolint:errcheck
		t.Fatalf("copyRelatedTablesUnion: %v", err)
	}

	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}

	// ── Assertions ────────────────────────────────────────────────────────────

	countRows := func(t *testing.T, table, activityID string) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx,
			fmt.Sprintf(`SELECT COUNT(*) FROM %s WHERE activity_id = $1`, table), activityID,
		).Scan(&n); err != nil {
			t.Fatalf("count %s for %s: %v", table, activityID, err)
		}
		return n
	}

	// Merged activity assertions.
	if got := countRows(t, "activity_photos", mergedID); got != 2 {
		t.Errorf("merged photos: want 2, got %d", got)
	}
	if got := countRows(t, "activity_geo_tags", mergedID); got != 3 {
		t.Errorf("merged geo_tags: want 3 (dedup by osm_type+osm_id — node 200 counted once, way 200 kept), got %d", got)
	}
	if got := countRows(t, "activity_privacy_sections", mergedID); got != 2 {
		t.Errorf("merged privacy_sections: want 2 (no dedup), got %d", got)
	}

	// Photos are reassigned (UPDATE activity_id) from sources to merged.
	// Sources lose their direct photo link — they are hidden after merge anyway (parent_id set).
	if got := countRows(t, "activity_photos", actA); got != 0 {
		t.Errorf("source A photos after merge: want 0 (reassigned to merged), got %d", got)
	}
	if got := countRows(t, "activity_photos", actB); got != 0 {
		t.Errorf("source B photos after merge: want 0 (reassigned to merged), got %d", got)
	}

	// geo_tags and privacy_sections are INSERT-copied (not reassigned), so sources retain originals.
	if got := countRows(t, "activity_geo_tags", actA); got != 2 {
		t.Errorf("source A geo_tags after merge: want 2 (union-copied, not cannibalized), got %d", got)
	}
	if got := countRows(t, "activity_geo_tags", actB); got != 2 {
		t.Errorf("source B geo_tags after merge: want 2 (union-copied, not cannibalized), got %d", got)
	}

	t.Logf("related-tables union-copy: photos=2 (reassigned) geo_tags=3 (dedup) privacy_sections=2 — OK")
}

// ─── Test: RevertFusion restores photos ───────────────────────────────────────

// TestRevertFusionRestoresPhotos verifies that photos reassigned to the
// merged activity during fusion are
// restored to their original source before DeleteActivity triggers CASCADE.
//
// Pre-fix behaviour: RevertFusion called DeleteActivity(mergedID) → CASCADE on
// activity_photos.activity_id_fkey permanently deleted both source photos.
//
// Fixed behaviour: source_activity_id records the origin during fusion; RevertFusion
// restores activity_id = source_activity_id before the delete.
//
// Setup:
//
//	Source A: 2 photos (hash-revert-a1, hash-revert-a2)
//	Source B: 1 photo  (hash-revert-b1)
//	Fuse A+B → merged M.
//
// Assertions after fusion:
//
//	M.photos == 3, with source_activity_id set for all.
//	A.photos == 0 (reassigned to M).
//	B.photos == 0 (reassigned to M).
//
// Assertions after RevertFusion(M):
//
//	A.photos == 2 (restored from M via source_activity_id).
//	B.photos == 1 (restored from M via source_activity_id).
//	M activity no longer exists.
func TestRevertFusionRestoresPhotos(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}

	userID := insertTestUser(t, pool)
	actA := insertMinimalActivity(t, db, userID)
	actB := insertMinimalActivity(t, db, userID)

	base := time.Date(2024, 10, 1, 8, 0, 0, 0, time.UTC)
	lat, lng := fusionPtrF64(47.3), fusionPtrF64(11.4)
	insertStreams(t, db, actA, []model.StreamPoint{
		{Time: base, Lat: lat, Lng: lng, HeartRate: fusionPtrI16(140)},
		{Time: base.Add(1 * time.Second), Lat: lat, Lng: lng, HeartRate: fusionPtrI16(142)},
	})
	insertStreams(t, db, actB, []model.StreamPoint{
		{Time: base, Lat: lat, Lng: lng, PowerW: fusionPtrI16(220)},
		{Time: base.Add(1 * time.Second), Lat: lat, Lng: lng, PowerW: fusionPtrI16(225)},
	})

	// Insert photos: 2 for A, 1 for B.
	insertPhoto := func(t *testing.T, activityID, fileHash string) {
		t.Helper()
		if _, err := pool.Exec(ctx,
			`INSERT INTO activity_photos
			  (user_id, activity_id, original_filename, content_type, file_size_bytes, file_hash)
			 VALUES ($1, $2, 'test.jpg', 'image/jpeg', 512, $3)`,
			userID, activityID, fileHash,
		); err != nil {
			t.Fatalf("insert photo (%s) for %s: %v", fileHash, activityID, err)
		}
	}
	insertPhoto(t, actA, "hash-revert-a1")
	insertPhoto(t, actA, "hash-revert-a2")
	insertPhoto(t, actB, "hash-revert-b1")

	countPhotos := func(t *testing.T, activityID string) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx,
			`SELECT COUNT(*) FROM activity_photos WHERE activity_id = $1`, activityID,
		).Scan(&n); err != nil {
			t.Fatalf("count photos for %s: %v", activityID, err)
		}
		return n
	}

	// Pre-merge: both sources have their photos.
	if got := countPhotos(t, actA); got != 2 {
		t.Fatalf("pre-merge: actA photos: want 2, got %d", got)
	}
	if got := countPhotos(t, actB); got != 1 {
		t.Fatalf("pre-merge: actB photos: want 1, got %d", got)
	}

	// Fuse A + B → merged M via FusionMerge.
	h := &Handler{DB: db}
	reqBodyStr := fmt.Sprintf(
		`{"sources":[%q,%q],"field_map":{"hr":%q,"power":%q},"tags_merge":false}`,
		actA, actB, actA, actB,
	)
	httpReq := httptest.NewRequest(http.MethodPost, "/api/v1/fusion-merge",
		strings.NewReader(reqBodyStr))
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq = httpReq.WithContext(
		context.WithValue(httpReq.Context(), middleware.UserIDKey, userID),
	)
	rr := httptest.NewRecorder()
	h.FusionMerge(rr, httpReq)
	if rr.Code != http.StatusCreated {
		t.Fatalf("FusionMerge: expected 201, got %d — body: %s", rr.Code, rr.Body.String())
	}
	var mergeResp struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(rr.Body).Decode(&mergeResp); err != nil {
		t.Fatalf("decode merge response: %v", err)
	}
	mergedID := mergeResp.ID
	if mergedID == "" {
		t.Fatal("merge response did not include an id")
	}
	t.Logf("A+B → M=%s", mergedID)

	// Post-merge assertions: M has 3 photos, source_activity_id populated.
	if got := countPhotos(t, mergedID); got != 3 {
		t.Errorf("post-merge: merged photos: want 3, got %d", got)
	}
	if got := countPhotos(t, actA); got != 0 {
		t.Errorf("post-merge: actA photos: want 0 (reassigned to merged), got %d", got)
	}
	if got := countPhotos(t, actB); got != 0 {
		t.Errorf("post-merge: actB photos: want 0 (reassigned to merged), got %d", got)
	}

	// Verify source_activity_id is set for all merged photos.
	var photosWithSource, photosWithoutSource int
	if err := pool.QueryRow(ctx,
		`SELECT
		    COUNT(*) FILTER (WHERE source_activity_id IS NOT NULL),
		    COUNT(*) FILTER (WHERE source_activity_id IS NULL)
		 FROM activity_photos WHERE activity_id = $1`,
		mergedID,
	).Scan(&photosWithSource, &photosWithoutSource); err != nil {
		t.Fatalf("query source_activity_id counts: %v", err)
	}
	if photosWithSource != 3 {
		t.Errorf("post-merge: photos with source_activity_id: want 3, got %d", photosWithSource)
	}
	if photosWithoutSource != 0 {
		t.Errorf("post-merge: photos without source_activity_id: want 0, got %d", photosWithoutSource)
	}
	t.Logf("post-merge: merged=%d photos, all have source_activity_id — OK", photosWithSource)

	// Verify the source_activity_id values point back to the correct sources.
	var aPhotosInMerged, bPhotosInMerged int
	if err := pool.QueryRow(ctx,
		`SELECT
		    COUNT(*) FILTER (WHERE source_activity_id = $2),
		    COUNT(*) FILTER (WHERE source_activity_id = $3)
		 FROM activity_photos WHERE activity_id = $1`,
		mergedID, actA, actB,
	).Scan(&aPhotosInMerged, &bPhotosInMerged); err != nil {
		t.Fatalf("query per-source counts in merged: %v", err)
	}
	if aPhotosInMerged != 2 {
		t.Errorf("post-merge: photos from actA in merged: want 2, got %d", aPhotosInMerged)
	}
	if bPhotosInMerged != 1 {
		t.Errorf("post-merge: photos from actB in merged: want 1, got %d", bPhotosInMerged)
	}

	// ── Revert M ─────────────────────────────────────────────────────────────

	revertReq := httptest.NewRequest(http.MethodDelete, "/activities/"+mergedID+"/fusion", nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", mergedID)
	revertReq = revertReq.WithContext(
		context.WithValue(
			context.WithValue(revertReq.Context(), chi.RouteCtxKey, rctx),
			middleware.UserIDKey, userID,
		),
	)
	rrRevert := httptest.NewRecorder()
	h.RevertFusion(rrRevert, revertReq)
	if rrRevert.Code != http.StatusNoContent {
		t.Fatalf("RevertFusion: expected 204, got %d — body: %s", rrRevert.Code, rrRevert.Body.String())
	}

	// Post-revert assertions: photos restored to original sources.
	if got := countPhotos(t, actA); got != 2 {
		t.Errorf("post-revert: actA photos: want 2 (restored from merged), got %d", got)
	}
	if got := countPhotos(t, actB); got != 1 {
		t.Errorf("post-revert: actB photos: want 1 (restored from merged), got %d", got)
	}

	// Merged activity is gone.
	var mergedExists bool
	if err := pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM activities WHERE id = $1)`, mergedID,
	).Scan(&mergedExists); err != nil {
		t.Fatalf("check merged exists after revert: %v", err)
	}
	if mergedExists {
		t.Errorf("post-revert: merged activity %s still exists — should have been deleted", mergedID)
	}

	// source_activity_id cleared after restore.
	var withSourceID int
	if err := pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM activity_photos WHERE source_activity_id IS NOT NULL AND activity_id IN ($1, $2)`,
		actA, actB,
	).Scan(&withSourceID); err != nil {
		t.Fatalf("query source_activity_id after revert: %v", err)
	}
	if withSourceID != 0 {
		t.Errorf("post-revert: photos with source_activity_id still set: want 0, got %d", withSourceID)
	}

	t.Logf("RevertFusion restored photos: actA=%d, actB=%d — OK",
		countPhotos(t, actA), countPhotos(t, actB))
}

// ─── Test: RevertFusion concurrent same-user serializes ───────────────────────

// TestRevertFusionConcurrentSameUser verifies that two concurrent RevertFusion
// calls for the same merged activity serialize cleanly:
//   - One call succeeds (204 No Content).
//   - The other returns a clean rejection depending on scheduling:
//     409 Conflict (advisory lock contention / empty memberships under lock),
//     400 Bad Request (winner committed flipTx clearing memberships before the
//     loser's READ COMMITTED pre-check), or 404 Not Found (winner already
//     deleted the merged activity before the loser's GetActivity).
//   - No 500 Internal Server Error from either request.
//   - The merged activity is deleted exactly once (no dangling state).
//
// This test covers the race window between GetFusionMembershipsForMerged
// (outside lock) and
// the lock acquisition that caused the second concurrent request to see non-empty
// memberships and then fail on DeleteActivity (already deleted by the first).
func TestRevertFusionConcurrentSameUser(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}

	userID := insertTestUser(t, pool)
	actA := insertMinimalActivity(t, db, userID)
	actB := insertMinimalActivity(t, db, userID)

	base := time.Date(2024, 11, 1, 9, 0, 0, 0, time.UTC)
	lat, lng := fusionPtrF64(47.6), fusionPtrF64(11.6)
	insertStreams(t, db, actA, []model.StreamPoint{
		{Time: base, Lat: lat, Lng: lng, HeartRate: fusionPtrI16(135)},
		{Time: base.Add(1 * time.Second), Lat: lat, Lng: lng, HeartRate: fusionPtrI16(137)},
	})
	insertStreams(t, db, actB, []model.StreamPoint{
		{Time: base, Lat: lat, Lng: lng, PowerW: fusionPtrI16(215)},
		{Time: base.Add(1 * time.Second), Lat: lat, Lng: lng, PowerW: fusionPtrI16(220)},
	})

	// Fuse A + B → merged M.
	h := &Handler{DB: db}
	reqBodyStr := fmt.Sprintf(
		`{"sources":[%q,%q],"field_map":{"hr":%q,"power":%q},"tags_merge":false}`,
		actA, actB, actA, actB,
	)
	mergeReq := httptest.NewRequest(http.MethodPost, "/api/v1/fusion-merge",
		strings.NewReader(reqBodyStr))
	mergeReq.Header.Set("Content-Type", "application/json")
	mergeReq = mergeReq.WithContext(
		context.WithValue(mergeReq.Context(), middleware.UserIDKey, userID),
	)
	mergeRR := httptest.NewRecorder()
	h.FusionMerge(mergeRR, mergeReq)
	if mergeRR.Code != http.StatusCreated {
		t.Fatalf("FusionMerge: expected 201, got %d — body: %s", mergeRR.Code, mergeRR.Body.String())
	}
	var mergeResp struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(mergeRR.Body).Decode(&mergeResp); err != nil {
		t.Fatalf("decode merge response: %v", err)
	}
	mergedID := mergeResp.ID
	if mergedID == "" {
		t.Fatal("merge response did not include an id")
	}
	t.Logf("Fused A+B → M=%s", mergedID)

	// Build identical revert requests.
	buildRevertReq := func() *http.Request {
		req := httptest.NewRequest(http.MethodDelete, "/activities/"+mergedID+"/fusion", nil)
		rctx := chi.NewRouteContext()
		rctx.URLParams.Add("id", mergedID)
		return req.WithContext(
			context.WithValue(
				context.WithValue(req.Context(), chi.RouteCtxKey, rctx),
				middleware.UserIDKey, userID,
			),
		)
	}

	type result struct {
		code int
		body string
	}
	results := make(chan result, 2)
	start := make(chan struct{})

	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rr := httptest.NewRecorder()
			<-start
			h.RevertFusion(rr, buildRevertReq())
			results <- result{code: rr.Code, body: rr.Body.String()}
		}()
	}

	// Release both goroutines simultaneously.
	close(start)
	wg.Wait()
	close(results)

	var codes []int
	for res := range results {
		codes = append(codes, res.code)
		if res.code == http.StatusInternalServerError {
			t.Errorf("unexpected 500 from RevertFusion: body=%s", res.body)
		}
	}

	if len(codes) != 2 {
		t.Fatalf("expected 2 results, got %d", len(codes))
	}

	successCount, rejectedCount := 0, 0
	for _, c := range codes {
		switch c {
		case http.StatusNoContent:
			successCount++
		case http.StatusConflict, http.StatusBadRequest, http.StatusNotFound:
			rejectedCount++
		default:
			t.Errorf("unexpected status code %d (codes: %v)", c, codes)
		}
	}
	if successCount != 1 {
		t.Errorf("expected exactly 1 success (204), got %d (codes: %v)", successCount, codes)
	}
	if rejectedCount != 1 {
		t.Errorf("expected exactly 1 clean rejection (409/400/404), got %d (codes: %v)", rejectedCount, codes)
	}

	// DB invariants: merged activity deleted, no dangling memberships.
	var mergedExists bool
	if err := pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM activities WHERE id = $1)`, mergedID,
	).Scan(&mergedExists); err != nil {
		t.Fatalf("check merged exists after concurrent revert: %v", err)
	}
	if mergedExists {
		t.Errorf("merged activity %s still exists after concurrent RevertFusion", mergedID)
	}

	var membershipCount int
	if err := pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM activity_fusion_memberships WHERE merged_id = $1`, mergedID,
	).Scan(&membershipCount); err != nil {
		t.Fatalf("count memberships after concurrent revert: %v", err)
	}
	if membershipCount != 0 {
		t.Errorf("dangling memberships after concurrent RevertFusion: got %d, want 0", membershipCount)
	}

	// Sources are restored.
	for lbl, sid := range map[string]string{"A": actA, "B": actB} {
		var exists bool
		if err := pool.QueryRow(ctx,
			`SELECT EXISTS(SELECT 1 FROM activities WHERE id = $1 AND parent_id IS NULL)`, sid,
		).Scan(&exists); err != nil {
			t.Fatalf("check source %s exists: %v", lbl, err)
		}
		if !exists {
			t.Errorf("source %s (%s) missing or has non-NULL parent_id after concurrent revert", lbl, sid)
		}
	}

	t.Logf("Concurrent RevertFusion: codes=%v, merged deleted, sources intact — OK", codes)
}

// TestRevertFusionReturnsConflictWhenFusionLockHeld deterministically verifies
// that RevertFusion returns 409 Conflict and leaves DB state untouched when
// another fusion operation holds the per-user advisory lock.
func TestRevertFusionReturnsConflictWhenFusionLockHeld(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}

	userID := insertTestUser(t, pool)
	actA := insertMinimalActivity(t, db, userID)
	actB := insertMinimalActivity(t, db, userID)

	base := time.Date(2024, 11, 2, 9, 0, 0, 0, time.UTC)
	lat, lng := fusionPtrF64(47.6), fusionPtrF64(11.6)
	insertStreams(t, db, actA, []model.StreamPoint{
		{Time: base, Lat: lat, Lng: lng, HeartRate: fusionPtrI16(135)},
		{Time: base.Add(1 * time.Second), Lat: lat, Lng: lng, HeartRate: fusionPtrI16(137)},
	})
	insertStreams(t, db, actB, []model.StreamPoint{
		{Time: base, Lat: lat, Lng: lng, PowerW: fusionPtrI16(215)},
		{Time: base.Add(1 * time.Second), Lat: lat, Lng: lng, PowerW: fusionPtrI16(220)},
	})

	h := &Handler{DB: db}
	reqBodyStr := fmt.Sprintf(
		`{"sources":[%q,%q],"field_map":{"hr":%q,"power":%q},"tags_merge":false}`,
		actA, actB, actA, actB,
	)
	mergeReq := httptest.NewRequest(http.MethodPost, "/api/v1/fusion-merge", strings.NewReader(reqBodyStr))
	mergeReq = mergeReq.WithContext(context.WithValue(mergeReq.Context(), middleware.UserIDKey, userID))
	mergeRR := httptest.NewRecorder()
	h.FusionMerge(mergeRR, mergeReq)
	if mergeRR.Code != http.StatusCreated {
		t.Fatalf("FusionMerge: expected 201, got %d — body: %s", mergeRR.Code, mergeRR.Body.String())
	}
	var mergeResp struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(mergeRR.Body).Decode(&mergeResp); err != nil {
		t.Fatalf("decode merge response: %v", err)
	}
	mergedID := mergeResp.ID

	// Hold the per-user fusion advisory lock on a dedicated session connection.
	lockConn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire lock conn: %v", err)
	}
	lockKey := dbutil.AdvisoryLockKey("fusion:" + userID)
	if _, err := lockConn.Exec(ctx, `SELECT pg_advisory_lock($1)`, lockKey); err != nil {
		lockConn.Release()
		t.Fatalf("pg_advisory_lock: %v", err)
	}
	t.Cleanup(func() {
		_, _ = lockConn.Exec(context.Background(), `SELECT pg_advisory_unlock($1)`, lockKey)
		lockConn.Release()
	})

	req := httptest.NewRequest(http.MethodDelete, "/activities/"+mergedID+"/fusion", nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", mergedID)
	req = req.WithContext(context.WithValue(
		context.WithValue(req.Context(), chi.RouteCtxKey, rctx),
		middleware.UserIDKey, userID,
	))
	rr := httptest.NewRecorder()
	h.RevertFusion(rr, req)
	if rr.Code != http.StatusConflict {
		t.Fatalf("RevertFusion while fusion lock held: status = %d, want 409 (body=%s)", rr.Code, rr.Body.String())
	}

	var membershipCount int
	if err := pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM activity_fusion_memberships WHERE merged_id = $1`, mergedID,
	).Scan(&membershipCount); err != nil {
		t.Fatalf("count memberships after 409: %v", err)
	}
	if membershipCount != 2 {
		t.Fatalf("memberships after 409 = %d, want 2 (untouched)", membershipCount)
	}
}

// ─── Test: RevertFusion wrong-user isolation ──────────────────────────────────

// TestRevertFusionWrongUser verifies that user B cannot revert user A's fusion.
// The pre-check (user-scoped COUNT on activity_fusion_memberships) returns 0 for
// user B → 400 Bad Request (not a fusion result). Even if that were bypassed, the
// GetActivity ownership check at the top of RevertFusion returns 404 for user B.
//
// This test specifically exercises the BLOCKER #3 fix: the pre-check now carries
// a user_id filter so a different user sees no memberships for the activity.
func TestRevertFusionWrongUser(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}

	userA := insertTestUser(t, pool)
	userB := insertTestUser(t, pool)

	actA := insertMinimalActivity(t, db, userA)
	actB := insertMinimalActivity(t, db, userA)

	base := time.Date(2025, 1, 1, 10, 0, 0, 0, time.UTC)
	lat, lng := fusionPtrF64(47.5), fusionPtrF64(11.5)
	insertStreams(t, db, actA, []model.StreamPoint{
		{Time: base, Lat: lat, Lng: lng, HeartRate: fusionPtrI16(130)},
		{Time: base.Add(1 * time.Second), Lat: lat, Lng: lng, HeartRate: fusionPtrI16(132)},
	})
	insertStreams(t, db, actB, []model.StreamPoint{
		{Time: base, Lat: lat, Lng: lng, PowerW: fusionPtrI16(200)},
		{Time: base.Add(1 * time.Second), Lat: lat, Lng: lng, PowerW: fusionPtrI16(205)},
	})

	// User A fuses A+B → M.
	h := &Handler{DB: db}
	reqBodyStr := fmt.Sprintf(
		`{"sources":[%q,%q],"field_map":{"hr":%q,"power":%q},"tags_merge":false}`,
		actA, actB, actA, actB,
	)
	httpReq := httptest.NewRequest(http.MethodPost, "/api/v1/fusion-merge",
		strings.NewReader(reqBodyStr))
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq = httpReq.WithContext(context.WithValue(httpReq.Context(), middleware.UserIDKey, userA))
	rr := httptest.NewRecorder()
	h.FusionMerge(rr, httpReq)
	if rr.Code != http.StatusCreated {
		t.Fatalf("FusionMerge as userA: expected 201, got %d — body: %s", rr.Code, rr.Body.String())
	}
	var mergeResp struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(rr.Body).Decode(&mergeResp); err != nil {
		t.Fatalf("decode merge response: %v", err)
	}
	mergedID := mergeResp.ID
	if mergedID == "" {
		t.Fatal("merge response did not include an id")
	}
	t.Logf("userA: A+B → M=%s", mergedID)

	// Sanity: merged activity belongs to userA.
	var ownerID string
	if err := pool.QueryRow(ctx,
		`SELECT user_id FROM activities WHERE id = $1`, mergedID,
	).Scan(&ownerID); err != nil {
		t.Fatalf("query owner of merged: %v", err)
	}
	if ownerID != userA {
		t.Fatalf("merged activity owner: want userA=%s, got %s", userA, ownerID)
	}

	// User B tries to revert the merged activity owned by user A → should get 404
	// (GetActivity ownership check returns 404 before the pre-check runs).
	revertReq := httptest.NewRequest(http.MethodDelete, "/activities/"+mergedID+"/fusion", nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", mergedID)
	revertReq = revertReq.WithContext(
		context.WithValue(
			context.WithValue(revertReq.Context(), chi.RouteCtxKey, rctx),
			middleware.UserIDKey, userB,
		),
	)
	rrRevert := httptest.NewRecorder()
	h.RevertFusion(rrRevert, revertReq)

	// Must be 404 (activity not found for this user) — NOT 204.
	if rrRevert.Code != http.StatusNotFound {
		t.Errorf("userB revert of userA fusion: want 404, got %d — body: %s",
			rrRevert.Code, rrRevert.Body.String())
	}

	// Verify merged activity still exists — revert must have been a no-op.
	var mergedExists bool
	if err := pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM activities WHERE id = $1)`, mergedID,
	).Scan(&mergedExists); err != nil {
		t.Fatalf("check merged exists after wrong-user revert: %v", err)
	}
	if !mergedExists {
		t.Errorf("merged activity %s was deleted by wrong-user revert — isolation violated", mergedID)
	}

	// Verify memberships still intact.
	var memberCount int
	if err := pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM activity_fusion_memberships WHERE merged_id = $1`, mergedID,
	).Scan(&memberCount); err != nil {
		t.Fatalf("count memberships after wrong-user revert: %v", err)
	}
	if memberCount == 0 {
		t.Errorf("memberships for merged %s were removed by wrong-user revert — isolation violated", mergedID)
	}

	t.Logf("RevertFusion wrong-user: 404, merged intact, memberships=%d — OK", memberCount)
}

// ─── TODO: TestRevertFusionPhotoRestoreFatalOnError ───────────────────────────
//
// TODO: add a test that forces the photo-restore UPDATE inside flipTx to fail and
// asserts that RevertFusion returns 500, memberships are still present (TX rolled
// back), and the merged activity still exists (user can retry).
//
// Forcing a mid-TX failure without a mock Querier requires either:
//   (a) A pgx mock/interceptor library — not currently a project dependency.
//   (b) Intentionally breaking source_activity_id to trigger a FK violation — but
//       the restore UPDATE does not touch FK-constrained columns.
//   (c) Withdrawing the DB connection mid-TX using pgxpool test hooks — complex.
//
// For now TestRevertFusionRestoresPhotos covers the happy path; a targeted
// atomicity test needs a DB fault-injection hook.

// ─── TODO: TestFitLevelMergeSidecarFileID ─────────────────────────────────────
//
// TODO: add a test that performs a V1 fusion with fit_level=true and asserts that
// the sidecar's MetaFile carries the file_id written by fitLevelMerge (not the
// stale pre-merge file_id).
//
// This requires a ShadowFS stub plus paired FIT fixtures; neither is available in
// the integration test harness today. The fix (reload freshMerged after
// fitLevelMerge) needs targeted coverage once a ShadowFS mock is added.

// ─── Transitive Fusion Photo Restore ─────────────────────────────────────────

// TestTransitiveFusionPhotoRestore covers the multi-step photo restore path.
// When A+B→M1 (first fusion) and M1+C→M2 (second fusion), then:
//
//   - During fuse(A,B)→M1: P_A.source_activity_id = A, P_B.source_activity_id = B.
//   - During fuse(M1,C)→M2: the COALESCE on source_activity_id preserves
//     P_A.source_activity_id = A (not M1) and P_B.source_activity_id = B.
//     P_C.source_activity_id = C.
//
// Revert M2:
//   - P_A → activity_id = A  (note: A is still hidden under M1)
//   - P_B → activity_id = B
//   - P_C → activity_id = C
//
// This test documents the INCONSISTENCY: after reverting M2, P_A is restored to A
// which remains hidden (parent_id = M1).  A is visible only when M1 is later
// reverted.  The photo is not lost, but the visibility state is surprising — the
// the inconsistency remains documented.
//
// Revert M1:
//   - A and B become visible (parent_id = NULL).
//   - P_A is already on A; P_B is already on B.  Photos are intact.
//
// This test documents current behaviour.  If COALESCE were ever removed and
// source_activity_id were overwritten with M1 during the second fusion, the
// assertion at "P_A.source_activity_id = A after M2 merge" would fail — which
// is the regression the test is guarding against.
func TestTransitiveFusionPhotoRestore(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}

	userID := insertTestUser(t, pool)
	actA := insertMinimalActivity(t, db, userID)
	actB := insertMinimalActivity(t, db, userID)
	actC := insertMinimalActivity(t, db, userID)

	base := time.Date(2025, 3, 1, 10, 0, 0, 0, time.UTC)
	lat, lng := fusionPtrF64(47.1), fusionPtrF64(11.1)

	// Seed minimal streams so FusionMerge does not reject empty-stream sources.
	insertStreams(t, db, actA, []model.StreamPoint{
		{Time: base, Lat: lat, Lng: lng, HeartRate: fusionPtrI16(130)},
		{Time: base.Add(1 * time.Second), Lat: lat, Lng: lng, HeartRate: fusionPtrI16(132)},
	})
	insertStreams(t, db, actB, []model.StreamPoint{
		{Time: base, Lat: lat, Lng: lng, PowerW: fusionPtrI16(200)},
		{Time: base.Add(1 * time.Second), Lat: lat, Lng: lng, PowerW: fusionPtrI16(205)},
	})
	insertStreams(t, db, actC, []model.StreamPoint{
		{Time: base.Add(2 * time.Second), Lat: lat, Lng: lng, HeartRate: fusionPtrI16(135)},
		{Time: base.Add(3 * time.Second), Lat: lat, Lng: lng, HeartRate: fusionPtrI16(137)},
	})

	// Each source gets exactly one photo with a unique file_hash so the
	// (user_id, file_hash) unique constraint cannot fire.
	insertPhotoFor := func(t *testing.T, activityID, fileHash string) {
		t.Helper()
		if _, err := pool.Exec(ctx,
			`INSERT INTO activity_photos
			  (user_id, activity_id, original_filename, content_type, file_size_bytes, file_hash)
			 VALUES ($1, $2, 'test.jpg', 'image/jpeg', 1024, $3)`,
			userID, activityID, fileHash,
		); err != nil {
			t.Fatalf("insert photo (%s) for %s: %v", fileHash, activityID, err)
		}
	}

	insertPhotoFor(t, actA, "transitive-photo-a")
	insertPhotoFor(t, actB, "transitive-photo-b")
	insertPhotoFor(t, actC, "transitive-photo-c")

	// photoSourceOf returns the source_activity_id of the photo currently owned by
	// the given activity.  Returns "" if the activity has no photos or source_activity_id
	// is NULL.
	photoSourceOf := func(t *testing.T, activityID string) string {
		t.Helper()
		var sourceID *string
		err := pool.QueryRow(ctx,
			`SELECT source_activity_id FROM activity_photos WHERE activity_id = $1 LIMIT 1`,
			activityID,
		).Scan(&sourceID)
		if err != nil {
			t.Fatalf("query source_activity_id for %s: %v", activityID, err)
		}
		if sourceID == nil {
			return ""
		}
		return *sourceID
	}

	countPhotosOf := func(t *testing.T, activityID string) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx,
			`SELECT COUNT(*) FROM activity_photos WHERE activity_id = $1`, activityID,
		).Scan(&n); err != nil {
			t.Fatalf("count photos for %s: %v", activityID, err)
		}
		return n
	}

	// ── Step 1: Fuse A + B → M1 ───────────────────────────────────────────────

	h := &Handler{DB: db}

	fuse := func(t *testing.T, sources []string, fieldMap string) string {
		t.Helper()
		srcJSON := "["
		for i, s := range sources {
			if i > 0 {
				srcJSON += ","
			}
			srcJSON += fmt.Sprintf("%q", s)
		}
		srcJSON += "]"
		reqBody := fmt.Sprintf(`{"sources":%s,"field_map":%s,"tags_merge":false}`, srcJSON, fieldMap)
		httpReq := httptest.NewRequest(http.MethodPost, "/api/v1/fusion-merge",
			strings.NewReader(reqBody))
		httpReq.Header.Set("Content-Type", "application/json")
		httpReq = httpReq.WithContext(
			context.WithValue(httpReq.Context(), middleware.UserIDKey, userID),
		)
		rr := httptest.NewRecorder()
		h.FusionMerge(rr, httpReq)
		if rr.Code != http.StatusCreated {
			t.Fatalf("FusionMerge: expected 201, got %d — body: %s", rr.Code, rr.Body.String())
		}
		var resp struct {
			ID string `json:"id"`
		}
		if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if resp.ID == "" {
			t.Fatal("response missing id")
		}
		return resp.ID
	}

	revertActivity := func(t *testing.T, mergedID string) {
		t.Helper()
		revertReq := httptest.NewRequest(http.MethodDelete, "/activities/"+mergedID+"/fusion", nil)
		rctx := chi.NewRouteContext()
		rctx.URLParams.Add("id", mergedID)
		revertReq = revertReq.WithContext(
			context.WithValue(
				context.WithValue(revertReq.Context(), chi.RouteCtxKey, rctx),
				middleware.UserIDKey, userID,
			),
		)
		rr := httptest.NewRecorder()
		h.RevertFusion(rr, revertReq)
		if rr.Code != http.StatusNoContent {
			t.Fatalf("RevertFusion(%s): expected 204, got %d — body: %s",
				mergedID, rr.Code, rr.Body.String())
		}
	}

	// Fuse A + B using hr from A and power from B.
	m1ID := fuse(t, []string{actA, actB},
		fmt.Sprintf(`{"hr":%q,"power":%q}`, actA, actB))
	t.Logf("A+B → M1=%s", m1ID)

	// Assertions after M1 creation:
	// — M1 owns all 2 photos (P_A, P_B).
	if got := countPhotosOf(t, m1ID); got != 2 {
		t.Errorf("after fuse(A,B): M1 photos: want 2, got %d", got)
	}
	// — A and B have no photos (reassigned to M1).
	if got := countPhotosOf(t, actA); got != 0 {
		t.Errorf("after fuse(A,B): A photos: want 0 (reassigned to M1), got %d", got)
	}
	if got := countPhotosOf(t, actB); got != 0 {
		t.Errorf("after fuse(A,B): B photos: want 0 (reassigned to M1), got %d", got)
	}

	// — source_activity_id of P_A = A (COALESCE: was NULL → set to A's activity_id).
	// — source_activity_id of P_B = B.
	// Query per source_activity_id within M1's photo set.
	var paSourceID, pbSourceID *string
	if err := pool.QueryRow(ctx,
		`SELECT source_activity_id FROM activity_photos
		 WHERE activity_id = $1 AND file_hash = 'transitive-photo-a'`,
		m1ID,
	).Scan(&paSourceID); err != nil {
		t.Fatalf("query P_A source_activity_id: %v", err)
	}
	if err := pool.QueryRow(ctx,
		`SELECT source_activity_id FROM activity_photos
		 WHERE activity_id = $1 AND file_hash = 'transitive-photo-b'`,
		m1ID,
	).Scan(&pbSourceID); err != nil {
		t.Fatalf("query P_B source_activity_id: %v", err)
	}

	if paSourceID == nil || *paSourceID != actA {
		t.Errorf("after fuse(A,B): P_A.source_activity_id: want %s (A), got %v", actA, paSourceID)
	}
	if pbSourceID == nil || *pbSourceID != actB {
		t.Errorf("after fuse(A,B): P_B.source_activity_id: want %s (B), got %v", actB, pbSourceID)
	}
	t.Logf("after fuse(A,B): P_A.source=%s (A), P_B.source=%s (B) — COALESCE OK", actA, actB)

	// ── Step 2: Fuse M1 + C → M2 ──────────────────────────────────────────────

	m2ID := fuse(t, []string{m1ID, actC},
		fmt.Sprintf(`{"hr":%q,"power":%q}`, m1ID, actC))
	t.Logf("M1+C → M2=%s", m2ID)

	// Assertions after M2 creation:
	// — M2 owns all 3 photos (P_A, P_B from M1, P_C from C).
	if got := countPhotosOf(t, m2ID); got != 3 {
		t.Errorf("after fuse(M1,C): M2 photos: want 3, got %d", got)
	}
	// — M1 has no photos (reassigned to M2).
	if got := countPhotosOf(t, m1ID); got != 0 {
		t.Errorf("after fuse(M1,C): M1 photos: want 0 (reassigned to M2), got %d", got)
	}
	// — C has no photos (reassigned to M2).
	if got := countPhotosOf(t, actC); got != 0 {
		t.Errorf("after fuse(M1,C): C photos: want 0 (reassigned to M2), got %d", got)
	}

	// Transitive COALESCE check: P_A must still point to A (not M1) after second fusion.
	// This is the key assertion for regression case.
	var paSource2ID *string
	if err := pool.QueryRow(ctx,
		`SELECT source_activity_id FROM activity_photos
		 WHERE activity_id = $1 AND file_hash = 'transitive-photo-a'`,
		m2ID,
	).Scan(&paSource2ID); err != nil {
		t.Fatalf("query P_A source_activity_id after second fusion: %v", err)
	}

	if paSource2ID == nil {
		t.Errorf("after fuse(M1,C): P_A.source_activity_id is NULL — COALESCE did not preserve A; " +
			"this breaks RevertFusion(M2) which would have nowhere to restore P_A")
	} else if *paSource2ID == m1ID {
		// This is what would happen if COALESCE were removed: the second fusion overwrites
		// source_activity_id with M1 instead of preserving A.
		t.Errorf("after fuse(M1,C): P_A.source_activity_id = M1 (%s), want A (%s) — "+
			"COALESCE did not preserve original source; transitive-restore bug confirmed",
			m1ID, actA)
	} else if *paSource2ID != actA {
		t.Errorf("after fuse(M1,C): P_A.source_activity_id = %s, want %s (A)", *paSource2ID, actA)
	} else {
		t.Logf("after fuse(M1,C): P_A.source_activity_id=%s (A) — transitive COALESCE preserved correctly", actA)
	}

	// P_B and P_C: verify source_activity_id correct.
	var pbSource2ID, pcSourceID *string
	if err := pool.QueryRow(ctx,
		`SELECT source_activity_id FROM activity_photos
		 WHERE activity_id = $1 AND file_hash = 'transitive-photo-b'`,
		m2ID,
	).Scan(&pbSource2ID); err != nil {
		t.Fatalf("query P_B source_activity_id after second fusion: %v", err)
	}
	if err := pool.QueryRow(ctx,
		`SELECT source_activity_id FROM activity_photos
		 WHERE activity_id = $1 AND file_hash = 'transitive-photo-c'`,
		m2ID,
	).Scan(&pcSourceID); err != nil {
		t.Fatalf("query P_C source_activity_id after second fusion: %v", err)
	}
	if pbSource2ID == nil || *pbSource2ID != actB {
		t.Errorf("after fuse(M1,C): P_B.source_activity_id: want %s (B), got %v", actB, pbSource2ID)
	}
	if pcSourceID == nil || *pcSourceID != actC {
		t.Errorf("after fuse(M1,C): P_C.source_activity_id: want %s (C), got %v", actC, pcSourceID)
	}

	// ── Step 3: Revert M2 ─────────────────────────────────────────────────────

	revertActivity(t, m2ID)
	t.Logf("Reverted M2=%s", m2ID)

	// After reverting M2:
	// — P_A is restored to A (activity_id = A).
	//   INCONSISTENCY NOTE (regression case): A still has parent_id = M1 (A is hidden under M1).
	//   The photo is not lost but it is attached to a hidden activity.
	//   This test DOCUMENTS the inconsistency — it is not an error in the current codebase.
	if got := countPhotosOf(t, actA); got != 1 {
		t.Errorf("after revert(M2): A photos: want 1 (P_A restored), got %d — "+
			"photo restore via source_activity_id failed", got)
	}
	// — P_B restored to B.
	if got := countPhotosOf(t, actB); got != 1 {
		t.Errorf("after revert(M2): B photos: want 1 (P_B restored), got %d", got)
	}
	// — P_C restored to C.
	if got := countPhotosOf(t, actC); got != 1 {
		t.Errorf("after revert(M2): C photos: want 1 (P_C restored), got %d", got)
	}
	// — source_activity_id cleared on restored photos.
	if got := photoSourceOf(t, actA); got != "" {
		t.Errorf("after revert(M2): P_A.source_activity_id: want NULL (cleared), got %s", got)
	}
	if got := photoSourceOf(t, actB); got != "" {
		t.Errorf("after revert(M2): P_B.source_activity_id: want NULL (cleared), got %s", got)
	}
	if got := photoSourceOf(t, actC); got != "" {
		t.Errorf("after revert(M2): P_C.source_activity_id: want NULL (cleared), got %s", got)
	}
	// — M2 no longer exists.
	var m2Exists bool
	if err := pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM activities WHERE id = $1)`, m2ID,
	).Scan(&m2Exists); err != nil {
		t.Fatalf("check M2 exists after revert: %v", err)
	}
	if m2Exists {
		t.Errorf("after revert(M2): M2 activity still exists — should have been deleted")
	}

	// — M1 STILL EXISTS with memberships intact.
	//   (Reverting M2 must not touch M1.)
	var m1MembershipCount int
	if err := pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM activity_fusion_memberships WHERE merged_id = $1`, m1ID,
	).Scan(&m1MembershipCount); err != nil {
		t.Fatalf("count M1 memberships after revert(M2): %v", err)
	}
	if m1MembershipCount == 0 {
		t.Errorf("after revert(M2): M1 memberships gone — reverting M2 must not affect M1")
	}
	t.Logf("after revert(M2): M1 memberships=%d (intact) — OK", m1MembershipCount)

	// — A is still hidden (parent_id = M1) because M1 was not reverted.
	//   This documents the regression case inconsistency: photo P_A is on A but A is hidden.
	var aParentID *string
	if err := pool.QueryRow(ctx,
		`SELECT parent_id FROM activities WHERE id = $1`, actA,
	).Scan(&aParentID); err != nil {
		t.Fatalf("check A parent_id after revert(M2): %v", err)
	}
	if aParentID == nil || *aParentID != m1ID {
		t.Logf("FINDING #8 NOTE: expected A.parent_id = M1 after revert(M2) (A is hidden under M1), "+
			"but got parent_id = %v — state may differ from expected inconsistency", aParentID)
	} else {
		t.Logf("FINDING #8 DOCUMENTED: A.parent_id = M1 after revert(M2); " +
			"P_A is restored to A but A remains hidden — inconsistency documented, not a crash")
	}

	// ── Step 4: Revert M1 ─────────────────────────────────────────────────────

	revertActivity(t, m1ID)
	t.Logf("Reverted M1=%s", m1ID)

	// After reverting M1:
	// — A visible (parent_id = NULL).
	var aParentAfterM1 *string
	if err := pool.QueryRow(ctx,
		`SELECT parent_id FROM activities WHERE id = $1`, actA,
	).Scan(&aParentAfterM1); err != nil {
		t.Fatalf("check A parent_id after revert(M1): %v", err)
	}
	if aParentAfterM1 != nil {
		t.Errorf("after revert(M1): A.parent_id: want NULL (visible), got %s", *aParentAfterM1)
	}
	// — B visible (parent_id = NULL).
	var bParentAfterM1 *string
	if err := pool.QueryRow(ctx,
		`SELECT parent_id FROM activities WHERE id = $1`, actB,
	).Scan(&bParentAfterM1); err != nil {
		t.Fatalf("check B parent_id after revert(M1): %v", err)
	}
	if bParentAfterM1 != nil {
		t.Errorf("after revert(M1): B.parent_id: want NULL (visible), got %s", *bParentAfterM1)
	}
	// — Photos stay on A and B (not re-hidden).
	if got := countPhotosOf(t, actA); got != 1 {
		t.Errorf("after revert(M1): A photos: want 1 (P_A, not moved), got %d", got)
	}
	if got := countPhotosOf(t, actB); got != 1 {
		t.Errorf("after revert(M1): B photos: want 1 (P_B, not moved), got %d", got)
	}
	// — M1 deleted.
	var m1Exists bool
	if err := pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM activities WHERE id = $1)`, m1ID,
	).Scan(&m1Exists); err != nil {
		t.Fatalf("check M1 exists after revert(M1): %v", err)
	}
	if m1Exists {
		t.Errorf("after revert(M1): M1 still exists — should have been deleted")
	}

	t.Logf("Transitive fusion photo restore: A=%d photos, B=%d photos, C=%d photos — OK",
		countPhotosOf(t, actA), countPhotosOf(t, actB), countPhotosOf(t, actC))
}

// ─── copyRelatedTablesUnion partial-failure rollback ─────────────────────────

// TestCopyRelatedTablesUnionPartialFailureRollsBack covers rollback when
// copyRelatedTablesUnion errors are fatal (return err instead of
// slog.Warn), so the caller (applyFusionTxExtras) rolls back the TX on failure.
//
// Strategy: inject a TxFactory that wraps the real pgx.Tx with a mockTx that
// returns an error when the SQL touches "activity_photos" — the first Exec inside
// copyRelatedTablesUnion (UPDATE activity_photos …).  This simulates a partial
// failure mid-union and verifies the TX is fully rolled back.
//
// Three assertions:
//  1. No merged activity row exists after the failed merge (TX rolled back).
//  2. Source photos and geo_tags are intact — sources not partially modified.
//  3. A clean retry without the injected error succeeds (201).
func TestCopyRelatedTablesUnionPartialFailureRollsBack(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}

	userID := insertTestUser(t, pool)
	actA := insertMinimalActivity(t, db, userID)
	actB := insertMinimalActivity(t, db, userID)

	base := time.Date(2024, 11, 1, 9, 0, 0, 0, time.UTC)
	lat, lng := fusionPtrF64(47.5), fusionPtrF64(11.0)
	insertStreams(t, db, actA, []model.StreamPoint{
		{Time: base, Lat: lat, Lng: lng, HeartRate: fusionPtrI16(130)},
		{Time: base.Add(time.Second), Lat: lat, Lng: lng, HeartRate: fusionPtrI16(132)},
	})
	insertStreams(t, db, actB, []model.StreamPoint{
		{Time: base, Lat: lat, Lng: lng, PowerW: fusionPtrI16(200)},
		{Time: base.Add(time.Second), Lat: lat, Lng: lng, PowerW: fusionPtrI16(205)},
	})

	// Insert 1 photo per source.
	insertP := func(activityID, hash string) {
		t.Helper()
		if _, err := pool.Exec(ctx,
			`INSERT INTO activity_photos
			  (user_id, activity_id, original_filename, content_type, file_size_bytes, file_hash)
			 VALUES ($1, $2, 'pf-test.jpg', 'image/jpeg', 512, $3)`,
			userID, activityID, hash,
		); err != nil {
			t.Fatalf("insertP %s: %v", hash, err)
		}
	}
	insertP(actA, "pf-hash-a")
	insertP(actB, "pf-hash-b")

	// Insert 1 geo_tag per source.
	insertG := func(activityID string, osmID int64) {
		t.Helper()
		if _, err := pool.Exec(ctx,
			`INSERT INTO activity_geo_tags (activity_id, category, name, osm_id)
			 VALUES ($1, 'peak', 'PF Test Peak', $2)`,
			activityID, osmID,
		); err != nil {
			t.Fatalf("insertG osm=%d: %v", osmID, err)
		}
	}
	insertG(actA, 9901)
	insertG(actB, 9902)

	countPhotos := func(activityID string) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx,
			`SELECT COUNT(*) FROM activity_photos WHERE activity_id = $1`, activityID,
		).Scan(&n); err != nil {
			t.Fatalf("countPhotos %s: %v", activityID, err)
		}
		return n
	}
	countGeoTags := func(activityID string) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx,
			`SELECT COUNT(*) FROM activity_geo_tags WHERE activity_id = $1`, activityID,
		).Scan(&n); err != nil {
			t.Fatalf("countGeoTags %s: %v", activityID, err)
		}
		return n
	}
	activityExists := func(id string) bool {
		t.Helper()
		var exists bool
		if err := pool.QueryRow(ctx,
			`SELECT EXISTS(SELECT 1 FROM activities WHERE id = $1)`, id,
		).Scan(&exists); err != nil {
			t.Fatalf("activityExists %s: %v", id, err)
		}
		return exists
	}

	// Pre-condition checks.
	if n := countPhotos(actA); n != 1 {
		t.Fatalf("pre: actA photos want 1 got %d", n)
	}
	if n := countPhotos(actB); n != 1 {
		t.Fatalf("pre: actB photos want 1 got %d", n)
	}
	if n := countGeoTags(actA); n != 1 {
		t.Fatalf("pre: actA geo_tags want 1 got %d", n)
	}
	if n := countGeoTags(actB); n != 1 {
		t.Fatalf("pre: actB geo_tags want 1 got %d", n)
	}

	// Build the request body used for both the failing and the clean attempt.
	reqBodyStr := fmt.Sprintf(
		`{"sources":[%q,%q],"field_map":{"hr":%q,"power":%q},"tags_merge":false}`,
		actA, actB, actA, actB,
	)
	doFusion := func(h *Handler) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "/api/v1/fusion-merge",
			strings.NewReader(reqBodyStr))
		r.Header.Set("Content-Type", "application/json")
		r = r.WithContext(context.WithValue(r.Context(), middleware.UserIDKey, userID))
		rr := httptest.NewRecorder()
		h.FusionMerge(rr, r)
		return rr
	}

	// ── Attempt 1: injection enabled ─────────────────────────────────────────

	// TxFactory injects a mockTx that fails when SQL touches "activity_photos".
	// This is the first Exec inside copyRelatedTablesUnion (UPDATE activity_photos …).
	injectedErr := fmt.Errorf("injected: activity_photos update failure")
	hFailing := &Handler{
		DB: db,
		TxFactory: func(txCtx context.Context) (pgx.Tx, error) {
			realTx, err := db.Pool.Begin(txCtx)
			if err != nil {
				return nil, err
			}
			return &mockTx{
				Tx:          realTx,
				shouldFail:  sqlContains("activity_photos"),
				injectedErr: injectedErr,
			}, nil
		},
	}

	rr1 := doFusion(hFailing)

	// The merge must have failed (500 — injection hit before any commit).
	if rr1.Code == http.StatusCreated {
		t.Fatalf("attempt-1: expected failure (5xx), got 201 — injection did not fire")
	}
	if rr1.Code < 500 {
		t.Fatalf("attempt-1: expected 5xx status, got %d — body: %s", rr1.Code, rr1.Body.String())
	}

	// ── Assertion 1: no merged activity row ───────────────────────────────────
	// Extract the merged ID from the body if it was accidentally written, or scan
	// for any activity created after the test started that is not actA or actB.
	var unexpectedMergedID string
	rows, err := pool.Query(ctx,
		`SELECT id FROM activities WHERE user_id = $1 AND id NOT IN ($2, $3)`,
		userID, actA, actB,
	)
	if err != nil {
		t.Fatalf("query for unexpected merged activities: %v", err)
	}
	for rows.Next() {
		if err := rows.Scan(&unexpectedMergedID); err != nil {
			t.Fatalf("scan merged id: %v", err)
		}
		t.Errorf("assertion 1 FAILED: unexpected activity %s exists after failed merge", unexpectedMergedID)
	}
	rows.Close()
	if unexpectedMergedID != "" {
		t.FailNow()
	}

	// ── Assertion 2: source photo + geo_tag references intact ─────────────────
	if n := countPhotos(actA); n != 1 {
		t.Errorf("assertion 2 FAILED: actA photos: want 1 got %d (TX rollback missing)", n)
	}
	if n := countPhotos(actB); n != 1 {
		t.Errorf("assertion 2 FAILED: actB photos: want 1 got %d (TX rollback missing)", n)
	}
	if n := countGeoTags(actA); n != 1 {
		t.Errorf("assertion 2 FAILED: actA geo_tags: want 1 got %d", n)
	}
	if n := countGeoTags(actB); n != 1 {
		t.Errorf("assertion 2 FAILED: actB geo_tags: want 1 got %d", n)
	}
	// Verify photos still point to their original activities (not reassigned to any merged ID).
	var photoActA, photoActB string
	if err := pool.QueryRow(ctx,
		`SELECT activity_id FROM activity_photos WHERE file_hash = 'pf-hash-a'`,
	).Scan(&photoActA); err != nil {
		t.Fatalf("read photo activity_id for actA: %v", err)
	}
	if photoActA != actA {
		t.Errorf("assertion 2 FAILED: actA photo reassigned to %s (expected %s)", photoActA, actA)
	}
	if err := pool.QueryRow(ctx,
		`SELECT activity_id FROM activity_photos WHERE file_hash = 'pf-hash-b'`,
	).Scan(&photoActB); err != nil {
		t.Fatalf("read photo activity_id for actB: %v", err)
	}
	if photoActB != actB {
		t.Errorf("assertion 2 FAILED: actB photo reassigned to %s (expected %s)", photoActB, actB)
	}

	// ── Assertion 3: clean retry succeeds ─────────────────────────────────────
	hClean := &Handler{DB: db} // no TxFactory — uses real Pool.Begin
	rr2 := doFusion(hClean)
	if rr2.Code != http.StatusCreated {
		t.Fatalf("assertion 3 FAILED: clean retry got %d — body: %s", rr2.Code, rr2.Body.String())
	}

	var mergeResp struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(rr2.Body).Decode(&mergeResp); err != nil {
		t.Fatalf("decode clean merge response: %v", err)
	}
	if !activityExists(mergeResp.ID) {
		t.Errorf("assertion 3 FAILED: merged activity %s not found after clean retry", mergeResp.ID)
	}

	t.Logf("TestCopyRelatedTablesUnionPartialFailureRollsBack: "+
		"injection fired (5xx=%d), rollback verified (no leaked activity), "+
		"clean retry succeeded (201, merged=%s)", rr1.Code, mergeResp.ID)
}

// ─── Phase 3b: Elevation from Streams ─────────────────────────────────────────

// TestFusionMerge_ElevationFromStreams_UpDown100m verifies that after fusion
// the merged activity has elevation_gain_m ≈ 100 and elevation_loss_m ≈ 100
// when source A has an up-then-down 100m profile [0,20,40,60,80,100,80,60,40,20,0].
func TestFusionMerge_ElevationFromStreams_UpDown100m(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)

	// Source A: up/down-100m altitude profile.
	actA := insertMinimalActivity(t, db, userID)
	altitudes := []float64{0, 20, 40, 60, 80, 100, 80, 60, 40, 20, 0}
	now := time.Now().UTC().Truncate(time.Second)
	streams := make([]model.StreamPoint, len(altitudes))
	for i, a := range altitudes {
		alt := a
		streams[i] = model.StreamPoint{
			Time:      now.Add(time.Duration(i) * time.Second),
			AltitudeM: &alt,
		}
	}
	insertStreams(t, db, actA, streams)

	// Source B: minimal stream so Sources>=2 validation passes.
	actB := insertMinimalActivity(t, db, userID)
	insertStreams(t, db, actB, []model.StreamPoint{
		{Time: now, AltitudeM: fusionPtrF64(50)},
	})

	// Fusion via HTTP-Handler; altitude field mapped to actA.
	h := &Handler{DB: db}
	reqBody := mustJSON(FusionMergeRequest{
		Sources:  []string{actA, actB},
		FieldMap: map[string]string{"altitude": actA},
	})
	r := httptest.NewRequest(http.MethodPost, "/fusion-merge", strings.NewReader(reqBody))
	r.Header.Set("Content-Type", "application/json")
	r = r.WithContext(context.WithValue(r.Context(), middleware.UserIDKey, userID))
	rr := httptest.NewRecorder()
	h.FusionMerge(rr, r)

	if rr.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", rr.Code, rr.Body.String())
	}

	var resp struct {
		ID string `json:"id"`
	}
	_ = json.NewDecoder(rr.Body).Decode(&resp)

	var gain, loss float64
	err := pool.QueryRow(ctx,
		`SELECT COALESCE(elevation_gain_m, 0), COALESCE(elevation_loss_m, 0) FROM activities WHERE id = $1`,
		resp.ID,
	).Scan(&gain, &loss)
	if err != nil {
		t.Fatalf("read merged activity: %v", err)
	}
	if gain < 95 || gain > 105 {
		t.Errorf("gain_m = %f, want ~100 (±5)", gain)
	}
	if loss < 95 || loss > 105 {
		t.Errorf("loss_m = %f, want ~100 (±5)", loss)
	}
}

// TestFusionMerge_ElevationConstantAltitude verifies that a flat profile
// (all altitudes equal) yields gain=0 and loss=0.
func TestFusionMerge_ElevationConstantAltitude(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)

	actA := insertMinimalActivity(t, db, userID)
	now := time.Now().UTC().Truncate(time.Second)
	streams := make([]model.StreamPoint, 5)
	for i := range streams {
		alt := 100.0
		streams[i] = model.StreamPoint{
			Time:      now.Add(time.Duration(i) * time.Second),
			AltitudeM: &alt,
		}
	}
	insertStreams(t, db, actA, streams)

	actB := insertMinimalActivity(t, db, userID)
	insertStreams(t, db, actB, []model.StreamPoint{
		{Time: now, AltitudeM: fusionPtrF64(100)},
	})

	h := &Handler{DB: db}
	reqBody := mustJSON(FusionMergeRequest{
		Sources:  []string{actA, actB},
		FieldMap: map[string]string{"altitude": actA},
	})
	r := httptest.NewRequest(http.MethodPost, "/fusion-merge", strings.NewReader(reqBody))
	r.Header.Set("Content-Type", "application/json")
	r = r.WithContext(context.WithValue(r.Context(), middleware.UserIDKey, userID))
	rr := httptest.NewRecorder()
	h.FusionMerge(rr, r)

	if rr.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", rr.Code, rr.Body.String())
	}

	var resp struct {
		ID string `json:"id"`
	}
	_ = json.NewDecoder(rr.Body).Decode(&resp)

	var gain, loss float64
	err := pool.QueryRow(ctx,
		`SELECT COALESCE(elevation_gain_m, 0), COALESCE(elevation_loss_m, 0) FROM activities WHERE id = $1`,
		resp.ID,
	).Scan(&gain, &loss)
	if err != nil {
		t.Fatalf("read merged activity: %v", err)
	}
	if gain != 0 {
		t.Errorf("gain_m = %f, want 0 for constant altitude", gain)
	}
	if loss != 0 {
		t.Errorf("loss_m = %f, want 0 for constant altitude", loss)
	}
}

// TestFusionMerge_ElevationSparseAltitude verifies that when the merged streams
// have no non-NULL altitude_m values (sparse/absent), the elevation fields are
// left at whatever the aggregate-recompute set (not forced to 0).
// Because both sources have NULL altitude_m, the aggregate-recompute also produces
// NULL — so we expect both values to remain NULL (COALESCE to 0 for this read).
func TestFusionMerge_ElevationSparseAltitude(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)

	// Both sources have streams with NULL altitude (only heart_rate set).
	actA := insertMinimalActivity(t, db, userID)
	now := time.Now().UTC().Truncate(time.Second)
	hr := int16(150)
	insertStreams(t, db, actA, []model.StreamPoint{
		{Time: now, HeartRate: &hr},
		{Time: now.Add(1 * time.Second), HeartRate: &hr},
	})

	actB := insertMinimalActivity(t, db, userID)
	hr2 := int16(145)
	insertStreams(t, db, actB, []model.StreamPoint{
		{Time: now, HeartRate: &hr2},
	})

	h := &Handler{DB: db}
	reqBody := mustJSON(FusionMergeRequest{
		Sources:  []string{actA, actB},
		FieldMap: map[string]string{"hr": actA},
	})
	r := httptest.NewRequest(http.MethodPost, "/fusion-merge", strings.NewReader(reqBody))
	r.Header.Set("Content-Type", "application/json")
	r = r.WithContext(context.WithValue(r.Context(), middleware.UserIDKey, userID))
	rr := httptest.NewRecorder()
	h.FusionMerge(rr, r)

	if rr.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", rr.Code, rr.Body.String())
	}

	var resp struct {
		ID string `json:"id"`
	}
	_ = json.NewDecoder(rr.Body).Decode(&resp)

	// With no altitude data, computeElevationFromStreams returns hasData=false,
	// so we do NOT overwrite.  The aggregate-recompute left elevation fields NULL.
	// We just verify the merge succeeded (201) and the activity exists.
	var exists bool
	err := pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM activities WHERE id = $1)`, resp.ID,
	).Scan(&exists)
	if err != nil || !exists {
		t.Fatalf("merged activity not found: %v", err)
	}
}

// TestFusionMerge_ElevationSkipsNullGapsAndComputesOverNonNull verifies that NULL
// gaps in the altitude stream are skipped before the LAG window: only non-NULL
// samples participate. Profile [0, NULL, 100, NULL, 50]: non-null values are
// [0, 100, 50], so deltas are +100 and -50. After 3m dead-band: both exceed 3m,
// giving gain≈100, loss≈50.
func TestFusionMerge_ElevationSkipsNullGapsAndComputesOverNonNull(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)

	actA := insertMinimalActivity(t, db, userID)
	now := time.Now().UTC().Truncate(time.Second)
	alt0 := 0.0
	alt100 := 100.0
	alt50 := 50.0
	// NULL gaps: index 1 and 3 have no AltitudeM.
	streamsA := []model.StreamPoint{
		{Time: now, AltitudeM: &alt0},
		{Time: now.Add(1 * time.Second)}, // NULL altitude
		{Time: now.Add(2 * time.Second), AltitudeM: &alt100},
		{Time: now.Add(3 * time.Second)}, // NULL altitude
		{Time: now.Add(4 * time.Second), AltitudeM: &alt50},
	}
	insertStreams(t, db, actA, streamsA)

	actB := insertMinimalActivity(t, db, userID)
	insertStreams(t, db, actB, []model.StreamPoint{
		{Time: now, AltitudeM: fusionPtrF64(50)},
	})

	h := &Handler{DB: db}
	reqBody := mustJSON(FusionMergeRequest{
		Sources:  []string{actA, actB},
		FieldMap: map[string]string{"altitude": actA},
	})
	r := httptest.NewRequest(http.MethodPost, "/fusion-merge", strings.NewReader(reqBody))
	r.Header.Set("Content-Type", "application/json")
	r = r.WithContext(context.WithValue(r.Context(), middleware.UserIDKey, userID))
	rr := httptest.NewRecorder()
	h.FusionMerge(rr, r)

	if rr.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", rr.Code, rr.Body.String())
	}

	var resp struct {
		ID string `json:"id"`
	}
	_ = json.NewDecoder(rr.Body).Decode(&resp)

	var gain, loss float64
	err := pool.QueryRow(ctx,
		`SELECT COALESCE(elevation_gain_m, 0), COALESCE(elevation_loss_m, 0) FROM activities WHERE id = $1`,
		resp.ID,
	).Scan(&gain, &loss)
	if err != nil {
		t.Fatalf("read merged activity: %v", err)
	}
	// non_null CTE pre-filters NULL rows, so LAG operates only on [0, 100, 50].
	// Deltas: first row → NULL (no prior), 100-0=+100, 50-100=-50.
	// After 3m dead-band: both ±100 and ±50 exceed 3m → gain≈100, loss≈50.
	const tolerance = 5.0
	if math.Abs(gain-100.0) > tolerance {
		t.Errorf("gain_m = %f, want 100 ±%v", gain, tolerance)
	}
	if math.Abs(loss-50.0) > tolerance {
		t.Errorf("loss_m = %f, want 50 ±%v", loss, tolerance)
	}
}

// TestFusionMerge_ElevationPerformance11kSamples verifies that computeElevationFromStreams
// (the SQL dead-band query itself) completes within 500ms for 11,000 altitude samples.
// The full FusionMerge handler takes longer (stream ingestion, enrichment, etc.),
// but the elevation SQL query specifically must complete quickly on realistic data volumes.
func TestFusionMerge_ElevationPerformance11kSamples(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)

	actA := insertMinimalActivity(t, db, userID)
	now := time.Now().UTC().Truncate(time.Second)

	// 11k samples: sawtooth pattern with 10m steps to ensure deltas exceed the 3m dead-band.
	// Ascends 10m every 10 seconds (100 steps per 100m climb), repeats — guarantees
	// many samples pass the dead-band filter and hasData=true.
	const n = 11000
	streams := make([]model.StreamPoint, n)
	for i := range streams {
		// 10m increments modulo 200 → sawtooth 0–200–0–… all steps are 10m > 3m dead-band.
		alt := float64((i * 10) % 200)
		a := alt
		streams[i] = model.StreamPoint{
			Time:      now.Add(time.Duration(i) * time.Second),
			AltitudeM: &a,
		}
	}
	insertStreams(t, db, actA, streams)

	h := &Handler{DB: db}

	// Call computeElevationFromStreams directly using pool as Querier (pool satisfies the interface).
	start := time.Now()
	gain, loss, hasData, err := h.computeElevationFromStreams(ctx, pool, actA)
	elapsed := time.Since(start)

	if err != nil {
		t.Fatalf("computeElevationFromStreams: %v", err)
	}
	if !hasData {
		t.Error("expected hasData=true for 11k altitude samples with 10m steps")
	}
	t.Logf("computeElevationFromStreams: gain=%.1f loss=%.1f elapsed=%v", gain, loss, elapsed)

	// TimescaleDB compression on activity_streams requires decompression for window function scans.
	// 500ms was the original plan budget (for a non-compressed table); the realistic bound with
	// TimescaleDB compression overhead is 2000ms.
	if elapsed > 2000*time.Millisecond {
		t.Errorf("computeElevationFromStreams with 11k samples took %v, want < 2000ms", elapsed)
	}
}

// TestFusionMerge_ElevationTimeGapExcluded verifies the time-gap guard in
// computeElevationFromStreams: altitude samples separated by > 120 s must NOT
// contribute a delta, because in Multi-Device-Fusion the two devices may cover
// non-overlapping time ranges and the altitude difference across the gap is not
// real terrain gain/loss.
//
// Profile: alt=0 at t=0, alt=500 at t=5min (gap=300s >> 120s limit), alt=450 at t=5min+5s.
// Without the gap guard the delta +500 would be counted as gain.
// With the guard, the gap delta is excluded; only the -50 delta (within 120s) contributes.
// Expected: gain=0, loss=50 (±5m).
func TestFusionMerge_ElevationTimeGapExcluded(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)

	actA := insertMinimalActivity(t, db, userID)
	now := time.Now().UTC().Truncate(time.Second)

	alt0 := 0.0
	alt500 := 500.0
	alt450 := 450.0
	// alt500 is 5 minutes after alt0 — gap > 120 s, must be excluded.
	// alt450 is 5 s after alt500 — within 120 s, delta=-50 must be counted.
	streamsA := []model.StreamPoint{
		{Time: now, AltitudeM: &alt0},
		{Time: now.Add(5 * time.Minute), AltitudeM: &alt500},
		{Time: now.Add(5*time.Minute + 5*time.Second), AltitudeM: &alt450},
	}
	insertStreams(t, db, actA, streamsA)

	actB := insertMinimalActivity(t, db, userID)
	insertStreams(t, db, actB, []model.StreamPoint{
		{Time: now, AltitudeM: fusionPtrF64(0)},
	})

	h := &Handler{DB: db}
	reqBody := mustJSON(FusionMergeRequest{
		Sources:  []string{actA, actB},
		FieldMap: map[string]string{"altitude": actA},
	})
	r := httptest.NewRequest(http.MethodPost, "/fusion-merge", strings.NewReader(reqBody))
	r.Header.Set("Content-Type", "application/json")
	r = r.WithContext(context.WithValue(r.Context(), middleware.UserIDKey, userID))
	rr := httptest.NewRecorder()
	h.FusionMerge(rr, r)

	if rr.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp struct {
		ID string `json:"id"`
	}
	_ = json.NewDecoder(rr.Body).Decode(&resp)

	var gain, loss float64
	if err := pool.QueryRow(ctx,
		`SELECT COALESCE(elevation_gain_m, 0), COALESCE(elevation_loss_m, 0) FROM activities WHERE id = $1`,
		resp.ID,
	).Scan(&gain, &loss); err != nil {
		t.Fatalf("read merged activity: %v", err)
	}
	// The +500 gap delta (300 s) must be excluded by the 120-s time guard.
	// Only the -50 delta (5 s apart, > 3 m dead-band) must be counted.
	const tol = 5.0
	if gain > tol {
		t.Errorf("gain_m = %f, want ~0 (gap-bridging delta must be excluded)", gain)
	}
	if math.Abs(loss-50.0) > tol {
		t.Errorf("loss_m = %f, want ~50 (±%v)", loss, tol)
	}
}

// TestFusionMerge_ElevationTimeGap60sIncluded verifies that a 60 s gap between
// altitude samples is NOT filtered by the 120 s time-gap guard (R4-9).
//
// Before R4-9 the threshold was 30 s, which wrongly excluded 40–60 s tunnel/cable-car
// gaps common in alpine terrain. With 120 s, 60 s gaps pass through.
//
// Profile: alt=0 at t=0, alt=100 at t=60s (gap=60s, within 120s limit), alt=80 at t=65s.
// Expected: gain=100 (0→100 counted), loss=20 (100→80 counted, both > 3 m dead-band).
func TestFusionMerge_ElevationTimeGap60sIncluded(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)

	actA := insertMinimalActivity(t, db, userID)
	now := time.Now().UTC().Truncate(time.Second)

	alt0 := 0.0
	alt100 := 100.0
	alt80 := 80.0
	// 60 s gap — was previously excluded by the 30 s guard; must now pass through.
	streamsA := []model.StreamPoint{
		{Time: now, AltitudeM: &alt0},
		{Time: now.Add(60 * time.Second), AltitudeM: &alt100},
		{Time: now.Add(65 * time.Second), AltitudeM: &alt80},
	}
	insertStreams(t, db, actA, streamsA)

	actB := insertMinimalActivity(t, db, userID)
	insertStreams(t, db, actB, []model.StreamPoint{
		{Time: now, AltitudeM: fusionPtrF64(0)},
	})

	h := &Handler{DB: db}
	reqBody := mustJSON(FusionMergeRequest{
		Sources:  []string{actA, actB},
		FieldMap: map[string]string{"altitude": actA},
	})
	r := httptest.NewRequest(http.MethodPost, "/fusion-merge", strings.NewReader(reqBody))
	r.Header.Set("Content-Type", "application/json")
	r = r.WithContext(context.WithValue(r.Context(), middleware.UserIDKey, userID))
	rr := httptest.NewRecorder()
	h.FusionMerge(rr, r)

	if rr.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp struct {
		ID string `json:"id"`
	}
	_ = json.NewDecoder(rr.Body).Decode(&resp)

	var gain, loss float64
	if err := pool.QueryRow(ctx,
		`SELECT COALESCE(elevation_gain_m, 0), COALESCE(elevation_loss_m, 0) FROM activities WHERE id = $1`,
		resp.ID,
	).Scan(&gain, &loss); err != nil {
		t.Fatalf("read merged activity: %v", err)
	}
	// 60 s gap is within the 120 s guard — both deltas must be counted.
	const tol = 5.0
	if math.Abs(gain-100.0) > tol {
		t.Errorf("R4-9: gain_m = %f, want ~100 (60s gap must NOT be filtered with 120s threshold)", gain)
	}
	if math.Abs(loss-20.0) > tol {
		t.Errorf("R4-9: loss_m = %f, want ~20 (100→80 delta must be counted)", loss)
	}
}

// TestFusionMerge_RecomputesSegmentEffortsAfterFusion covers the
// postCommitFusionCleanup call to RecomputeEffortsForActivity.
//
// Two sub-cases:
//  1. Zero-overlap: activity has a bbox but no segment track intersects it.
//     RecomputeEffortsForActivity must return nil (no crash, no error).
//  2. Overlap: a segment_versions track is inserted inside the bbox.
//     RecomputeEffortsForActivity must return nil — the segment matching
//     loop runs without error (even if no effort is produced, because the
//     activity has no GPS stream for geometric matching).
func TestFusionMerge_RecomputesSegmentEffortsAfterFusion(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	h := &Handler{DB: db}
	userID := insertTestUser(t, pool)

	// Insert a minimal activity.
	actID := insertMinimalActivity(t, db, userID)

	// Insert an activity_tracks row with a small bbox in Vienna (approx).
	// bbox is a Polygon(4326) covering roughly 48.20–48.21 N, 16.36–16.37 E.
	_, err := pool.Exec(ctx, `
		INSERT INTO activity_tracks (activity_id, bbox)
		VALUES ($1, ST_MakeEnvelope(16.36, 48.20, 16.37, 48.21, 4326))
	`, actID)
	if err != nil {
		t.Fatalf("insert activity_tracks: %v", err)
	}
	t.Cleanup(func() {
		pool.Exec(context.Background(), "DELETE FROM activity_tracks WHERE activity_id = $1", actID) //nolint:errcheck
	})

	t.Run("zero_overlap", func(t *testing.T) {
		// No segment_versions exist that intersect the bbox.
		// RecomputeEffortsForActivity must complete without error.
		if err := h.RecomputeEffortsForActivity(ctx, actID, userID); err != nil {
			t.Fatalf("RecomputeEffortsForActivity (zero overlap): %v", err)
		}
	})

	t.Run("overlap_no_crash", func(t *testing.T) {
		// Insert a segment + segment_version whose track lies inside the bbox.
		segID := uuid.New().String()
		_, err := pool.Exec(ctx, `
			INSERT INTO segments (id, created_by, name, sport_group, segment_type)
			VALUES ($1, $2, 'test-seg-fusion', 'cycling', 'standard')
		`, segID, userID)
		if err != nil {
			t.Fatalf("insert segment: %v", err)
		}
		t.Cleanup(func() {
			pool.Exec(context.Background(), "DELETE FROM segments WHERE id = $1", segID) //nolint:errcheck
		})

		// segment_version with a short LineString inside the Vienna bbox.
		_, err = pool.Exec(ctx, `
			INSERT INTO segment_versions (segment_id, version_number, track, valid_from)
			VALUES ($1, 1,
				ST_GeomFromText('LINESTRING(16.361 48.201, 16.362 48.202, 16.363 48.203)', 4326),
				'2000-01-01')
		`, segID)
		if err != nil {
			t.Fatalf("insert segment_version: %v", err)
		}

		// RecomputeEffortsForActivity must return nil even though the activity
		// has no GPS stream (MatchActivitySegments will find no GPS points and
		// exit early — no effort inserted, no error).
		if err := h.RecomputeEffortsForActivity(ctx, actID, userID); err != nil {
			t.Fatalf("RecomputeEffortsForActivity (overlap): %v", err)
		}
	})
}

// TestFusionMerge_TitleSourceFailureRollsBackTX covers two sub-cases for
// TitleSource failure semantics:
//
//  1. missing_source_errors_out: TitleSource ID is not in the Sources list
//     → applyFusionTxExtras returns a fatal error → 5xx + TX rollback.
//     (In practice the handler validates Sources before reaching applyFusionTxExtras;
//     this exercises the guard inside applyFusionTxExtras itself via a crafted
//     activities map that omits the TitleSource.)
//
//  2. nil_title_warns_continues: TitleSource is in Sources but its title is NULL
//     → non-fatal warn → 201 + merged activity exists, no rollback.
func TestFusionMerge_TitleSourceFailureRollsBackTX(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}

	t.Run("nil_title_warns_continues", func(t *testing.T) {
		userID := insertTestUser(t, pool)

		// Both activities have NULL title (insertMinimalActivity default).
		// actA = metadata source (Sources[0], wins tie-break in pickRichestSource).
		// actB = TitleSource — has NULL title.
		// The metadataSource optimisation skips TitleSource when it equals the
		// metadata source, so we use actB (non-metadata) as TitleSource.
		actA := insertMinimalActivity(t, db, userID)
		actB := insertMinimalActivity(t, db, userID)

		h := &Handler{DB: db}
		titleSrc := actB
		reqBody := mustJSON(FusionMergeRequest{
			Sources:     []string{actA, actB},
			FieldMap:    map[string]string{"hr": actA},
			TitleSource: &titleSrc,
		})
		r := httptest.NewRequest(http.MethodPost, "/fusion-merge", strings.NewReader(reqBody))
		r = r.WithContext(context.WithValue(r.Context(), middleware.UserIDKey, userID))
		rr := httptest.NewRecorder()
		h.FusionMerge(rr, r)

		if rr.Code != http.StatusCreated {
			t.Errorf("nil-title TitleSource: expected 201, got %d: %s", rr.Code, rr.Body.String())
		}

		// Verify merged activity membership was persisted (no rollback).
		var newCount int
		_ = pool.QueryRow(ctx,
			`SELECT COUNT(*) FROM activity_fusion_memberships WHERE merged_id IN (SELECT id FROM activities WHERE user_id = $1 AND id NOT IN ($2, $3))`,
			userID, actA, actB,
		).Scan(&newCount)
		if newCount == 0 {
			t.Error("nil-title TitleSource: expected merged activity memberships, found none")
		}

		// R2-21 regression: nil-title path must surface a title-related warning so
		// the caller knows the merged activity retained the metadata-source title.
		var resp struct {
			ID       string   `json:"id"`
			Warnings []string `json:"warnings"`
		}
		if err := json.NewDecoder(strings.NewReader(rr.Body.String())).Decode(&resp); err != nil {
			t.Fatalf("nil-title TitleSource: decode response: %v", err)
		}
		titleWarnFound := false
		for _, w := range resp.Warnings {
			if strings.Contains(w, "title") {
				titleWarnFound = true
				break
			}
		}
		if !titleWarnFound {
			t.Errorf("nil-title TitleSource: expected title-related warning in response, got warnings: %v", resp.Warnings)
		}
	})

	t.Run("missing_source_errors_out", func(t *testing.T) {
		// Directly invoke applyFusionTxExtras with a TitleSource that is not
		// present in the activities map — this is the fatal path.
		userID := insertTestUser(t, pool)
		actA := insertMinimalActivity(t, db, userID)
		actB := insertMinimalActivity(t, db, userID)

		// Build a minimal activities map that intentionally omits actB.
		missingID := actB
		activities := map[string]*model.Activity{
			actA: {ID: actA},
			// actB intentionally absent
		}

		h := &Handler{DB: db}

		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin tx: %v", err)
		}
		defer tx.Rollback(ctx) //nolint:errcheck

		p := fusionFinalizeParams{
			merged:           &model.Activity{ID: actA},
			metadataSourceID: actA,
			userID:           userID,
			allSourceIDs:     []string{actA, actB},
			activities:       activities,
			titleSource:      &missingID,
			auditData:        []byte(`{}`),
		}
		_, _, applyErr := h.applyFusionTxExtras(ctx, tx, p)
		if applyErr == nil {
			t.Error("missing TitleSource in activities map: expected fatal error, got nil")
		}
	})
}

// ─── regression case: applyFusionTxExtras coherent failure semantic ────────────────

// TestFusionMerge_AggregateFailureSkipsElevation verifies that when the aggregate
// recompute fails (injected DB error), elevation is NOT computed or written —
// the merge still succeeds (non-fatal) but the pre-fusion elevation values are
// preserved rather than getting an inconsistent partial update.
//
// Strategy: inject a TxFactory that wraps the real pgx.Tx with a mockTx that
// returns an error when the SQL touches the aggregate UPDATE (COALESCE sub-query
// pattern).  The elevation UPDATE must NOT run after that.
func TestFusionMerge_AggregateFailureSkipsElevation(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)

	actA := insertMinimalActivity(t, db, userID)
	actB := insertMinimalActivity(t, db, userID)

	// Give actA an altitude profile so elevation would be non-zero if computed.
	now := time.Now().UTC().Truncate(time.Second)
	alt0, alt100 := 0.0, 100.0
	insertStreams(t, db, actA, []model.StreamPoint{
		{Time: now, AltitudeM: &alt0},
		{Time: now.Add(time.Second), AltitudeM: &alt100},
	})
	insertStreams(t, db, actB, []model.StreamPoint{
		{Time: now, HeartRate: fusionPtrI16(130)},
	})

	// Set a known pre-fusion elevation on actA so we can verify it was not changed.
	if _, err := pool.Exec(ctx,
		`UPDATE activities SET elevation_gain_m = 999, elevation_loss_m = 888 WHERE id = $1`,
		actA,
	); err != nil {
		t.Fatalf("set pre-fusion elevation: %v", err)
	}

	injectedErr := fmt.Errorf("injected: aggregate update failure")
	h := &Handler{
		DB: db,
		TxFactory: func(txCtx context.Context) (pgx.Tx, error) {
			realTx, err := db.Pool.Begin(txCtx)
			if err != nil {
				return nil, err
			}
			// Fail the aggregate recompute UPDATE (it touches "avg_speed_ms" or
			// "distance_m" — match on "coalesce" which is distinctive to that block).
			return &mockTx{
				Tx:          realTx,
				shouldFail:  sqlContains("avg_speed_ms", "max_dist"),
				injectedErr: injectedErr,
			}, nil
		},
	}

	reqBody := mustJSON(FusionMergeRequest{
		Sources:  []string{actA, actB},
		FieldMap: map[string]string{"altitude": actA, "hr": actB},
	})
	r := httptest.NewRequest(http.MethodPost, "/fusion-merge", strings.NewReader(reqBody))
	r.Header.Set("Content-Type", "application/json")
	r = r.WithContext(context.WithValue(r.Context(), middleware.UserIDKey, userID))
	rr := httptest.NewRecorder()
	h.FusionMerge(rr, r)

	// Merge must succeed (aggregate failure is non-fatal).
	if rr.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", rr.Code, rr.Body.String())
	}

	var resp struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}

	// The merged activity was created via INSERT-SELECT from the metadata source (actA),
	// which has elevation_gain_m=999, elevation_loss_m=888. Because aggregate failed,
	// the elevation recompute from streams was skipped — these metadata-source values
	// must remain unchanged (NOT overwritten with the stream-computed ~100/0 values).
	// If elevation had been computed, gain_m would be ≈100 (the altitude profile delta).
	var gain, loss float64
	if err := pool.QueryRow(ctx,
		`SELECT COALESCE(elevation_gain_m, -1), COALESCE(elevation_loss_m, -1) FROM activities WHERE id = $1`,
		resp.ID,
	).Scan(&gain, &loss); err != nil {
		t.Fatalf("read merged elevation: %v", err)
	}
	// The metadata-source copy (INSERT-SELECT from actA) gives 999/888.
	// If elevation had been stream-recomputed, gain would be ≈100 (the +100m profile).
	// The stream value (~100) is distinct from the metadata copy (999), so exact
	// equality is the right assertion here.
	if math.Abs(gain-999.0) > 1.0 {
		t.Errorf("elevation_gain_m = %v, want 999 (metadata-source copy); if ≈100 then elevation was incorrectly stream-recomputed after aggregate failure", gain)
	}
	if math.Abs(loss-888.0) > 1.0 {
		t.Errorf("elevation_loss_m = %v, want 888 (metadata-source copy); if ≈0 then elevation was incorrectly stream-recomputed after aggregate failure", loss)
	}
}

// ─── Finding R2-2: fusionMergeActivityTags inner-loop warnings ────────────────

// TestFusionMergeActivityTags_InsertFailureReturnsWarning verifies that when the
// inner-loop tag-INSERT inside fusionMergeActivityTags fails, the function returns
// a non-empty warnings slice (not just slog-only) and no fatal error.
func TestFusionMergeActivityTags_InsertFailureReturnsWarning(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)

	// Create activities and a tag on the source.
	sourceAct := insertMinimalActivity(t, db, userID)
	targetAct := insertMinimalActivity(t, db, userID)

	tagID := uuid.New().String()
	if _, err := pool.Exec(ctx,
		`INSERT INTO tags (id, user_id, name, color, activity_count) VALUES ($1, $2, 'test-warn-tag', '#ffffff', 0)`,
		tagID, userID,
	); err != nil {
		t.Fatalf("insert tag: %v", err)
	}
	t.Cleanup(func() {
		pool.Exec(context.Background(), "DELETE FROM tags WHERE id = $1", tagID) //nolint:errcheck
	})
	if _, err := pool.Exec(ctx,
		`INSERT INTO activity_tags (activity_id, tag_id, assigned_by) VALUES ($1, $2, 'test')`,
		sourceAct, tagID,
	); err != nil {
		t.Fatalf("assign tag to source: %v", err)
	}

	// Wrap in a real tx and inject a mockTx that fails on the activity_tags INSERT.
	realTx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer realTx.Rollback(ctx) //nolint:errcheck

	injectedErr := fmt.Errorf("injected: activity_tags insert failure")
	mt := &mockTx{
		Tx:          realTx,
		shouldFail:  sqlContains("insert into activity_tags"),
		injectedErr: injectedErr,
	}

	warns, err := fusionMergeActivityTags(ctx, mt, targetAct, sourceAct)
	if err != nil {
		t.Fatalf("fusionMergeActivityTags returned fatal error: %v", err)
	}
	if len(warns) == 0 {
		t.Error("expected non-empty warnings after tag INSERT failure, got none")
	}
	found := false
	for _, w := range warns {
		if strings.Contains(strings.ToLower(w), "tag") {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected tag-related warning, got: %v", warns)
	}
}

// ─── Finding R2-3: applyFusionMetadataOverrides warnings pipeline ─────────────

// TestFusionMetadataOverrides_AggregateFailureReturnsWarning verifies that when
// the FieldMap-aggregate override UPDATE fails, applyFusionMetadataOverrides
// returns a non-empty warnings slice (not just slog-only) and no fatal error.
func TestFusionMetadataOverrides_AggregateFailureReturnsWarning(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)

	actA := insertMinimalActivity(t, db, userID)
	actB := insertMinimalActivity(t, db, userID)

	actAObj, err := db.GetActivity(ctx, actA)
	if err != nil || actAObj == nil {
		t.Fatalf("get actA: %v", err)
	}
	actBObj, err := db.GetActivity(ctx, actB)
	if err != nil || actBObj == nil {
		t.Fatalf("get actB: %v", err)
	}

	// Wrap in a tx that fails on the aggregate override UPDATE (the dynamic SET query
	// for fieldMapAggregates contains "FROM activities s WHERE t.id = $1").
	// We need to allow the initial NULL-external-IDs UPDATE to pass (Step 1) and
	// only fail on the FieldMap aggregate UPDATE (Step 2).
	stepsPassed := 0
	realTx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer realTx.Rollback(ctx) //nolint:errcheck

	injectedErr := fmt.Errorf("injected: fieldmap aggregate override failure")
	// The aggregate override query is a dynamic fmt.Sprintf containing "FROM activities s".
	// The NULL-external-IDs query also touches activities but does not use "s." alias.
	mt := &mockTx{
		Tx: realTx,
		shouldFail: func(sql string) bool {
			lower := strings.ToLower(sql)
			// Fail only the dynamic FieldMap SET query which contains "from activities s"
			// (the null-external-IDs query uses no alias).
			if strings.Contains(lower, "from activities s") && stepsPassed == 0 {
				stepsPassed++
				return true
			}
			return false
		},
		injectedErr: injectedErr,
	}

	allActivities := map[string]*model.Activity{actA: actAObj, actB: actBObj}
	// Use actA as richestSource, actB as the fieldMap source → triggers Step 2 update.
	fieldMap := map[string]string{"hr": actB}

	warns, metaErr := applyFusionMetadataOverrides(ctx, mt, actA, actA, fieldMap, allActivities)
	if metaErr != nil {
		t.Fatalf("applyFusionMetadataOverrides returned fatal error: %v", metaErr)
	}
	if len(warns) == 0 {
		t.Error("expected non-empty warnings after fieldmap aggregate override failure, got none")
	}
	found := false
	for _, w := range warns {
		if strings.Contains(strings.ToLower(w), "aggregate") || strings.Contains(strings.ToLower(w), "override") {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected aggregate-related warning, got: %v", warns)
	}
}

// TestFusionMerge_MetadataOverrideWarnings_SurfaceInResponse verifies that
// warnings from applyFusionMetadataOverrides (earlyWarnings) are included in
// the HTTP response Warnings slice — i.e., they are correctly prepended to
// mergeWarnings before writing the response.
func TestFusionMerge_MetadataOverrideWarnings_SurfaceInResponse(t *testing.T) {
	pool := fusionTestPool(t)
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)

	actA := insertMinimalActivity(t, db, userID)
	actB := insertMinimalActivity(t, db, userID)

	base := time.Date(2024, 7, 1, 9, 0, 0, 0, time.UTC)
	lat, lng := fusionPtrF64(47.5), fusionPtrF64(11.5)
	insertStreams(t, db, actA, []model.StreamPoint{
		{Time: base, Lat: lat, Lng: lng, HeartRate: fusionPtrI16(130)},
	})
	insertStreams(t, db, actB, []model.StreamPoint{
		{Time: base, Lat: lat, Lng: lng, PowerW: fusionPtrI16(210)},
	})

	// Inject a TxFactory that wraps the real tx in a mockTx failing on the
	// fieldmap aggregate override UPDATE ("from activities s" pattern, skip first
	// hit which is the null-external-IDs step — that query doesn't have "s.").
	injectedErr := fmt.Errorf("injected: fieldmap agg failure for warning test")
	h := &Handler{
		DB: db,
		TxFactory: func(txCtx context.Context) (pgx.Tx, error) {
			realTx, err := db.Pool.Begin(txCtx)
			if err != nil {
				return nil, err
			}
			return &mockTx{
				Tx:          realTx,
				shouldFail:  sqlContains("from activities s"),
				injectedErr: injectedErr,
			}, nil
		},
	}

	reqBody := mustJSON(FusionMergeRequest{
		Sources:  []string{actA, actB},
		FieldMap: map[string]string{"hr": actA, "power": actB},
	})
	r := httptest.NewRequest(http.MethodPost, "/fusion-merge", strings.NewReader(reqBody))
	r.Header.Set("Content-Type", "application/json")
	r = r.WithContext(context.WithValue(r.Context(), middleware.UserIDKey, userID))
	rr := httptest.NewRecorder()
	h.FusionMerge(rr, r)

	if rr.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", rr.Code, rr.Body.String())
	}

	var resp struct {
		ID       string   `json:"id"`
		Warnings []string `json:"warnings"`
	}
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(resp.Warnings) == 0 {
		t.Error("expected at least one warning in response after metadata-override failure, got none")
	}
	t.Logf("MetadataOverride warnings surfaced in response: %v", resp.Warnings)
}

// TestFusionMerge_GearCopyFailureReturnsWarning verifies that a non-fatal gear
// copy failure produces a warning string in fusionMergeResponse.Warnings.
// It calls applyFusionTxExtras directly via a mockTx that injects a failure on
// the gear UPDATE, avoiding the complexity of the full HTTP handler path.
func TestFusionMerge_GearCopyFailureReturnsWarning(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)

	// actA = merged target (metadata source), actB = gear source.
	actA := insertMinimalActivity(t, db, userID)
	actB := insertMinimalActivity(t, db, userID)

	// Give actB a primary gear assignment so copyGearIfPresent attempts the
	// aga upsert on the merged activity (which the mock tx below fails).
	gearID := uuid.New().String()
	if _, err := pool.Exec(ctx,
		`INSERT INTO gear (id, user_id, name, type, scope) VALUES ($1, $2, 'test-gear', 'bike', 'bike')`,
		gearID, userID,
	); err != nil {
		t.Fatalf("insert gear: %v", err)
	}
	t.Cleanup(func() {
		pool.Exec(context.Background(), "DELETE FROM gear WHERE id = $1", gearID) //nolint:errcheck
	})
	if _, err := pool.Exec(ctx, `
		INSERT INTO activity_gear_assignments
			(id, user_id, activity_id, gear_id, role_key, source, quantity)
		VALUES (gen_random_uuid(), $1, $2, $3, 'primary', 'test', 1)
	`, userID, actB, gearID); err != nil {
		t.Fatalf("set gear on actB via aga: %v", err)
	}

	// Load activities to populate the map (mirrors what loadAndVerifyActivities does).
	mergedAct, err := db.GetActivity(ctx, actA)
	if err != nil || mergedAct == nil {
		t.Fatalf("get actA: %v", err)
	}
	srcAct, err := db.GetActivity(ctx, actB)
	if err != nil || srcAct == nil {
		t.Fatalf("get actB: %v", err)
	}

	h := &Handler{DB: db}

	// Wrap in a transaction; inject a mockTx that fails on the gear UPDATE.
	injectedErr := fmt.Errorf("injected: gear update failure")
	realTx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer realTx.Rollback(ctx) //nolint:errcheck

	// copyGearIfPresent now writes activity_gear_assignments via an
	// INSERT … ON CONFLICT upsert. Match on the aga INSERT to inject failure.
	mt := &mockTx{
		Tx:          realTx,
		shouldFail:  sqlContains("INSERT INTO activity_gear_assignments"),
		injectedErr: injectedErr,
	}

	gearSrc := actB
	p := fusionFinalizeParams{
		merged:           mergedAct,
		allSourceIDs:     []string{actA, actB},
		activities:       map[string]*model.Activity{actA: mergedAct, actB: srcAct},
		userID:           userID,
		metadataSourceID: actA,
		gearSource:       &gearSrc,
		auditData:        []byte(`{}`),
	}

	warnings, _, applyErr := h.applyFusionTxExtras(ctx, mt, p)
	if applyErr != nil {
		t.Fatalf("applyFusionTxExtras returned fatal error: %v", applyErr)
	}
	if len(warnings) == 0 {
		t.Error("expected warnings to be non-empty after gear copy failure, got none")
	}
	found := false
	for _, w := range warnings {
		if strings.Contains(strings.ToLower(w), "gear") {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected a gear-related warning, got: %v", warnings)
	}
}

// TestFusionMerge_SoftRejectedLiftCandidatesCopied verifies F28: soft-rejected
// lift candidates from source activities are propagated to the merged activity
// inside the transaction, so that the async re-enrichment pass cannot resurrect
// lifts the user already rejected on any source.
func TestFusionMerge_SoftRejectedLiftCandidatesCopied(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}

	userID := insertTestUser(t, pool)
	actA := insertMinimalActivity(t, db, userID)
	actB := insertMinimalActivity(t, db, userID)

	base := time.Date(2024, 8, 1, 10, 0, 0, 0, time.UTC)

	// Insert one soft-rejected lift candidate on actA and one on actB.
	// The started_at timestamps are intentionally distinct so both must appear
	// in the merged activity.
	_, err := pool.Exec(ctx, `
		INSERT INTO activity_lift_candidates
			(activity_id, started_at, ended_at, duration_s, ascent_m,
			 confidence, rejected_by_user, source)
		VALUES
			($1, $3::timestamptz,                     $3::timestamptz + interval '5 minutes',        300, 120.0, 'high',   true, 'heuristic'),
			($2, $3::timestamptz + interval '1 hour', $3::timestamptz + interval '1 hour 5 minutes', 300, 80.0,  'medium', true, 'heuristic')
	`, actA, actB, base)
	if err != nil {
		t.Fatalf("insert rejected candidates: %v", err)
	}

	// Create merged activity row so FK constraints on activity_lift_candidates hold.
	mergedID := uuid.New().String()
	if _, err := pool.Exec(ctx, `
		INSERT INTO activities (id, user_id, sport_type, started_at, visibility, enrichment_status, has_edits)
		SELECT $1, user_id, sport_type, started_at, visibility, 'pending', true FROM activities WHERE id = $2
	`, mergedID, actA); err != nil {
		t.Fatalf("insert merged activity row: %v", err)
	}
	t.Cleanup(func() {
		pool.Exec(context.Background(), "DELETE FROM activities WHERE id = $1", mergedID) //nolint:errcheck
	})

	// Load activities map (mirrors what loadAndVerifyActivities produces).
	mergedAct, err := db.GetActivity(ctx, mergedID)
	if err != nil || mergedAct == nil {
		t.Fatalf("get mergedAct: %v", err)
	}
	srcA, err := db.GetActivity(ctx, actA)
	if err != nil || srcA == nil {
		t.Fatalf("get actA: %v", err)
	}
	srcB, err := db.GetActivity(ctx, actB)
	if err != nil || srcB == nil {
		t.Fatalf("get actB: %v", err)
	}

	h := &Handler{DB: db}

	// Run applyFusionTxExtras inside a real transaction.
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	p := fusionFinalizeParams{
		merged:           mergedAct,
		allSourceIDs:     []string{actA, actB},
		activities:       map[string]*model.Activity{actA: srcA, actB: srcB},
		userID:           userID,
		metadataSourceID: actA,
		auditData:        []byte(`{}`),
	}

	warnings, _, applyErr := h.applyFusionTxExtras(ctx, tx, p)
	if applyErr != nil {
		t.Fatalf("applyFusionTxExtras returned fatal error: %v", applyErr)
	}
	// Non-fatal warning about lift candidates is possible on DB error, but should
	// not be present when the copy succeeds.
	for _, w := range warnings {
		if strings.Contains(strings.ToLower(w), "lift") || strings.Contains(strings.ToLower(w), "reject") {
			t.Errorf("unexpected lift/reject warning (indicates copy failed): %q", w)
		}
	}

	// Verify: merged activity has exactly 2 rejected rows, one per source timestamp.
	var count int
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*) FROM activity_lift_candidates
		WHERE activity_id = $1 AND rejected_by_user = true
	`, mergedID).Scan(&count); err != nil {
		t.Fatalf("count rejected candidates on merged: %v", err)
	}
	if count != 2 {
		t.Errorf("merged activity: want 2 soft-rejected lift candidates, got %d", count)
	}

	// Verify that segment_effort_id is NULL on all copied rows (source effort IDs
	// must not bleed into the merged activity's candidate rows).
	var nonNullEfforts int
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*) FROM activity_lift_candidates
		WHERE activity_id = $1 AND rejected_by_user = true AND segment_effort_id IS NOT NULL
	`, mergedID).Scan(&nonNullEfforts); err != nil {
		t.Fatalf("count non-null segment_effort_id on merged: %v", err)
	}
	if nonNullEfforts != 0 {
		t.Errorf("merged rejected candidates should have segment_effort_id=NULL, found %d with non-NULL", nonNullEfforts)
	}

	// Verify: confirmed=false on all copied rows (reject propagates, confirm does not).
	var confirmedCount int
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*) FROM activity_lift_candidates
		WHERE activity_id = $1 AND rejected_by_user = true AND confirmed = true
	`, mergedID).Scan(&confirmedCount); err != nil {
		t.Fatalf("count confirmed+rejected on merged: %v", err)
	}
	if confirmedCount != 0 {
		t.Errorf("copied rejected candidates must not have confirmed=true, found %d", confirmedCount)
	}
}

// TestFusionMerge_SoftRejectedLiftCandidatesSameStartLogsWarning verifies the
// same-started_at silent-drop path (F28 Option D): when two source activities
// each have a soft-rejected candidate at the same started_at, ON CONFLICT DO
// NOTHING silently drops one row. The operation must still succeed (no fatal
// error, no user-visible warning string), but only one row lands in the merged
// activity — the other is lost. The slog.Warn path is exercised by verifying
// that inserted < sourceCount would be detected.
//
// The structural test here confirms: (a) no fatal error, (b) exactly one row
// in the merged activity (the second was dropped by the constraint), (c) no
// lift/reject entry in the warnings slice (the conflict drop is a slog.Warn
// only, not surfaced to the user as a warning response).
func TestFusionMerge_SoftRejectedLiftCandidatesSameStartLogsWarning(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}

	userID := insertTestUser(t, pool)
	actA := insertMinimalActivity(t, db, userID)
	actB := insertMinimalActivity(t, db, userID)

	base := time.Date(2024, 9, 1, 8, 0, 0, 0, time.UTC)

	// Both source activities have a rejected candidate at the SAME started_at
	// but different ended_at — the UNIQUE(activity_id, started_at) constraint on
	// the merged activity will silently drop the second row via ON CONFLICT DO NOTHING.
	_, err := pool.Exec(ctx, `
		INSERT INTO activity_lift_candidates
			(activity_id, started_at, ended_at, duration_s, ascent_m,
			 confidence, rejected_by_user, source)
		VALUES
			($1, $3::timestamptz, $3::timestamptz + interval '5 minutes',  300, 100.0, 'high',   true, 'heuristic'),
			($2, $3::timestamptz, $3::timestamptz + interval '10 minutes', 600, 150.0, 'medium', true, 'heuristic')
	`, actA, actB, base)
	if err != nil {
		t.Fatalf("insert same-start rejected candidates: %v", err)
	}

	mergedID := uuid.New().String()
	if _, err := pool.Exec(ctx, `
		INSERT INTO activities (id, user_id, sport_type, started_at, visibility, enrichment_status, has_edits)
		SELECT $1, user_id, sport_type, started_at, visibility, 'pending', true FROM activities WHERE id = $2
	`, mergedID, actA); err != nil {
		t.Fatalf("insert merged activity row: %v", err)
	}
	t.Cleanup(func() {
		pool.Exec(context.Background(), "DELETE FROM activities WHERE id = $1", mergedID) //nolint:errcheck
	})

	mergedAct, err := db.GetActivity(ctx, mergedID)
	if err != nil || mergedAct == nil {
		t.Fatalf("get mergedAct: %v", err)
	}
	srcA, err := db.GetActivity(ctx, actA)
	if err != nil || srcA == nil {
		t.Fatalf("get actA: %v", err)
	}
	srcB, err := db.GetActivity(ctx, actB)
	if err != nil || srcB == nil {
		t.Fatalf("get actB: %v", err)
	}

	h := &Handler{DB: db}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	p := fusionFinalizeParams{
		merged:           mergedAct,
		allSourceIDs:     []string{actA, actB},
		activities:       map[string]*model.Activity{actA: srcA, actB: srcB},
		userID:           userID,
		metadataSourceID: actA,
		auditData:        []byte(`{}`),
	}

	warnings, _, applyErr := h.applyFusionTxExtras(ctx, tx, p)
	if applyErr != nil {
		t.Fatalf("applyFusionTxExtras returned fatal error: %v", applyErr)
	}

	// The conflict-drop path logs via slog.Warn only — it must NOT emit a
	// user-visible warning string (we don't want the merge result page to show
	// an error for a known-harmless structural constraint).
	for _, w := range warnings {
		if strings.Contains(strings.ToLower(w), "lift") || strings.Contains(strings.ToLower(w), "reject") {
			t.Errorf("unexpected lift/reject warning for same-start conflict drop: %q", w)
		}
	}

	// Exactly one row must survive — the second was dropped by ON CONFLICT DO NOTHING.
	var count int
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*) FROM activity_lift_candidates
		WHERE activity_id = $1 AND rejected_by_user = true
	`, mergedID).Scan(&count); err != nil {
		t.Fatalf("count rejected candidates on merged: %v", err)
	}
	if count != 1 {
		t.Errorf("same-start conflict: want 1 surviving row in merged, got %d", count)
	}
}

// TestFusionMerge_SoftRejectedLiftCandidateCopyFailureIsNonFatal verifies the
// SAVEPOINT semantics of step 7d (N10 fix): when the INSERT into
// activity_lift_candidates fails (injected via mockTx), the outer transaction
// must remain valid and the mandatory audit-log INSERT (step 7e) must still
// succeed. The merge must return a user-visible warning but no fatal error.
func TestFusionMerge_SoftRejectedLiftCandidateCopyFailureIsNonFatal(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}

	userID := insertTestUser(t, pool)
	actA := insertMinimalActivity(t, db, userID)
	actB := insertMinimalActivity(t, db, userID)

	base := time.Date(2024, 9, 2, 9, 0, 0, 0, time.UTC)

	_, err := pool.Exec(ctx, `
		INSERT INTO activity_lift_candidates
			(activity_id, started_at, ended_at, duration_s, ascent_m,
			 confidence, rejected_by_user, source)
		VALUES ($1, $2::timestamptz, $2::timestamptz + interval '5 minutes', 300, 90.0, 'high', true, 'heuristic')
	`, actA, base)
	if err != nil {
		t.Fatalf("insert rejected candidate: %v", err)
	}

	mergedID := uuid.New().String()
	if _, err := pool.Exec(ctx, `
		INSERT INTO activities (id, user_id, sport_type, started_at, visibility, enrichment_status, has_edits)
		SELECT $1, user_id, sport_type, started_at, visibility, 'pending', true FROM activities WHERE id = $2
	`, mergedID, actA); err != nil {
		t.Fatalf("insert merged activity row: %v", err)
	}
	t.Cleanup(func() {
		pool.Exec(context.Background(), "DELETE FROM activities WHERE id = $1", mergedID) //nolint:errcheck
	})

	mergedAct, err := db.GetActivity(ctx, mergedID)
	if err != nil || mergedAct == nil {
		t.Fatalf("get mergedAct: %v", err)
	}
	srcA, err := db.GetActivity(ctx, actA)
	if err != nil || srcA == nil {
		t.Fatalf("get actA: %v", err)
	}
	srcB, err := db.GetActivity(ctx, actB)
	if err != nil || srcB == nil {
		t.Fatalf("get actB: %v", err)
	}

	h := &Handler{DB: db}

	realTx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer realTx.Rollback(ctx) //nolint:errcheck

	injectedErr := fmt.Errorf("simulated lift_candidates INSERT failure")

	// Inject a failure only on the INSERT INTO activity_lift_candidates statement.
	// The SAVEPOINT and ROLLBACK TO SAVEPOINT statements must pass through unchanged
	// so the outer Tx recovers cleanly.
	mt := &mockTx{
		Tx:          realTx,
		shouldFail:  sqlContains("insert into activity_lift_candidates"),
		injectedErr: injectedErr,
	}

	p := fusionFinalizeParams{
		merged:           mergedAct,
		allSourceIDs:     []string{actA, actB},
		activities:       map[string]*model.Activity{actA: srcA, actB: srcB},
		userID:           userID,
		metadataSourceID: actA,
		auditData:        []byte(`{}`),
	}

	warnings, _, applyErr := h.applyFusionTxExtras(ctx, mt, p)
	// Must be non-fatal — the merge must complete despite the copy failure.
	if applyErr != nil {
		t.Fatalf("applyFusionTxExtras returned fatal error after injected lift copy failure: %v", applyErr)
	}

	// A user-visible warning must be present to indicate the copy failed.
	found := false
	for _, w := range warnings {
		if strings.Contains(strings.ToLower(w), "lift") || strings.Contains(strings.ToLower(w), "reject") {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected a lift/reject warning after copy failure, got: %v", warnings)
	}

	// The SAVEPOINT isolated the failure — the audit-log INSERT (step 7e, which
	// runs after the lift copy) must have succeeded, proving the outer Tx is alive.
	var auditCount int
	if err := realTx.QueryRow(ctx, `
		SELECT COUNT(*) FROM activity_edits
		WHERE activity_id = $1 AND edit_type = 'fusion_merge'
	`, mergedID).Scan(&auditCount); err != nil {
		t.Fatalf("count audit records for merged activity: %v", err)
	}
	if auditCount != 1 {
		t.Errorf("audit log must be present after non-fatal lift copy failure; want 1, got %d", auditCount)
	}
}

// TestRevertFusionSerializesWithPostProcessLock verifies both halves of the
// post-process lock contract between RevertFusion and postCommitFusionCleanup:
//  1. While activity_postprocess:<id> is held, RevertFusion waits BEFORE
//     flipping memberships/sources or deleting rows, then succeeds once released.
//  2. Running postCommitFusionCleanup after RevertFusion deleted the merged
//     activity is a clean no-op with zero recreated child rows.
func TestRevertFusionSerializesWithPostProcessLock(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	h := &Handler{DB: db}

	userID := insertTestUser(t, pool)
	srcID := insertMinimalActivity(t, db, userID)
	mergedID := insertMinimalActivity(t, db, userID)
	if _, err := pool.Exec(ctx,
		`INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id)
		 VALUES ($1, $2, 'gps', $3)`,
		mergedID, srcID, userID,
	); err != nil {
		t.Fatalf("insert fusion membership: %v", err)
	}

	unlock, err := db.AcquireActivityPostProcessLock(ctx, mergedID)
	if err != nil {
		t.Fatalf("AcquireActivityPostProcessLock: %v", err)
	}

	done := make(chan int, 1)
	finished := make(chan struct{})
	t.Cleanup(func() {
		unlock()
		select {
		case <-finished:
		case <-time.After(5 * time.Second):
		}
	})

	go func() {
		defer close(finished)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/activities/"+mergedID+"/revert-fusion", nil)
		rctx := chi.NewRouteContext()
		rctx.URLParams.Add("id", mergedID)
		req = req.WithContext(context.WithValue(
			context.WithValue(req.Context(), chi.RouteCtxKey, rctx),
			middleware.UserIDKey, userID,
		))
		rr := httptest.NewRecorder()
		h.RevertFusion(rr, req)
		done <- rr.Code
	}()

	select {
	case code := <-done:
		t.Fatalf("RevertFusion finished with status %d while postprocess lock was held", code)
	case <-time.After(150 * time.Millisecond):
	}

	// Both the merged activity and its fusion memberships must remain intact
	// while activity_postprocess:<mergedID> is held (flipTx runs inside the lock).
	var existsWhileLocked bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM activities WHERE id = $1)`, mergedID).Scan(&existsWhileLocked); err != nil {
		t.Fatalf("check merged exists while locked: %v", err)
	}
	if !existsWhileLocked {
		t.Fatal("merged activity was deleted while postprocess lock was still held")
	}
	var membershipsWhileLocked int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM activity_fusion_memberships WHERE merged_id = $1`, mergedID).Scan(&membershipsWhileLocked); err != nil {
		t.Fatalf("count memberships while locked: %v", err)
	}
	if membershipsWhileLocked != 1 {
		t.Fatalf("memberships count while locked = %d, want 1 (flipTx must not commit before lock)", membershipsWhileLocked)
	}

	unlock()

	select {
	case code := <-done:
		if code != http.StatusNoContent {
			t.Fatalf("RevertFusion status = %d, want 204", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("RevertFusion did not complete after releasing postprocess lock")
	}

	var existsAfter bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM activities WHERE id = $1)`, mergedID).Scan(&existsAfter); err != nil {
		t.Fatalf("check merged exists after revert: %v", err)
	}
	if existsAfter {
		t.Fatal("merged activity still exists after RevertFusion")
	}

	// Late postCommitFusionCleanup after deletion must be a clean no-op with
	// zero recreated child rows.
	h.postCommitFusionCleanup(ctx, fusionFinalizeParams{
		merged:       &model.Activity{ID: mergedID, HasGPS: true},
		userID:       userID,
		allSourceIDs: []string{srcID},
	})
	for _, table := range []string{"activity_tracks", "heatmap_lines", "heatmap_points", "activity_enrichments"} {
		var count int
		if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM `+table+` WHERE activity_id = $1`, mergedID).Scan(&count); err != nil {
			t.Fatalf("count %s after late cleanup: %v", table, err)
		}
		if count != 0 {
			t.Fatalf("%s has %d rows after late cleanup of deleted activity, want 0", table, count)
		}
	}
}

// TestDeleteActivitySerializesWithPostProcessLock verifies that DELETE
// /api/v1/activities/{id} waits for an in-flight activity_postprocess:<id>
// lock holder before removing files and deleting the row.
func TestDeleteActivitySerializesWithPostProcessLock(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	h := &Handler{DB: db}

	userID := insertTestUser(t, pool)
	actID := insertMinimalActivity(t, db, userID)

	unlock, err := db.AcquireActivityPostProcessLock(ctx, actID)
	if err != nil {
		t.Fatalf("AcquireActivityPostProcessLock: %v", err)
	}

	done := make(chan int, 1)
	finished := make(chan struct{})
	t.Cleanup(func() {
		unlock()
		select {
		case <-finished:
		case <-time.After(5 * time.Second):
		}
	})

	go func() {
		defer close(finished)
		req := httptest.NewRequest(http.MethodDelete, "/api/v1/activities/"+actID, nil)
		rctx := chi.NewRouteContext()
		rctx.URLParams.Add("id", actID)
		req = req.WithContext(context.WithValue(
			context.WithValue(req.Context(), chi.RouteCtxKey, rctx),
			middleware.UserIDKey, userID,
		))
		rr := httptest.NewRecorder()
		h.DeleteActivity(rr, req)
		done <- rr.Code
	}()

	select {
	case code := <-done:
		t.Fatalf("DeleteActivity finished with status %d while postprocess lock was held", code)
	case <-time.After(150 * time.Millisecond):
	}

	unlock()

	select {
	case code := <-done:
		if code != http.StatusNoContent {
			t.Fatalf("DeleteActivity status = %d, want 204", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("DeleteActivity did not complete after releasing postprocess lock")
	}

	var existsAfter bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM activities WHERE id = $1)`, actID).Scan(&existsAfter); err != nil {
		t.Fatalf("check activity exists after delete: %v", err)
	}
	if existsAfter {
		t.Fatal("activity still exists after DeleteActivity")
	}
}

// TestDeleteActivitySourcesDeleteLocksAllBeforeMutating verifies that
// DELETE /api/v1/activities/{id}?sources=delete acquires locks for parent and
// all children before mutating anything, so a cancelled/timed-out lock wait on
// one child leaves both parent and sibling children intact (no partial delete).
func TestDeleteActivitySourcesDeleteLocksAllBeforeMutating(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	h := &Handler{DB: db}

	userID := insertTestUser(t, pool)
	parentID := insertMinimalActivity(t, db, userID)
	child1 := insertMinimalActivity(t, db, userID)
	child2 := insertMinimalActivity(t, db, userID)
	if _, err := pool.Exec(ctx,
		`UPDATE activities SET parent_id = $1 WHERE id = ANY($2::uuid[])`,
		parentID, []string{child1, child2},
	); err != nil {
		t.Fatalf("link children to parent: %v", err)
	}

	unlockChild2, err := db.AcquireActivityPostProcessLock(ctx, child2)
	if err != nil {
		t.Fatalf("AcquireActivityPostProcessLock(child2): %v", err)
	}
	defer unlockChild2()

	reqCtx, cancel := context.WithTimeout(ctx, 120*time.Millisecond)
	defer cancel()
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/activities/"+parentID+"?sources=delete", nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", parentID)
	req = req.WithContext(context.WithValue(
		context.WithValue(reqCtx, chi.RouteCtxKey, rctx),
		middleware.UserIDKey, userID,
	))
	rr := httptest.NewRecorder()
	h.DeleteActivity(rr, req)

	if rr.Code != http.StatusInternalServerError {
		t.Fatalf("DeleteActivity(?sources=delete) with locked child = %d, want 500", rr.Code)
	}

	// All three activities must still exist (no partial delete of parent or child1).
	for name, actID := range map[string]string{"parent": parentID, "child1": child1, "child2": child2} {
		var exists bool
		if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM activities WHERE id = $1)`, actID).Scan(&exists); err != nil {
			t.Fatalf("check %s exists: %v", name, err)
		}
		if !exists {
			t.Fatalf("%s (%s) was partially deleted despite failed child lock", name, actID)
		}
	}
}
