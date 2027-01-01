package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

func TestPutMLUserSettingRejectsInvalidChatProfileContextWindow(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	userID := insertTestUser(t, pool)

	req := mlUserSettingRequest(userID, "chat_profile", []byte(`{"enabled":true,"base_profile":"custom","overrides":{"max_context_tokens":512}}`))
	rec := httptest.NewRecorder()
	h.PutMLUserSetting(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s, want 400", rec.Code, rec.Body.String())
	}
}

func TestPutMLUserSettingAcceptsValidChatProfileContextWindow(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	userID := insertTestUser(t, pool)

	req := mlUserSettingRequest(userID, "chat_profile", []byte(`{"enabled":true,"base_profile":"custom","overrides":{"max_context_tokens":16000}}`))
	rec := httptest.NewRecorder()
	h.PutMLUserSetting(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s, want 200", rec.Code, rec.Body.String())
	}
}

func TestValidateMLUserSettingChatProfileBoundsAndLegacyTolerance(t *testing.T) {
	validCases := []string{
		`{"enabled":true,"base_profile":"auto","overrides":{}}`,
		`{"enabled":true,"base_profile":"custom","overrides":{"max_context_tokens":null,"max_tools":12,"max_tools_per_turn":4,"tool_result_limit":20,"few_shot_count":0,"system_prompt_mode":"standard","history_messages":30,"max_response_tokens":16000,"temperature":0.5,"top_p":0.9,"presence_penalty":-0.5,"use_router":true,"enable_sql_agent":true,"top_k":40,"schema_mode":"filtered","sql_complexity":"simple","max_sql_retries":1,"reasoning_mode":"free"}}`,
		`{"enabled":true,"base_profile":"auto","capability_profile":""}`,
		`{"enabled":true,"base_profile":"auto","capability_profile":"tiny"}`,
		`{"enabled":true,"base_profile":"custom","capability_profile":"large","overrides":{"tool_exposure":"auto","max_hops":2}}`,
		`{"overrides":{"tool_exposure":"full","max_hops":16}}`,
		`{"overrides":{"tool_exposure":"index","use_router":false}}`,
		`{"overrides":{"tool_exposure":"domains","replay_turns":3}}`,
	}
	for _, raw := range validCases {
		var body any
		if err := json.Unmarshal([]byte(raw), &body); err != nil {
			t.Fatalf("unmarshal %s: %v", raw, err)
		}
		if err := validateMLUserSetting("chat_profile", body); err != nil {
			t.Fatalf("validateMLUserSetting(%s) = %v, want nil", raw, err)
		}
	}

	invalidCases := []string{
		`{"enabled":"yes"}`,
		`{"base_profile":"ultra"}`,
		`{"overrides":"not-an-object"}`,
		`{"overrides":{"max_tools":0}}`,
		`{"overrides":{"max_tools":31}}`,
		`{"overrides":{"max_tools_per_turn":6}}`,
		`{"overrides":{"tool_result_limit":2}}`,
		`{"overrides":{"few_shot_count":-1}}`,
		`{"overrides":{"system_prompt_mode":"verbose"}}`,
		`{"overrides":{"history_messages":4}}`,
		`{"overrides":{"history_messages":31}}`,
		`{"overrides":{"max_response_tokens":400}}`,
		`{"overrides":{"temperature":2.5}}`,
		`{"overrides":{"top_p":0}}`,
		`{"overrides":{"presence_penalty":3}}`,
		`{"overrides":{"use_router":"true"}}`,
		`{"capability_profile":"ultra"}`,
		`{"capability_profile":"auto"}`,
		`{"capability_profile":3}`,
		`{"overrides":{"tool_exposure":"router"}}`,
		`{"overrides":{"tool_exposure":""}}`,
		`{"overrides":{"tool_exposure":false}}`,
		`{"overrides":{"max_hops":1}}`,
		`{"overrides":{"max_hops":17}}`,
		`{"overrides":{"max_hops":6.5}}`,
		`{"overrides":{"max_hops":"8"}}`,
	}
	for _, raw := range invalidCases {
		var body any
		if err := json.Unmarshal([]byte(raw), &body); err != nil {
			t.Fatalf("unmarshal %s: %v", raw, err)
		}
		if err := validateMLUserSetting("chat_profile", body); err == nil {
			t.Fatalf("validateMLUserSetting(%s) = nil, want error", raw)
		}
	}
}

func TestValidateMLUserSettingSpeechLanguage(t *testing.T) {
	for _, language := range []any{"interface", "auto", "de", "it"} {
		if err := validateMLUserSetting("speech_language", language); err != nil {
			t.Errorf("%v: %v, want nil", language, err)
		}
	}
	for _, language := range []any{"", "xx", nil, 7.0, map[string]any{"language": "de"}} {
		if err := validateMLUserSetting("speech_language", language); err == nil {
			t.Errorf("%v was accepted", language)
		}
	}
	if !validMLUserSettingKeys["speech_language"] {
		t.Error("the key is not writable")
	}
}

