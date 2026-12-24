package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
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
	var systemCode *string
	if isSystem {
		known := map[string]string{
			"Pendeln":   "is_commute",
			"Indoor":    "is_indoor",
			"virtuell":  "is_virtual",
			"E-Bike":    "is_electric",
			"Frost":     "frost",
			"Rundtour":  "round_trip",
			"Gipfel":    "summit",
			"Lift":      "lift",
			"Wettkampf": "race",
			"manuell":   "manual_entry",
			"Regen":     "weather_rain",
		}
		if code, ok := known[name]; ok {
			systemCode = &code
		}
	}
	var id string
	if err := pool.QueryRow(context.Background(),
		`INSERT INTO tags (user_id, name, color, is_system, system_code) VALUES ($1, $2, '#111111', $3, $4) RETURNING id::text`,
		userID, name, isSystem, systemCode).Scan(&id); err != nil {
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

func TestRuleCommuteRemovalForOtherAndUnassignedBikes(t *testing.T) {
	pool := fusionTestPool(t)
	owner := insertTestUser(t, pool)
	h := newTestHandler(t, pool)
	ctx := t.Context()
	tag := ruleSafetyTag(t, pool, owner, "Pendeln", true)
	if _, err := createCommuteRule(ctx, h.DB, owner, 11, 12, 13, 14, 100, tag); err != nil {
		t.Fatal(err)
	}
	var bikeA, bikeB string
	for i, dest := range []*string{&bikeA, &bikeB} {
		if err := pool.QueryRow(ctx, `INSERT INTO gear(user_id,name,type,scope)VALUES($1,$2,'bike','bike') RETURNING id::text`, owner, fmt.Sprint("Bike ", i)).Scan(dest); err != nil {
			t.Fatal(err)
		}
	}
	var ruleID string
	if err := pool.QueryRow(ctx, `INSERT INTO automation_rules(user_id,name,priority,trigger_event,conditions,actions)
 VALUES($1,'Remove commute',1,'on_enrichment_complete',$2::jsonb,$3::jsonb) RETURNING id::text`, owner,
		`[{"field":"gear_id","op":"neq","value":"`+bikeA+`"}]`, `[{"action":"remove_tag","params":{"tag_id":"`+tag+`"}}]`).Scan(&ruleID); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, bike := range []string{bikeA, bikeB, ""} {
		var id string
		if err := pool.QueryRow(ctx, `INSERT INTO activities(user_id,sport_type,started_at,start_location,end_location)
 VALUES($1,'cycling',now(),ST_SetSRID(ST_Point(12,11),4326),ST_SetSRID(ST_Point(14,13),4326)) RETURNING id::text`, owner).Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
		if bike != "" {
			if _, err := pool.Exec(ctx, `INSERT INTO activity_gear_assignments(user_id,activity_id,gear_id,role_key,source)VALUES($1,$2,$3,'primary','user')`, owner, id, bike); err != nil {
				t.Fatal(err)
			}
		}
	}
	rr := httptest.NewRecorder()
	h.ApplySingleRule(rr, ruleSafetyRequest(http.MethodPost, "/automation-rules/"+ruleID+"/apply?dry_run=true&compare=true", owner, ruleID, ""))
	var response struct {
		Matches    int `json:"total_matches"`
		Comparison struct {
			Added int `json:"added_count"`
		} `json:"comparison"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &response); err != nil || response.Matches != 2 || response.Comparison.Added != 1 {
		t.Fatalf("expected B and no assignment, with one new match: %s", rr.Body)
	}
	// The first rule creates the tag. Removing it in the next rule is
	// executable even if the tag was absent at the start of this phase.
	rr = httptest.NewRecorder()
	h.ApplyRules(rr, ruleSafetyRequest(http.MethodPost, "/automation-rules/apply?dry_run=true&compare=true", owner, "", ""))
	var combined struct {
		Comparison struct {
			Items []struct {
				Rule     string `json:"rule_id"`
				Activity string `json:"activity_id"`
				After    struct {
					Effects []struct {
						Executable bool `json:"executable"`
					} `json:"effects"`
				} `json:"after"`
			} `json:"items"`
		} `json:"comparison"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &combined); err != nil {
		t.Fatal(err)
	}
	executable := false
	for _, item := range combined.Comparison.Items {
		if item.Rule == ruleID && item.Activity == ids[2] && len(item.After.Effects) == 1 {
			executable = item.After.Effects[0].Executable
		}
	}
	if !executable {
		t.Fatalf("expected effective removal after commute match: %s", rr.Body)
	}
	all, err := h.DB.ListRules(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	for i, id := range ids {
		for range 2 {
			if err := h.ApplyRulesToActivity(ctx, id, owner, all, "on_enrichment_complete"); err != nil {
				t.Fatal(err)
			}
			var flag, cached, assigned bool
			if err := pool.QueryRow(ctx, `SELECT a.is_commute,COALESCE('Pendeln'=ANY(a.tags),false),EXISTS(SELECT FROM activity_tags WHERE activity_id=a.id AND tag_id=$2) FROM activities a WHERE a.id=$1`, id, tag).Scan(&flag, &cached, &assigned); err != nil {
				t.Fatal(err)
			}
			if flag != (i == 0) || cached != flag || assigned != flag {
				t.Errorf("bike %d flag=%v cached=%v assigned=%v", i, flag, cached, assigned)
			}
		}
	}
	var count int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM activity_tags WHERE tag_id=$1", tag).Scan(&count); err != nil || count != 1 {
		t.Fatalf("commute count %d %v", count, err)
	}
}

func TestRuleComparisonReadonlyPagesAndOwnership(t *testing.T) {
	pool := fusionTestPool(t)
	owner, other := insertTestUser(t, pool), insertTestUser(t, pool)
	h := newTestHandler(t, pool)
	h.DB.ReadonlyPool = testdb.OpenReadonly(t)
	ctx := t.Context()
	rule := ruleSafetyRule(t, pool, owner, true, nil, `[{"action":"notify","params":{"template":"Synthetic"}}]`)
	request := func(user, query string, status int) []byte {
		t.Helper()
		rr := httptest.NewRecorder()
		h.ApplySingleRule(rr, ruleSafetyRequest(http.MethodPost, "/automation-rules/"+rule+"/apply?"+query, user, rule, ""))
		if rr.Code != status {
			t.Fatalf("preview status %d, want %d: %s", rr.Code, status, rr.Body)
		}
		return rr.Body.Bytes()
	}
	request(other, "compare=true&dry_run=true", 404)
	request(owner, "compare=true", 400)
	for _, total := range []int{0, 500, 501} {
		if total > 0 {
			if _, err := pool.Exec(ctx, `INSERT INTO activities(user_id,sport_type,started_at,distance_m)
    SELECT $1,'cycling',now()-i*interval '1 minute',2000 FROM generate_series(1,$2::integer) i`, owner, map[int]int{500: 500, 501: 1}[total]); err != nil {
				t.Fatal(err)
			}
		}
		var result struct {
			Scanned    int               `json:"scanned_activities"`
			Total      int               `json:"total_activities"`
			Capped     bool              `json:"scan_capped"`
			Matches    []json.RawMessage `json:"matches"`
			Comparison struct {
				Changed   int               `json:"changed_count"`
				Items     []json.RawMessage `json:"items"`
				Truncated bool              `json:"truncated"`
			} `json:"comparison"`
		}
		raw := request(owner, "compare=true&dry_run=true&offset=498&limit=1", 200)
		if err := json.Unmarshal(raw, &result); err != nil {
			t.Fatal(err)
		}
		if result.Scanned != min(500, total) || result.Total != total || result.Capped != (total > 500) || result.Comparison.Changed != result.Scanned || result.Comparison.Truncated != (total > 499) || result.Matches == nil || result.Comparison.Items == nil || len(result.Matches) != min(1, total) || len(result.Comparison.Items) != min(1, total) {
			t.Fatalf("unexpected page %s", raw)
		}
	}
	var changed bool
	if err := pool.QueryRow(ctx, `SELECT times_applied<>0 OR last_evaluated_at IS NOT NULL OR EXISTS(SELECT FROM notifications WHERE user_id=$1 AND category='rule') FROM automation_rules WHERE user_id=$1 AND id=$2`, owner, rule).Scan(&changed); err != nil || changed {
		t.Fatalf("preview changed state: %v, %v", changed, err)
	}
}

func TestGearDeliveryNeedsOwnedCurrentPreview(t *testing.T) {
	pool := fusionTestPool(t)
	owner, other := insertTestUser(t, pool), insertTestUser(t, pool)
	h := newTestHandler(t, pool)
	h.DB.ReadonlyPool = testdb.OpenReadonly(t)
	ctx := t.Context()
	var id string
	if err := pool.QueryRow(ctx, `INSERT INTO automation_rules(user_id,name,trigger_event,is_active,conditions,actions)
 VALUES ($1,'Reminder','on_gear_usage_update',false,'[{"field":"gear_total_activities","op":"gte","value":0}]',
 '[{"action":"webhook","params":{"url":"https://hooks.example.com/private-path?token=private-value"}}]') RETURNING id::text`, owner).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO gear(user_id,name,type,scope)VALUES($1,'A','bike','bike'),($2,'B','bike','bike')`, owner, other); err != nil {
		t.Fatal(err)
	}
	invoke := func(user, query, body string, status int) []byte {
		t.Helper()
		rr := httptest.NewRecorder()
		if body != "" {
			h.SetGearDelivery(rr, ruleSafetyRequest(http.MethodPut, "/automation-rules/"+id+"/gear-delivery", user, id, body))
		} else {
			h.ApplySingleRule(rr, ruleSafetyRequest(http.MethodPost, "/automation-rules/"+id+"/apply"+query, user, id, ""))
		}
		if rr.Code != status {
			t.Fatalf("status %d, want %d: %s", rr.Code, status, rr.Body)
		}
		return rr.Body.Bytes()
	}
	invoke(owner, "", "", 409)
	invoke(owner, "?dry_run=true&compare=true", "", 400)
	preview := func(enabled bool) string {
		t.Helper()
		data := invoke(owner, "?dry_run=true", "", 200)
		var result struct {
			Digest  string `json:"definition_digest"`
			Total   int    `json:"total_gear"`
			Matches []struct {
				Enabled bool `json:"delivery_enabled"`
			} `json:"gear_matches"`
		}
		if err := json.Unmarshal(data, &result); err != nil || len(result.Digest) != 64 || result.Total != 1 || len(result.Matches) != 1 || result.Matches[0].Enabled != enabled || bytes.Contains(data, []byte("private-")) || !bytes.Contains(data, []byte("https://hooks.example.com")) {
			t.Fatalf("unexpected gear preview %s", data)
		}
		return `{"enabled":true,"definition_digest":"` + result.Digest + `"}`
	}
	approve := preview(false)
	invoke(other, "", approve, 404)
	invoke(owner, "", `{"enabled":true}`, 400)
	if _, err := pool.Exec(ctx, "UPDATE automation_rules SET priority=priority+1 WHERE id=$1", id); err != nil {
		t.Fatal(err)
	}
	invoke(owner, "", approve, 409)
	invoke(owner, "", preview(false), 200)
	preview(true)
	invoke(owner, "", `{"enabled":false}`, 200)
	preview(false)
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
		body := `{"name":"Weather","trigger_event":"on_import","conditions":[{"field":"` + field + `","op":"` + op + `","value":"` + tag + `"}],"actions":[{"action":"notify","params":{"template":"Test"}}]}`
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

func TestApplyRulesAndSingleRuleOverrideTagRemovalsAndAggregateCount(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	owner := insertTestUser(t, pool)
	h := newTestHandler(t, pool)

	customTag := ruleSafetyTag(t, pool, owner, "OverrideCustom", false)
	ruleID := ruleSafetyRule(t, pool, owner, true, nil, `[{"action":"add_tag","params":{"tag_id":"`+customTag+`"}}]`)
	if _, err := pool.Exec(ctx, `
		UPDATE automation_rules
		SET conditions = '[{"field":"distance_m","op":"gt","value":1000}]'::jsonb,
		    apply_retroactively = true
		WHERE id = $1`, ruleID); err != nil {
		t.Fatalf("update rule conditions: %v", err)
	}

	actIDs := make([]string, 2)
	for i := range 2 {
		if err := pool.QueryRow(ctx, `
			INSERT INTO activities (user_id, sport_type, started_at, distance_m)
			VALUES ($1, 'running', NOW() - ($2 * interval '1 hour'), 5000) RETURNING id::text`,
			owner, i,
		).Scan(&actIDs[i]); err != nil {
			t.Fatalf("insert activity %d: %v", i, err)
		}
		if _, err := pool.Exec(ctx,
			`INSERT INTO activity_tag_removals (activity_id, tag_id) VALUES ($1, $2)`,
			actIDs[i], customTag,
		); err != nil {
			t.Fatalf("insert removal %d: %v", i, err)
		}
	}

	assertPreview := func(path, ruleParam string, wantSuppressed bool, wantTotal int) {
		t.Helper()
		rr := httptest.NewRecorder()
		if ruleParam == "" {
			h.ApplyRules(rr, ruleSafetyRequest(http.MethodPost, path, owner, "", ""))
		} else {
			h.ApplySingleRule(rr, ruleSafetyRequest(http.MethodPost, path, owner, ruleParam, ""))
		}
		if rr.Code != http.StatusOK {
			t.Fatalf("POST %s status=%d body=%s", path, rr.Code, rr.Body.String())
		}
		var body struct {
			TotalMatches                        int `json:"total_matches"`
			SuppressedTagRemovalsTotal          int `json:"suppressed_tag_removals_total"`
			SuppressedTagRemovalActivitiesTotal int `json:"suppressed_tag_removal_activities_total"`
			Matches                             []struct {
				Rules []struct {
					Action     string `json:"action"`
					Suppressed bool   `json:"suppressed"`
				} `json:"rules"`
			} `json:"matches"`
		}
		if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
		if body.SuppressedTagRemovalsTotal != wantTotal || body.SuppressedTagRemovalActivitiesTotal != wantTotal {
			t.Fatalf("POST %s aggregate suppressed = (%d, %d), want (%d, %d)",
				path, body.SuppressedTagRemovalsTotal, body.SuppressedTagRemovalActivitiesTotal, wantTotal, wantTotal)
		}
		if body.TotalMatches != 2 || len(body.Matches) != 1 || len(body.Matches[0].Rules) != 1 || body.Matches[0].Rules[0].Action != "add_tag: OverrideCustom" {
			t.Fatalf("POST %s unexpected matches (limit=1): %s", path, rr.Body.String())
		}
		if got := body.Matches[0].Rules[0].Suppressed; got != wantSuppressed {
			t.Fatalf("POST %s suppressed=%v, want %v", path, got, wantSuppressed)
		}
	}

	// Paginated limit=1 still returns total=2 suppressed removals across all 2 activities.
	assertPreview("/api/v1/automation-rules/apply?dry_run=true&compare=true&limit=1", "", true, 2)
	assertPreview("/api/v1/automation-rules/apply?dry_run=true&compare=true&limit=1&override_tag_removals=true", "", false, 0)
	assertPreview("/api/v1/automation-rules/"+ruleID+"/apply?dry_run=true&compare=true&limit=1", ruleID, true, 2)
	assertPreview("/api/v1/automation-rules/"+ruleID+"/apply?dry_run=true&compare=true&limit=1&override_tag_removals=true", ruleID, false, 0)

	waitJobDone := func(jobID string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			var status string
			if err := pool.QueryRow(ctx, `SELECT status FROM background_jobs WHERE id = $1`, jobID).Scan(&status); err == nil {
				if status == "completed" || status == "failed" {
					if status != "completed" {
						t.Fatalf("job %s finished with status %q", jobID, status)
					}
					return
				}
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for job %s", jobID)
	}

	// Single-rule live apply with override_tag_removals=true restores tags and clears removals.
	rr := httptest.NewRecorder()
	h.ApplySingleRule(rr, ruleSafetyRequest(http.MethodPost, "/api/v1/automation-rules/"+ruleID+"/apply?override_tag_removals=true", owner, ruleID, ""))
	if rr.Code != http.StatusAccepted {
		t.Fatalf("ApplySingleRule live status=%d body=%s", rr.Code, rr.Body.String())
	}
	var jobResp struct {
		JobID string `json:"job_id"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &jobResp); err != nil || jobResp.JobID == "" {
		t.Fatalf("decode job_id: %v (%s)", err, rr.Body.String())
	}
	waitJobDone(jobResp.JobID)

	for _, actID := range actIDs {
		var linked, removalExists bool
		if err := pool.QueryRow(ctx, `
			SELECT EXISTS(SELECT 1 FROM activity_tags WHERE activity_id = $1 AND tag_id = $2),
			       EXISTS(SELECT 1 FROM activity_tag_removals WHERE activity_id = $1 AND tag_id = $2)`,
			actID, customTag,
		).Scan(&linked, &removalExists); err != nil {
			t.Fatal(err)
		}
		if !linked || removalExists {
			t.Fatalf("after ApplySingleRule override=true (%s): linked=%v removalExists=%v, want true/false", actID, linked, removalExists)
		}
	}

	// Re-remove manually and test ApplyRules bulk endpoint with override_tag_removals=true.
	if _, err := h.DB.UnassignActivitiesFromTag(ctx, customTag, owner, actIDs); err != nil {
		t.Fatalf("UnassignActivitiesFromTag: %v", err)
	}
	rr = httptest.NewRecorder()
	h.ApplyRules(rr, ruleSafetyRequest(http.MethodPost, "/api/v1/automation-rules/apply?override_tag_removals=true", owner, "", ""))
	if rr.Code != http.StatusAccepted {
		t.Fatalf("ApplyRules live status=%d body=%s", rr.Code, rr.Body.String())
	}
	jobResp.JobID = ""
	if err := json.Unmarshal(rr.Body.Bytes(), &jobResp); err != nil || jobResp.JobID == "" {
		t.Fatalf("decode ApplyRules job_id: %v (%s)", err, rr.Body.String())
	}
	waitJobDone(jobResp.JobID)

	for _, actID := range actIDs {
		var linked, removalExists bool
		if err := pool.QueryRow(ctx, `
			SELECT EXISTS(SELECT 1 FROM activity_tags WHERE activity_id = $1 AND tag_id = $2),
			       EXISTS(SELECT 1 FROM activity_tag_removals WHERE activity_id = $1 AND tag_id = $2)`,
			actID, customTag,
		).Scan(&linked, &removalExists); err != nil {
			t.Fatal(err)
		}
		if !linked || removalExists {
			t.Fatalf("after ApplyRules override=true (%s): linked=%v removalExists=%v, want true/false", actID, linked, removalExists)
		}
	}
}

