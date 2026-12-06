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
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestSportConflictResolutionChangeIncludesModifiers(t *testing.T) {
	activity := &model.Activity{SportType: "cycling", IsElectric: false, IsIndoor: false, IsVirtual: false}
	resolution := &database.SportConflictResolution{SportType: "cycling", IsElectric: boolPtr(true)}

	if !sportConflictResolutionChangesActivity(activity, resolution) {
		t.Fatal("modifier-only sport conflict resolution should trigger recompute")
	}
}

func sportConflictTestHandler(t *testing.T) (*Handler, string) {
	t.Helper()
	pool := testdb.Open(t)
	ctx := context.Background()

	userID := uuid.NewString()
	if _, err := pool.Exec(ctx,
		`INSERT INTO users (id, username, email, email_verified, registration_source)
		 VALUES ($1, $2, $3, true, 'test')`,
		userID, "sconf-"+userID[:8], "sconf-"+userID[:8]+"@example.com"); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM activities WHERE user_id = $1`, userID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
	})
	return &Handler{DB: &database.DB{Pool: pool}}, userID
}

func TestResolveSportConflictRejectsNonSelectableTupleWithCode(t *testing.T) {
	h, userID := sportConflictTestHandler(t)
	ctx := context.Background()

	act, err := h.DB.InsertActivity(ctx, userID, &model.ActivityData{
		SportType:            "running",
		StartedAt:            time.Now().UTC(),
		SportConflictPending: true,
	})
	if err != nil {
		t.Fatalf("InsertActivity: %v", err)
	}

	body, _ := json.Marshal(map[string]any{"sport_type": "training"})
	req := httptest.NewRequest(http.MethodPatch, "/api/v1/activities/"+act.ID+"/resolve-sport-conflict", bytes.NewReader(body))
	req = injectChiURLParam(req, "id", act.ID)
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID))
	rr := httptest.NewRecorder()
	h.ResolveSportConflict(rr, req)

	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400: %s", rr.Code, rr.Body.String())
	}
	var problem model.ProblemDetail
	if err := json.NewDecoder(rr.Body).Decode(&problem); err != nil {
		t.Fatalf("decode problem: %v", err)
	}
	if problem.Code != invalidSportTupleCode {
		t.Fatalf("code = %q, want %q", problem.Code, invalidSportTupleCode)
	}

	reloaded, err := h.DB.GetActivity(ctx, act.ID)
	if err != nil {
		t.Fatalf("GetActivity: %v", err)
	}
	if !reloaded.SportConflictPending || reloaded.SportType != "running" {
		t.Fatalf("pending/sport = %v/%q, want true/running", reloaded.SportConflictPending, reloaded.SportType)
	}
}
