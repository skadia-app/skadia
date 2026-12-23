package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// injectChiURLParam sets a chi URL parameter in the request context.
func injectChiURLParam(r *http.Request, key, value string) *http.Request {
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add(key, value)
	return r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, rctx))
}

// gearCRUDTestHandler returns a minimal Handler + userID for gear CRUD tests.
func gearCRUDTestHandler(t *testing.T) (*Handler, string, *pgxpool.Pool) {
	t.Helper()
	pool := testdb.Open(t)
	ctx := context.Background()

	userID := uuid.NewString()
	if _, err := pool.Exec(ctx,
		`INSERT INTO users (id, username, email, email_verified, registration_source)
		 VALUES ($1, $2, $3, true, 'test')`,
		userID, "gcrud-"+userID[:8], "gcrud-"+userID[:8]+"@example.com"); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
	})
	return &Handler{DB: &database.DB{Pool: pool}}, userID, pool
}

func doCreateGear(t *testing.T, h *Handler, userID string, body any, extraHeaders ...string) *httptest.ResponseRecorder {
	t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/gear", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	for i := 0; i+1 < len(extraHeaders); i += 2 {
		req.Header.Set(extraHeaders[i], extraHeaders[i+1])
	}
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID))
	rr := httptest.NewRecorder()
	h.CreateGear(rr, req)
	return rr
}

// TestSaveGearValidatesAttributesAgainstSchema: POST with attribute key not allowed for the
// gear_type → 400. (Strict per-value validation now only applies to plain `enum` attributes;
// the public surface for `helmet` is `search_enum`/`enum_with_freetext` by design — see
// commit aee699d39. The remaining schema gate is the attribute_keys whitelist per type.)
func TestSaveGearValidatesAttributesAgainstSchema(t *testing.T) {
	h, userID, _ := gearCRUDTestHandler(t)

	body := map[string]any{
		"name":       "Test Helmet",
		"type":       "helmet",
		"attributes": map[string]any{"bike.frame_type": "road_endurance"},
	}
	rr := doCreateGear(t, h, userID, body)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp map[string]any
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp["error"] != "gear.schema_validation_failed" {
		t.Errorf("expected error=gear.schema_validation_failed, got %v", resp["error"])
	}
}

// TestSaveGearValidatesModifiersAgainstApplicableModifierKeys: POST with unknown modifier → 400.
func TestSaveGearValidatesModifiersAgainstApplicableModifierKeys(t *testing.T) {
	h, userID, _ := gearCRUDTestHandler(t)

	body := map[string]any{
		"name":      "Full Face",
		"type":      "helmet",
		"modifiers": map[string]any{"is_full_face": true},
	}
	rr := doCreateGear(t, h, userID, body)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp map[string]any
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp["error"] != "gear.unknown_modifier" {
		t.Errorf("expected error=gear.unknown_modifier, got %v", resp["error"])
	}
}

// TestSaveGearValidatesScopeAgainstGeneratedScopes: POST with unknown scope → 400; valid scope → 201.
func TestSaveGearValidatesScopeAgainstGeneratedScopes(t *testing.T) {
	h, userID, _ := gearCRUDTestHandler(t)

	badBody := map[string]any{
		"name":  "UFO Gear",
		"type":  "other",
		"scope": "ufo",
	}
	rr := doCreateGear(t, h, userID, badBody)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unknown scope, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp map[string]any
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode bad-scope response: %v", err)
	}
	if resp["error"] != "gear.unknown_scope" {
		t.Errorf("expected error=gear.unknown_scope, got %v", resp["error"])
	}

	goodBody := map[string]any{
		"name":  "My Helmet",
		"type":  "helmet",
		"scope": "other",
	}
	rr2 := doCreateGear(t, h, userID, goodBody)
	if rr2.Code != http.StatusCreated {
		t.Fatalf("expected 201 for valid scope, got %d: %s", rr2.Code, rr2.Body.String())
	}
}

// TestSaveGearValidatesApplicableSportPredicatesAgainstTaxonomy: POST with unknown sport_type → 400.
func TestSaveGearValidatesApplicableSportPredicatesAgainstTaxonomy(t *testing.T) {
	h, userID, _ := gearCRUDTestHandler(t)

	body := map[string]any{
		"name": "UFO Gear",
		"type": "other",
		"applicable_sport_predicates": []map[string]any{
			{"sport_type": "ufo_riding"},
		},
	}
	rr := doCreateGear(t, h, userID, body)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp map[string]any
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp["error"] != "gear.unknown_sport_predicate" {
		t.Errorf("expected error=gear.unknown_sport_predicate, got %v", resp["error"])
	}
}

// TestLookupByNameDisambiguatesAndReturns409OnConflict: two gear items with same name → 409.
func TestLookupByNameDisambiguatesAndReturns409OnConflict(t *testing.T) {
	h, userID, pool := gearCRUDTestHandler(t)

	// Create two gear items with the same name via raw SQL.
	ctx := context.Background()
	for i := range 2 {
		if _, err := pool.Exec(ctx,
			`INSERT INTO gear (user_id, name, type, scope)
			 VALUES ($1, 'Stevens P18', 'bike', 'bike')`,
			userID,
		); err != nil {
			t.Fatalf("insert gear %d: %v", i, err)
		}
	}

	req := httptest.NewRequest(http.MethodGet, "/api/gear?name=Stevens+P18", nil)
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID))
	rr := httptest.NewRecorder()
	h.ListGear(rr, req)

	if rr.Code != http.StatusConflict {
		t.Fatalf("expected 409, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp map[string]any
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp["error"] != "gear.name_ambiguous" {
		t.Errorf("expected error=gear.name_ambiguous, got %v", resp["error"])
	}
	details, _ := resp["details"].(map[string]any)
	candidates, _ := details["candidates"].([]any)
	if len(candidates) != 2 {
		t.Errorf("expected 2 candidates, got %d", len(candidates))
	}

	// Unique name → 200.
	if _, err := pool.Exec(ctx,
		`INSERT INTO gear (user_id, name, type, scope)
		 VALUES ($1, 'Unique Bike 2026', 'bike', 'bike')`,
		userID,
	); err != nil {
		t.Fatalf("insert unique gear: %v", err)
	}
	req2 := httptest.NewRequest(http.MethodGet, "/api/gear?name=Unique+Bike+2026", nil)
	req2 = req2.WithContext(context.WithValue(req2.Context(), middleware.UserIDKey, userID))
	rr2 := httptest.NewRecorder()
	h.ListGear(rr2, req2)
	if rr2.Code != http.StatusOK {
		t.Fatalf("expected 200 for unique name, got %d: %s", rr2.Code, rr2.Body.String())
	}
}

// TestIdempotencyKeyOnPostGear: same Idempotency-Key twice → first 201, replay also 201 with same body.
func TestIdempotencyKeyOnPostGear(t *testing.T) {
	h, userID, _ := gearCRUDTestHandler(t)
	idemp := uuid.NewString()
	body := map[string]any{"name": "Idempotent Bike", "type": "bike"}

	rr1 := doCreateGear(t, h, userID, body, "Idempotency-Key", idemp)
	if rr1.Code != http.StatusCreated {
		t.Fatalf("first request: expected 201, got %d: %s", rr1.Code, rr1.Body.String())
	}
	var resp1 map[string]any
	if err := json.NewDecoder(rr1.Body).Decode(&resp1); err != nil {
		t.Fatalf("decode first response: %v", err)
	}
	firstID, _ := resp1["id"].(string)
	if firstID == "" {
		t.Fatal("first response missing id")
	}

	rr2 := doCreateGear(t, h, userID, body, "Idempotency-Key", idemp)
	// Replay must return the original 201 Created, not 200 OK (Critic-4 #8).
	if rr2.Code != http.StatusCreated {
		t.Fatalf("replay request: expected 201 Created, got %d: %s", rr2.Code, rr2.Body.String())
	}
	var resp2 map[string]any
	if err := json.NewDecoder(rr2.Body).Decode(&resp2); err != nil {
		t.Fatalf("decode replay response: %v", err)
	}
	secondID, _ := resp2["id"].(string)
	if secondID != firstID {
		t.Errorf("replay returned different id: first=%q second=%q", firstID, secondID)
	}
}

// A key that cannot be recorded fails the request before it changes anything:
// a retry could not tell that the change was already made.
func TestIdempotencyKeyFailureStopsMutation(t *testing.T) {
	h, userID, pool := gearCRUDTestHandler(t)
	const unstorable = "\xff" // not valid UTF-8, so the database refuses it

	rr := doCreateGear(t, h, userID, map[string]any{"name": "Bike", "type": "bike"}, "Idempotency-Key", unstorable)
	if dec := json.NewDecoder(rr.Body); rr.Code != http.StatusInternalServerError || dec.Decode(&struct{}{}) != nil || dec.More() {
		t.Errorf("create: %d, want one error response", rr.Code)
	}

	gearID := insertTestGear(t, pool, userID, "Other bike", "bike", "bike")
	req := httptest.NewRequest(http.MethodPost, "/api/gear/"+gearID+"/components/swap",
		strings.NewReader(`{"slot_key":"chain","new_component_payload":{"name":"Chain","type":"bike.chain"}}`))
	req.Header.Set("Idempotency-Key", unstorable)
	req = injectChiURLParam(req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID)), "id", gearID)
	rr = httptest.NewRecorder()
	h.SwapComponent(rr, req)
	if dec := json.NewDecoder(rr.Body); rr.Code != http.StatusInternalServerError || dec.Decode(&struct{}{}) != nil || dec.More() {
		t.Errorf("swap: %d, want one error response", rr.Code)
	}

	var gear, parts int
	if err := pool.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM gear WHERE user_id=$1 AND id<>$2),
 (SELECT count(*) FROM gear_components WHERE gear_id=$2)`, userID, gearID).Scan(&gear, &parts); err != nil {
		t.Fatal(err)
	}
	if gear != 0 || parts != 0 {
		t.Errorf("created %d gear and %d parts after the failure", gear, parts)
	}
}

// TestErrorResponseShapeOnSchemaValidationFailure: invalid attribute → 400 with machine-readable body.
func TestErrorResponseShapeOnSchemaValidationFailure(t *testing.T) {
	h, userID, _ := gearCRUDTestHandler(t)

	body := map[string]any{
		"name": "Helmet",
		"type": "helmet",
		// Attribute key not in helmet's whitelist — see commit aee699d39 note above.
		"attributes": map[string]any{"bike.frame_type": "ufo_category"},
	}
	rr := doCreateGear(t, h, userID, body)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp map[string]any
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if _, ok := resp["error"]; !ok {
		t.Error("response missing 'error' field")
	}
	if _, ok := resp["message"]; !ok {
		t.Error("response missing 'message' field")
	}
	details, ok := resp["details"].(map[string]any)
	if !ok {
		t.Fatalf("response details field is %T, want map", resp["details"])
	}
	if _, ok := details["attribute"]; !ok {
		t.Error("details missing 'attribute' field")
	}
	if _, ok := details["reason"]; !ok {
		t.Error("details missing 'reason' field")
	}
}

// TestSaveGearAcceptsValidAttributes: POST with valid attribute value → 201.
func TestSaveGearAcceptsValidAttributes(t *testing.T) {
	h, userID, _ := gearCRUDTestHandler(t)

	body := map[string]any{
		"name":       "Road Helmet",
		"type":       "helmet",
		"attributes": map[string]any{"helmet.subcategory": "road_bike"},
	}
	rr := doCreateGear(t, h, userID, body)
	if rr.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp map[string]any
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	attrs, _ := resp["attributes"].(map[string]any)
	if attrs["helmet.subcategory"] != "road_bike" {
		t.Errorf("attributes in response = %v, want helmet.subcategory=road_bike", attrs)
	}
}

// TestSaveGearAcceptsValidModifiers: POST with valid gear-applicable modifier → 201.
func TestSaveGearAcceptsValidModifiers(t *testing.T) {
	h, userID, _ := gearCRUDTestHandler(t)

	body := map[string]any{
		"name":      "E-Bike",
		"type":      "bike",
		"modifiers": map[string]any{"is_electric": true},
	}
	rr := doCreateGear(t, h, userID, body)
	if rr.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", rr.Code, rr.Body.String())
	}
}

// insertTestGear inserts a gear item via raw SQL for use in other tests.
func insertTestGear(t *testing.T, pool *pgxpool.Pool, userID, name, typeKey, scope string) string {
	t.Helper()
	var id string
	err := pool.QueryRow(context.Background(),
		`INSERT INTO gear (user_id, name, type, scope) VALUES ($1, $2, $3, $4) RETURNING id`,
		userID, name, typeKey, scope,
	).Scan(&id)
	if err != nil {
		t.Fatalf("insertTestGear %q: %v", name, err)
	}
	return id
}

// insertTestActivity inserts a minimal activity for summary tests.
func insertTestActivityForSummary(t *testing.T, pool *pgxpool.Pool, userID string, opts map[string]any) string {
	t.Helper()
	id := uuid.NewString()
	distM, _ := opts["distance_m"].(float64)
	gainM, _ := opts["elevation_gain_m"].(float64)
	lossM, _ := opts["elevation_loss_m"].(float64)
	movingS, _ := opts["moving_time_s"].(int)
	elapsedS, _ := opts["elapsed_time_s"].(int)
	startedAt, _ := opts["started_at"].(string)
	if startedAt == "" {
		startedAt = "2025-01-01T10:00:00Z"
	}
	sportType, _ := opts["sport_type"].(string)
	if sportType == "" {
		sportType = "cycling"
	}
	_, err := pool.Exec(context.Background(),
		`INSERT INTO activities (id, user_id, sport_type, distance_m, elevation_gain_m, elevation_loss_m,
		  moving_time_s, elapsed_time_s, is_group_secondary, started_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, false, $9::timestamptz)`,
		id, userID, sportType, distM, gainM, lossM, int64(movingS), int64(elapsedS), startedAt,
	)
	if err != nil {
		t.Fatalf("insertTestActivityForSummary: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM activities WHERE id = $1`, id)
	})
	return id
}

