package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

func insertGearForFusionUsageTest(t *testing.T, h *Handler, userID, name string) string {
	t.Helper()
	gearID := uuid.NewString()
	if _, err := h.DB.Pool.Exec(t.Context(),
		`INSERT INTO gear (id, user_id, name, type, scope) VALUES ($1, $2, $3, 'bike', 'bike')`,
		gearID, userID, name,
	); err != nil {
		t.Fatalf("insert gear %q: %v", name, err)
	}
	return gearID
}

func assignPrimaryGearForFusionUsageTest(t *testing.T, h *Handler, userID, activityID, gearID string) {
	t.Helper()
	if _, err := h.DB.Pool.Exec(t.Context(), `
		INSERT INTO activity_gear_assignments
			(id, user_id, activity_id, gear_id, role_key, source, quantity)
		VALUES (gen_random_uuid(), $1, $2, $3, 'primary', 'user', 1)`,
		userID, activityID, gearID,
	); err != nil {
		t.Fatalf("assign primary gear %s to %s: %v", gearID, activityID, err)
	}
}

func assertGearTotals(t *testing.T, h *Handler, gearID string, wantActs int, wantDist float64) {
	t.Helper()
	var gotActs int
	var gotDist float64
	if err := h.DB.Pool.QueryRow(t.Context(),
		`SELECT total_activities, total_distance_m FROM gear WHERE id = $1`, gearID,
	).Scan(&gotActs, &gotDist); err != nil {
		t.Fatalf("query gear %s totals: %v", gearID, err)
	}
	if gotActs != wantActs || gotDist != wantDist {
		t.Fatalf("gear %s totals = (%d activities, %.1f m), want (%d, %.1f)",
			gearID, gotActs, gotDist, wantActs, wantDist)
	}
}

func assertGearFullTotals(t *testing.T, h *Handler, gearID string, wantActs int, wantDist float64, wantMovingS, wantElapsedS int, wantGain float64) {
	t.Helper()
	var gotActs, gotMovingS, gotElapsedS int
	var gotDist, gotGain float64
	if err := h.DB.Pool.QueryRow(t.Context(), `
		SELECT total_activities, total_distance_m, total_moving_time_s, total_time_s, total_elevation_gain_m
		FROM gear WHERE id = $1`, gearID,
	).Scan(&gotActs, &gotDist, &gotMovingS, &gotElapsedS, &gotGain); err != nil {
		t.Fatalf("query gear %s full totals: %v", gearID, err)
	}
	if gotActs != wantActs || gotDist != wantDist || gotMovingS != wantMovingS || gotElapsedS != wantElapsedS || gotGain != wantGain {
		t.Fatalf("gear %s full totals = (%d acts, %.1f m, %d/%d s, %.1f gain), want (%d, %.1f, %d/%d, %.1f)",
			gearID, gotActs, gotDist, gotMovingS, gotElapsedS, gotGain,
			wantActs, wantDist, wantMovingS, wantElapsedS, wantGain)
	}
}