func TestGetChatProfileDefaultsReturnsAutoMetadataWithoutKeyDecrypt(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	userID := insertTestUser(t, pool)

	// Seed tool_agent with ciphertext that cannot be decrypted (no encryption key configured)
	// to prove GetChatProfileDefaults never decrypts API keys.
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO llm_system_config (role, backend_type, api_base, model_name, api_key_enc, context_window, enabled, eval_status)
		VALUES ('tool_agent', 'openai_compat', 'https://api.example.test/v1', 'mistral-22b', 'not-valid-ciphertext', 32768, true, 'passed')
		ON CONFLICT (role) DO UPDATE SET
			backend_type = EXCLUDED.backend_type,
			api_base = EXCLUDED.api_base,
			model_name = EXCLUDED.model_name,
			api_key_enc = EXCLUDED.api_key_enc,
			context_window = EXCLUDED.context_window,
			enabled = EXCLUDED.enabled,
			eval_status = EXCLUDED.eval_status
	`); err != nil {
		t.Fatalf("seed tool_agent: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/settings/ml/chat-profile-defaults", nil)
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID))
	rec := httptest.NewRecorder()
	h.GetChatProfileDefaults(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s, want 200", rec.Code, rec.Body.String())
	}
	var got agent.ProfileDefaults
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if got.DefaultProfile != "auto" {
		t.Fatalf("default_profile = %q, want auto", got.DefaultProfile)
	}
	if got.AutoResolvedProfile != "medium" {
		t.Fatalf("auto_resolved_profile = %q, want medium", got.AutoResolvedProfile)
	}
	if got.ActiveContextWindow == nil || *got.ActiveContextWindow != 32768 {
		t.Fatalf("active_context_window = %v, want 32768", got.ActiveContextWindow)
	}
	if got.AutoBudgetProfile != "medium" ||
		got.BudgetProfile != "medium" || got.BudgetResolvedFrom != agent.ProfileSourceContextWindow ||
		got.CapabilityProfile != "medium" || got.CapabilityResolvedFrom != agent.ProfileSourceModelName {
		t.Fatalf("profile axes = %+v, want medium budget from context_window and medium capability from model_name", got)
	}
}

func TestGetChatProfileDefaultsResolvesAxesFromWindowAndStoredChoice(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	userID := insertTestUser(t, pool)
	ctx := context.Background()

	// A large model name with a small configured window: budget follows the
	// window, capability follows the user's stored choice.
	if _, err := pool.Exec(ctx, `
		INSERT INTO llm_system_config (role, backend_type, api_base, model_name, api_key_enc, context_window, enabled, eval_status)
		VALUES ('tool_agent', 'openai_compat', 'https://api.example.test/v1', 'gemini-2.5-flash', NULL, 8000, true, 'passed')
		ON CONFLICT (role) DO UPDATE SET
			backend_type = EXCLUDED.backend_type,
			api_base = EXCLUDED.api_base,
			model_name = EXCLUDED.model_name,
			api_key_enc = EXCLUDED.api_key_enc,
			context_window = EXCLUDED.context_window,
			enabled = EXCLUDED.enabled,
			eval_status = EXCLUDED.eval_status
	`); err != nil {
		t.Fatalf("seed tool_agent: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO ml_user_settings (user_id, setting_key, value_json)
		VALUES ($1, 'chat_profile', '{"enabled":true,"base_profile":"custom","capability_profile":"medium","overrides":{"tool_exposure":"auto"}}')
	`, userID); err != nil {
		t.Fatalf("seed chat_profile: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/settings/ml/chat-profile-defaults", nil)
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID))
	rec := httptest.NewRecorder()
	h.GetChatProfileDefaults(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s, want 200", rec.Code, rec.Body.String())
	}
	var raw map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	want := map[string]any{
		"auto_resolved_profile":    "large",
		"auto_budget_profile":      "small",
		"budget_profile":           "small",
		"budget_resolved_from":     "context_window",
		"capability_profile":       "medium",
		"capability_resolved_from": "user_override",
		"active_context_window":    float64(8000),
	}
	for key, value := range want {
		if raw[key] != value {
			t.Fatalf("%s = %v, want %v (body=%s)", key, raw[key], value, rec.Body.String())
		}
	}
	presets, ok := raw["presets"].(map[string]any)
	if !ok {
		t.Fatalf("presets missing: %s", rec.Body.String())
	}
	small, ok := presets["small"].(map[string]any)
	if !ok || small["tool_exposure"] != "auto" || small["max_hops"] != float64(6) || small["replay_turns"] != float64(1) {
		t.Fatalf("small preset = %v, want tool_exposure auto, max_hops 6, replay_turns 1", presets["small"])
	}
}

func mlUserSettingRequest(userID, key string, body []byte) *http.Request {
	req := httptest.NewRequest(http.MethodPut, "/settings/ml/user/"+key, bytes.NewReader(body))
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID))
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("key", key)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	return req
}
