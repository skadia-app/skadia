package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestAddActivityGearAssignmentRejectsUnknownRole(t *testing.T) {
	h, userID, pool := gearCRUDTestHandler(t)
	ctx := context.Background()

	bike, err := h.DB.CreateGear(ctx, userID, &model.GearCreate{Name: "Role Test Bike", Type: "bike"})
	if err != nil {
		t.Fatalf("CreateGear: %v", err)
	}
	activityID := uuid.NewString()
	if _, err := pool.Exec(ctx, `
		INSERT INTO activities
			(id, user_id, sport_type, title, started_at, file_hash, visibility, enrichment_status, moving_time_s)
		VALUES
			($1, $2, 'cycling', 'role-test', $3, $4, 'private', 'complete', 600)`,
		activityID, userID, time.Now().UTC(), "hash-role-"+activityID[:8],
	); err != nil {
		t.Fatalf("insert activity: %v", err)
	}

	add := func(roleKey string) *httptest.ResponseRecorder {
		body, err := json.Marshal(map[string]string{"gear_id": bike.ID, "role_key": roleKey})
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/v1/activities/"+activityID+"/gear-assignments", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req = injectChiURLParam(req, "id", activityID)
		req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID))
		rr := httptest.NewRecorder()
		h.AddActivityGearAssignment(rr, req)
		return rr
	}

	if rr := add("not-a-role"); rr.Code != http.StatusBadRequest {
		t.Fatalf("unknown role_key: status %d, want 400: %s", rr.Code, rr.Body.String())
	}
	if rr := add("carried"); rr.Code != http.StatusCreated {
		t.Fatalf("known role_key: status %d, want 201: %s", rr.Code, rr.Body.String())
	}
	if rr := add("additional"); rr.Code != http.StatusCreated {
		t.Fatal(rr.Body.String())
	}
	if _, err := pool.Exec(ctx, `UPDATE activity_gear_assignments SET distance_m_override=CASE role_key WHEN 'carried' THEN 20000 ELSE 35000 END WHERE activity_id=$1`, activityID); err != nil {
		t.Fatal(err)
	}
	rr := add("primary")
	var problem struct {
		Error   string `json:"error"`
		Details struct {
			GearID string   `json:"gear_id"`
			Field  string   `json:"field"`
			Values []string `json:"values"`
		} `json:"details"`
	}
	if rr.Code != http.StatusConflict || json.Unmarshal(rr.Body.Bytes(), &problem) != nil || problem.Error != "gear_assignment_conflict" || problem.Details.GearID != bike.ID || problem.Details.Field != "distance_m_override" || len(problem.Details.Values) != 2 {
		t.Fatalf("unexpected conflict %d %s", rr.Code, rr.Body.String())
	}

}