func executeRevertFusion(t *testing.T, h *Handler, userID, mergedID string) *httptest.ResponseRecorder {
	t.Helper()
	revertReq := httptest.NewRequestWithContext(withUserAndAdmin(t.Context(), userID, false),
		http.MethodPost, "/api/v1/activities/"+mergedID+"/revert-fusion", nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", mergedID)
	revertReq = revertReq.WithContext(context.WithValue(revertReq.Context(), chi.RouteCtxKey, rctx))
	revertRR := httptest.NewRecorder()
	h.RevertFusion(revertRR, revertReq)
	return revertRR
}

func TestFusionMergeAndRevert_AdHocGearUsageTotals(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	ctx := t.Context()

	user := insertTestUser(t, pool)
	// Drain post-commit goroutines before user/activity teardown and pool.Close().
	t.Cleanup(shutdown.Reset)

	gearA := insertGearForFusionUsageTest(t, h, user, "Road Bike")
	gearB := insertGearForFusionUsageTest(t, h, user, "Gravel Bike")
	gearC := insertGearForFusionUsageTest(t, h, user, "Winter Bike")

	// Attach a component, component_assignment, and chain rotation to gearB so
	// dependent table refreshes are verified across merge and revert too.
	comp1 := uuid.NewString()
	comp2 := uuid.NewString()
	for _, c := range []struct{ id, name string }{{comp1, "Chain 1"}, {comp2, "Chain 2"}} {
		if _, err := pool.Exec(ctx, `
			INSERT INTO gear_components (id, gear_id, name, type, installed_at)
			VALUES ($1, $2, $3, 'component', NOW() - INTERVAL '3 hours')`,
			c.id, gearB, c.name,
		); err != nil {
			t.Fatalf("insert component %s: %v", c.name, err)
		}
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO component_assignments (component_id, gear_id, installed_at)
		VALUES ($1, $2, NOW() - INTERVAL '3 hours')`,
		comp1, gearB,
	); err != nil {
		t.Fatalf("insert component assignment: %v", err)
	}
	km := 500.0
	rotation, err := h.DB.CreateChainRotation(ctx, user, gearB, &database.ChainRotationGroupCreate{
		Name:           "Gravel Rotation",
		SwapIntervalKM: &km,
		ComponentIDs:   []string{comp1, comp2},
	})
	if err != nil {
		t.Fatalf("CreateChainRotation: %v", err)
	}
	rotMemberID := rotation.Members[0].ID

	actA := insertMinimalActivity(t, h.DB, user)
	actB := insertMinimalActivity(t, h.DB, user)

	// Make actA the metadata source (higher field richness) with 20 km and gearA;
	// actB has 21 km and gearB. Place both after rotation creation so chain
	// rotation counts them.
	if _, err := pool.Exec(ctx, `
		UPDATE activities
		SET title = 'Ride A', description = 'Primary', started_at = NOW() + INTERVAL '2 minutes',
		    distance_m = 20000, moving_time_s = 3000, elapsed_time_s = 3200, elevation_gain_m = 300
		WHERE id = $1`, actA,
	); err != nil {
		t.Fatalf("enrich actA: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		UPDATE activities
		SET started_at = NOW() + INTERVAL '2 minutes',
		    distance_m = 21000, moving_time_s = 3100, elapsed_time_s = 3300, elevation_gain_m = 310
		WHERE id = $1`, actB,
	); err != nil {
		t.Fatalf("enrich actB: %v", err)
	}
	assignPrimaryGearForFusionUsageTest(t, h, user, actA, gearA)
	assignPrimaryGearForFusionUsageTest(t, h, user, actB, gearB)

	for _, gid := range []string{gearA, gearB} {
		if err := h.DB.RefreshGearAndDependentUsageStatsOwnerVerified(ctx, gid); err != nil {
			t.Fatalf("initial refresh gear %s: %v", gid, err)
		}
	}
	assertGearFullTotals(t, h, gearA, 1, 20000, 3000, 3200, 300)
	assertGearFullTotals(t, h, gearB, 1, 21000, 3100, 3300, 310)

	// Step 1: Ad-hoc fusion picking gearB (from non-metadata source actB).
	// Neither source has streams, so this also exercises the !EffectiveChanged
	// merge refresh path.
	body := mustJSON(FusionMergeRequest{
		Sources:    []string{actA, actB},
		FieldMap:   map[string]string{"hr": actA},
		GearSource: &actB,
	})
	req := httptest.NewRequestWithContext(withUserAndAdmin(ctx, user, false),
		http.MethodPost, "/api/v1/fusion-merge", strings.NewReader(body))
	rr := httptest.NewRecorder()
	h.FusionMerge(rr, req)

	if rr.Code != http.StatusCreated {
		t.Fatalf("FusionMerge returned %d: %s", rr.Code, rr.Body.String())
	}
	var resp fusionMergeResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode merge response: %v", err)
	}

	// Both sources are now hidden fusion sources:
	// - gearA (only on hidden actA) must drop to 0.
	// - gearB (on merged AND hidden actB) must count only merged once (20000 m, not 41000 m),
	//   along with its component, component_assignment, and chain_rotation_member.
	assertGearFullTotals(t, h, gearA, 0, 0, 0, 0, 0)
	assertGearFullTotals(t, h, gearB, 1, 20000, 3000, 3200, 300)

	var compActs, caActs, memActs int
	var compDist, caDist, memDist float64
	if err := pool.QueryRow(ctx, `SELECT total_activities, total_distance_m FROM gear_components WHERE id = $1`, comp1).Scan(&compActs, &compDist); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT activities_count, distance_m FROM component_assignments WHERE component_id = $1 AND removed_at IS NULL`, comp1).Scan(&caActs, &caDist); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT total_activities, total_distance_m FROM chain_rotation_members WHERE id = $1`, rotMemberID).Scan(&memActs, &memDist); err != nil {
		t.Fatal(err)
	}
	if compActs != 1 || compDist != 20000 || caActs != 1 || caDist != 20000 || memActs != 1 || memDist != 20000 {
		t.Fatalf("dependent counters after merge = comp(%d,%.0f) ca(%d,%.0f) mem(%d,%.0f), want all (1, 20000)",
			compActs, compDist, caActs, caDist, memActs, memDist)
	}

	summary, err := h.DB.GetGearSummary(ctx, user, database.GearSummaryFilter{})
	if err != nil {
		t.Fatalf("GetGearSummary after merge: %v", err)
	}
	if summary.ActivityCount != 1 || summary.GearCount != 1 || summary.TotalDistanceM != 20000 {
		t.Fatalf("summary after merge = %+v, want 1 activity, 1 gear, 20000 m", summary)
	}

	// Step 2: Reassign the merged activity to gearC so RevertFusion must also
	// clear a gear item that exists only on the deleted merged activity.
	if err := h.DB.AssignManualActivityGear(ctx, user, resp.ID, gearC); err != nil {
		t.Fatalf("AssignManualActivityGear(gearC): %v", err)
	}
	assertGearTotals(t, h, gearB, 0, 0)
	assertGearTotals(t, h, gearC, 1, 20000)

	// Step 3: Revert fusion.
	revertRR := executeRevertFusion(t, h, user, resp.ID)
	if revertRR.Code != http.StatusNoContent {
		t.Fatalf("RevertFusion returned %d: %s", revertRR.Code, revertRR.Body.String())
	}

	// Restored sources count again; deleted merged activity's gearC resets to 0.
	assertGearFullTotals(t, h, gearA, 1, 20000, 3000, 3200, 300)
	assertGearFullTotals(t, h, gearB, 1, 21000, 3100, 3300, 310)
	assertGearFullTotals(t, h, gearC, 0, 0, 0, 0, 0)

	if err := pool.QueryRow(ctx, `SELECT total_activities, total_distance_m FROM gear_components WHERE id = $1`, comp1).Scan(&compActs, &compDist); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT total_activities, total_distance_m FROM chain_rotation_members WHERE id = $1`, rotMemberID).Scan(&memActs, &memDist); err != nil {
		t.Fatal(err)
	}
	if compActs != 1 || compDist != 21000 || memActs != 1 || memDist != 21000 {
		t.Fatalf("dependent counters after revert = comp(%d,%.0f) mem(%d,%.0f), want (1, 21000)",
			compActs, compDist, memActs, memDist)
	}

	summaryAfterRevert, err := h.DB.GetGearSummary(ctx, user, database.GearSummaryFilter{})
	if err != nil {
		t.Fatalf("GetGearSummary after revert: %v", err)
	}
	if summaryAfterRevert.ActivityCount != 2 || summaryAfterRevert.GearCount != 2 || summaryAfterRevert.TotalDistanceM != 41000 {
		t.Fatalf("summary after revert = %+v, want 2 activities, 2 gears, 41000 m", summaryAfterRevert)
	}
}

func TestFusionMergeAndRevert_GroupModeGearUsageCountsOnce(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	ctx := t.Context()

	user := insertTestUser(t, pool)
	t.Cleanup(shutdown.Reset)

	gearA := insertGearForFusionUsageTest(t, h, user, "Road Bike")
	gearB := insertGearForFusionUsageTest(t, h, user, "Gravel Bike")
	gearThird := insertGearForFusionUsageTest(t, h, user, "Spare Bike")
	gearC := insertGearForFusionUsageTest(t, h, user, "Post-Merge Bike")

	meta := insertMinimalActivity(t, h.DB, user)
	other := insertMinimalActivity(t, h.DB, user)
	third := insertMinimalActivity(t, h.DB, user)

	if _, err := pool.Exec(ctx,
		`UPDATE activities SET title = 'Group Ride', description = 'Primary', distance_m = 25000 WHERE id = $1`,
		meta,
	); err != nil {
		t.Fatalf("enrich meta: %v", err)
	}
	if _, err := pool.Exec(ctx,
		`UPDATE activities SET title = 'Secondary Rich', description = 'Secondary', distance_m = 26000 WHERE id = $1`,
		other,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE activities SET distance_m = 27000 WHERE id = $1`, third); err != nil {
		t.Fatal(err)
	}
	assignPrimaryGearForFusionUsageTest(t, h, user, meta, gearA)
	assignPrimaryGearForFusionUsageTest(t, h, user, other, gearB)
	assignPrimaryGearForFusionUsageTest(t, h, user, third, gearThird)

	var groupID string
	if err := pool.QueryRow(ctx, `
		INSERT INTO recording_groups (user_id, primary_activity_id)
		VALUES ($1, $2) RETURNING id::text`,
		user, meta,
	).Scan(&groupID); err != nil {
		t.Fatalf("insert recording group: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO recording_group_members (group_id, activity_id)
		VALUES ($1, $2), ($1, $3), ($1, $4)`,
		groupID, meta, other, third,
	); err != nil {
		t.Fatalf("insert group members: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE activities SET is_group_secondary = true WHERE id IN ($1, $2)`, other, third); err != nil {
		t.Fatalf("mark secondaries: %v", err)
	}
	for _, gid := range []string{gearA, gearB, gearThird} {
		if err := h.DB.RefreshGearAndDependentUsageStatsOwnerVerified(ctx, gid); err != nil {
			t.Fatalf("initial refresh gear %s: %v", gid, err)
		}
	}
	assertGearTotals(t, h, gearA, 1, 25000)
	assertGearTotals(t, h, gearB, 0, 0)
	assertGearTotals(t, h, gearThird, 0, 0)

	// Fuse the two secondaries {other, third} inside the 3-member group, demoting
	// the non-source primary (meta). meta's gearA must drop to 0 synchronously on
	// HTTP 201 without waiting for postCommitFusionCleanup.
	body := mustJSON(FusionMergeRequest{
		Sources:    []string{other, third},
		FieldMap:   map[string]string{"hr": other},
		GearSource: &third,
		GroupID:    &groupID,
	})
	req := httptest.NewRequestWithContext(withUserAndAdmin(ctx, user, false),
		http.MethodPost, "/api/v1/fusion-merge", strings.NewReader(body))
	rr := httptest.NewRecorder()
	h.FusionMerge(rr, req)

	if rr.Code != http.StatusCreated {
		t.Fatalf("FusionMerge returned %d: %s", rr.Code, rr.Body.String())
	}
	var resp fusionMergeResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode merge response: %v", err)
	}

	// Merged (metadata from other: 26000 m) becomes group primary with gearThird
	// (counted once); non-source meta was demoted so gearA drops to 0 immediately.
	assertGearTotals(t, h, gearA, 0, 0)
	assertGearTotals(t, h, gearB, 0, 0)
	assertGearTotals(t, h, gearThird, 1, 26000)

	// Reassign merged to gearC, then revert the group-mode fusion.
	if err := h.DB.AssignManualActivityGear(ctx, user, resp.ID, gearC); err != nil {
		t.Fatalf("AssignManualActivityGear(gearC): %v", err)
	}
	assertGearTotals(t, h, gearThird, 0, 0)
	assertGearTotals(t, h, gearC, 1, 26000)

	revertRR := executeRevertFusion(t, h, user, resp.ID)
	if revertRR.Code != http.StatusNoContent {
		t.Fatalf("RevertFusion (group mode) returned %d: %s", revertRR.Code, revertRR.Body.String())
	}

	// Merged-only gearC must reset to 0 synchronously; exactly the newly elected
	// group primary counts once among {meta, other, third}.
	assertGearTotals(t, h, gearC, 0, 0)

	var electedPrimary string
	if err := pool.QueryRow(ctx, `SELECT primary_activity_id::text FROM recording_groups WHERE id = $1`, groupID).Scan(&electedPrimary); err != nil {
		t.Fatalf("query elected primary: %v", err)
	}
	expected := map[string]struct {
		gearID string
		dist   float64
	}{
		meta:  {gearA, 25000},
		other: {gearB, 26000},
		third: {gearThird, 27000},
	}
	for actID, info := range expected {
		if actID == electedPrimary {
			assertGearTotals(t, h, info.gearID, 1, info.dist)
		} else {
			assertGearTotals(t, h, info.gearID, 0, 0)
		}
	}
}

