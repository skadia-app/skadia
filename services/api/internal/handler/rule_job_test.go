package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestApplyRulesRejectsConcurrentJob(t *testing.T) {
	pool := fusionTestPool(t)
	user := insertTestUser(t, pool)
	h := newTestHandler(t, pool)
	rule := ruleSafetyRule(t, pool, user, true, nil, `[{"action":"set_visibility","params":{"visibility":"private"}}]`)
	id, created, err := h.DB.InsertRuleApplyJobGuarded(t.Context(), user, "rule_apply", &rule, nil, 0)
	if err != nil || !created {
		t.Fatalf("reserve: %v", err)
	}
	for _, one := range []bool{false, true} {
		rr := httptest.NewRecorder()
		req := ruleSafetyRequest(http.MethodPost, "/apply", user, rule, "")
		if one {
			h.ApplySingleRule(rr, req)
		} else {
			h.ApplyRules(rr, req)
		}
		var conflict map[string]string
		if rr.Code != 409 || json.Unmarshal(rr.Body.Bytes(), &conflict) != nil || conflict["job_id"] != id || conflict["error"] != "rule apply already running" {
			t.Fatalf("status=%d body=%s", rr.Code, rr.Body)
		}
	}
}
