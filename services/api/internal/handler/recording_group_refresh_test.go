package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

func insertGroupRefreshGear(t *testing.T, pool *pgxpool.Pool, userID string) string {
	t.Helper()
	id := uuid.NewString()
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO gear (id, user_id, name, type, scope) VALUES ($1, $2, 'Test Bike', 'bike', 'bike')`,
		id, userID,
	); err != nil {
		t.Fatalf("insert gear: %v", err)
	}
	return id
}

// insertGroupRefreshGPSActivity inserts an activity with a synthetic track and
// heatmap rows, assigns gearID as primary gear and refreshes the gear totals.
func insertGroupRefreshGPSActivity(t *testing.T, db *database.DB, userID, gearID string, distanceM float64) string {
	t.Helper()
	ctx := context.Background()
	id := insertMinimalActivity(t, db, userID)
	if _, err := db.Pool.Exec(ctx,
		`UPDATE activities SET has_gps = true, distance_m = $2, moving_time_s = 1800, elapsed_time_s = 1800 WHERE id = $1`,
		id, distanceM,
	); err != nil {
		t.Fatalf("update activity: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO activity_tracks (activity_id, track_full, track_simplified, bbox, point_count)
		VALUES (
			$1,
			ST_GeomFromText('LINESTRING(0 0, 0.001 0.001, 0.002 0.002)', 4326),
			ST_GeomFromText('LINESTRING(0 0, 0.002 0.002)', 4326),
			ST_Envelope(ST_GeomFromText('LINESTRING(0 0, 0.002 0.002)', 4326)),
			3
		)
		ON CONFLICT (activity_id) DO UPDATE SET track_full = EXCLUDED.track_full,
			track_simplified = EXCLUDED.track_simplified, bbox = EXCLUDED.bbox,
			point_count = EXCLUDED.point_count`, id,
	); err != nil {
		t.Fatalf("insert track: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO activity_gear_assignments (user_id, activity_id, gear_id, role_key, source)
		VALUES ($1, $2, $3, 'primary', 'user')
		ON CONFLICT (activity_id) WHERE role_key = 'primary' DO UPDATE SET gear_id = EXCLUDED.gear_id`,
		userID, id, gearID,
	); err != nil {
		t.Fatalf("insert gear assignment: %v", err)
	}
	if err := db.RefreshGearAndDependentUsageStatsOwnerVerified(ctx, gearID); err != nil {
		t.Fatalf("refresh gear: %v", err)
	}
	if err := db.RebuildActivityHeatmapAtomic(ctx, userID, id); err != nil {
		t.Fatalf("rebuild heatmap: %v", err)
	}
	return id
}

func groupRefreshSecondary(t *testing.T, pool *pgxpool.Pool, activityID string) bool {
	t.Helper()
	var v bool
	if err := pool.QueryRow(context.Background(),
		`SELECT is_group_secondary FROM activities WHERE id = $1`, activityID,
	).Scan(&v); err != nil {
		t.Fatalf("load is_group_secondary: %v", err)
	}
	return v
}

func groupRefreshHeatmapLines(t *testing.T, pool *pgxpool.Pool, activityID string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(),
		`SELECT count(*) FROM heatmap_lines WHERE activity_id = $1`, activityID,
	).Scan(&n); err != nil {
		t.Fatalf("count heatmap lines: %v", err)
	}
	return n
}

func groupRefreshGearActivities(t *testing.T, pool *pgxpool.Pool, gearID string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(),
		`SELECT total_activities FROM gear WHERE id = $1`, gearID,
	).Scan(&n); err != nil {
		t.Fatalf("load gear totals: %v", err)
	}
	return n
}

func TestAddGroupMember_RefreshesGearAndHeatmapOfNewSecondary(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)

	act1 := insertMinimalActivity(t, db, userID)
	act2 := insertMinimalActivity(t, db, userID)
	group, err := db.CreateRecordingGroup(ctx, userID, []string{act1, act2}, act1, "")
	if err != nil {
		t.Fatalf("CreateRecordingGroup: %v", err)
	}

	gearID := insertGroupRefreshGear(t, pool, userID)
	act3 := insertGroupRefreshGPSActivity(t, db, userID, gearID, 15000)
	if n := groupRefreshGearActivities(t, pool, gearID); n != 1 {
		t.Fatalf("gear activities before add = %d, want 1", n)
	}
	if n := groupRefreshHeatmapLines(t, pool, act3); n == 0 {
		t.Fatalf("new member has no heatmap rows before add")
	}

	h := &Handler{DB: db}
	if code := doAddGroupMember(t, h, userID, group.ID, act3); code != http.StatusOK {
		t.Fatalf("AddGroupMember: expected 200, got %d", code)
	}

	if !groupRefreshSecondary(t, pool, act3) {
		t.Fatalf("new member is not flagged as group secondary")
	}
	drainCountingRefresh(t, h, userID)
	if groupRefreshGearActivities(t, pool, gearID) != 0 {
		t.Fatal("no gear refresh after add")
	}
	// New secondaries keep their heatmap rows (#181).
	if n := groupRefreshHeatmapLines(t, pool, act3); n == 0 {
		t.Fatalf("new secondary lost its heatmap rows")
	}
}

func TestRunCliqueIntegration_RefreshesGearAndHeatmapOfSecondaries(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)

	gearA := insertGroupRefreshGear(t, pool, userID)
	gearB := insertGroupRefreshGear(t, pool, userID)
	actA := insertGroupRefreshGPSActivity(t, db, userID, gearA, 20000)
	actB := insertGroupRefreshGPSActivity(t, db, userID, gearB, 19000)

	idA, idB := actA, actB
	if idB < idA {
		idA, idB = idB, idA
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO fusion_candidates (user_id, activity_id_a, activity_id_b, overlap_percent, field_richness_a, field_richness_b)
		VALUES ($1, $2, $3, 99, 1, 1)`, userID, idA, idB,
	); err != nil {
		t.Fatalf("insert fusion candidate: %v", err)
	}

	h := &Handler{DB: db}
	if err := h.runCliqueIntegration(ctx, userID, 75, model.DefaultFusionTimeWindowMin, nil); err != nil {
		t.Fatalf("runCliqueIntegration: %v", err)
	}

	secondary, secondaryGear := actB, gearB
	primary, primaryGear := actA, gearA
	if groupRefreshSecondary(t, pool, actA) {
		secondary, secondaryGear, primary, primaryGear = actA, gearA, actB, gearB
	}
	if !groupRefreshSecondary(t, pool, secondary) {
		t.Fatalf("clique integration did not create a group with a secondary")
	}
	drainCountingRefresh(t, h, userID)
	if groupRefreshGearActivities(t, pool, secondaryGear) != 0 {
		t.Fatal("no gear refresh of new secondary")
	}
	// New secondaries keep their heatmap rows (#181).
	if n := groupRefreshHeatmapLines(t, pool, secondary); n == 0 {
		t.Fatalf("new secondary lost its heatmap rows")
	}
	if n := groupRefreshGearActivities(t, pool, primaryGear); n != 1 {
		t.Fatalf("primary gear activities = %d, want 1", n)
	}
	if n := groupRefreshHeatmapLines(t, pool, primary); n == 0 {
		t.Fatalf("primary lost its heatmap rows")
	}
}