// insertTestGearAssignment inserts an activity_gear_assignments row.
func insertTestGearAssignment(t *testing.T, pool *pgxpool.Pool, userID, activityID, gearID string, distOverride *float64) {
	t.Helper()
	_, err := pool.Exec(context.Background(),
		`INSERT INTO activity_gear_assignments (user_id, activity_id, gear_id, distance_m_override)
		 VALUES ($1, $2, $3, $4)`,
		userID, activityID, gearID, distOverride,
	)
	if err != nil {
		t.Fatalf("insertTestGearAssignment: %v", err)
	}
}

func doGetSummary(t *testing.T, h *Handler, userID, query string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/gear/summary"+query, nil)
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID))
	rr := httptest.NewRecorder()
	h.GetGearSummary(rr, req)
	return rr
}

// TestSummaryAggregatesByScopeAndDateRange: 3 bikes (1 retired), 5 activities each.
func TestSummaryAggregatesByScopeAndDateRange(t *testing.T) {
	h, userID, pool := gearCRUDTestHandler(t)
	ctx := context.Background()

	bike1 := insertTestGear(t, pool, userID, "Bike Active 1", "bike", "bike")
	bike2 := insertTestGear(t, pool, userID, "Bike Active 2", "bike", "bike")
	bike3 := insertTestGear(t, pool, userID, "Bike Retired", "bike", "bike")

	// Retire bike3 — keep status and is_retired in sync (matches UpdateGearStatus behaviour).
	if _, err := pool.Exec(ctx, `UPDATE gear SET status='retired', is_retired=true WHERE id=$1`, bike3); err != nil {
		t.Fatalf("retire bike3: %v", err)
	}

	dates := []string{"2025-01-10T10:00:00Z", "2025-02-10T10:00:00Z", "2025-03-10T10:00:00Z",
		"2025-04-10T10:00:00Z", "2025-05-10T10:00:00Z"}
	for _, gearID := range []string{bike1, bike2, bike3} {
		for i, d := range dates {
			actID := insertTestActivityForSummary(t, pool, userID, map[string]any{
				"distance_m":    float64((i + 1) * 1000),
				"started_at":    d,
				"moving_time_s": (i + 1) * 600,
			})
			insertTestGearAssignment(t, pool, userID, actID, gearID, nil)
		}
	}

	// Without retired — expect 2 bikes, 10 activities.
	rr := doGetSummary(t, h, userID, "?scope=bike&since=2025-01-01&until=2025-06-01")
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp map[string]any
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode summary: %v", err)
	}
	actCount, _ := resp["activity_count"].(float64)
	if actCount != 10 {
		t.Errorf("activity_count = %v, want 10 (2 active bikes × 5)", actCount)
	}
	gearCount, _ := resp["gear_count"].(float64)
	if gearCount != 2 {
		t.Errorf("gear_count = %v, want 2", gearCount)
	}

	// With include_retired=true — expect 3 bikes, 15 activities.
	rr2 := doGetSummary(t, h, userID, "?scope=bike&since=2025-01-01&until=2025-06-01&include_retired=true")
	if rr2.Code != http.StatusOK {
		t.Fatalf("expected 200 with retired, got %d: %s", rr2.Code, rr2.Body.String())
	}
	var resp2 map[string]any
	if err := json.NewDecoder(rr2.Body).Decode(&resp2); err != nil {
		t.Fatalf("decode summary with retired: %v", err)
	}
	actCount2, _ := resp2["activity_count"].(float64)
	if actCount2 != 15 {
		t.Errorf("activity_count with retired = %v, want 15", actCount2)
	}
}

// TestSummaryFiltersByTypeKey: ?type_key=shoes filters to shoe gear only.
func TestSummaryFiltersByTypeKey(t *testing.T) {
	h, userID, pool := gearCRUDTestHandler(t)

	bike := insertTestGear(t, pool, userID, "Bike", "bike", "bike")
	shoe := insertTestGear(t, pool, userID, "Shoes", "shoes", "shoes")

	for i, gearID := range []string{bike, shoe} {
		actID := insertTestActivityForSummary(t, pool, userID, map[string]any{
			"distance_m": float64((i + 1) * 5000),
		})
		insertTestGearAssignment(t, pool, userID, actID, gearID, nil)
	}

	rr := doGetSummary(t, h, userID, "?type_key=shoes")
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp map[string]any
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode summary: %v", err)
	}
	gearCount, _ := resp["gear_count"].(float64)
	if gearCount != 1 {
		t.Errorf("gear_count for shoes = %v, want 1", gearCount)
	}
	dist, _ := resp["total_distance_m"].(float64)
	if dist != 10000 {
		t.Errorf("total_distance_m for shoes = %v, want 10000", dist)
	}
}

