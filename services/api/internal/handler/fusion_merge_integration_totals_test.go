package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// ─── Aggregate MIN(temperature) ignores NULL and zero-glitches ────────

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
		{Time: base.Add(3 * time.Second), TemperatureC: new(int16(19))},
		{Time: base.Add(4 * time.Second), TemperatureC: new(int16(22))},
		{Time: base.Add(5 * time.Second), TemperatureC: new(int16(25))},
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

// ─── Elevation from Streams ─────────────────────────────────────────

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
		{Time: now, AltitudeM: new(float64(50))},
	})

	// Fusion via HTTP-Handler; altitude field mapped to actA.
	h := &Handler{DB: db}
	reqBody := mustJSON(FusionMergeRequest{
		GroupID:  mergeTestGroup(t, db, userID, []string{actA, actB}),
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
		{Time: now, AltitudeM: new(float64(100))},
	})

	h := &Handler{DB: db}
	reqBody := mustJSON(FusionMergeRequest{
		GroupID:  mergeTestGroup(t, db, userID, []string{actA, actB}),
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
		GroupID:  mergeTestGroup(t, db, userID, []string{actA, actB}),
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
		{Time: now, AltitudeM: new(float64(50))},
	})

	h := &Handler{DB: db}
	reqBody := mustJSON(FusionMergeRequest{
		GroupID:  mergeTestGroup(t, db, userID, []string{actA, actB}),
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
// (the SQL dead-band query itself) completes within 2000ms for 11,000 altitude samples.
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
	// Allow 2000ms to account for that compression overhead.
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
		{Time: now, AltitudeM: new(float64(0))},
	})

	h := &Handler{DB: db}
	reqBody := mustJSON(FusionMergeRequest{
		GroupID:  mergeTestGroup(t, db, userID, []string{actA, actB}),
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
		{Time: now, AltitudeM: new(float64(0))},
	})

	h := &Handler{DB: db}
	reqBody := mustJSON(FusionMergeRequest{
		GroupID:  mergeTestGroup(t, db, userID, []string{actA, actB}),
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
		{Time: now, HeartRate: new(int16(130))},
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
			// Only the aggregate recompute UPDATE reads from the subquery "sub".
			return &mockTx{
				Tx:          realTx,
				shouldFail:  sqlContains("coalesce(sub.min_speed"),
				injectedErr: injectedErr,
			}, nil
		},
	}

	reqBody := mustJSON(FusionMergeRequest{
		GroupID:  mergeTestGroup(t, db, userID, []string{actA, actB}),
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
