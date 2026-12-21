package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/event"
	"github.com/skadia-app/skadia/services/api/internal/pmc"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

// The training load curve is stored per day. It has to follow a merge and its
// revert without waiting for the next import.
func TestFusionMergeAndRevertRefreshTrainingLoad(t *testing.T) {
	ctx := t.Context()
	pool := fusionGearUsageTestPool(t)
	db := &database.DB{Pool: pool}
	invalidator := &event.FakeInvalidator{}
	h := &Handler{DB: db, PMC: &pmc.Service{DB: db}, AnalyticsInvalidator: invalidator}
	user := insertFusionGearUsageUser(t, pool)
	t.Cleanup(shutdown.Reset)

	first, second := insertFusionGearUsageActivity(t, db, user), insertFusionGearUsageActivity(t, db, user)
	if _, err := pool.Exec(ctx, `UPDATE activities SET computed_tss = CASE id WHEN $1::uuid THEN 40 ELSE 60 END
		WHERE id IN ($1::uuid, $2::uuid)`, first, second); err != nil {
		t.Fatal(err)
	}
	if err := h.PMC.RecalculatePMC(ctx, user, time.Time{}); err != nil {
		t.Fatal(err)
	}
	storedLoad := func() float64 {
		t.Helper()
		var load float64
		if err := pool.QueryRow(ctx, `SELECT COALESCE(SUM(tss), 0) FROM pmc_daily
			WHERE user_id = $1 AND sport_group = '__combined__'`, user).Scan(&load); err != nil {
			t.Fatal(err)
		}
		return load
	}
	if got := storedLoad(); got != 100 {
		t.Fatalf("load before the merge = %.0f, want 100", got)
	}
	request := func(handle http.HandlerFunc, pattern, path, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		router := chi.NewRouter()
		router.Post(pattern, handle)
		rr := httptest.NewRecorder()
		router.ServeHTTP(rr, httptest.NewRequestWithContext(fusionGearUsageContext(ctx, user, false),
			http.MethodPost, path, strings.NewReader(body)))
		if rr.Code != want {
			t.Fatalf("%s: %d %s", path, rr.Code, rr.Body.String())
		}
		return rr
	}
	waitForLoad := func(want float64) {
		t.Helper()
		deadline := time.Now().Add(20 * time.Second)
		for storedLoad() != want {
			if time.Now().After(deadline) {
				t.Fatalf("stored load = %.0f, want %.0f", storedLoad(), want)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}

	body := fusionGearUsageJSON(t, FusionMergeRequest{Sources: []string{first, second}, FieldMap: map[string]string{"hr": first}})
	rr := request(h.FusionMerge, "/fusion-merge", "/fusion-merge", body, http.StatusCreated)
	var merged fusionMergeResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &merged); err != nil {
		t.Fatal(err)
	}
	var mergedLoad float64
	if err := pool.QueryRow(ctx, `SELECT COALESCE(computed_tss, 0) FROM activities WHERE id = $1`, merged.ID).Scan(&mergedLoad); err != nil {
		t.Fatal(err)
	}
	if mergedLoad >= 100 {
		t.Fatalf("merged load = %.0f, fixture cannot show double counting", mergedLoad)
	}
	waitForLoad(mergedLoad)

	request(h.RevertFusion, "/activities/{id}/revert-fusion", "/activities/"+merged.ID+"/revert-fusion", "", http.StatusNoContent)
	waitForLoad(100)
	if len(invalidator.CallsCopy()) == 0 {
		t.Error("dependent analytics were not invalidated")
	}
}