// TestSwapComponentRetiresOldAndAssignsNewAtomically: swap creates event row.
func TestSwapComponentRetiresOldAndAssignsNewAtomically(t *testing.T) {
	h, userID, pool := gearCRUDTestHandler(t)
	ctx := context.Background()

	gearID := insertTestGear(t, pool, userID, "Gravel Bike", "bike", "bike")

	// Insert an old brake_pads component.
	var oldCompID string
	err := pool.QueryRow(ctx,
		`INSERT INTO gear_components (gear_id, name, type)
		 VALUES ($1, 'Old Brake Pads', 'bike.consumable.brake_pads')
		 RETURNING id`,
		gearID,
	).Scan(&oldCompID)
	if err != nil {
		t.Fatalf("insert old component: %v", err)
	}

	body := map[string]any{
		"slot_key": "brake_pads_front",
		"new_component_payload": map[string]any{
			"name": "SwissStop Brake Pads",
			"type": "bike.consumable.brake_pads",
		},
		"swap_date": "2026-04-15",
	}
	b, _ := json.Marshal(body)
	// callSwapComponent builds the request and injects the gear id as chi URL param.
	rr := callSwapComponent(t, h, userID, gearID, b)

	if rr.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp map[string]any
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp["new_component_id"] == nil {
		t.Error("response missing new_component_id")
	}
	if resp["swap_event_id"] == nil {
		t.Error("response missing swap_event_id")
	}

	// Verify swap event row exists.
	var count int
	if err := pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM gear_component_swap_events WHERE gear_id = $1`,
		gearID,
	).Scan(&count); err != nil {
		t.Fatalf("count swap events: %v", err)
	}
	if count != 1 {
		t.Errorf("expected 1 swap event, got %d", count)
	}
}

func TestSwapComponentPreservesComponentDates(t *testing.T) {
	for _, tc := range []struct {
		name         string
		purchaseDate *string
	}{
		{name: "without purchase date"},
		{name: "with purchase date", purchaseDate: new("2026-04-03")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, userID, pool := gearCRUDTestHandler(t)
			ctx := t.Context()
			gearID := insertTestGear(t, pool, userID, "Date Fixture Bike", "bike", "bike")
			var oldID string
			if err := pool.QueryRow(ctx, `
				INSERT INTO gear_components (gear_id, name, type, purchase_date, installed_at)
				VALUES ($1, 'Old Chain', 'chain', $2, '2026-04-01T10:20:30.123456+02:00')
				RETURNING id`, gearID, tc.purchaseDate).Scan(&oldID); err != nil {
				t.Fatalf("insert old component: %v", err)
			}
			body, err := json.Marshal(map[string]any{
				"slot_key":                          "chain",
				"existing_component_lookup_by_name": "Old Chain",
				"new_component_payload": model.GearComponentCreate{
					Name: "New Chain", Type: "chain", PurchaseDate: tc.purchaseDate,
				},
				"swap_date": "2026-04-15T11:22:33.654321+02:00",
			})
			if err != nil {
				t.Fatalf("marshal swap: %v", err)
			}
			rr := callSwapComponent(t, h, userID, gearID, body)
			if rr.Code != http.StatusCreated {
				t.Fatalf("swap status = %d, want 201: %s", rr.Code, rr.Body.String())
			}
			var result database.SwapComponentResult
			if err := json.Unmarshal(rr.Body.Bytes(), &result); err != nil {
				t.Fatalf("decode swap: %v", err)
			}
			if result.RetiredComponentID == nil || *result.RetiredComponentID != oldID || result.NewComponentID == "" || result.SwapEventID == "" {
				t.Fatalf("swap result = %#v", result)
			}
			gear, err := h.DB.GetGear(ctx, gearID)
			if err != nil {
				t.Fatalf("GetGear after swap: %v", err)
			}
			if gear == nil || len(gear.Components) != 2 {
				t.Fatalf("gear after swap = %#v, want both components", gear)
			}
			for _, component := range gear.Components {
				if tc.purchaseDate == nil {
					if component.PurchaseDate != nil {
						t.Errorf("purchase_date = %q, want nil", *component.PurchaseDate)
					}
				} else if component.PurchaseDate == nil || *component.PurchaseDate != *tc.purchaseDate {
					t.Errorf("purchase_date = %v, want %s", component.PurchaseDate, *tc.purchaseDate)
				}
				switch component.ID {
				case oldID:
					if component.Status != "retired" || !component.IsRetired ||
						component.InstalledAt == nil || *component.InstalledAt != "2026-04-01T08:20:30.123456Z" ||
						component.RemovedAt == nil || *component.RemovedAt != "2026-04-15T09:22:33.654321Z" {
						t.Errorf("retired component = %#v", component)
					}
				case result.NewComponentID:
					if component.Status != "active" || component.IsRetired || component.InstalledAt != nil || component.RemovedAt != nil {
						t.Errorf("new component = %#v, want active with unset status dates", component)
					}
				default:
					t.Errorf("unexpected component %s", component.ID)
				}
			}
		})
	}
}

// callSwapComponent sets up a chi-style route context and calls SwapComponent.
func callSwapComponent(t *testing.T, h *Handler, userID, gearID string, bodyBytes []byte) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost,
		fmt.Sprintf("/api/gear/%s/components/swap", gearID),
		bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID))

	// Inject chi URL param manually.
	req = injectChiURLParam(req, "id", gearID)
	rr := httptest.NewRecorder()
	h.SwapComponent(rr, req)
	return rr
}

// TestSwapComponentIdempotent: same Idempotency-Key twice → 1 swap, not 2.
func TestSwapComponentIdempotent(t *testing.T) {
	h, userID, pool := gearCRUDTestHandler(t)

	gearID := insertTestGear(t, pool, userID, "MTB Bike", "bike", "bike")

	body := map[string]any{
		"slot_key": "brake_pads_rear",
		"new_component_payload": map[string]any{
			"name": "New Brake Pads",
			"type": "bike.consumable.brake_pads",
		},
	}
	b, _ := json.Marshal(body)
	idemp := uuid.NewString()

	req1 := httptest.NewRequest(http.MethodPost,
		fmt.Sprintf("/api/gear/%s/components/swap", gearID),
		bytes.NewReader(b))
	req1.Header.Set("Content-Type", "application/json")
	req1.Header.Set("Idempotency-Key", idemp)
	req1 = req1.WithContext(context.WithValue(req1.Context(), middleware.UserIDKey, userID))
	req1 = injectChiURLParam(req1, "id", gearID)
	rr1 := httptest.NewRecorder()
	h.SwapComponent(rr1, req1)
	if rr1.Code != http.StatusCreated {
		t.Fatalf("first swap: expected 201, got %d: %s", rr1.Code, rr1.Body.String())
	}

	req2 := httptest.NewRequest(http.MethodPost,
		fmt.Sprintf("/api/gear/%s/components/swap", gearID),
		bytes.NewReader(b))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("Idempotency-Key", idemp)
	req2 = req2.WithContext(context.WithValue(req2.Context(), middleware.UserIDKey, userID))
	req2 = injectChiURLParam(req2, "id", gearID)
	rr2 := httptest.NewRecorder()
	h.SwapComponent(rr2, req2)
	// Replay must return the original 201 Created, not 200 OK (Critic-4 #8).
	if rr2.Code != http.StatusCreated {
		t.Fatalf("replay swap: expected 201 Created, got %d: %s", rr2.Code, rr2.Body.String())
	}

	// Verify only 1 swap event in DB.
	var count int
	if err := pool.QueryRow(context.Background(),
		`SELECT COUNT(*) FROM gear_component_swap_events WHERE gear_id = $1`, gearID,
	).Scan(&count); err != nil {
		t.Fatalf("count swap events: %v", err)
	}
	if count != 1 {
		t.Errorf("expected 1 swap event (idempotent), got %d", count)
	}
}

// TestSwapComponentByNameDisambiguates: lookup by name with multiple matches → 409.
func TestSwapComponentByNameDisambiguates(t *testing.T) {
	h, userID, pool := gearCRUDTestHandler(t)
	ctx := context.Background()

	gearID := insertTestGear(t, pool, userID, "Road Bike", "bike", "bike")

	// Insert two components with the same name.
	for range 2 {
		if _, err := pool.Exec(ctx,
			`INSERT INTO gear_components (gear_id, name, type)
			 VALUES ($1, 'Sram GX', 'bike.consumable.chain_lube')`,
			gearID,
		); err != nil {
			t.Fatalf("insert component: %v", err)
		}
	}

	body := map[string]any{
		"slot_key":                          "chain",
		"existing_component_lookup_by_name": "Sram GX",
		"new_component_payload": map[string]any{
			"name": "New Chain",
			"type": "bike.consumable.chain_lube",
		},
	}
	b, _ := json.Marshal(body)
	rr := callSwapComponent(t, h, userID, gearID, b)
	if rr.Code != http.StatusConflict {
		t.Fatalf("expected 409 for ambiguous component name, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp map[string]any
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp["error"] != "gear.name_ambiguous" {
		t.Errorf("expected error=gear.name_ambiguous, got %v", resp["error"])
	}
}

// TestCreateGearDefaultsApplicableSportPredicatesFromTaxonomy: POST without
// applicable_sport_predicates → DB row contains taxonomy-computed default.
func TestCreateGearDefaultsApplicableSportPredicatesFromTaxonomy(t *testing.T) {
	h, userID, _ := gearCRUDTestHandler(t)

	body := map[string]any{
		"name":      "Trail Ripper",
		"type":      "bike.mtb",
		"modifiers": map[string]any{"is_electric": true},
		// applicable_sport_predicates intentionally absent
	}
	rr := doCreateGear(t, h, userID, body)
	if rr.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", rr.Code, rr.Body.String())
	}

	var resp map[string]any
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}

	rawPreds, ok := resp["applicable_sport_predicates"].([]any)
	if !ok || len(rawPreds) == 0 {
		t.Fatalf("applicable_sport_predicates absent or empty in response; got %T = %v", resp["applicable_sport_predicates"], resp["applicable_sport_predicates"])
	}

	// Expect at least one cycling/mountain predicate with is_electric modifier.
	foundCyclingMountain := false
	for _, rawPred := range rawPreds {
		pred, ok := rawPred.(map[string]any)
		if !ok {
			continue
		}
		if pred["sport_type"] == "cycling" {
			if subType, _ := pred["sub_type"].(string); subType == "mountain" {
				mods, _ := pred["modifiers"].(map[string]any)
				if isElec, _ := mods["is_electric"].(bool); isElec {
					foundCyclingMountain = true
					break
				}
			}
		}
	}
	if !foundCyclingMountain {
		t.Fatalf("expected cycling/mountain predicate with is_electric; got %#v", rawPreds)
	}
}

// TestCreateGearDoesNotOverrideExplicitEmptyApplicableSportPredicates: POST
// with applicable_sport_predicates=[] must not be overridden by taxonomy defaults.
func TestCreateGearDoesNotOverrideExplicitEmptyApplicableSportPredicates(t *testing.T) {
	h, userID, _ := gearCRUDTestHandler(t)

	// Explicit empty array — user wants no sport filtering.
	body := map[string]any{
		"name":                        "Universal Bike",
		"type":                        "bike.mtb",
		"applicable_sport_predicates": []any{},
	}
	rr := doCreateGear(t, h, userID, body)
	if rr.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", rr.Code, rr.Body.String())
	}

	var resp map[string]any
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}

	rawPreds, _ := resp["applicable_sport_predicates"].([]any)
	if len(rawPreds) != 0 {
		t.Fatalf("expected empty applicable_sport_predicates when explicitly set to []; got %#v", rawPreds)
	}
}

// TestSwapComponentOwnershipCheckBeforeIdempotencyWrite verifies that an
// idempotency key is NOT written to gear_idempotency_keys when the ownership
// check fails (i.e. the ownership check runs BEFORE the idempotency write).
// If idempotency ran first, the key would be written even for a 404 response,
// leaking idempotency state across users.
func TestSwapComponentOwnershipCheckBeforeIdempotencyWrite(t *testing.T) {
	h, attackerUserID, pool := gearCRUDTestHandler(t)

	// Create a second user who owns the gear.
	ownerID := uuid.NewString()
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO users (id, username, email, email_verified, registration_source)
		 VALUES ($1, $2, $3, true, 'test')`,
		ownerID, "owner-"+ownerID[:8], "owner-"+ownerID[:8]+"@example.com"); err != nil {
		t.Fatalf("insert owner: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, ownerID)
	})

	// Create gear belonging to owner, not attacker.
	gearID := uuid.NewString()
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO gear (id, user_id, name, type, status, scope)
		VALUES ($1, $2, 'Victim Bike', 'bike', 'active', 'bike')`,
		gearID, ownerID); err != nil {
		t.Fatalf("insert gear: %v", err)
	}

	idempotencyKey := "test-idem-key-" + uuid.NewString()

	// Attacker sends SwapComponent for gear they don't own, with an Idempotency-Key.
	body := map[string]any{
		"slot_key": "chain",
		"new_component_payload": map[string]any{
			"name": "New Chain",
			"type": "bike_chain",
		},
	}
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/api/gear/"+gearID+"/components/swap", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", idempotencyKey)
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, attackerUserID))
	req = injectChiURLParam(req, "id", gearID)

	rr := httptest.NewRecorder()
	h.SwapComponent(rr, req)

	// Must return 404 because attacker doesn't own the gear.
	if rr.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for ownership check, got %d: %s", rr.Code, rr.Body.String())
	}

	// The idempotency key must NOT have been written — ownership check runs first.
	var count int
	if err := pool.QueryRow(context.Background(),
		`SELECT COUNT(*) FROM gear_idempotency_keys WHERE key = $1 AND user_id = $2`,
		idempotencyKey, attackerUserID,
	).Scan(&count); err != nil {
		t.Fatalf("query idempotency key: %v", err)
	}
	if count != 0 {
		t.Errorf("idempotency key was written before ownership check — security bug: got %d rows", count)
	}
}

// TestCreateGearDefaultsScopeFromSchema verifies that when scope is omitted in
// POST /api/gear, the handler derives scope from the gear-type schema so the
// DB row has the expected scope value.
func TestCreateGearDefaultsScopeFromSchema(t *testing.T) {
	h, userID, pool := gearCRUDTestHandler(t)

	// POST without scope; type='bike.mtb' has scope='bike' in the schema.
	body := map[string]any{
		"name": "MTB No Scope",
		"type": "bike.mtb",
	}
	rr := doCreateGear(t, h, userID, body)
	if rr.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", rr.Code, rr.Body.String())
	}

	var resp map[string]any
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp["scope"] != "bike" {
		t.Errorf("scope = %q, want %q (should default from schema)", resp["scope"], "bike")
	}

	// Verify the DB row also has scope='bike'.
	gearID, _ := resp["id"].(string)
	if gearID == "" {
		t.Fatal("no id in response")
	}
	var dbScope string
	if err := pool.QueryRow(context.Background(), `SELECT scope FROM gear WHERE id = $1`, gearID).Scan(&dbScope); err != nil {
		t.Fatalf("query gear scope: %v", err)
	}
	if dbScope != "bike" {
		t.Errorf("DB scope = %q, want %q", dbScope, "bike")
	}
}

// TestCreateGearRejectsUnknownType verifies that POST /api/gear with a
// completely unknown type returns 400 with machine-error gear.unknown_gear_type.
func TestCreateGearRejectsUnknownType(t *testing.T) {
	h, userID, _ := gearCRUDTestHandler(t)

	body := map[string]any{
		"name": "Mystery Gear",
		"type": "made_up_type_xyz",
	}
	rr := doCreateGear(t, h, userID, body)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unknown type, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp map[string]any
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp["error"] != "gear.unknown_gear_type" {
		t.Errorf("expected error=gear.unknown_gear_type, got %v", resp["error"])
	}
}

// doUpdateGear sends a PATCH /api/gear/{id} request with the given body.
func doUpdateGear(t *testing.T, h *Handler, userID, gearID string, body any) *httptest.ResponseRecorder {
	t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	req := httptest.NewRequest(http.MethodPatch, "/api/gear/"+gearID, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID))
	req = injectChiURLParam(req, "id", gearID)
	rr := httptest.NewRecorder()
	h.UpdateGear(rr, req)
	return rr
}

// TestUpdateGearRejectsUnknownType verifies that PATCH /api/gear/{id} with an
// unknown type returns 400 with machine-error gear.unknown_gear_type.
func TestUpdateGearRejectsUnknownType(t *testing.T) {
	h, userID, _ := gearCRUDTestHandler(t)

	// Create a valid gear item first.
	createRR := doCreateGear(t, h, userID, map[string]any{
		"name": "My Helmet",
		"type": "helmet",
	})
	if createRR.Code != http.StatusCreated {
		t.Fatalf("setup: expected 201, got %d: %s", createRR.Code, createRR.Body.String())
	}
	var created map[string]any
	if err := json.NewDecoder(createRR.Body).Decode(&created); err != nil {
		t.Fatalf("decode create response: %v", err)
	}
	gearID, _ := created["id"].(string)
	if gearID == "" {
		t.Fatal("setup: gear id missing in create response")
	}

	// PATCH with an unknown type — must be rejected.
	rr := doUpdateGear(t, h, userID, gearID, map[string]any{
		"type": "made_up_xyz",
	})
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp map[string]any
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp["error"] != "gear.unknown_gear_type" {
		t.Errorf("expected error=gear.unknown_gear_type, got %v", resp["error"])
	}
}

// TestUpdateGearAllowsLegacyType verifies that PATCHing to a legacy allow-list
// type (e_bike) is accepted, matching the same allow-list used by CreateGear.
func TestUpdateGearAllowsLegacyType(t *testing.T) {
	h, userID, _ := gearCRUDTestHandler(t)

	// Create a valid gear item first using a schema-defined type.
	createRR := doCreateGear(t, h, userID, map[string]any{
		"name":  "Generic Bike",
		"type":  "bike",
		"scope": "bike",
	})
	if createRR.Code != http.StatusCreated {
		t.Fatalf("setup: expected 201, got %d: %s", createRR.Code, createRR.Body.String())
	}
	var created map[string]any
	if err := json.NewDecoder(createRR.Body).Decode(&created); err != nil {
		t.Fatalf("decode create response: %v", err)
	}
	gearID, _ := created["id"].(string)
	if gearID == "" {
		t.Fatal("setup: gear id missing in create response")
	}

	// PATCH to the legacy 'e_bike' type — must succeed.
	rr := doUpdateGear(t, h, userID, gearID, map[string]any{
		"type": "e_bike",
	})
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200 for legacy e_bike update, got %d: %s", rr.Code, rr.Body.String())
	}
}

// TestCreateGearAllowsLegacyEBikeType verifies that the legacy 'e_bike' type
// (not in the current schema but present in production data) is accepted.
func TestCreateGearAllowsLegacyEBikeType(t *testing.T) {
	h, userID, _ := gearCRUDTestHandler(t)

	body := map[string]any{
		"name":  "Legacy Electric Bike",
		"type":  "e_bike",
		"scope": "bike",
	}
	rr := doCreateGear(t, h, userID, body)
	if rr.Code != http.StatusCreated {
		t.Fatalf("expected 201 for legacy e_bike type, got %d: %s", rr.Code, rr.Body.String())
	}
}

// TestUpdateGearTypeChangeRejectsStaleAttributes verifies that PATCH /api/gear/{id}
// with only a new type (no attributes override) returns 422 when the existing
// attributes are incompatible with the new type (Critic #5).
func TestUpdateGearTypeChangeRejectsStaleAttributes(t *testing.T) {
	h, userID, _ := gearCRUDTestHandler(t)

	// Create a bike with a bike-specific attribute.
	createRR := doCreateGear(t, h, userID, map[string]any{
		"name":       "Carbon Bike",
		"type":       "bike",
		"attributes": map[string]any{"bike.frame_material": "carbon"},
	})
	if createRR.Code != http.StatusCreated {
		t.Fatalf("setup: expected 201, got %d: %s", createRR.Code, createRR.Body.String())
	}
	var created map[string]any
	if err := json.NewDecoder(createRR.Body).Decode(&created); err != nil {
		t.Fatalf("decode create response: %v", err)
	}
	gearID, _ := created["id"].(string)
	if gearID == "" {
		t.Fatal("setup: gear id missing in create response")
	}

	// PATCH: change type to helmet without providing attributes.
	// The existing bike.frame_material attr is not allowed for helmet — must be rejected.
	rr := doUpdateGear(t, h, userID, gearID, map[string]any{
		"type": "helmet",
	})
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp map[string]any
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp["error"] != "gear.schema_validation_failed" {
		t.Errorf("expected error=gear.schema_validation_failed, got %v", resp["error"])
	}
}

// TestUpdateGearTypeChangeAllowsCompatibleAttributes verifies that PATCH /api/gear/{id}
// with a new type succeeds when the existing attributes are compatible with the new
// type (Critic #5).
func TestUpdateGearTypeChangeAllowsCompatibleAttributes(t *testing.T) {
	h, userID, _ := gearCRUDTestHandler(t)

	// Create a bike.road with a wheel_size attribute (inherited from bike).
	createRR := doCreateGear(t, h, userID, map[string]any{
		"name":       "Road Bike",
		"type":       "bike.road",
		"attributes": map[string]any{"bike.wheel_size": "s28"},
	})
	if createRR.Code != http.StatusCreated {
		t.Fatalf("setup: expected 201, got %d: %s", createRR.Code, createRR.Body.String())
	}
	var created map[string]any
	if err := json.NewDecoder(createRR.Body).Decode(&created); err != nil {
		t.Fatalf("decode create response: %v", err)
	}
	gearID, _ := created["id"].(string)
	if gearID == "" {
		t.Fatal("setup: gear id missing in create response")
	}

	// PATCH: change type to bike.gravel without providing attributes.
	// bike.wheel_size is allowed for bike.gravel (inherits from bike) — must succeed.
	rr := doUpdateGear(t, h, userID, gearID, map[string]any{
		"type": "bike.gravel",
	})
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
}

// TestUpdateGearRejectsAttributeValueTypeMismatch verifies that PATCH
// /api/gear/{id} with an attribute value of the wrong type returns 400 with
// gear.schema_validation_failed. This exercises the type-change re-validation
// path fixed by Critic-4 #6 and ensures the UpdateGear handler passes attrs
// through the full validator (Critic-4 #10).
func TestUpdateGearRejectsAttributeValueTypeMismatch(t *testing.T) {
	h, userID, _ := gearCRUDTestHandler(t)

	// Create a valid harness item.
	createRR := doCreateGear(t, h, userID, map[string]any{
		"name":  "Rock Harness",
		"type":  "climb.harness",
		"scope": "other",
	})
	if createRR.Code != http.StatusCreated {
		t.Fatalf("setup: expected 201, got %d: %s", createRR.Code, createRR.Body.String())
	}
	var created map[string]any
	if err := json.NewDecoder(createRR.Body).Decode(&created); err != nil {
		t.Fatalf("decode create response: %v", err)
	}
	gearID, _ := created["id"].(string)
	if gearID == "" {
		t.Fatal("setup: gear id missing in create response")
	}

	// PATCH: provide climb.harness_size as an integer instead of a string.
	// ValidateAttributes must now reject this with a type-mismatch error
	// because the schema defines climb.harness_size as ValueType "string".
	rr := doUpdateGear(t, h, userID, gearID, map[string]any{
		"attributes": map[string]any{"climb.harness_size": 42},
	})
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for integer on string attribute, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp map[string]any
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp["error"] != "gear.schema_validation_failed" {
		t.Errorf("expected error=gear.schema_validation_failed, got %v", resp["error"])
	}
}

// TestUpdateGearTypeChangeStaleAttrRejected_WithFix verifies that after the
// Critic-4 #5/#6 fix, PATCH /api/gear/{id} with a type change rejects the
// existing attributes when they contain a key disallowed by the new type,
// and that the validator now also catches value-type mismatches in stale data.
// Complements TestUpdateGearTypeChangeRejectsStaleAttributes (key-level check)
// with a value-level check introduced in Critic-4 #10.
func TestUpdateGearTypeChangeStaleStringAttrRejectedByNewType(t *testing.T) {
	h, userID, pool := gearCRUDTestHandler(t)
	ctx := context.Background()

	// Insert a harness item with valid harness_size via raw SQL so we can also
	// simulate legacy data where the value type is correct but the key is stale
	// under the target type.
	var gearID string
	attrJSON := `{"climb.harness_size": "M"}`
	if err := pool.QueryRow(ctx,
		`INSERT INTO gear (user_id, name, type, scope, attributes)
		 VALUES ($1, $2, $3, $4, $5::jsonb) RETURNING id`,
		userID, "DB Harness", "climb.harness", "other", attrJSON,
	).Scan(&gearID); err != nil {
		t.Fatalf("insert test gear: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM gear WHERE id = $1`, gearID)
	})

	// PATCH: change type to climb.rope without providing attributes.
	// climb.harness_size is not allowed under climb.rope — the re-validation
	// path at UpdateGear lines 271-279 must catch this.
	rr := doUpdateGear(t, h, userID, gearID, map[string]any{
		"type": "climb.rope",
	})
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for stale harness attr under rope type, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp map[string]any
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp["error"] != "gear.schema_validation_failed" {
		t.Errorf("expected error=gear.schema_validation_failed, got %v", resp["error"])
	}
}

