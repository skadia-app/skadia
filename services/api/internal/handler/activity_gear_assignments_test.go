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
