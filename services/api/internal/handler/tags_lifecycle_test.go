package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/skadia-app/skadia/services/api/internal/activitysync"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

func TestTagDeleteImpactAndMergePreviewEndpoints(t *testing.T) {
	h, db, userID, _ := systemSyncHandlerEnv(t)
	ctx := context.Background()

	src, err := db.CreateTag(ctx, userID, "HandlerSrc", "#112233", "#FFFFFF", false, nil, nil, "", nil, nil, nil)
	if err != nil {
		t.Fatalf("CreateTag src: %v", err)
	}
	dst, err := db.CreateTag(ctx, userID, "HandlerDst", "#334455", "#FFFFFF", false, nil, nil, "", nil, nil, nil)
	if err != nil {
		t.Fatalf("CreateTag dst: %v", err)
	}
	cycID := insertHandlerSyncActivity(t, db, userID, "cycling")
	runID := insertHandlerSyncActivity(t, db, userID, "running")
	if _, err := db.AssignActivitiesToTag(ctx, src.ID, userID, []string{cycID, runID}); err != nil {
		t.Fatalf("AssignActivitiesToTag: %v", err)
	}
	if _, err := db.CreateRule(ctx, userID, &model.AutomationRuleCreate{
		Name:            "Handler Rule",
		TriggerEvent:    "on_import",
		Conditions:      json.RawMessage(`[{"field":"has_gps","op":"eq","value":true}]`),
		ConditionsLogic: "and",
		Actions:         json.RawMessage(`[{"action":"add_tag","params":{"tag_id":"` + src.ID + `"}}]`),
	}); err != nil {
		t.Fatalf("CreateRule: %v", err)
	}

	// GET /api/v1/tags/{id}/delete-impact
	req := httptest.NewRequest(http.MethodGet, "/api/v1/tags/"+src.ID+"/delete-impact", nil)
	req = req.WithContext(withUserAndAdmin(req.Context(), userID, false))
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", src.ID)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	w := httptest.NewRecorder()
	h.GetTagDeleteImpact(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GetTagDeleteImpact status = %d, body = %s", w.Code, w.Body.String())
	}
	var impact database.TagDeleteImpact
	if err := json.Unmarshal(w.Body.Bytes(), &impact); err != nil {
		t.Fatalf("unmarshal impact: %v", err)
	}
	if impact.ActivityAssignments != 2 || impact.AutomationRuleRefs != 1 {
		t.Fatalf("impact = %+v, want assignments=2 rules=1", impact)
	}

	// GET /api/v1/tags/{id}/merge-preview?source_tag_id=... (ordinary target)
	req = httptest.NewRequest(http.MethodGet, "/api/v1/tags/"+dst.ID+"/merge-preview?source_tag_id="+src.ID, nil)
	req = req.WithContext(withUserAndAdmin(req.Context(), userID, false))
	rctx = chi.NewRouteContext()
	rctx.URLParams.Add("id", dst.ID)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	w = httptest.NewRecorder()
	h.GetTagMergePreview(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GetTagMergePreview status = %d, body = %s", w.Code, w.Body.String())
	}
	var preview database.TagMergePreview
	if err := json.Unmarshal(w.Body.Bytes(), &preview); err != nil {
		t.Fatalf("unmarshal preview: %v", err)
	}
	if preview.ActivityAssignments != 2 || preview.TransferableAssignments != 2 ||
		preview.AlreadyPresentAssignments != 0 || preview.DiscardedAssignments != 0 ||
		len(preview.AffectedRules) != 1 || preview.BlockedReason != nil {
		t.Fatalf("ordinary preview = %+v, want 2/2/0/0 affected=1 unblocked", preview)
	}

	// GET /api/v1/tags/{ebike}/merge-preview?source_tag_id=... (electric target discloses discarded running activity)
	ebikeID, err := db.GetSystemTagIDByCode(ctx, userID, "is_electric")
	if err != nil {
		t.Fatalf("GetSystemTagIDByCode is_electric: %v", err)
	}
	req = httptest.NewRequest(http.MethodGet, "/api/v1/tags/"+ebikeID+"/merge-preview?source_tag_id="+src.ID, nil)
	req = req.WithContext(withUserAndAdmin(req.Context(), userID, false))
	rctx = chi.NewRouteContext()
	rctx.URLParams.Add("id", ebikeID)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	w = httptest.NewRecorder()
	h.GetTagMergePreview(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GetTagMergePreview electric status = %d, body = %s", w.Code, w.Body.String())
	}
	var elecPreview database.TagMergePreview
	if err := json.Unmarshal(w.Body.Bytes(), &elecPreview); err != nil {
		t.Fatalf("unmarshal electric preview: %v", err)
	}
	if elecPreview.ActivityAssignments != 2 || elecPreview.TransferableAssignments != 1 ||
		elecPreview.AlreadyPresentAssignments != 0 || elecPreview.DiscardedAssignments != 1 {
		t.Fatalf("electric preview = %+v, want total=2 transferable=1 already=0 discarded=1", elecPreview)
	}
}