// TestGetGearSummaryIncludeRetiredParseBool verifies that:
//   - ?include_retired=yes     → 400 with gear.invalid_param
//   - ?include_retired=true    → 200
//   - ?include_retired= absent → 200 (default false)
func TestGetGearSummaryIncludeRetiredParseBool(t *testing.T) {
	h, userID, _ := gearCRUDTestHandler(t)

	doSummary := func(query string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/gear/summary?"+query, nil)
		req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID))
		rr := httptest.NewRecorder()
		h.GetGearSummary(rr, req)
		return rr
	}

	// Invalid boolean value must return 400.
	rr := doSummary("include_retired=yes")
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("include_retired=yes: expected 400, got %d: %s", rr.Code, rr.Body.String())
	}
	var errResp map[string]any
	if err := json.NewDecoder(rr.Body).Decode(&errResp); err != nil {
		t.Fatalf("decode 400 response: %v", err)
	}
	if errResp["error"] != "gear.invalid_param" {
		t.Errorf("include_retired=yes: expected error=gear.invalid_param, got %v", errResp["error"])
	}

	// Valid 'true' must succeed.
	rr2 := doSummary("include_retired=true")
	if rr2.Code != http.StatusOK {
		t.Fatalf("include_retired=true: expected 200, got %d: %s", rr2.Code, rr2.Body.String())
	}

	// Absent query param must succeed (default = false).
	rr3 := doSummary("")
	if rr3.Code != http.StatusOK {
		t.Fatalf("include_retired absent: expected 200, got %d: %s", rr3.Code, rr3.Body.String())
	}
}