func TestRuleVersionPreconditions(t *testing.T) {
	pool := fusionTestPool(t)
	owner := insertTestUser(t, pool)
	h := newTestHandler(t, pool)
	const path = "/api/v1/automation-rules"
	rr := httptest.NewRecorder()
	h.CreateRule(rr, ruleSafetyRequest(http.MethodPost, path, owner, "", `{"name":"First","conditions":`+ruleSafetyConditions+`,"actions":[{"action":"notify","params":{"template":"ok"}}]}`))
	var rule struct {
		ID      string
		Version int
	}
	if rr.Code != 201 || rr.Header().Get("ETag") != `"1"` || json.Unmarshal(rr.Body.Bytes(), &rule) != nil || rule.Version != 1 {
		t.Fatalf("create: %d %v %s", rr.Code, rr.Header(), rr.Body)
	}
	for _, tc := range []struct {
		headers        []string
		body           string
		status         int
		etag, contains string
	}{
		{[]string{`"1"`, `"2"`}, `{"name":"lost"}`, 400, "", "invalid_version"},
		{[]string{`"1"`}, `{"version":2,"name":"lost"}`, 400, "", "conflicting_version_constraint"},
		{[]string{`W/"1"`}, `{"version":1,"name":"Second"}`, 200, `"2"`, `"name":"Second"`},
		{[]string{`"1"`}, `{"is_active":false}`, 412, `"2"`, `"name":"Second"`},
		{nil, `{"version":1,"name":"lost"}`, 409, `"2"`, `"code":"version_conflict"`},
		{[]string{"*"}, `{"version":2,"is_active":false}`, 200, `"3"`, `"is_active":false`},
	} {
		req := ruleSafetyRequest(http.MethodPut, path+"/"+rule.ID, owner, rule.ID, tc.body)
		for _, header := range tc.headers {
			req.Header.Add("If-Match", header)
		}
		rr = httptest.NewRecorder()
		h.UpdateRule(rr, req)
		if rr.Code != tc.status || rr.Header().Get("ETag") != tc.etag || !bytes.Contains(rr.Body.Bytes(), []byte(tc.contains)) {
			t.Fatalf("%+v: %d %v %s", tc, rr.Code, rr.Header(), rr.Body)
		}
	}
	rr = httptest.NewRecorder()
	h.GetRule(rr, ruleSafetyRequest(http.MethodGet, path+"/"+rule.ID, owner, rule.ID, ""))
	if rr.Code != 200 || rr.Header().Get("ETag") != `"3"` || !bytes.Contains(rr.Body.Bytes(), []byte(`"name":"Second"`)) {
		t.Fatalf("reload: %d %v %s", rr.Code, rr.Header(), rr.Body)
	}
}