func TestFusionMerge_GroupMode_RefreshesDemotedPrimaryGear(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	t.Cleanup(shutdown.Reset)
	userID := insertTestUser(t, pool)

	actA := insertMinimalActivity(t, db, userID)
	actB := insertMinimalActivity(t, db, userID)
	gearID := insertGroupRefreshGear(t, pool, userID)
	if _, err := pool.Exec(ctx, `
		INSERT INTO activity_gear_assignments (user_id, activity_id, gear_id, role_key, source)
		VALUES ($1, $2, $3, 'primary', 'user')`, userID, actA, gearID,
	); err != nil {
		t.Fatalf("insert gear assignment: %v", err)
	}
	group, err := db.CreateRecordingGroup(ctx, userID, []string{actA, actB}, actA, "")
	if err != nil {
		t.Fatalf("CreateRecordingGroup: %v", err)
	}
	// Sentinel value: only a refresh after the merge overwrites it.
	if _, err := pool.Exec(ctx, `UPDATE gear SET total_activities = 99 WHERE id = $1`, gearID); err != nil {
		t.Fatalf("seed gear sentinel: %v", err)
	}

	reqBody := fmt.Sprintf(
		`{"sources":[%q,%q],"field_map":{"gps":%q},"tags_merge":false,"group_id":%q}`,
		actA, actB, actA, group.ID,
	)
	httpReq := httptest.NewRequest(http.MethodPost, "/api/v1/fusion-merge", strings.NewReader(reqBody))
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq = httpReq.WithContext(context.WithValue(httpReq.Context(), middleware.UserIDKey, userID))
	rr := httptest.NewRecorder()
	h := &Handler{DB: db}
	h.FusionMerge(rr, httpReq)
	if rr.Code != http.StatusCreated {
		t.Fatalf("FusionMerge: expected 201, got %d — body: %s", rr.Code, rr.Body.String())
	}

	if !groupRefreshSecondary(t, pool, actA) {
		t.Fatalf("old primary is not flagged as group secondary after merge")
	}

	drainCountingRefresh(t, h, userID)
	var want int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM activity_gear_assignments aga
		  JOIN activities a ON a.id = aga.activity_id
		 WHERE aga.gear_id = $1 AND NOT a.is_group_secondary`, gearID,
	).Scan(&want); err != nil {
		t.Fatalf("compute expected gear activities: %v", err)
	}
	if got := groupRefreshGearActivities(t, pool, gearID); got != want {
		t.Fatalf("gear activities = %d after merge, want %d", got, want)
	}
}

// insertGroupRefreshCandidate stores an undismissed fusion candidate pair.
func insertGroupRefreshCandidate(t *testing.T, pool *pgxpool.Pool, userID, a, b string) {
	t.Helper()
	if b < a {
		a, b = b, a
	}
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO fusion_candidates (user_id, activity_id_a, activity_id_b, overlap_percent, field_richness_a, field_richness_b)
		VALUES ($1, $2, $3, 99, 1, 1)`, userID, a, b,
	); err != nil {
		t.Fatalf("insert fusion candidate: %v", err)
	}
}