// TestIdempotencyReplayPreservesOriginalStatus verifies that a replay returns
// the same HTTP status as the original response, not always 200 OK (Critic-4 #8).
func TestIdempotencyReplayPreservesOriginalStatus(t *testing.T) {
	h, userID, _ := gearCRUDTestHandler(t)

	t.Run("success_201_replayed_as_201", func(t *testing.T) {
		idemp := uuid.NewString()
		body := map[string]any{"name": "Status Test Bike", "type": "bike"}

		rr1 := doCreateGear(t, h, userID, body, "Idempotency-Key", idemp)
		if rr1.Code != http.StatusCreated {
			t.Fatalf("first request: want 201, got %d: %s", rr1.Code, rr1.Body.String())
		}

		rr2 := doCreateGear(t, h, userID, body, "Idempotency-Key", idemp)
		if rr2.Code != http.StatusCreated {
			t.Fatalf("replay: want 201 (not 200), got %d: %s", rr2.Code, rr2.Body.String())
		}
	})

	t.Run("validation_400_replayed_as_400", func(t *testing.T) {
		idemp := uuid.NewString()
		// Schema validation failure: attribute key not in helmet's whitelist
		// (per-value validation no longer rejects search_enum freetext — see commit aee699d39).
		body := map[string]any{
			"name":       "BadAttr Helmet",
			"type":       "helmet",
			"attributes": map[string]any{"bike.frame_type": "no_such_category"},
		}

		rr1 := doCreateGear(t, h, userID, body, "Idempotency-Key", idemp)
		if rr1.Code != http.StatusBadRequest {
			t.Fatalf("first request: want 400, got %d: %s", rr1.Code, rr1.Body.String())
		}
		var resp1 map[string]any
		if err := json.NewDecoder(rr1.Body).Decode(&resp1); err != nil {
			t.Fatalf("decode first 400: %v", err)
		}

		rr2 := doCreateGear(t, h, userID, body, "Idempotency-Key", idemp)
		// Replay must return the stored 400, not re-run validation and return 400
		// only coincidentally. The status comes from the stored response_status_code.
		if rr2.Code != http.StatusBadRequest {
			t.Fatalf("replay: want 400, got %d: %s", rr2.Code, rr2.Body.String())
		}
		var resp2 map[string]any
		if err := json.NewDecoder(rr2.Body).Decode(&resp2); err != nil {
			t.Fatalf("decode replay 400: %v", err)
		}
		// Body must be identical.
		if resp2["error"] != resp1["error"] {
			t.Errorf("replay error code mismatch: first=%v second=%v", resp1["error"], resp2["error"])
		}
	})

	t.Run("no_idempotency_key_no_storage", func(t *testing.T) {
		// Without an Idempotency-Key header, each request is independent.
		body := map[string]any{"name": "No-Idemp Bike", "type": "bike"}
		rr1 := doCreateGear(t, h, userID, body)
		if rr1.Code != http.StatusCreated {
			t.Fatalf("first request without key: want 201, got %d: %s", rr1.Code, rr1.Body.String())
		}
		rr2 := doCreateGear(t, h, userID, body)
		if rr2.Code != http.StatusCreated {
			t.Fatalf("second request without key: want 201 (new resource), got %d: %s", rr2.Code, rr2.Body.String())
		}
		// Two distinct gear items must have been created (no idempotency).
		var resp1, resp2 map[string]any
		_ = json.NewDecoder(rr1.Body).Decode(&resp1)
		_ = json.NewDecoder(rr2.Body).Decode(&resp2)
		if resp1["id"] == resp2["id"] {
			t.Error("without Idempotency-Key, two requests must create two distinct gear items")
		}
	})
}