func TestUpdateTagRejectsNonPresentationFieldsOnSystemTags(t *testing.T) {
	h, db, userID, _ := systemSyncHandlerEnv(t)
	ctx := context.Background()

	rainID, err := db.GetSystemTagIDByCode(ctx, userID, "weather_rain")
	if err != nil {
		t.Fatalf("GetSystemTagIDByCode weather_rain: %v", err)
	}

	rejectedPayloads := []struct {
		name string
		body map[string]any
	}{
		{"name change", map[string]any{"name": "Downpour"}},
		{"name null", map[string]any{"name": nil}},
		{"location object", map[string]any{"location": map[string]any{"lat": 47.2, "lng": 11.4}}},
		{"location null", map[string]any{"location": nil}},
		{"location set", map[string]any{"lat": 47.2, "lng": 11.4}},
		{"location clear", map[string]any{"lat": nil, "lng": nil}},
		{"category change", map[string]any{"category": "standort"}},
		{"is_system flip", map[string]any{"is_system": false}},
		{"is_auto flip", map[string]any{"is_auto": true}},
		{"system_code change", map[string]any{"system_code": "other"}},
		{"system_code null", map[string]any{"system_code": nil}},
		{"conditions set", map[string]any{"conditions": []any{}}},
		{"conditions null", map[string]any{"conditions": nil}},
		{"non-presentation unknown field", map[string]any{"cover_file_id": "00000000-0000-0000-0000-000000000001"}},
	}
	for _, tc := range rejectedPayloads {
		t.Run(tc.name, func(t *testing.T) {
			w := callUpdateTag(t, h, userID, rainID, tc.body)
			if w.Code != http.StatusConflict {
				t.Fatalf("%s: status = %d, body = %s, want 409", tc.name, w.Code, w.Body.String())
			}
		})
	}

	// Presentation-only update with unchanged name succeeds and preserves category='weather'.
	existingRain, err := db.GetTagByID(ctx, rainID, userID)
	if err != nil || existingRain == nil {
		t.Fatalf("GetTagByID weather_rain: %v", err)
	}
	w := callUpdateTag(t, h, userID, rainID, map[string]any{
		"name":        existingRain.Name,
		"color":       "#1E40AF",
		"text_color":  "#FFFFFF",
		"description": "Updated weather description",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("presentation update status = %d, body = %s, want 200", w.Code, w.Body.String())
	}
	var resp tagResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal updated tag: %v", err)
	}
	if resp.Category != "weather" || !resp.IsSystem || resp.SystemCode == nil || *resp.SystemCode != "weather_rain" {
		t.Fatalf("unexpected tag metadata after presentation edit: %+v", resp)
	}
}

