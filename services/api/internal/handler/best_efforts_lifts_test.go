package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/bestefforts"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

// callActivity sends a request for the activity to a handler.
func (e *rvtEnv) callActivity(handle http.HandlerFunc, method, id, body string) *httptest.ResponseRecorder {
	e.t.Helper()
	r := chi.NewRouter()
	r.Method(method, "/activities/{id}", handle)
	req := httptest.NewRequest(method, "/activities/"+id, strings.NewReader(body))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, e.userID)))
	return rec
}

// bestEffort reads one best effort of the activity as its page does.
func (e *rvtEnv) bestEffort(id, category string) database.BestEffortRanked {
	e.t.Helper()
	rec := e.callActivity(e.h.GetActivityBestEfforts, http.MethodGet, id, "")
	var page struct {
		BestEfforts []database.BestEffortRanked `json:"best_efforts"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || rec.Code != http.StatusOK {
		e.t.Fatalf("best efforts: %d %s", rec.Code, rec.Body)
	}
	for _, effort := range page.BestEfforts {
		if effort.Category == category && effort.ElapsedTimeS != nil {
			return effort
		}
	}
	e.t.Fatalf("no %s in %s", category, rec.Body)
	return database.BestEffortRanked{}
}

// Confirming a lift on the activity page takes its ascent out of the best
// efforts, and the switch of the activity brings it back.
func TestConfirmedLiftLeavesBestEfforts(t *testing.T) {
	e, id := newTREnv(t)
	e.h.BestEfforts = &bestefforts.Service{Store: e.h.DB}
	// 600 m on foot in 50 minutes, then 600 m in a cable car in five.
	e.exec(`UPDATE activity_streams s SET altitude_m = 1000 + 0.2 * LEAST(t.s, 3000) + 2 * GREATEST(0, LEAST(t.s, 3300) - 3000)
		FROM (SELECT time, extract(epoch FROM time - $2::timestamptz) AS s FROM activity_streams WHERE activity_id = $1) t
		WHERE s.activity_id = $1 AND s.time = t.time`, id, rvtStart)
	e.exec(`INSERT INTO activity_lift_candidates (activity_id, started_at, ended_at, duration_s, ascent_m, descent_m, distance_m, confidence)
		VALUES ($1, $2, $3, 300, 600, 0, 100, 'high')`, id, ewtAt(3000), ewtAt(3300))
	if err := e.h.DB.QueueDerivedRecompute(e.ctx, e.userID, []string{id}); err != nil {
		t.Fatal(err)
	}
	e.h.DB.StartQueuedRecompute(e.ctx, e.userID)
	e.srDrain()
	if got := e.bestEffort(id, "elev_500hm"); *got.ElapsedTimeS != 250 || !got.Suspicious {
		t.Errorf("before the review: %d s, suspicious %t; want the 250 s of the cable car, marked", *got.ElapsedTimeS, got.Suspicious)
	}

	if rec := callBulkLifts(t, e.h, e.userID, id, "confirm-all"); rec.Code >= 300 {
		t.Fatalf("confirm lifts: %d %s", rec.Code, rec.Body)
	}
	e.srDrain()
	if got := e.bestEffort(id, "elev_500hm"); *got.ElapsedTimeS != 2500 || got.Suspicious {
		t.Errorf("confirmed lift: %d s, suspicious %t; want 2500 s on foot", *got.ElapsedTimeS, got.Suspicious)
	}

	if rec := e.callActivity(e.h.UpdateActivity, http.MethodPut, id, `{"exclude_lift_subtraction": true}`); rec.Code != http.StatusOK {
		t.Fatalf("switch: %d %s", rec.Code, rec.Body)
	}
	e.srDrain()
	if got := e.bestEffort(id, "elev_500hm"); *got.ElapsedTimeS != 250 {
		t.Errorf("lifts not subtracted: %d s, want 250", *got.ElapsedTimeS)
	}
	if e.srQueued() != 0 || e.srRunningJobs() != 0 {
		t.Error("recompute keeps running")
	}
}
