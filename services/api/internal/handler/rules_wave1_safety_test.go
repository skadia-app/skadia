package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/rules"
)

func ruleSafetyRequest(method, target, userID, ruleID, body string) *http.Request {
	req := httptest.NewRequest(method, target, bytes.NewBufferString(body))
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID))
	rctx := chi.NewRouteContext()
	if ruleID != "" {
		rctx.URLParams.Add("id", ruleID)
	}
	return req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
}

func ruleSafetyTag(t *testing.T, pool *pgxpool.Pool, userID, name string, isSystem bool) string {
	t.Helper()
	var id string
	if err := pool.QueryRow(context.Background(),
		`INSERT INTO tags (user_id, name, color, is_system) VALUES ($1, $2, '#111111', $3) RETURNING id::text`,
		userID, name, isSystem).Scan(&id); err != nil {
		t.Fatalf("insert tag: %v", err)
	}
	return id
}

func ruleSafetyRule(t *testing.T, pool *pgxpool.Pool, userID string, isActive bool, systemType *string, actions string) string {
	t.Helper()
	var id string
	if err := pool.QueryRow(context.Background(), `
		INSERT INTO automation_rules (user_id, name, is_active, is_system, system_type, conditions, conditions_logic, actions)
		VALUES ($1, 'Rule', $2, $3::text IS NOT NULL, $3::text, '[{"field":"distance_m","op":"gt","value":1000}]'::jsonb, 'and', $4::jsonb)
		RETURNING id::text`, userID, isActive, systemType, actions).Scan(&id); err != nil {
		t.Fatalf("insert rule: %v", err)
	}
	return id
}

const ruleSafetyConditions = `[{"field":"distance_m","op":"gt","value":1000}]`

func TestCreateRuleReturnsBadRequestForWave1Violations(t *testing.T) {
	pool := fusionTestPool(t)
	owner := insertTestUser(t, pool)
	other := insertTestUser(t, pool)
	h := newTestHandler(t, pool)
	foreignTag := ruleSafetyTag(t, pool, other, "Foreign", false)

	for name, body := range map[string]string{
		"foreign tag":           `{"name":"x","conditions":` + ruleSafetyConditions + `,"actions":[{"action":"add_tag","params":{"tag_id":"` + foreignTag + `"}}]}`,
		"empty number":          `{"name":"x","conditions":[{"field":"distance_m","op":"gt","value":""}],"actions":[{"action":"set_visibility","params":{"visibility":"private"}}]}`,
		"webhook allowlist":     `{"name":"x","conditions":` + ruleSafetyConditions + `,"actions":[{"action":"webhook","params":{"url":"https://hooks.example.com","allowlist":["127.0.0.1"]}}]}`,
		"empty branches bypass": `{"name":"x","branches":[]}`,
	} {
		t.Run(name, func(t *testing.T) {
			rr := httptest.NewRecorder()
			h.CreateRule(rr, ruleSafetyRequest(http.MethodPost, "/api/v1/automation-rules", owner, "", body))
			if rr.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, body = %s, want 400", rr.Code, rr.Body.String())
			}
		})
	}
}

func TestCreateRuleReturnsBadRequestOverWebhookCap(t *testing.T) {
	pool := fusionTestPool(t)
	owner := insertTestUser(t, pool)
	h := newTestHandler(t, pool)
	body := `{"name":"hook","conditions":` + ruleSafetyConditions + `,"actions":[{"action":"webhook","params":{"url":"https://hooks.example.com/x"}}]}`
	for i := range rules.MaxActiveWebhookRulesPerUser + 1 {
		rr := httptest.NewRecorder()
		h.CreateRule(rr, ruleSafetyRequest(http.MethodPost, "/api/v1/automation-rules", owner, "", body))
		want := http.StatusCreated
		if i == rules.MaxActiveWebhookRulesPerUser {
			want = http.StatusBadRequest
		}
		if rr.Code != want {
			t.Fatalf("rule %d: status = %d, body = %s, want %d", i, rr.Code, rr.Body.String(), want)
		}
	}
}