// TestMergeTagModifierReconcilesMoreThanFiftyActivitiesIncludingArrayOnly verifies
// that merging a custom tag with >50 activities (including legacy array-only
// associations) into the is_virtual system modifier tag reconciles every affected
// activity (not capped at 50), clearing stale heatmap_lines across all 55 rows.
func TestMergeTagModifierReconcilesMoreThanFiftyActivitiesIncludingArrayOnly(t *testing.T) {
	h, db, userID, _ := systemSyncHandlerEnv(t)
	ctx := context.Background()

	virtualID, err := db.GetSystemTagIDByCode(ctx, userID, "is_virtual")
	if err != nil {
		t.Fatalf("GetSystemTagIDByCode is_virtual: %v", err)
	}
	srcTag, err := db.CreateTag(ctx, userID, "ZwiftLegacy", "#8B5CF6", "#FFFFFF", false, nil, nil, "", nil, nil, nil)
	if err != nil {
		t.Fatalf("CreateTag src: %v", err)
	}

	const totalActivities = 55
	const arrayOnlyCount = 5
	actIDs := make([]string, totalActivities)
	for i := range totalActivities {
		actID := insertHandlerSyncActivity(t, db, userID, "cycling")
		actIDs[i] = actID
		// Seed a heatmap_lines row for every activity so we can verify
		// ReconcileAfterChange removes it when is_virtual flips to true.
		if _, err := db.Pool.Exec(ctx, `
			INSERT INTO heatmap_lines (user_id, activity_id, sport_type, geom, geom_3857, activity_date)
			VALUES ($1, $2, 'cycling',
			        ST_GeomFromText('LINESTRING(10 50, 10.01 50.01)', 4326),
			        ST_Transform(ST_GeomFromText('LINESTRING(10 50, 10.01 50.01)', 4326), 3857),
			        CURRENT_DATE)`,
			userID, actID,
		); err != nil {
			t.Fatalf("insert heatmap_lines %d: %v", i, err)
		}
		if i < arrayOnlyCount {
			// Array-only legacy association (no activity_tags row).
			if _, err := db.Pool.Exec(ctx, `UPDATE activities SET tags = ARRAY[$2::text] WHERE id = $1`, actID, srcTag.Name); err != nil {
				t.Fatalf("seed array-only %d: %v", i, err)
			}
		} else {
			if _, err := db.AssignActivitiesToTag(ctx, srcTag.ID, userID, []string{actID}); err != nil {
				t.Fatalf("assign src %d: %v", i, err)
			}
		}
	}

	body, _ := json.Marshal(map[string]string{"source_tag_id": srcTag.ID})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/tags/"+virtualID+"/merge", bytes.NewReader(body))
	req = req.WithContext(withUserAndAdmin(req.Context(), userID, false))
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", virtualID)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	w := httptest.NewRecorder()
	h.MergeTag(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("MergeTag status = %d, body = %s", w.Code, w.Body.String())
	}

	var virtualCount, remainingHeatmap int
	if err := db.Pool.QueryRow(ctx, `
		SELECT COUNT(*) FILTER (WHERE is_virtual = true AND exclude_from_heatmap = true),
		       (SELECT COUNT(*) FROM heatmap_lines WHERE user_id = $1 AND activity_id = ANY($2::uuid[]))
		FROM activities
		WHERE id = ANY($2::uuid[])`,
		userID, actIDs,
	).Scan(&virtualCount, &remainingHeatmap); err != nil {
		t.Fatalf("verify 55 merged activities: %v", err)
	}
	if virtualCount != totalActivities {
		t.Fatalf("virtual+excluded activities = %d, want %d", virtualCount, totalActivities)
	}
	if remainingHeatmap != 0 {
		t.Fatalf("remaining heatmap_lines = %d, want 0 (all %d activities including array-only must be reconciled)", remainingHeatmap, totalActivities)
	}
}