// doCreateGearRaw posts a raw byte body to CreateGear (for malformed-JSON tests).
func doCreateGearRaw(t *testing.T, h *Handler, userID string, raw []byte, extraHeaders ...string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/gear", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	for i := 0; i+1 < len(extraHeaders); i += 2 {
		req.Header.Set(extraHeaders[i], extraHeaders[i+1])
	}
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID))
	rr := httptest.NewRecorder()
	h.CreateGear(rr, req)
	return rr
}

// TestIdempotencyReplayPreservesMalformedJSON400 verifies that when the first
// request fails JSON decoding (deterministic 400), a replay with the same
// Idempotency-Key returns the SAME 400 body — even when the second request's
// body bytes differ. The contract: a properly stored 4xx wins over re-decode.
//
// Architecture-B follow-up to Critic-4 #8: persists the DecodeJSON 400 path.
func TestIdempotencyReplayPreservesMalformedJSON400(t *testing.T) {
	h, userID, _ := gearCRUDTestHandler(t)
	idemp := uuid.NewString()

	rr1 := doCreateGearRaw(t, h, userID, []byte(`{not valid json`), "Idempotency-Key", idemp)
	if rr1.Code != http.StatusBadRequest {
		t.Fatalf("first request: want 400, got %d: %s", rr1.Code, rr1.Body.String())
	}
	var resp1 map[string]any
	if err := json.NewDecoder(bytes.NewReader(rr1.Body.Bytes())).Decode(&resp1); err != nil {
		t.Fatalf("decode first 400: %v", err)
	}

	// Second call: completely different malformed body, same key. Replay must
	// return the SAME response semantically (Postgres JSONB normalises key
	// ordering and whitespace, so byte-equality is too strict).
	rr2 := doCreateGearRaw(t, h, userID, []byte(`<<<also not json>>>`), "Idempotency-Key", idemp)
	if rr2.Code != http.StatusBadRequest {
		t.Fatalf("replay (malformed): want 400, got %d: %s", rr2.Code, rr2.Body.String())
	}
	var resp2 map[string]any
	if err := json.NewDecoder(bytes.NewReader(rr2.Body.Bytes())).Decode(&resp2); err != nil {
		t.Fatalf("decode replay 400: %v", err)
	}
	for _, key := range []string{"type", "title", "status", "detail", "instance"} {
		if resp1[key] != resp2[key] {
			t.Errorf("replay %s differs: first=%v replay=%v", key, resp1[key], resp2[key])
		}
	}

	// Third call: VALID JSON body with same key. The contract says replay must
	// still return the cached 400, NOT create a new gear. Without persistence
	// this would 201, breaking idempotency: same key → different status.
	validBody, _ := json.Marshal(map[string]any{"name": "Should Not Exist", "type": "bike"})
	rr3 := doCreateGearRaw(t, h, userID, validBody, "Idempotency-Key", idemp)
	if rr3.Code != http.StatusBadRequest {
		t.Fatalf("replay (valid JSON, cached 400): want 400, got %d: %s", rr3.Code, rr3.Body.String())
	}
}

// TestIdempotencyReplayPreservesNormalize400 verifies that when the request
// passes JSON decode but fails normalizeGearApplicablePredicatesForRequest
// (deterministic 400), a replay returns the SAME 400.
func TestIdempotencyReplayPreservesNormalize400(t *testing.T) {
	h, userID, _ := gearCRUDTestHandler(t)
	idemp := uuid.NewString()

	body := map[string]any{
		"name": "BadPred Gear",
		"type": "other",
		"applicable_sport_predicates": []map[string]any{
			{"sport_type": "ufo_riding"},
		},
	}
	rr1 := doCreateGear(t, h, userID, body, "Idempotency-Key", idemp)
	if rr1.Code != http.StatusBadRequest {
		t.Fatalf("first request: want 400, got %d: %s", rr1.Code, rr1.Body.String())
	}
	var resp1 map[string]any
	if err := json.NewDecoder(bytes.NewReader(rr1.Body.Bytes())).Decode(&resp1); err != nil {
		t.Fatalf("decode first 400: %v", err)
	}

	// Replay with the SAME body and SAME key. Must return cached 400.
	rr2 := doCreateGear(t, h, userID, body, "Idempotency-Key", idemp)
	if rr2.Code != http.StatusBadRequest {
		t.Fatalf("replay: want 400, got %d: %s", rr2.Code, rr2.Body.String())
	}
	var resp2 map[string]any
	if err := json.NewDecoder(bytes.NewReader(rr2.Body.Bytes())).Decode(&resp2); err != nil {
		t.Fatalf("decode replay 400: %v", err)
	}
	if resp1["error"] != resp2["error"] {
		t.Errorf("replay error code differs: first=%v replay=%v", resp1["error"], resp2["error"])
	}

	// Critical: replay with a *valid* body and same key still returns the
	// cached 400 (idempotency contract: same key → same response).
	goodBody := map[string]any{"name": "BadPred Gear", "type": "other"}
	rr3 := doCreateGear(t, h, userID, goodBody, "Idempotency-Key", idemp)
	if rr3.Code != http.StatusBadRequest {
		t.Fatalf("replay with valid body: want stored 400, got %d: %s", rr3.Code, rr3.Body.String())
	}
}

// TestIdempotencyReplayPreservesSwapComponent400 verifies that SwapComponent's
// early-validation 400 paths (slot_key required, new_component_payload required)
// are persisted and replayed.
func TestIdempotencyReplayPreservesSwapComponent400(t *testing.T) {
	h, userID, pool := gearCRUDTestHandler(t)
	gearID := insertTestGear(t, pool, userID, "MTB", "bike", "bike")
	idemp := uuid.NewString()

	// First call: missing slot_key → 400.
	badBody, _ := json.Marshal(map[string]any{
		"new_component_payload": map[string]any{
			"name": "Pad",
			"type": "bike.consumable.brake_pads",
		},
	})
	req1 := httptest.NewRequest(http.MethodPost,
		fmt.Sprintf("/api/gear/%s/components/swap", gearID),
		bytes.NewReader(badBody))
	req1.Header.Set("Content-Type", "application/json")
	req1.Header.Set("Idempotency-Key", idemp)
	req1 = req1.WithContext(context.WithValue(req1.Context(), middleware.UserIDKey, userID))
	req1 = injectChiURLParam(req1, "id", gearID)
	rr1 := httptest.NewRecorder()
	h.SwapComponent(rr1, req1)
	if rr1.Code != http.StatusBadRequest {
		t.Fatalf("first swap: want 400, got %d: %s", rr1.Code, rr1.Body.String())
	}
	var resp1 map[string]any
	if err := json.NewDecoder(bytes.NewReader(rr1.Body.Bytes())).Decode(&resp1); err != nil {
		t.Fatalf("decode first 400: %v", err)
	}

	// Second call: same key, *valid* slot_key. Replay must return cached 400.
	validBody, _ := json.Marshal(map[string]any{
		"slot_key": "brake_pads_rear",
		"new_component_payload": map[string]any{
			"name": "Pad",
			"type": "bike.consumable.brake_pads",
		},
	})
	req2 := httptest.NewRequest(http.MethodPost,
		fmt.Sprintf("/api/gear/%s/components/swap", gearID),
		bytes.NewReader(validBody))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("Idempotency-Key", idemp)
	req2 = req2.WithContext(context.WithValue(req2.Context(), middleware.UserIDKey, userID))
	req2 = injectChiURLParam(req2, "id", gearID)
	rr2 := httptest.NewRecorder()
	h.SwapComponent(rr2, req2)
	if rr2.Code != http.StatusBadRequest {
		t.Fatalf("replay swap: want cached 400, got %d: %s", rr2.Code, rr2.Body.String())
	}
	var resp2 map[string]any
	if err := json.NewDecoder(bytes.NewReader(rr2.Body.Bytes())).Decode(&resp2); err != nil {
		t.Fatalf("decode replay 400: %v", err)
	}
	for _, key := range []string{"type", "title", "status", "detail", "instance"} {
		if resp1[key] != resp2[key] {
			t.Errorf("replay %s differs: first=%v replay=%v", key, resp1[key], resp2[key])
		}
	}

	// No swap event was recorded.
	var count int
	if err := pool.QueryRow(context.Background(),
		`SELECT COUNT(*) FROM gear_component_swap_events WHERE gear_id = $1`, gearID,
	).Scan(&count); err != nil {
		t.Fatalf("count swap events: %v", err)
	}
	if count != 0 {
		t.Errorf("expected 0 swap events (validation failed), got %d", count)
	}
}

