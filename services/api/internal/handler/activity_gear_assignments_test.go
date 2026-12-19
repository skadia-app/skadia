package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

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