func TestCommuteRulePathsRefreshHasAutomation(t *testing.T) {
	_, db, userID, _ := systemSyncHandlerEnv(t)
	ctx := context.Background()

	commuteTagID, err := db.GetSystemTagIDByCode(ctx, userID, "is_commute")
	if err != nil || commuteTagID == "" {
		t.Fatalf("GetSystemTagIDByCode(is_commute) = (%q, %v)", commuteTagID, err)
	}
	hasAuto := func() bool {
		t.Helper()
		var v bool
		if err := db.Pool.QueryRow(ctx, `SELECT has_automation FROM tags WHERE id = $1`, commuteTagID).Scan(&v); err != nil {
			t.Fatalf("read has_automation: %v", err)
		}
		return v
	}

	// Path 1: createCommuteRule
	ruleID, err := createCommuteRule(ctx, db, userID, 48.1, 11.5, 48.2, 11.6, 200, commuteTagID)
	if err != nil {
		t.Fatalf("createCommuteRule: %v", err)
	}
	if !hasAuto() {
		t.Fatal("has_automation = false after createCommuteRule")
	}

	// Path 2: extendCommuteRuleRaw (appended branch must use "else_if").
	rule, err := db.GetRule(ctx, ruleID, userID)
	if err != nil || rule == nil {
		t.Fatalf("GetRule: %v", err)
	}
	extBranches := json.RawMessage(`[{"type":"else_if","condition_groups":[{"logic":"and","conditions":[{"field":"has_gps","op":"eq","value":true}]}],"actions":[{"action":"add_tag","params":{"tag_id":"` + commuteTagID + `"}}]}]`)
	if err := extendCommuteRuleRaw(ctx, db, rule, extBranches); err != nil {
		t.Fatalf("extendCommuteRuleRaw: %v", err)
	}
	if !hasAuto() {
		t.Fatal("has_automation = false after extendCommuteRuleRaw")
	}

	// Remove the system commute rule directly in DB so has_automation drops to false, then test Path 3: createCommuteRuleRaw.
	if _, err := db.Pool.Exec(ctx, `DELETE FROM automation_rules WHERE id = $1`, ruleID); err != nil {
		t.Fatalf("delete commute rule: %v", err)
	}
	if err := db.RefreshTagAutomation(ctx, userID); err != nil {
		t.Fatalf("RefreshTagAutomation: %v", err)
	}
	if hasAuto() {
		t.Fatal("has_automation = true after deleting commute rule")
	}
	freshBranches := json.RawMessage(`[{"type":"if","condition_groups":[{"logic":"and","conditions":[{"field":"has_gps","op":"eq","value":true}]}],"actions":[{"action":"add_tag","params":{"tag_id":"` + commuteTagID + `"}}]}]`)
	if _, err := createCommuteRuleRaw(ctx, db, userID, freshBranches); err != nil {
		t.Fatalf("createCommuteRuleRaw: %v", err)
	}
	if !hasAuto() {
		t.Fatal("has_automation = false after createCommuteRuleRaw")
	}
}