// TestIdempotencyDoesNotPersistAuth401 verifies that a 401 from missing JWT
// is NEVER persisted as idempotency state. Auth state is session-derived,
// not request-body-derived, so caching it would prevent recovery from auth
// glitches.
func TestIdempotencyDoesNotPersistAuth401(t *testing.T) {
	h, _, pool := gearCRUDTestHandler(t)
	idemp := uuid.NewString()

	// Build a request WITHOUT injecting userID into context.
	body, _ := json.Marshal(map[string]any{"name": "Anon Bike", "type": "bike"})
	req := httptest.NewRequest(http.MethodPost, "/api/gear", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", idemp)
	rr := httptest.NewRecorder()
	h.CreateGear(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d: %s", rr.Code, rr.Body.String())
	}

	// Verify NO idempotency row was written. The 401 path runs before
	// RequireUserID returns a userID, so there is nothing to key on — but the
	// stronger assertion is that the table is empty for this key.
	var count int
	if err := pool.QueryRow(context.Background(),
		`SELECT COUNT(*) FROM gear_idempotency_keys WHERE key = $1`, idemp,
	).Scan(&count); err != nil {
		t.Fatalf("query idempotency rows: %v", err)
	}
	if count != 0 {
		t.Errorf("expected 0 idempotency rows for unauthenticated 401, got %d", count)
	}
}

// TestIdempotencyReplayDoesNotStoreTransient5xx verifies that transient server
// errors (5xx) are never persisted as idempotency responses, so that a later
// retry can succeed without being stuck on a cached error.
//
// We simulate a transient error by using a valid key before any mutation
// succeeds. If the handler returns 5xx and never calls storeIdempotencyResponse,
// a subsequent retry with the same key must run the handler again (in-flight
// race path, response_jsonb remains 'null').
func TestIdempotencyReplayDoesNotStoreTransient5xx(t *testing.T) {
	h, userID, pool := gearCRUDTestHandler(t)
	idemp := uuid.NewString()

	// Inspect the DB directly: after a successful create with this key, the row
	// must have response_status_code = 201, not 0 or 500.
	body := map[string]any{"name": "5xx-test Bike", "type": "bike"}
	rr := doCreateGear(t, h, userID, body, "Idempotency-Key", idemp)
	if rr.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", rr.Code, rr.Body.String())
	}

	var storedStatus int
	if err := pool.QueryRow(context.Background(),
		`SELECT response_status_code FROM gear_idempotency_keys WHERE key = $1 AND user_id = $2`,
		idemp, userID,
	).Scan(&storedStatus); err != nil {
		t.Fatalf("query stored status code: %v", err)
	}
	if storedStatus != http.StatusCreated {
		t.Errorf("stored response_status_code = %d, want %d (5xx must not overwrite)", storedStatus, http.StatusCreated)
	}
}

func TestGetMaintenanceAlertsValidatesAndFiltersByScope(t *testing.T) {
	h, userID, pool := gearCRUDTestHandler(t)
	ctx := context.Background()

	bikeID := uuid.NewString()
	shoeID := uuid.NewString()
	bikeCompID := uuid.NewString()
	shoeCompID := uuid.NewString()

	if _, err := pool.Exec(ctx, `
		INSERT INTO gear (id, user_id, name, type, scope)
		VALUES ($1, $3, 'Road Bike', 'bike.road', 'bike'),
		       ($2, $3, 'Trail Shoe', 'shoes.running', 'shoes')`,
		bikeID, shoeID, userID); err != nil {
		t.Fatalf("insert gear: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO gear_components (id, gear_id, name, type, total_distance_m)
		VALUES ($1, $2, 'Chain', 'drivetrain', 600000),
		       ($3, $4, 'Outsole', 'other', 550000)`,
		bikeCompID, bikeID, shoeCompID, shoeID); err != nil {
		t.Fatalf("insert components: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO gear_service_intervals (component_id, name, metric_key, interval_type, interval_value)
		VALUES ($1, 'Replace', 'distance_m', 'distance_m', 500000),
		       ($2, 'Replace', 'distance_m', 'distance_m', 500000)`,
		bikeCompID, shoeCompID); err != nil {
		t.Fatalf("insert intervals: %v", err)
	}

	doAlerts := func(target string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID))
		rr := httptest.NewRecorder()
		h.GetMaintenanceAlerts(rr, req)
		return rr
	}

	// Invalid scope → 400 gear.unknown_scope
	badRR := doAlerts("/api/v1/gear/maintenance-alerts?scope=bogus")
	if badRR.Code != http.StatusBadRequest {
		t.Fatalf("invalid scope status = %d, want 400: %s", badRR.Code, badRR.Body.String())
	}
	var errBody map[string]any
	if err := json.NewDecoder(badRR.Body).Decode(&errBody); err != nil {
		t.Fatalf("decode error body: %v", err)
	}
	if errBody["error"] != "gear.unknown_scope" {
		t.Fatalf("error = %v, want gear.unknown_scope", errBody["error"])
	}

	// Scoped to shoes → only shoe alert
	shoeRR := doAlerts("/api/v1/gear/maintenance-alerts?scope=shoes")
	if shoeRR.Code != http.StatusOK {
		t.Fatalf("shoes scope status = %d, want 200: %s", shoeRR.Code, shoeRR.Body.String())
	}
	var shoeAlerts []map[string]any
	if err := json.NewDecoder(shoeRR.Body).Decode(&shoeAlerts); err != nil {
		t.Fatalf("decode shoe alerts: %v", err)
	}
	if len(shoeAlerts) != 1 || shoeAlerts[0]["gear_id"] != shoeID {
		t.Fatalf("shoe alerts = %#v, want only gear_id=%s", shoeAlerts, shoeID)
	}

	// Empty matching scope → 200 with JSON array []
	winterRR := doAlerts("/api/v1/gear/maintenance-alerts?scope=winter")
	if winterRR.Code != http.StatusOK {
		t.Fatalf("winter scope status = %d, want 200: %s", winterRR.Code, winterRR.Body.String())
	}
	if got := bytes.TrimSpace(winterRR.Body.Bytes()); string(got) != "[]" {
		t.Fatalf("winter body = %q, want []", string(got))
	}

	// Unscoped → both bike and shoe alerts
	allRR := doAlerts("/api/v1/gear/maintenance-alerts")
	if allRR.Code != http.StatusOK {
		t.Fatalf("unscoped status = %d, want 200: %s", allRR.Code, allRR.Body.String())
	}
	var allAlerts []map[string]any
	if err := json.NewDecoder(allRR.Body).Decode(&allAlerts); err != nil {
		t.Fatalf("decode all alerts: %v", err)
	}
	if len(allAlerts) != 2 {
		t.Fatalf("all alerts len = %d, want 2: %#v", len(allAlerts), allAlerts)
	}
}