func TestFusionMergeAndRevert_MultisportParentLegGearUsage(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	ctx := t.Context()

	user := insertTestUser(t, pool)
	t.Cleanup(shutdown.Reset)

	gearLeg := insertGearForFusionUsageTest(t, h, user, "Tri Bike")
	gearA := insertGearForFusionUsageTest(t, h, user, "Road Bike")
	gearB := insertGearForFusionUsageTest(t, h, user, "Gravel Bike")

	msParent := insertMinimalActivity(t, h.DB, user)
	msLeg := insertMinimalActivity(t, h.DB, user)
	actA := insertMinimalActivity(t, h.DB, user)
	actB := insertMinimalActivity(t, h.DB, user)

	if _, err := pool.Exec(ctx, `UPDATE activities SET sport_type = 'multisport', distance_m = 24000 WHERE id = $1`, msParent); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE activities SET parent_id = $1, distance_m = 24000 WHERE id = $2`, msParent, msLeg); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE activities SET title = 'Ride A', description = 'Primary', distance_m = 22000 WHERE id = $1`, actA); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE activities SET distance_m = 23000 WHERE id = $1`, actB); err != nil {
		t.Fatal(err)
	}

	assignPrimaryGearForFusionUsageTest(t, h, user, msLeg, gearLeg)
	assignPrimaryGearForFusionUsageTest(t, h, user, actA, gearA)
	assignPrimaryGearForFusionUsageTest(t, h, user, actB, gearB)

	for _, gid := range []string{gearLeg, gearA, gearB} {
		if err := h.DB.RefreshGearAndDependentUsageStatsOwnerVerified(ctx, gid); err != nil {
			t.Fatalf("initial refresh gear %s: %v", gid, err)
		}
	}
	assertGearTotals(t, h, gearLeg, 1, 24000)

	// Fuse msParent together with actA and actB, selecting gearB from non-metadata actB.
	body := mustJSON(FusionMergeRequest{
		Sources:    []string{msParent, actA, actB},
		FieldMap:   map[string]string{"hr": actA},
		GearSource: &actB,
	})
	req := httptest.NewRequestWithContext(withUserAndAdmin(ctx, user, false),
		http.MethodPost, "/api/v1/fusion-merge", strings.NewReader(body))
	rr := httptest.NewRecorder()
	h.FusionMerge(rr, req)

	if rr.Code != http.StatusCreated {
		t.Fatalf("FusionMerge returned %d: %s", rr.Code, rr.Body.String())
	}
	var resp fusionMergeResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode merge response: %v", err)
	}

	// msParent is now a hidden fusion source, so its child leg's gear must drop to 0.
	assertGearTotals(t, h, gearLeg, 0, 0)
	assertGearTotals(t, h, gearA, 0, 0)
	assertGearTotals(t, h, gearB, 1, 22000)

	revertRR := executeRevertFusion(t, h, user, resp.ID)
	if revertRR.Code != http.StatusNoContent {
		t.Fatalf("RevertFusion returned %d: %s", revertRR.Code, revertRR.Body.String())
	}

	// Once msParent is restored, msLeg's gear must be counted again immediately.
	assertGearTotals(t, h, gearLeg, 1, 24000)
	assertGearTotals(t, h, gearA, 1, 22000)
	assertGearTotals(t, h, gearB, 1, 23000)
}

func TestDeleteMergedActivityRetainsSourcesAndRefreshesGear(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	ctx := t.Context()

	user := insertTestUser(t, pool)
	t.Cleanup(shutdown.Reset)

	gearA := insertGearForFusionUsageTest(t, h, user, "Road Bike")
	gearB := insertGearForFusionUsageTest(t, h, user, "Gravel Bike")
	gearC := insertGearForFusionUsageTest(t, h, user, "Merged-Only Bike")

	actA := insertMinimalActivity(t, h.DB, user)
	actB := insertMinimalActivity(t, h.DB, user)
	if _, err := pool.Exec(ctx, `UPDATE activities SET title = 'Ride A', description = 'Primary', distance_m = 18000 WHERE id = $1`, actA); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE activities SET distance_m = 19000 WHERE id = $1`, actB); err != nil {
		t.Fatal(err)
	}
	assignPrimaryGearForFusionUsageTest(t, h, user, actA, gearA)
	assignPrimaryGearForFusionUsageTest(t, h, user, actB, gearB)

	body := mustJSON(FusionMergeRequest{
		Sources:    []string{actA, actB},
		FieldMap:   map[string]string{"hr": actA},
		GearSource: &actB,
	})
	req := httptest.NewRequestWithContext(withUserAndAdmin(ctx, user, false),
		http.MethodPost, "/api/v1/fusion-merge", strings.NewReader(body))
	rr := httptest.NewRecorder()
	h.FusionMerge(rr, req)
	if rr.Code != http.StatusCreated {
		t.Fatalf("FusionMerge returned %d: %s", rr.Code, rr.Body.String())
	}
	var resp fusionMergeResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode merge response: %v", err)
	}

	if err := h.DB.AssignManualActivityGear(ctx, user, resp.ID, gearC); err != nil {
		t.Fatalf("AssignManualActivityGear(gearC): %v", err)
	}
	assertGearTotals(t, h, gearA, 0, 0)
	assertGearTotals(t, h, gearB, 0, 0)
	assertGearTotals(t, h, gearC, 1, 18000)

	// Delete the merged activity via DELETE /api/v1/activities/{id} (default retains sources).
	delReq := httptest.NewRequestWithContext(withUserAndAdmin(ctx, user, false),
		http.MethodDelete, "/api/v1/activities/"+resp.ID, nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", resp.ID)
	delReq = delReq.WithContext(context.WithValue(delReq.Context(), chi.RouteCtxKey, rctx))
	delRR := httptest.NewRecorder()
	h.DeleteActivity(delRR, delReq)

	if delRR.Code != http.StatusNoContent {
		t.Fatalf("DeleteActivity returned %d: %s", delRR.Code, delRR.Body.String())
	}

	// Cascading activity_fusion_memberships un-hides actA and actB; gearC resets to 0.
	assertGearTotals(t, h, gearC, 0, 0)
	assertGearTotals(t, h, gearA, 1, 18000)
	assertGearTotals(t, h, gearB, 1, 19000)
}