// removeHeatmapRows simulates a secondary whose rows an earlier rebuild removed.
func removeHeatmapRows(t *testing.T, db *database.DB, activityID string) {
	t.Helper()
	if _, err := db.Pool.Exec(context.Background(), `WITH l AS (DELETE FROM heatmap_lines WHERE activity_id = $1)
		DELETE FROM heatmap_points WHERE activity_id = $1`, activityID); err != nil {
		t.Fatalf("delete heatmap rows: %v", err)
	}
}

func TestDissolveRecordingGroup_NotRecreatedByCliqueIntegration(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)
	h := &Handler{DB: db}

	gearA := insertGroupRefreshGear(t, pool, userID)
	gearB := insertGroupRefreshGear(t, pool, userID)
	actA := insertGroupRefreshGPSActivity(t, db, userID, gearA, 20000)
	actB := insertGroupRefreshGPSActivity(t, db, userID, gearB, 19000)
	insertGroupRefreshCandidate(t, pool, userID, actA, actB)

	if err := h.runCliqueIntegration(ctx, userID, 75, model.DefaultFusionTimeWindowMin, nil); err != nil {
		t.Fatalf("first runCliqueIntegration: %v", err)
	}
	groups, err := db.GetRecordingGroupsForActivities(ctx, []string{actA})
	if err != nil || groups[actA] == nil {
		t.Fatalf("clique integration did not group the pair: %v", err)
	}
	groupID := groups[actA].ID

	if err := db.DissolveRecordingGroup(ctx, userID, groupID); err != nil {
		t.Fatalf("DissolveRecordingGroup: %v", err)
	}
	if err := h.runCliqueIntegration(ctx, userID, 75, model.DefaultFusionTimeWindowMin, nil); err != nil {
		t.Fatalf("second runCliqueIntegration: %v", err)
	}
	groups, err = db.GetRecordingGroupsForActivities(ctx, []string{actA, actB})
	if err != nil {
		t.Fatalf("GetRecordingGroupsForActivities: %v", err)
	}
	if len(groups) != 0 {
		t.Fatalf("dissolved group was recreated by clique integration")
	}

	// An explicit re-group still works after the pair was dismissed.
	actX := insertMinimalActivity(t, db, userID)
	group, err := db.CreateRecordingGroup(ctx, userID, []string{actB, actX}, actX, "")
	if err != nil {
		t.Fatalf("CreateRecordingGroup: %v", err)
	}
	if code := doAddGroupMember(t, h, userID, group.ID, actA); code != http.StatusOK {
		t.Fatalf("AddGroupMember after dissolve: expected 200, got %d", code)
	}
}

