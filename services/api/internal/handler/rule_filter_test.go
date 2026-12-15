package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestFilteredRuleApplication(t *testing.T) {
	pool := fusionTestPool(t)
	user := insertTestUser(t, pool)
	h := newTestHandler(t, pool)
	rule := ruleSafetyRule(t, pool, user, true, nil, `[{"action":"set_visibility","params":{"visibility":"public"}}]`)
	ctx := t.Context()
	if _, err := pool.Exec(ctx, `INSERT INTO activities(user_id,sport_type,started_at,distance_m,visibility) VALUES
 ($1,'cycling','2023-08-03T22:00Z',3000,'private'),
 ($1,'cycling','2023-08-04T00:00Z',3000,'private'),
 ($1,'running','2023-08-03T16:00Z',3000,'private')`, user); err != nil {
		t.Fatal(err)
	}
	const query = "from=2023-08-03&to=2023-08-03&sport_type=cycling"
	for _, id := range []string{"", rule} {
		call := func(params string) *httptest.ResponseRecorder {
			rr := httptest.NewRecorder()
			req := ruleSafetyRequest(http.MethodPost, "/apply?"+params, user, id, "")
			if id == "" {
				h.ApplyRules(rr, req)
			} else {
				h.ApplySingleRule(rr, req)
			}
			return rr
		}
		for _, q := range []string{"from=invalid", "sport_type=invalid&dry_run=true", "to=2023-08-03&from=2023-08-04"} {
			if rr := call(q); rr.Code != 400 {
				t.Fatalf("%s: %d %s", q, rr.Code, rr.Body)
			}
		}
		var result struct {
			Total   int    `json:"total_activities"`
			Scanned int    `json:"scanned_activities"`
			Job     string `json:"job_id"`
		}
		if rr := call(query + "&dry_run=true"); rr.Code != 200 || json.Unmarshal(rr.Body.Bytes(), &result) != nil || result.Total != 1 || result.Scanned != 1 {
			t.Fatalf("preview: %d %s", rr.Code, rr.Body)
		}
		if rr := call(query); rr.Code != 202 || json.Unmarshal(rr.Body.Bytes(), &result) != nil || result.Job == "" {
			t.Fatalf("live: %d %s", rr.Code, rr.Body)
		}
		deadline := time.Now().Add(10 * time.Second)
		for {
			var status string
			if err := pool.QueryRow(ctx, `SELECT status FROM background_jobs WHERE id=$1 AND progress_total=1`, result.Job).Scan(&status); err != nil {
				t.Fatal(err)
			}
			if status == "completed" {
				break
			}
			if status != "running" || time.Now().After(deadline) {
				t.Fatalf("job: %s", status)
			}
			time.Sleep(20 * time.Millisecond)
		}
		var count int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM activities WHERE user_id=$1 AND visibility='public'`, user).Scan(&count); err != nil || count != 1 {
			t.Fatalf("public: %d %v", count, err)
		}
		got, err := h.DB.GetRule(ctx, rule, user)
		if err != nil || got.LastMatchedCount != 1 || got.TimesApplied != 1 {
			t.Fatalf("metrics: %#v %v", got, err)
		}
	}
}