func TestUpdateSystemRuleActionsReturnsForbidden(t *testing.T) {
	pool := fusionTestPool(t)
	owner := insertTestUser(t, pool)
	h := newTestHandler(t, pool)
	frostTag := ruleSafetyTag(t, pool, owner, "Frost", true)
	otherTag := ruleSafetyTag(t, pool, owner, "Other", false)
	frost := "frost"
	ruleID := ruleSafetyRule(t, pool, owner, true, &frost, `[{"action":"add_tag","params":{"tag_id":"`+frostTag+`"}}]`)

	// Editor save: same actions, branches null, changed conditions.
	body := `{"name":"Frost","is_active":false,"conditions":[{"field":"min_temperature_c","op":"lte","value":-3}],` +
		`"actions":[{"action":"add_tag","params":{"tag_id":"` + frostTag + `"}}],"branches":null,"trigger_event":"on_import","stop_on_match":false}`
	rr := httptest.NewRecorder()
	h.UpdateRule(rr, ruleSafetyRequest(http.MethodPut, "/api/v1/automation-rules/"+ruleID, owner, ruleID, body))
	if rr.Code != http.StatusOK {
		t.Fatalf("unchanged actions: status = %d, body = %s, want 200", rr.Code, rr.Body.String())
	}

	body = `{"actions":[{"action":"add_tag","params":{"tag_id":"` + otherTag + `"}}]}`
	rr = httptest.NewRecorder()
	h.UpdateRule(rr, ruleSafetyRequest(http.MethodPut, "/api/v1/automation-rules/"+ruleID, owner, ruleID, body))
	if rr.Code != http.StatusForbidden {
		t.Fatalf("changed actions: status = %d, body = %s, want 403", rr.Code, rr.Body.String())
	}
}

func TestUpdateRuleClearsBranchesAndDeactivatesLegacyRule(t *testing.T) {
	pool := fusionTestPool(t)
	owner := insertTestUser(t, pool)
	h := newTestHandler(t, pool)
	tag := ruleSafetyTag(t, pool, owner, "Branch", false)
	branches := `[{"type":"if","condition_groups":[{"logic":"and","conditions":` + ruleSafetyConditions + `}],"actions":[{"action":"add_tag","params":{"tag_id":"` + tag + `"}}]}]`
	var ruleID string
	if err := pool.QueryRow(context.Background(), `
		INSERT INTO automation_rules (user_id, name, conditions, conditions_logic, actions, branches)
		VALUES ($1, 'Legacy', '[{"field":"distance_m","op":"gt","value":""}]'::jsonb, 'and', '[]'::jsonb, $2::jsonb)
		RETURNING id::text`, owner, branches).Scan(&ruleID); err != nil {
		t.Fatalf("insert rule: %v", err)
	}

	rr := httptest.NewRecorder()
	h.UpdateRule(rr, ruleSafetyRequest(http.MethodPut, "/api/v1/automation-rules/"+ruleID, owner, ruleID, `{"is_active":false}`))
	if rr.Code != http.StatusOK {
		t.Fatalf("deactivate: status = %d, body = %s, want 200", rr.Code, rr.Body.String())
	}

	rr = httptest.NewRecorder()
	h.UpdateRule(rr, ruleSafetyRequest(http.MethodPut, "/api/v1/automation-rules/"+ruleID, owner, ruleID, `{"branches":null}`))
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("invalid fallback status = %d", rr.Code)
	}
	rr = httptest.NewRecorder()
	h.UpdateRule(rr, ruleSafetyRequest(http.MethodPut, "/api/v1/automation-rules/"+ruleID, owner, ruleID, `{"branches":null,"conditions":`+ruleSafetyConditions+`,"actions":[{"action":"add_tag","params":{"tag_id":"`+tag+`"}}]}`))
	if rr.Code != http.StatusOK {
		t.Fatalf("clear branches: status = %d, body = %s, want 200", rr.Code, rr.Body.String())
	}
	var isNull bool
	if err := pool.QueryRow(context.Background(), `SELECT branches IS NULL FROM automation_rules WHERE id = $1`, ruleID).Scan(&isNull); err != nil {
		t.Fatalf("read branches: %v", err)
	}
	if !isNull {
		t.Fatal("branches not cleared to SQL NULL")
	}
}