func TestFusionMerge_AdHocMode_RestoresRemainingGroupMember(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	t.Cleanup(shutdown.Reset)
	userID := insertTestUser(t, pool)

	actA := insertMinimalActivity(t, db, userID)
	actC := insertMinimalActivity(t, db, userID)
	gearB := insertGroupRefreshGear(t, pool, userID)
	actB := insertGroupRefreshGPSActivity(t, db, userID, gearB, 19000)

	if _, err := db.CreateRecordingGroup(ctx, userID, []string{actA, actB}, actA, ""); err != nil {
		t.Fatalf("CreateRecordingGroup: %v", err)
	}
	if err := db.RefreshGearAndDependentUsageStatsOwnerVerified(ctx, gearB); err != nil {
		t.Fatalf("refresh gear: %v", err)
	}
	removeHeatmapRows(t, db, actB)
	if !groupRefreshSecondary(t, pool, actB) || groupRefreshGearActivities(t, pool, gearB) != 0 {
		t.Fatalf("setup: B should be a secondary excluded from its gear")
	}

	// Ad-hoc merge of A with an outside activity: trigger 000313 removes A from
	// the group, the deferred trigger dissolves it and B is no longer secondary.
	reqBody := fmt.Sprintf(`{"sources":[%q,%q],"field_map":{"gps":%q},"tags_merge":false}`, actA, actC, actA)
	httpReq := httptest.NewRequest(http.MethodPost, "/api/v1/fusion-merge", strings.NewReader(reqBody))
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq = httpReq.WithContext(context.WithValue(httpReq.Context(), middleware.UserIDKey, userID))
	rr := httptest.NewRecorder()
	h := &Handler{DB: db}
	h.FusionMerge(rr, httpReq)
	if rr.Code != http.StatusCreated {
		t.Fatalf("FusionMerge: expected 201, got %d — body: %s", rr.Code, rr.Body.String())
	}

	if groupRefreshSecondary(t, pool, actB) {
		t.Fatalf("remaining member still secondary after the group dissolved")
	}
	drainCountingRefresh(t, h, userID)
	if groupRefreshGearActivities(t, pool, gearB) != 1 {
		t.Fatal("no gear refresh of remaining member")
	}
	if groupRefreshHeatmapLines(t, pool, actB) == 0 {
		t.Fatal("no heatmap restore of remaining member")
	}
}

