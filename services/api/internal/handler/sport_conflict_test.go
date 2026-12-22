package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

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

func TestResolveSportConflictUppercaseIDClosesQuestionAndRepeats(t *testing.T) {
	h, userID := sportConflictTestHandler(t)
	act, err := h.DB.InsertActivity(t.Context(), userID, &model.ActivityData{SportType: "cycling", StartedAt: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.DB.ReportSportConflict(t.Context(), userID, act.ID, map[string]any{"activity_id": act.ID, "platform_source": "garmin", "platform_sport": "running"}, nil); err != nil {
		t.Fatal(err)
	}
	id := strings.ToUpper(act.ID)
	for _, want := range []string{"resolved", "already_resolved"} {
		req := httptest.NewRequest(http.MethodPatch, "/api/v1/activities/"+id+"/resolve-sport-conflict", nil)
		req = injectChiURLParam(req, "id", id)
		req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID))
		rr := httptest.NewRecorder()
		h.ResolveSportConflict(rr, req)
		var response map[string]string
		if err := json.Unmarshal(rr.Body.Bytes(), &response); err != nil || rr.Code != http.StatusOK || response["status"] != want {
			t.Fatalf("status=%d body=%s err=%v", rr.Code, rr.Body.String(), err)
		}
		var pending bool
		var questions int
		if err := h.DB.Pool.QueryRow(t.Context(), `SELECT sport_conflict_pending,
			(SELECT count(*) FROM import_queue WHERE user_id=$2 AND metadata->>'activity_id'=$1::text AND queue_type='sport_conflict' AND status='pending')
			FROM activities WHERE id=$1::text::uuid AND user_id=$2`, act.ID, userID).Scan(&pending, &questions); err != nil || pending || questions != 0 {
			t.Fatalf("pending=%v questions=%d err=%v", pending, questions, err)
		}
	}
}

func TestResolveSportConflictSubtypeAloneIsNotANewSelection(t *testing.T) {
	for _, modifier := range []bool{false, true} {
		t.Run(map[bool]string{false: "subtype only", true: "unchanged modifier with subtype"}[modifier], func(t *testing.T) {
			h, user := sportConflictTestHandler(t)
			act, err := h.DB.InsertActivity(t.Context(), user, &model.ActivityData{SportType: "cycling", SubType: "road", IsElectric: true, StartedAt: time.Now().UTC(), SportConflictPending: true})
			if err != nil {
				t.Fatal(err)
			}
			body := map[string]any{"sub_type": "mountain"}
			if modifier {
				body["is_electric"] = true
			}
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPatch, "/api/v1/activities/"+act.ID+"/resolve-sport-conflict", bytes.NewReader(raw))
			req = injectChiURLParam(req, "id", act.ID)
			req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, user))
			rr := httptest.NewRecorder()
			h.ResolveSportConflict(rr, req)
			if rr.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
			}
			got, err := h.DB.GetActivity(t.Context(), act.ID)
			if err != nil || got.SubType == nil || *got.SubType != "road" || got.SportType != "cycling" || !got.IsElectric || got.SportConflictPending || got.SportTypeIsManual != modifier {
				t.Fatalf("activity=%+v err=%v", got, err)
			}
		})
	}
}