func TestAddActivityGearAssignmentExplicitPrimaryKeepsPreviousGear(t *testing.T) {
	h, userID, pool := gearCRUDTestHandler(t)
	ctx := context.Background()

	oldBike, err := h.DB.CreateGear(ctx, userID, &model.GearCreate{Name: "Juliet Bike", Type: "bike"})
	if err != nil {
		t.Fatalf("CreateGear old bike: %v", err)
	}
	newBike, err := h.DB.CreateGear(ctx, userID, &model.GearCreate{Name: "Kilo Bike", Type: "bike"})
	if err != nil {
		t.Fatalf("CreateGear new bike: %v", err)
	}
	activityID := uuid.NewString()
	if _, err := pool.Exec(ctx, `
		INSERT INTO activities
			(id, user_id, sport_type, title, started_at, file_hash, visibility, enrichment_status, moving_time_s)
		VALUES
			($1, $2, 'cycling', 'primary-test', $3, $4, 'private', 'complete', 600)`,
		activityID, userID, time.Now().UTC(), "hash-prim-"+activityID[:8],
	); err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	if _, err := h.DB.AddActivityGearAssignment(ctx, userID, activityID, oldBike.ID, ""); err != nil {
		t.Fatalf("add old bike: %v", err)
	}

	body, err := json.Marshal(map[string]string{"gear_id": newBike.ID, "role_key": "primary"})
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/activities/"+activityID+"/gear-assignments", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req = injectChiURLParam(req, "id", activityID)
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID))
	rr := httptest.NewRecorder()
	h.AddActivityGearAssignment(rr, req)
	if rr.Code != http.StatusCreated {
		t.Fatalf("status %d, want 201: %s", rr.Code, rr.Body.String())
	}
	var got model.ActivityGearAssignment
	if err := json.NewDecoder(rr.Body).Decode(&got); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if got.GearID != newBike.ID || got.RoleKey != "primary" {
		t.Fatalf("response = %#v, want the new bike as primary", got)
	}

	assignments, err := h.DB.ListActivityGearAssignments(ctx, userID, activityID)
	if err != nil {
		t.Fatalf("ListActivityGearAssignments: %v", err)
	}
	roles := map[string]string{}
	for _, a := range assignments {
		roles[a.GearID] = a.RoleKey
	}
	if len(assignments) != 2 || roles[newBike.ID] != "primary" || roles[oldBike.ID] != "additional" {
		t.Fatalf("assignments = %#v, want new bike primary and old bike additional", assignments)
	}
}

func TestRemovePrimaryActivityGearPromotesRemainingBike(t *testing.T) {
	h, userID, pool := gearCRUDTestHandler(t)
	ctx := context.Background()

	firstBike, err := h.DB.CreateGear(ctx, userID, &model.GearCreate{Name: "Sierra Bike", Type: "bike"})
	if err != nil {
		t.Fatalf("CreateGear first bike: %v", err)
	}
	secondBike, err := h.DB.CreateGear(ctx, userID, &model.GearCreate{Name: "Tango Bike", Type: "bike"})
	if err != nil {
		t.Fatalf("CreateGear second bike: %v", err)
	}
	activityID := uuid.NewString()
	if _, err := pool.Exec(ctx, `
		INSERT INTO activities
			(id, user_id, sport_type, title, started_at, file_hash, visibility, enrichment_status, moving_time_s)
		VALUES
			($1, $2, 'cycling', 'remove-test', $3, $4, 'private', 'complete', 600)`,
		activityID, userID, time.Now().UTC(), "hash-rem-"+activityID[:8],
	); err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	primary, err := h.DB.AddActivityGearAssignment(ctx, userID, activityID, firstBike.ID, "")
	if err != nil {
		t.Fatalf("add first bike: %v", err)
	}
	if _, err := h.DB.AddActivityGearAssignment(ctx, userID, activityID, secondBike.ID, ""); err != nil {
		t.Fatalf("add second bike: %v", err)
	}

	remove := func(assignmentID string) int {
		req := httptest.NewRequest(http.MethodDelete, "/api/v1/activities/"+activityID+"/gear-assignments/"+assignmentID, nil)
		rctx := chi.NewRouteContext()
		rctx.URLParams.Add("id", activityID)
		rctx.URLParams.Add("assignmentID", assignmentID)
		req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
		req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID))
		rr := httptest.NewRecorder()
		h.RemoveActivityGearAssignment(rr, req)
		return rr.Code
	}

	if code := remove(primary.ID); code != http.StatusNoContent {
		t.Fatalf("remove primary: status %d, want 204", code)
	}
	assignments, err := h.DB.ListActivityGearAssignments(ctx, userID, activityID)
	if err != nil {
		t.Fatalf("ListActivityGearAssignments: %v", err)
	}
	if len(assignments) != 1 || assignments[0].GearID != secondBike.ID || assignments[0].RoleKey != "primary" {
		t.Fatalf("assignments = %#v, want the remaining bike promoted to primary", assignments)
	}
	if code := remove(uuid.NewString()); code != http.StatusNotFound {
		t.Fatalf("remove unknown assignment: status %d, want 404", code)
	}
}