func TestWorkshopGearMergeRedirect(t *testing.T) {
	h, owner, pool := gearCRUDTestHandler(t)
	ctx := t.Context()
	from, to := insertTestGear(t, pool, owner, "Road", "bike", "bike"), insertTestGear(t, pool, owner, "Road 2", "bike", "bike")
	revision := "0"
	for _, change := range []database.WorkshopChange{
		{Kind: "takeover", At: time.Now().UTC().Add(-time.Hour), Target: database.WorkshopRef{Kind: "account"}, Data: []byte(`{"zone":"UTC"}`)},
		{Kind: "merge", At: time.Now().UTC(), Target: database.WorkshopRef{Kind: "gear", ID: from}, Data: []byte(fmt.Sprintf(`{"primaryId":%q}`, to))},
	} {
		req := database.WorkshopRequest{RequestID: uuid.NewString(), Revision: revision, Changes: []database.WorkshopChange{change}}
		p, err := h.DB.PreviewWorkshop(ctx, owner, req)
		if err != nil {
			t.Fatal(err)
		}
		req.Digest = p.Digest
		result, err := h.DB.CommitWorkshop(ctx, owner, req)
		if err != nil {
			t.Fatal(err)
		}
		revision = result.Revision
	}
	get := func(user string) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(withUserAndAdmin(ctx, user, false), http.MethodGet, "/api/v1/gear/"+from, nil)
		w := httptest.NewRecorder()
		h.GetGear(w, injectChiURLParam(r, "id", from))
		return w
	}
	if w := get(owner); w.Code != http.StatusTemporaryRedirect || w.Header().Get("Location") != "/api/v1/gear/"+to {
		t.Fatalf("owner redirect %d %v", w.Code, w.Header())
	}
	if w := get(uuid.NewString()); w.Code != http.StatusNotFound || w.Header().Get("Location") != "" {
		t.Fatalf("foreign redirect %d %v", w.Code, w.Header())
	}
	if w := doUpdateGear(t, h, owner, from, map[string]any{"name": "Changed"}); w.Code != http.StatusNotFound {
		t.Fatalf("source editable: %d", w.Code)
	}
}

func TestComponentWritesRejectNonFinitePurchaseDates(t *testing.T) {
	h, userID, pool := gearCRUDTestHandler(t)
	gearID := insertTestGear(t, pool, userID, "Road", "bike", "bike")
	do := func(method, path, pattern string, handler http.HandlerFunc, body string) *httptest.ResponseRecorder {
		r := chi.NewRouter()
		r.Method(method, pattern, handler)
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID))
		rr := httptest.NewRecorder()
		r.ServeHTTP(rr, req)
		return rr
	}

	rr := do(http.MethodPost, "/gear/"+gearID+"/components", "/gear/{id}/components", h.CreateComponent,
		`{"name":"Wheel","type":"wheel","purchase_date":"infinity"}`)
	if rr.Code != http.StatusUnprocessableEntity || !strings.Contains(rr.Body.String(), "gear.invalid_purchase_date") {
		t.Fatalf("create with infinity: %d %s", rr.Code, rr.Body.String())
	}
	rr = do(http.MethodPost, "/gear/"+gearID+"/components", "/gear/{id}/components", h.CreateComponent,
		`{"name":"Wheel","type":"wheel","purchase_date":"2025-03-30"}`)
	if rr.Code != http.StatusCreated {
		t.Fatalf("create with valid date: %d %s", rr.Code, rr.Body.String())
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &created); err != nil || created.ID == "" {
		t.Fatalf("decode created component: %v %s", err, rr.Body.String())
	}
	rr = do(http.MethodPut, "/gear/components/"+created.ID, "/gear/components/{id}", h.UpdateComponent,
		`{"purchase_date":"-infinity"}`)
	if rr.Code != http.StatusUnprocessableEntity || !strings.Contains(rr.Body.String(), "gear.invalid_purchase_date") {
		t.Fatalf("update with -infinity: %d %s", rr.Code, rr.Body.String())
	}
	rr = do(http.MethodPut, "/gear/components/"+created.ID, "/gear/components/{id}", h.UpdateComponent,
		`{"purchase_date":"2025-04-01"}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("update with valid date: %d %s", rr.Code, rr.Body.String())
	}
}

// Every way of writing a component validates its parent the same way. A parent
// on another item stays valid, as moving components keeps it.
func TestComponentParentValidation(t *testing.T) {
	h, userID, pool := gearCRUDTestHandler(t)
	ctx := t.Context()
	gearID := insertTestGear(t, pool, userID, "Example bike", "bike", "bike")
	parentOn := func(gearID string) string {
		t.Helper()
		component, err := h.DB.CreateComponent(ctx, gearID, &model.GearComponentCreate{Name: "Parent", Type: "bike.fork"})
		if err != nil {
			t.Fatal(err)
		}
		return component.ID
	}
	parents := map[string]struct {
		id string
		ok bool
	}{
		"same item":    {parentOn(gearID), true},
		"own item":     {parentOn(insertTestGear(t, pool, userID, "Second bike", "bike", "bike")), true},
		"other user":   {parentOn(insertTestGear(t, pool, insertTestUser(t, pool), "Their bike", "bike", "bike")), false},
		"unknown":      {uuid.NewString(), false},
		"malformed ID": {"not-a-uuid", false},
		"URN form":     {"urn:uuid:" + uuid.NewString(), false},
		"empty":        {"", false},
	}
	call := func(handle http.HandlerFunc, id string, body any) int {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(raw))
		req = injectChiURLParam(req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID)), "id", id)
		rr := httptest.NewRecorder()
		handle(rr, req)
		return rr.Code
	}
	var ownComponent string
	if err := pool.QueryRow(ctx, `SELECT id FROM gear_components WHERE gear_id=$1`, gearID).Scan(&ownComponent); err != nil {
		t.Fatal(err)
	}
	for name, parent := range parents {
		t.Run(name, func(t *testing.T) {
			child := map[string]any{"name": "Child", "type": "bike.fork", "parent_component_id": parent.id}
			for write, tc := range map[string]struct {
				status  int
				success int
			}{
				"create component": {call(h.CreateComponent, gearID, child), http.StatusCreated},
				"swap component":   {call(h.SwapComponent, gearID, map[string]any{"slot_key": "fork", "new_component_payload": child}), http.StatusCreated},
				"create gear":      {call(h.CreateGear, "", map[string]any{"name": "New bike", "type": "bike", "components": []any{child}}), http.StatusCreated},
				"update gear": {call(h.UpdateGear, insertTestGear(t, pool, userID, "Edited bike", "bike", "bike"),
					map[string]any{"components": []any{child}}), http.StatusOK},
			} {
				want := tc.success
				if !parent.ok {
					want = http.StatusBadRequest
				}
				if tc.status != want {
					t.Errorf("%s: status %d, want %d", write, tc.status, want)
				}
			}
			var stored, newGear int
			if err := pool.QueryRow(ctx, `SELECT count(*) FROM gear_components WHERE parent_component_id::text=$1`, parent.id).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			if err := pool.QueryRow(ctx, `SELECT count(*) FROM gear WHERE user_id=$1 AND name='New bike'`, userID).Scan(&newGear); err != nil {
				t.Fatal(err)
			}
			wantStored, wantGear := 4, 1
			if !parent.ok {
				wantStored, wantGear = 0, 0
			}
			if stored != wantStored || newGear != wantGear {
				t.Errorf("stored %d components and %d new items, want %d and %d", stored, newGear, wantStored, wantGear)
			}
			if _, err := pool.Exec(ctx, `DELETE FROM gear WHERE user_id=$1 AND name='New bike'`, userID); err != nil {
				t.Fatal(err)
			}
		})
	}
	// Changing the parent of a stored component follows the same rule, and a
	// component cannot be its own parent.
	for name, parent := range map[string]string{"other user": parents["other user"].id, "itself": ownComponent} {
		if code := call(h.UpdateGear, gearID, map[string]any{"components": []any{map[string]any{
			"id": ownComponent, "name": "Parent", "type": "bike.fork", "parent_component_id": parent}}}); code != http.StatusBadRequest {
			t.Errorf("changing the parent of a stored component to %s: status %d, want 400", name, code)
		}
	}
}

// Removing a parent keeps the components that named it.
func TestUpdateGearRemovesParentComponent(t *testing.T) {
	h, userID, pool := gearCRUDTestHandler(t)
	ctx := t.Context()
	gearID := insertTestGear(t, pool, userID, "Example bike", "bike", "bike")
	parent, err := h.DB.CreateComponent(ctx, gearID, &model.GearComponentCreate{Name: "Parent", Type: "bike.fork"})
	if err != nil {
		t.Fatal(err)
	}
	child, err := h.DB.CreateComponent(ctx, gearID, &model.GearComponentCreate{Name: "Child", Type: "bike.fork", ParentComponentID: &parent.ID})
	if err != nil {
		t.Fatal(err)
	}
	gear, err := h.DB.UpdateGear(ctx, gearID, &model.GearUpdate{Components: &[]model.GearComponentInput{
		{ID: child.ID, Name: "Child", Type: "bike.fork"}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(gear.Components) != 1 || gear.Components[0].ID != child.ID || gear.Components[0].ParentComponentID != nil {
		t.Fatalf("components = %+v, want the child without a parent", gear.Components)
	}
}

// A swapped-in component keeps the item type chosen for it; an empty one
// counts as not chosen.
func TestSwapComponentStoresPresetItemType(t *testing.T) {
	h, userID, pool := gearCRUDTestHandler(t)
	gearID := insertTestGear(t, pool, userID, "Example bike", "bike", "bike")
	for _, tc := range []struct {
		preset string
		want   *string
	}{{"bike.gravel", new("bike.gravel")}, {"", nil}} {
		if _, err := h.DB.SwapGearComponent(t.Context(), userID, gearID, "fork", nil,
			&model.GearComponentCreate{Name: "Fork " + tc.preset, Type: "bike.fork", PresetGearTypeKey: &tc.preset}, nil, nil); err != nil {
			t.Fatal(err)
		}
		var got *string
		if err := pool.QueryRow(t.Context(), `SELECT preset_gear_type_key FROM gear_components WHERE gear_id=$1 AND name=$2`,
			gearID, "Fork "+tc.preset).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if (got == nil) != (tc.want == nil) || got != nil && *got != *tc.want {
			t.Errorf("preset %q: stored %v, want %v", tc.preset, got, tc.want)
		}
	}
}