func TestFusionMerge_GroupMode_RejectsNonMemberSource(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)

	actA := insertMinimalActivity(t, db, userID)
	actB := insertMinimalActivity(t, db, userID)
	actOut := insertMinimalActivity(t, db, userID)
	group, err := db.CreateRecordingGroup(ctx, userID, []string{actA, actB}, actA, "")
	if err != nil {
		t.Fatalf("CreateRecordingGroup: %v", err)
	}

	reqBody := fmt.Sprintf(`{"sources":[%q,%q],"field_map":{"gps":%q},"tags_merge":false,"group_id":%q}`,
		actA, actOut, actA, group.ID)
	httpReq := httptest.NewRequest(http.MethodPost, "/api/v1/fusion-merge", strings.NewReader(reqBody))
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq = httpReq.WithContext(context.WithValue(httpReq.Context(), middleware.UserIDKey, userID))
	rr := httptest.NewRecorder()
	h := &Handler{DB: db}
	h.FusionMerge(rr, httpReq)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("FusionMerge with non-member source: expected 400, got %d — body: %s", rr.Code, rr.Body.String())
	}
}

func TestRevertFusion_GroupMode_RestoresNewPrimary(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	t.Cleanup(shutdown.Reset)
	userID := insertTestUser(t, pool)

	actA := insertMinimalActivity(t, db, userID)
	gearB := insertGroupRefreshGear(t, pool, userID)
	actB := insertGroupRefreshGPSActivity(t, db, userID, gearB, 19000)
	group, err := db.CreateRecordingGroup(ctx, userID, []string{actA, actB}, actA, "")
	if err != nil {
		t.Fatalf("CreateRecordingGroup: %v", err)
	}

	reqBody := fmt.Sprintf(`{"sources":[%q,%q],"field_map":{"gps":%q},"tags_merge":false,"group_id":%q}`,
		actA, actB, actA, group.ID)
	httpReq := httptest.NewRequest(http.MethodPost, "/api/v1/fusion-merge", strings.NewReader(reqBody))
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq = httpReq.WithContext(context.WithValue(httpReq.Context(), middleware.UserIDKey, userID))
	rr := httptest.NewRecorder()
	h := &Handler{DB: db}
	h.FusionMerge(rr, httpReq)
	if rr.Code != http.StatusCreated {
		t.Fatalf("FusionMerge: expected 201, got %d — body: %s", rr.Code, rr.Body.String())
	}
	var resp struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil || resp.ID == "" {
		t.Fatalf("decode FusionMerge response: %v", err)
	}
	drainCountingRefresh(t, h, userID)
	removeHeatmapRows(t, db, actB)
	if _, err := pool.Exec(ctx, `UPDATE gear SET total_activities = 99 WHERE id = $1`, gearB); err != nil {
		t.Fatalf("seed gear sentinel: %v", err)
	}

	revReq := httptest.NewRequest(http.MethodDelete, "/activities/"+resp.ID+"/fusion", nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", resp.ID)
	revReq = revReq.WithContext(context.WithValue(
		context.WithValue(revReq.Context(), chi.RouteCtxKey, rctx),
		middleware.UserIDKey, userID,
	))
	revRR := httptest.NewRecorder()
	h.RevertFusion(revRR, revReq)
	if revRR.Code != http.StatusNoContent {
		t.Fatalf("RevertFusion: expected 204, got %d — body: %s", revRR.Code, revRR.Body.String())
	}

	// The merged primary is gone; the trigger picks B (GPS) as the new primary.
	if groupRefreshSecondary(t, pool, actB) {
		t.Fatalf("B is still secondary after the revert")
	}
	var want int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM activity_gear_assignments aga
		  JOIN activities a ON a.id = aga.activity_id
		 WHERE aga.gear_id = $1 AND NOT a.is_group_secondary`, gearB,
	).Scan(&want); err != nil {
		t.Fatalf("compute expected gear activities: %v", err)
	}
	drainCountingRefresh(t, h, userID)
	if groupRefreshGearActivities(t, pool, gearB) != want {
		t.Fatal("no gear refresh after revert")
	}
	if groupRefreshHeatmapLines(t, pool, actB) == 0 {
		t.Fatal("no heatmap restore after revert")
	}
}