func TestApplySingleRuleRejectsInactiveAndSyncRules(t *testing.T) {
	pool := fusionTestPool(t)
	owner := insertTestUser(t, pool)
	h := newTestHandler(t, pool)
	inactiveID := ruleSafetyRule(t, pool, owner, false, nil, `[{"action":"set_visibility","params":{"visibility":"private"}}]`)
	indoor := "indoor_sync"
	syncID := ruleSafetyRule(t, pool, owner, true, &indoor, `[]`)

	for _, id := range []string{inactiveID, syncID} {
		rr := httptest.NewRecorder()
		h.ApplySingleRule(rr, ruleSafetyRequest(http.MethodPost, "/api/v1/automation-rules/"+id+"/apply?dry_run=false", owner, id, ""))
		if rr.Code != http.StatusConflict {
			t.Fatalf("rule %s: status = %d, body = %s, want 409", id, rr.Code, rr.Body.String())
		}
	}
}

func TestRuleDryRunCapsScannedActivities(t *testing.T) {
	pool := fusionTestPool(t)
	owner := insertTestUser(t, pool)
	h := newTestHandler(t, pool)
	total := maxSyncDryRunActivities + 5
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO activities (id, user_id, sport_type, started_at, distance_m)
		SELECT gen_random_uuid(), $1, 'cycling', NOW() - make_interval(hours => g), 500
		FROM generate_series(1, $2) g`, owner, total); err != nil {
		t.Fatalf("insert activities: %v", err)
	}
	ruleID := ruleSafetyRule(t, pool, owner, true, nil, `[{"action":"set_visibility","params":{"visibility":"private"}}]`)

	check := func(name string, rr *httptest.ResponseRecorder) {
		t.Helper()
		if rr.Code != http.StatusOK {
			t.Fatalf("%s: status = %d, body = %s", name, rr.Code, rr.Body.String())
		}
		var resp struct {
			TotalMatches      int  `json:"total_matches"`
			Truncated         bool `json:"truncated"`
			ScannedActivities int  `json:"scanned_activities"`
			TotalActivities   int  `json:"total_activities"`
			ScanCapped        bool `json:"scan_capped"`
		}
		if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
			t.Fatalf("%s: decode: %v", name, err)
		}
		if !resp.ScanCapped || resp.ScannedActivities != maxSyncDryRunActivities || resp.TotalActivities != total {
			t.Fatalf("%s: response = %+v, want capped scan of %d/%d", name, resp, maxSyncDryRunActivities, total)
		}
		// No activity matches distance_m > 1000, so nothing is truncated.
		if resp.TotalMatches != 0 || resp.Truncated {
			t.Fatalf("%s: total_matches = %d truncated = %v, want 0/false", name, resp.TotalMatches, resp.Truncated)
		}
	}

	rr := httptest.NewRecorder()
	h.ApplyRules(rr, ruleSafetyRequest(http.MethodPost, "/api/v1/automation-rules/apply?dry_run=true", owner, "", ""))
	check("all rules", rr)

	rr = httptest.NewRecorder()
	h.ApplySingleRule(rr, ruleSafetyRequest(http.MethodPost, fmt.Sprintf("/api/v1/automation-rules/%s/apply?dry_run=true", ruleID), owner, ruleID, ""))
	check("single rule", rr)
}

// run_task actions are checked when the rule is saved: params, then the
// owner's own startable user schedule; failures answer 400 naming the
// reference, an own schedule is created.
func TestCreateRuleRunTaskValidation(t *testing.T) {
	pool := fusionTestPool(t)
	owner := insertTestUser(t, pool)
	other := insertTestUser(t, pool)
	h := newTestHandler(t, pool)
	schedule := func(userID, kind string) string {
		t.Helper()
		var eventKey any
		if kind == "event" {
			eventKey = "handler.rules.changed"
		}
		var id string
		if err := pool.QueryRow(context.Background(), `
			INSERT INTO task_schedules (task_key, scope, user_id, kind, event_key)
			VALUES ('handlertest.run_task', 'user', $1::uuid, $2, $3) RETURNING id::text`, userID, kind, eventKey).Scan(&id); err != nil {
			t.Fatalf("insert schedule: %v", err)
		}
		t.Cleanup(func() {
			_, _ = pool.Exec(context.Background(), `DELETE FROM task_schedules WHERE id = $1::uuid`, id)
		})
		return id
	}
	body := func(params string) string {
		return `{"name":"start","trigger_event":"on_import","conditions":` + ruleSafetyConditions +
			`,"actions":[{"action":"run_task","params":` + params + `}]}`
	}
	for name, tc := range map[string]struct {
		params, wantInBody string
	}{
		"missing schedule": {`{}`, "schedule_id"},
		"invalid schedule": {`{"schedule_id":"abc"}`, "schedule_id"},
		"foreign schedule": {`{"schedule_id":"` + schedule(other, "manual") + `"}`, "task_schedule"},
		"event schedule":   {`{"schedule_id":"` + schedule(owner, "event") + `"}`, "task_schedule"},
	} {
		t.Run(name, func(t *testing.T) {
			rr := httptest.NewRecorder()
			h.CreateRule(rr, ruleSafetyRequest(http.MethodPost, "/api/v1/automation-rules", owner, "", body(tc.params)))
			if rr.Code != http.StatusBadRequest || !bytes.Contains(rr.Body.Bytes(), []byte(tc.wantInBody)) {
				t.Fatalf("status = %d, body = %s, want 400 naming %s", rr.Code, rr.Body.String(), tc.wantInBody)
			}
		})
	}
	rr := httptest.NewRecorder()
	h.CreateRule(rr, ruleSafetyRequest(http.MethodPost, "/api/v1/automation-rules", owner, "", body(`{"schedule_id":"`+schedule(owner, "manual")+`"}`)))
	if rr.Code != http.StatusCreated {
		t.Fatalf("own schedule: status = %d, body = %s", rr.Code, rr.Body.String())
	}
}

func TestRuleWeatherTagCannotRunDuringImport(t *testing.T) {
	pool := fusionTestPool(t)
	owner := insertTestUser(t, pool)
	h := newTestHandler(t, pool)
	tag := ruleSafetyTag(t, pool, owner, "Synthetic", true)
	if _, err := pool.Exec(t.Context(), "UPDATE tags SET category='weather' WHERE id=$1", tag); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"has_tag", "tags"} {
		op := "eq"
		if field == "tags" {
			op = "contains"
		}
		body := `{"name":"Weather","trigger_event":"on_import","conditions":[{"field":"` + field + `","op":"` + op + `","value":"Synthetic"}],"actions":[{"action":"notify","params":{"template":"Test"}}]}`
		rr := httptest.NewRecorder()
		h.CreateRule(rr, ruleSafetyRequest(http.MethodPost, "/automation-rules", owner, "", body))
		if rr.Code != 400 || !bytes.Contains(rr.Body.Bytes(), []byte("conditions[0].value")) || !bytes.Contains(rr.Body.Bytes(), []byte("field_trigger")) {
			t.Fatalf("%s status=%d body=%s", field, rr.Code, rr.Body)
		}
	}
}

func TestUpdateRuleRewritesSportWithLockedLogic(t *testing.T) {
	pool := fusionTestPool(t)
	owner := insertTestUser(t, pool)
	h := newTestHandler(t, pool)
	id := ruleSafetyRule(t, pool, owner, true, nil, `[{"action":"notify","params":{"template":"ok"}}]`)
	if _, err := pool.Exec(t.Context(), "UPDATE automation_rules SET conditions_logic='or' WHERE id=$1", id); err != nil {
		t.Fatal(err)
	}
	const conditions = `"conditions":[{"field":"sport_type","op":"eq","value":"mountain_biking"}]`
	for _, tc := range []struct {
		body string
		want int
	}{
		{`{` + conditions + `}`, http.StatusBadRequest},
		{`{"conditions_logic":"and",` + conditions + `}`, http.StatusOK},
		{`{"conditions_logic":"or",` + conditions + `}`, http.StatusBadRequest},
	} {
		rr := httptest.NewRecorder()
		h.UpdateRule(rr, ruleSafetyRequest(http.MethodPatch, "/api/v1/automation-rules/"+id, owner, id, tc.body))
		if rr.Code != tc.want {
			t.Fatalf("patch %s: got %d %s, want %d", tc.body, rr.Code, rr.Body.String(), tc.want)
		}
	}
	var canonical bool
	if err := pool.QueryRow(t.Context(), `SELECT conditions_logic='and' AND conditions =
		'[{"field":"sport_type","op":"eq","value":"cycling"},{"field":"sub_type","op":"eq","value":"mountain"}]'::jsonb
		FROM automation_rules WHERE id=$1`, id).Scan(&canonical); err != nil || !canonical {
		t.Fatalf("expected unchanged canonical conjunction: %v", err)
	}
}