func TestCreateManualActivitySyncsTagJunction(t *testing.T) {
	h, db, userID, _ := systemSyncHandlerEnv(t)
	dir := t.TempDir()
	h.ShadowFS = shadowfs.NewUnifiedShadowFS(db.Pool, shadowfs.NewLocalBackend(dir), nil, "local", dir, shadowfs.NewSchemaRenderer(), nil, 1, 0, "", "", "")
	ctx := context.Background()

	tag, err := db.CreateTag(ctx, userID, "ManualTag", "#224466", "#FFFFFF", false, nil, nil, "", nil, nil, nil)
	if err != nil {
		t.Fatalf("CreateTag: %v", err)
	}
	payload, _ := json.Marshal(CreateManualActivityRequest{
		SportType:    "strength",
		Title:        "Core Session",
		StartedAt:    time.Now().UTC().Format(time.RFC3339),
		ElapsedTimeS: 1800,
		Tags:         []string{tag.ID},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/activities/manual", bytes.NewReader(payload))
	req = req.WithContext(withUserAndAdmin(req.Context(), userID, false))
	w := httptest.NewRecorder()
	h.CreateManualActivity(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("CreateManualActivity status = %d, body = %s", w.Code, w.Body.String())
	}
	var resp struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || resp.ID == "" {
		t.Fatalf("unmarshal manual activity response: %v (%s)", err, w.Body.String())
	}

	var linked bool
	var count int
	if err := db.Pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM activity_tags WHERE activity_id = $1 AND tag_id = $2),
		        (SELECT activity_count FROM tags WHERE id = $2)`,
		resp.ID, tag.ID).Scan(&linked, &count); err != nil {
		t.Fatalf("query junction & count: %v", err)
	}
	if !linked || count != 1 {
		t.Fatalf("manual activity tag state: linked=%v count=%d, want true/1", linked, count)
	}
}

func TestTagResponseSystemCodeDisplayKeys(t *testing.T) {
	for code, wantKey := range map[string]string{
		"is_indoor":    "tags.system.is_indoor.label",
		"race":         "tags.system.race.label",
		"manual_entry": "tags.system.manual_entry.label",
		"weather_rain": "tags.system.weather_rain.label",
	} {
		c := code
		resp := tagResponseFromModel(model.Tag{
			Name:       "placeholder",
			IsSystem:   true,
			SystemCode: &c,
		})
		if resp.DisplayKey == nil || *resp.DisplayKey != wantKey {
			t.Errorf("code %q: DisplayKey = %v, want %q", code, resp.DisplayKey, wantKey)
		}
	}
}

func TestTagMutationBeforeSnapshotFailureAbortsAndMergeSurfacesReconcileError(t *testing.T) {
	h, db, userID, _ := systemSyncHandlerEnv(t)
	ctx := context.Background()

	indoorID, err := db.GetSystemTagIDByCode(ctx, userID, "is_indoor")
	if err != nil {
		t.Fatalf("GetSystemTagIDByCode is_indoor: %v", err)
	}
	virtualID, err := db.GetSystemTagIDByCode(ctx, userID, "is_virtual")
	if err != nil {
		t.Fatalf("GetSystemTagIDByCode is_virtual: %v", err)
	}
	runID := insertHandlerSyncActivity(t, db, userID, "running")

	// 1. Before-snapshot failure during AssignActivitiesToTag (invalid UUID triggers
	//    DB error in snapshotActivities) must fail BEFORE mutating the valid activity.
	assignBody, _ := json.Marshal(map[string]any{"activity_ids": []string{runID, "not-a-valid-uuid"}})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/tags/"+indoorID+"/assign-activities", bytes.NewReader(assignBody))
	req = req.WithContext(withUserAndAdmin(req.Context(), userID, false))
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", indoorID)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	w := httptest.NewRecorder()
	h.AssignActivitiesToTag(w, req)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("AssignActivitiesToTag snapshot error status = %d, want 500 (body=%s)", w.Code, w.Body.String())
	}
	var isIndoor bool
	if err := db.Pool.QueryRow(ctx, `SELECT is_indoor FROM activities WHERE id = $1`, runID).Scan(&isIndoor); err != nil {
		t.Fatalf("query is_indoor after failed assign: %v", err)
	}
	if isIndoor {
		t.Fatal("activity was mutated despite pre-mutation before-snapshot failure on assign")
	}

	// 2. Assign indoor cleanly, then verify before-snapshot failure during
	//    UnassignActivitiesFromTag aborts BEFORE unassigning.
	if _, err := db.AssignActivitiesToTag(ctx, indoorID, userID, []string{runID}); err != nil {
		t.Fatalf("AssignActivitiesToTag setup: %v", err)
	}
	unassignBody, _ := json.Marshal(map[string]any{"activity_ids": []string{runID, "not-a-valid-uuid"}})
	req = httptest.NewRequest(http.MethodDelete, "/api/v1/tags/"+indoorID+"/activities", bytes.NewReader(unassignBody))
	req = req.WithContext(withUserAndAdmin(req.Context(), userID, false))
	rctx = chi.NewRouteContext()
	rctx.URLParams.Add("id", indoorID)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	w = httptest.NewRecorder()
	h.UnassignActivitiesFromTag(w, req)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("UnassignActivitiesFromTag snapshot error status = %d, want 500 (body=%s)", w.Code, w.Body.String())
	}
	if err := db.Pool.QueryRow(ctx, `SELECT is_indoor FROM activities WHERE id = $1`, runID).Scan(&isIndoor); err != nil {
		t.Fatalf("query is_indoor after failed unassign: %v", err)
	}
	if !isIndoor {
		t.Fatal("activity was mutated despite pre-mutation before-snapshot failure on unassign")
	}

	// 3. MergeTag surfaces post-commit reconciliation errors as HTTP 500 while
	//    keeping the committed merge intact.
	srcTag, err := db.CreateTag(ctx, userID, "MergeReconcileFailSrc", "#6366F1", "#FFFFFF", false, nil, nil, "", nil, nil, nil)
	if err != nil {
		t.Fatalf("CreateTag src: %v", err)
	}
	if _, err := db.AssignActivitiesToTag(ctx, srcTag.ID, userID, []string{runID}); err != nil {
		t.Fatalf("AssignActivitiesToTag src: %v", err)
	}
	h.ActivitySync = &activitysync.Reconciler{
		DB: db,
		RefreshFilePath: func(context.Context, string, string) error {
			return errors.New("simulated file path failure")
		},
	}
	mergeBody, _ := json.Marshal(map[string]string{"source_tag_id": srcTag.ID})
	req = httptest.NewRequest(http.MethodPost, "/api/v1/tags/"+virtualID+"/merge", bytes.NewReader(mergeBody))
	req = req.WithContext(withUserAndAdmin(req.Context(), userID, false))
	rctx = chi.NewRouteContext()
	rctx.URLParams.Add("id", virtualID)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	w = httptest.NewRecorder()
	h.MergeTag(w, req)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("MergeTag reconcile error status = %d, want 500 (body=%s)", w.Code, w.Body.String())
	}
	var isVirtual bool
	if err := db.Pool.QueryRow(ctx, `SELECT is_virtual FROM activities WHERE id = $1`, runID).Scan(&isVirtual); err != nil {
		t.Fatalf("query is_virtual after merge: %v", err)
	}
	if !isVirtual {
		t.Fatal("primary merge mutation was not preserved: is_virtual = false, want true")
	}
}

func TestUpdateTagExplicitConditionsNullClearsLegacyIsAuto(t *testing.T) {
	h, db, userID, _ := systemSyncHandlerEnv(t)
	ctx := context.Background()

	// Seed a legacy custom tag with is_auto=true and conditions populated.
	legacyConds := []byte(`[{"field":"distance_m","op":"gt","value":1000}]`)
	tag, err := db.CreateTag(ctx, userID, "LegacyAutoCustom", "#10B981", "#FFFFFF", true, legacyConds, nil, "and", nil, nil, nil)
	if err != nil {
		t.Fatalf("CreateTag legacy custom: %v", err)
	}

	// Updating with explicit conditions: null must reset is_auto to false and clear conditions.
	w := callUpdateTag(t, h, userID, tag.ID, map[string]any{"conditions": nil})
	if w.Code != http.StatusOK {
		t.Fatalf("UpdateTag(conditions: null) status = %d, body = %s", w.Code, w.Body.String())
	}
	var resp tagResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.IsAuto {
		t.Fatalf("UpdateTag(conditions: null) left is_auto=true, want false")
	}
	if len(resp.Conditions) != 0 {
		t.Fatalf("UpdateTag(conditions: null) conditions = %s, want empty/null", string(resp.Conditions))
	}

	// Subsequent update with non-empty conditions must NEVER re-promote is_auto to true.
	w = callUpdateTag(t, h, userID, tag.ID, map[string]any{
		"conditions": []map[string]any{{"field": "distance_m", "op": "gt", "value": 2000}},
	})
	if w.Code != http.StatusOK {
		t.Fatalf("UpdateTag(conditions: [...]) status = %d, body = %s", w.Code, w.Body.String())
	}
	var resp2 tagResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp2); err != nil {
		t.Fatalf("decode response2: %v", err)
	}
	if resp2.IsAuto {
		t.Fatalf("UpdateTag(conditions: [...]) promoted is_auto=true, want false")
	}
}
