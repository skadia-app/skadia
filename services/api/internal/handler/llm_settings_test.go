package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func testPublicLLMEndpointPolicy() *model.LLMEndpointPolicy {
	return (&model.LLMEndpointPolicy{}).WithLookupHost(func(context.Context, string) ([]string, error) {
		return []string{"93.184.216.34"}, nil
	})
}

func TestPutLLMConfigRoleAcceptsExplicitRoleAndRejectsLegacyDefault(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	h.Config = &HandlerConfig{LLMEndpointPolicy: testPublicLLMEndpointPolicy()}
	if _, err := pool.Exec(context.Background(), `UPDATE llm_system_config SET api_key_enc = NULL WHERE role = 'tool_agent'`); err != nil {
		t.Fatalf("clear previous key state: %v", err)
	}

	body := []byte(`{"backend_type":"llama_server","api_base":"http://llm.example/v1","model_name":"tool-model","context_window":16000,"api_key_state":"unchanged","enabled":true}`)
	req := llmRoleRequest(t, http.MethodPut, "/admin/llm-config/tool_agent", "tool_agent", body)
	rec := httptest.NewRecorder()
	h.PutLLMConfigRole(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("tool_agent status = %d body=%s, want 200", rec.Code, rec.Body.String())
	}
	configs, err := h.DB.GetLLMSystemConfig(context.Background())
	if err != nil {
		t.Fatalf("GetLLMSystemConfig: %v", err)
	}
	var toolConfig *model.LLMSystemConfig
	for i := range configs {
		if configs[i].Role == model.LLMRoleToolAgent {
			toolConfig = &configs[i]
			break
		}
	}
	if toolConfig == nil {
		t.Fatal("tool_agent config not found")
	}
	if toolConfig.EvalStatus != model.LLMEvalStatusUntested {
		t.Fatalf("eval status = %q, want honest untested after saving active config", toolConfig.EvalStatus)
	}
	if toolConfig.ContextWindow == nil || *toolConfig.ContextWindow != 16000 {
		t.Fatalf("context_window = %#v, want 16000", toolConfig.ContextWindow)
	}

	req = llmRoleRequest(t, http.MethodPut, "/admin/llm-config/default", "default", body)
	rec = httptest.NewRecorder()
	h.PutLLMConfigRole(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("default status = %d body=%s, want 400", rec.Code, rec.Body.String())
	}
}

func TestPutLLMConfigRoleRejectsInvalidContextWindow(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	h.Config = &HandlerConfig{}

	body := []byte(`{"backend_type":"llama_server","api_base":"http://llm.example/v1","model_name":"tool-model","context_window":512,"api_key_state":"unchanged","enabled":true}`)
	req := llmRoleRequest(t, http.MethodPut, "/admin/llm-config/tool_agent", "tool_agent", body)
	rec := httptest.NewRecorder()
	h.PutLLMConfigRole(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s, want 400 for invalid context_window", rec.Code, rec.Body.String())
	}
}

func TestPutLLMConfigRolePreservesContextWindowWhenOmitted(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	h.Config = &HandlerConfig{LLMEndpointPolicy: testPublicLLMEndpointPolicy()}
	ctx := context.Background()

	if _, err := pool.Exec(ctx, `
		INSERT INTO llm_system_config (role, backend_type, api_base, model_name, context_window, enabled)
		VALUES ('tool_agent', 'llama_server', 'http://llm.example/v1', 'tool-model', 16000, true)
		ON CONFLICT (role) DO UPDATE SET
			backend_type = EXCLUDED.backend_type,
			api_base = EXCLUDED.api_base,
			model_name = EXCLUDED.model_name,
			context_window = EXCLUDED.context_window,
			enabled = EXCLUDED.enabled
	`); err != nil {
		t.Fatalf("seed system config: %v", err)
	}

	body := []byte(`{"backend_type":"llama_server","api_base":"http://llm.example/v1","model_name":"tool-model","api_key_state":"unchanged","enabled":true}`)
	req := llmRoleRequest(t, http.MethodPut, "/admin/llm-config/tool_agent", "tool_agent", body)
	rec := httptest.NewRecorder()
	h.PutLLMConfigRole(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s, want 200", rec.Code, rec.Body.String())
	}

	var contextWindow int
	if err := pool.QueryRow(ctx, `SELECT context_window FROM llm_system_config WHERE role = 'tool_agent'`).Scan(&contextWindow); err != nil {
		t.Fatalf("query context_window: %v", err)
	}
	if contextWindow != 16000 {
		t.Fatalf("context_window = %d, want preserved 16000", contextWindow)
	}
}

func TestPutLLMConfigRoleRejectsUnsupportedBackendType(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	h.Config = &HandlerConfig{}

	body := []byte(`{"backend_type":"bedrock","api_base":"https://bedrock.example/v1","model_name":"claude","api_key_state":"unchanged","enabled":true}`)
	req := llmRoleRequest(t, http.MethodPut, "/admin/llm-config/tool_agent", "tool_agent", body)
	rec := httptest.NewRecorder()
	h.PutLLMConfigRole(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s, want 400 for unsupported direct backend", rec.Code, rec.Body.String())
	}
}

func TestPutLLMConfigRoleAcceptsAnthropicAndGeminiPaths(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	h.Config = &HandlerConfig{Secrets: testSecrets, LLMEndpointPolicy: testPublicLLMEndpointPolicy()}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `UPDATE llm_system_config SET api_key_enc = NULL WHERE role IN ('tool_agent', 'vision')`)
	})

	// Anthropic native backend
	body := []byte(`{"backend_type":"anthropic","api_base":"https://api.anthropic.com","model_name":"claude-test","api_key_state":"set","api_key":"sk-ant-1","enabled":true}`)
	req := llmRoleRequest(t, http.MethodPut, "/admin/llm-config/tool_agent", "tool_agent", body)
	rec := httptest.NewRecorder()
	h.PutLLMConfigRole(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("anthropic save status = %d body=%s, want 200", rec.Code, rec.Body.String())
	}

	// Google AI Studio /v1beta/openai path
	geminiBody := []byte(`{"backend_type":"openai","api_base":"https://generativelanguage.googleapis.com/v1beta/openai/","model_name":"gemini-test","api_key_state":"set","api_key":"AIza-test","enabled":true}`)
	req = llmRoleRequest(t, http.MethodPut, "/admin/llm-config/vision", "vision", geminiBody)
	rec = httptest.NewRecorder()
	h.PutLLMConfigRole(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("gemini save status = %d body=%s, want 200", rec.Code, rec.Body.String())
	}

	var storedBase string
	if err := pool.QueryRow(context.Background(), `SELECT api_base FROM llm_system_config WHERE role = 'vision'`).Scan(&storedBase); err != nil {
		t.Fatalf("query vision api_base: %v", err)
	}
	if storedBase != "https://generativelanguage.googleapis.com/v1beta/openai" {
		t.Fatalf("vision api_base = %q, want normalized /v1beta/openai", storedBase)
	}
	for role, want := range map[string]string{"tool_agent": "sk-ant-1", "vision": "AIza-test"} {
		cfg, enc, err := h.DB.GetLLMRole(t.Context(), role)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := model.OpenLLMKey(testSecrets, cfg, enc); err != nil || got != want {
			t.Errorf("stored key of %s: %q, %v", role, got, err)
		}
	}

	h.Config.Secrets = nil
	rec = httptest.NewRecorder()
	h.PutLLMConfigRole(rec, llmRoleRequest(t, http.MethodPut, "/admin/llm-config/vision", "vision", geminiBody))
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "ENCRYPTION_KEY") {
		t.Errorf("saving without a key: got %d %s", rec.Code, rec.Body.String())
	}
}

func TestPutLLMConfigRoleNormalizesOllamaExecutionBaseBeforeStorage(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	h.Config = &HandlerConfig{}
	if _, err := pool.Exec(context.Background(), `UPDATE llm_system_config SET api_key_enc = NULL WHERE role = 'tool_agent'`); err != nil {
		t.Fatalf("clear previous key state: %v", err)
	}

	body := []byte(`{"backend_type":"ollama","api_base":"http://ollama:11434","model_name":"qwen3:8b","api_key_state":"unchanged","enabled":true}`)
	req := llmRoleRequest(t, http.MethodPut, "/admin/llm-config/tool_agent", "tool_agent", body)
	rec := httptest.NewRecorder()
	h.PutLLMConfigRole(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s, want 200", rec.Code, rec.Body.String())
	}

	var apiBase string
	if err := pool.QueryRow(context.Background(), `SELECT api_base FROM llm_system_config WHERE role = 'tool_agent'`).Scan(&apiBase); err != nil {
		t.Fatalf("query api_base: %v", err)
	}
	if apiBase != "http://ollama:11434/v1" {
		t.Fatalf("stored api_base = %q, want OpenAI-compatible Ollama execution base", apiBase)
	}
}

func TestPutLLMConfigRoleRejectsImplicitKeyCarryAcrossProviderBaseChange(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	h.Config = &HandlerConfig{LLMEndpointPolicy: testPublicLLMEndpointPolicy()}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `UPDATE llm_system_config SET api_key_enc = NULL WHERE role = 'tool_agent'`)
	})

	if _, err := pool.Exec(context.Background(), `
		INSERT INTO llm_system_config (role, backend_type, api_base, model_name, api_key_enc, enabled)
		VALUES ('tool_agent', 'openai', 'https://api.openai.com/v1', 'old-model', 'encrypted-key', true)
		ON CONFLICT (role) DO UPDATE SET
			backend_type = EXCLUDED.backend_type,
			api_base = EXCLUDED.api_base,
			model_name = EXCLUDED.model_name,
			api_key_enc = EXCLUDED.api_key_enc,
			enabled = EXCLUDED.enabled
	`); err != nil {
		t.Fatalf("seed system config: %v", err)
	}

	body := []byte(`{"backend_type":"llama_server","api_base":"https://llm.example/v1","model_name":"new-model","api_key_state":"unchanged","enabled":true}`)
	req := llmRoleRequest(t, http.MethodPut, "/admin/llm-config/tool_agent", "tool_agent", body)
	rec := httptest.NewRecorder()
	h.PutLLMConfigRole(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s, want 400 for implicit key carry", rec.Code, rec.Body.String())
	}
}

func TestPutLLMConfigRoleRejectsClearWithAPIKey(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	h.Config = &HandlerConfig{}

	body := []byte(`{"backend_type":"llama_server","api_base":"https://llm.example/v1","model_name":"tool-model","api_key_state":"clear","api_key":"new-key","enabled":true}`)
	req := llmRoleRequest(t, http.MethodPut, "/admin/llm-config/tool_agent", "tool_agent", body)
	rec := httptest.NewRecorder()
	h.PutLLMConfigRole(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s, want 400 for clear plus api_key", rec.Code, rec.Body.String())
	}
}

func TestPutLLMConfigRoleRejectsDisabledRoleWithAPIKey(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	h.Config = &HandlerConfig{}

	body := []byte(`{"backend_type":"disabled","api_key_state":"set","api_key":"hidden-key","enabled":false}`)
	req := llmRoleRequest(t, http.MethodPut, "/admin/llm-config/tool_agent", "tool_agent", body)
	rec := httptest.NewRecorder()
	h.PutLLMConfigRole(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s, want 400 for disabled role with api_key", rec.Code, rec.Body.String())
	}
}

func TestPutLLMConfigRoleRejectsDefaultBlockedLiteLLMAPIBase(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	h.Config = &HandlerConfig{}

	body := []byte(`{"backend_type":"openai","api_base":"http://litellm:4000/v1","model_name":"tool-model","api_key_state":"unchanged","enabled":true}`)
	req := llmRoleRequest(t, http.MethodPut, "/admin/llm-config/tool_agent", "tool_agent", body)
	rec := httptest.NewRecorder()
	h.PutLLMConfigRole(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s, want 400 for blocked litellm host", rec.Code, rec.Body.String())
	}
}

func TestPatchLLMUserConfigRejectsUnevaluatedOverride(t *testing.T) {
	pool := fusionTestPool(t)
	userID := insertTestUser(t, pool)
	h := newTestHandler(t, pool)

	ctx := context.Background()
	evalReport := map[string]any{
		"identity": map[string]any{
			"role": "tool_agent", "backend_type": "llama_server", "api_base_host": "llm.example", "model_name": "system-model",
			"suite_id": model.LLMEvalSuiteID, "suite_hash": model.LLMEvalSuiteHash,
		},
		"model_evals": []map[string]string{},
	}
	raw, err := json.Marshal(evalReport)
	if err != nil {
		t.Fatalf("marshal eval report: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO llm_system_config (role, backend_type, api_base, model_name, enabled, eval_status, eval_report)
		VALUES ('tool_agent', 'llama_server', 'http://llm.example/v1', 'system-model', true, 'passed', $1::jsonb)
		ON CONFLICT (role) DO UPDATE SET
			backend_type = EXCLUDED.backend_type,
			api_base = EXCLUDED.api_base,
					model_name = EXCLUDED.model_name,
					context_window = NULL,
					api_key_enc = NULL,
				enabled = EXCLUDED.enabled,
				eval_status = EXCLUDED.eval_status,
				eval_report = EXCLUDED.eval_report
	`, string(raw)); err != nil {
		t.Fatalf("seed system config: %v", err)
	}

	req := llmUserRequest(t, userID, []byte(`{"role":"tool_agent","model_name":"unevaluated-model"}`))
	rec := httptest.NewRecorder()
	h.PatchLLMUserConfig(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s, want 400", rec.Code, rec.Body.String())
	}
}

func TestPatchLLMUserConfigAcceptsEvaluatedOverride(t *testing.T) {
	pool := fusionTestPool(t)
	userID := insertTestUser(t, pool)
	h := newTestHandler(t, pool)

	evalReport := map[string]any{
		"identity": map[string]any{
			"role": "tool_agent", "backend_type": "llama_server", "api_base_host": "llm.example", "model_name": "system-model",
			"suite_id": model.LLMEvalSuiteID, "suite_hash": model.LLMEvalSuiteHash,
		},
		"model_evals": []map[string]string{{
			"role": "tool_agent", "backend_type": "llama_server", "api_base_host": "llm.example", "model_name": "user-model", "status": "passed",
			"suite_id": model.LLMEvalSuiteID, "suite_hash": model.LLMEvalSuiteHash,
		}},
	}
	raw, err := json.Marshal(evalReport)
	if err != nil {
		t.Fatalf("marshal eval report: %v", err)
	}
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO llm_system_config (role, backend_type, api_base, model_name, enabled, eval_status, eval_report)
		VALUES ('tool_agent', 'llama_server', 'http://llm.example/v1', 'system-model', true, 'passed', $1::jsonb)
		ON CONFLICT (role) DO UPDATE SET
				backend_type = EXCLUDED.backend_type,
				api_base = EXCLUDED.api_base,
					model_name = EXCLUDED.model_name,
					context_window = NULL,
					api_key_enc = NULL,
				enabled = EXCLUDED.enabled,
				eval_status = EXCLUDED.eval_status,
				eval_report = EXCLUDED.eval_report
	`, string(raw)); err != nil {
		t.Fatalf("seed system config: %v", err)
	}

	req := llmUserRequest(t, userID, []byte(`{"role":"tool_agent","model_name":"user-model"}`))
	rec := httptest.NewRecorder()
	h.PatchLLMUserConfig(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s, want 200", rec.Code, rec.Body.String())
	}

	configs, err := h.DB.GetLLMUserConfig(context.Background(), userID)
	if err != nil {
		t.Fatalf("GetLLMUserConfig: %v", err)
	}
	if len(configs) != 1 || configs[0].ModelName == nil || *configs[0].ModelName != "user-model" {
		t.Fatalf("configs = %#v, want saved user-model override", configs)
	}
}

func TestGetLLMConfigReturnsEvalFieldsAndKeyPresence(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)

	if _, err := pool.Exec(context.Background(), `
		INSERT INTO llm_system_config (role, backend_type, enabled, capability_flags, eval_status, eval_report, api_key_enc)
		VALUES ('document_extract', 'disabled', false, ARRAY['document_extract'], 'waived', '{"admin_reason":"manual"}'::jsonb, 'encrypted')
		ON CONFLICT (role) DO UPDATE SET
			backend_type = EXCLUDED.backend_type,
			enabled = EXCLUDED.enabled,
			capability_flags = EXCLUDED.capability_flags,
			eval_status = EXCLUDED.eval_status,
			eval_report = EXCLUDED.eval_report,
			api_key_enc = EXCLUDED.api_key_enc
	`); err != nil {
		t.Fatalf("seed system config: %v", err)
	}

	rec := httptest.NewRecorder()
	h.GetLLMConfig(rec, httptest.NewRequest(http.MethodGet, "/admin/llm-config", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s, want 200", rec.Code, rec.Body.String())
	}
	var configs []model.LLMSystemConfig
	if err := json.NewDecoder(rec.Body).Decode(&configs); err != nil {
		t.Fatalf("decode: %v", err)
	}
	var found *model.LLMSystemConfig
	for i := range configs {
		if configs[i].Role == "document_extract" {
			found = &configs[i]
			break
		}
	}
	if found == nil {
		t.Fatal("document_extract config not returned")
	}
	if found.EvalStatus != model.LLMEvalStatusWaived || len(found.CapabilityFlags) != 1 || found.CapabilityFlags[0] != "document_extract" || !found.HasAPIKey {
		t.Fatalf("document_extract = %#v, want eval/capability/key fields", found)
	}
}

func TestPatchLLMConfigEvalWaiverRequiresAdminReason(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)

	req := llmRoleRequest(t, http.MethodPatch, "/admin/llm-config/tool_agent/eval-waiver", "tool_agent", []byte(`{"admin_reason":"  "}`))
	rec := httptest.NewRecorder()
	h.PatchLLMConfigEvalWaiver(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s, want 400", rec.Code, rec.Body.String())
	}
}

func legacyLLMFailureIdentity(name string) model.LLMEvalIdentity {
	return model.LLMEvalIdentity{
		Role: model.LLMRoleToolAgent, BackendType: model.LLMBackendLlamaServer, APIBaseHost: "llm.example",
		ModelName: name, SuiteID: model.LLMEvalSuiteID, SuiteHash: model.LLMEvalSuiteHash,
	}
}

func TestPatchLLMConfigEvalWaiverStoresReasonAndPreservesFailedCases(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	h.Config = &HandlerConfig{LLMContextWindow: 8000}

	if _, err := pool.Exec(context.Background(), `
		INSERT INTO llm_system_config (role, backend_type, api_base, model_name, enabled, eval_status, eval_report)
		VALUES ('tool_agent', 'llama_server', 'http://llm.example/v1', 'candidate-model', true, 'failed', $1::jsonb)
			ON CONFLICT (role) DO UPDATE SET
				backend_type = EXCLUDED.backend_type,
				api_base = EXCLUDED.api_base,
				model_name = EXCLUDED.model_name,
				api_key_enc = NULL,
				context_window = NULL,
				reasoning_effort = NULL,
				enabled = EXCLUDED.enabled,
				eval_status = EXCLUDED.eval_status,
				eval_report = EXCLUDED.eval_report
	`, map[string]any{"failed_cases": []string{"tool"}, "identity": legacyLLMFailureIdentity("candidate-model")}); err != nil {
		t.Fatalf("seed system config: %v", err)
	}

	req := llmRoleRequest(t, http.MethodPatch, "/admin/llm-config/tool_agent/eval-waiver", "tool_agent", []byte(`{"admin_reason":"Temporary local validation while eval service is offline"}`))
	rec := httptest.NewRecorder()
	h.PatchLLMConfigEvalWaiver(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s, want 200", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "litellm") {
		t.Fatalf("body = %s, must not contain legacy litellm fields", rec.Body.String())
	}

	configs, err := h.DB.GetLLMSystemConfig(context.Background())
	if err != nil {
		t.Fatalf("GetLLMSystemConfig: %v", err)
	}
	var got *model.LLMSystemConfig
	for i := range configs {
		if configs[i].Role == model.LLMRoleToolAgent {
			got = &configs[i]
			break
		}
	}
	if got == nil {
		t.Fatal("tool_agent config not found")
	}
	if got.EvalStatus != model.LLMEvalStatusWaived {
		t.Fatalf("eval status = %q, want waived", got.EvalStatus)
	}
	if reason, _ := got.EvalReport["admin_reason"].(string); reason == "" {
		t.Fatalf("eval report = %#v, want admin_reason", got.EvalReport)
	}
	failedCases, _ := got.EvalReport["failed_cases"].([]any)
	if len(failedCases) != 1 || failedCases[0] != "tool" {
		t.Fatalf("failed_cases = %#v, want preserved failed_cases", got.EvalReport["failed_cases"])
	}
	identity, _ := got.EvalReport["identity"].(map[string]any)
	if _, rewroteWindow := identity["context_window"]; rewroteWindow || !got.EvalGatePassedWithFallback(8000) {
		t.Fatalf("legacy identity changed or no longer accepted: %v", identity)
	}
	if identity["api_base_host"] != "llm.example" || identity["model_name"] != "candidate-model" {
		t.Fatalf("eval report identity = %#v, want current config identity", got.EvalReport["identity"])
	}
}

func TestPatchLLMConfigEvalWaiverRejectsNonFailedRole(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	h.Config = &HandlerConfig{}

	if _, err := pool.Exec(context.Background(), `
		INSERT INTO llm_system_config (role, backend_type, api_base, model_name, enabled, eval_status, eval_report)
		VALUES ('tool_agent', 'llama_server', 'http://llm.example/v1', 'candidate-model', true, 'untested', '{}'::jsonb)
		ON CONFLICT (role) DO UPDATE SET
			eval_status = EXCLUDED.eval_status,
			eval_report = EXCLUDED.eval_report,
			enabled = EXCLUDED.enabled
	`); err != nil {
		t.Fatalf("seed system config: %v", err)
	}

	req := llmRoleRequest(t, http.MethodPatch, "/admin/llm-config/tool_agent/eval-waiver", "tool_agent", []byte(`{"admin_reason":"not needed"}`))
	rec := httptest.NewRecorder()
	h.PatchLLMConfigEvalWaiver(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s, want 400 for waiving untested role", rec.Code, rec.Body.String())
	}
}

func TestResolveAdminLLMKeyEnforcesSameOriginGuard(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	h.Config = &HandlerConfig{Secrets: testSecrets}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `UPDATE llm_system_config SET api_key_enc = NULL WHERE role = 'tool_agent'`)
	})

	place, err := model.LLMKeyBinding("tool_agent", model.LLMBackendOpenAI, new("https://api.openai.com/v1"))
	if err != nil {
		t.Fatal(err)
	}
	enc, err := testSecrets.Seal(place, "stored-secret-key")
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO llm_system_config (role, backend_type, api_base, model_name, api_key_enc, enabled)
		VALUES ('tool_agent', 'openai', 'https://api.openai.com/v1', 'gpt-test', $1, true)
		ON CONFLICT (role) DO UPDATE SET
			backend_type = EXCLUDED.backend_type,
			api_base = EXCLUDED.api_base,
			model_name = EXCLUDED.model_name,
			api_key_enc = EXCLUDED.api_key_enc,
			enabled = EXCLUDED.enabled
	`, enc); err != nil {
		t.Fatalf("seed system config: %v", err)
	}

	// Same role + backend + canonical api_base -> reuses stored key
	got, err := h.resolveAdminLLMKey(context.Background(), "tool_agent", model.LLMBackendOpenAI, "https://api.openai.com/v1", nil)
	if err != nil {
		t.Fatalf("resolveAdminLLMKey matching: %v", err)
	}
	if got != "stored-secret-key" {
		t.Fatalf("got = %q, want stored-secret-key", got)
	}

	// Different api_base -> MUST NOT leak stored key
	got, err = h.resolveAdminLLMKey(context.Background(), "tool_agent", model.LLMBackendOpenAI, "https://attacker.example/v1", nil)
	if err != nil {
		t.Fatalf("resolveAdminLLMKey cross-base: %v", err)
	}
	if got != "" {
		t.Fatalf("cross-base leaked stored key %q, want empty", got)
	}

	// Different backend_type -> MUST NOT leak stored key
	got, err = h.resolveAdminLLMKey(context.Background(), "tool_agent", model.LLMBackendAnthropic, "https://api.openai.com/v1", nil)
	if err != nil {
		t.Fatalf("resolveAdminLLMKey cross-backend: %v", err)
	}
	if got != "" {
		t.Fatalf("cross-backend leaked stored key %q, want empty", got)
	}
}

func TestLLMConnectionReturnsStructuredMessageCodes(t *testing.T) {
	h := &Handler{}
	body := []byte(`{"backend_type":"openai","api_base":"https://llm.invalid/v1","model_name":"tool-model"}`)
	req := httptest.NewRequest(http.MethodPost, "/admin/llm-config/test", bytes.NewReader(body))
	rec := httptest.NewRecorder()

	h.TestLLMConnection(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s, want 200", rec.Code, rec.Body.String())
	}
	var got struct {
		Success     bool   `json:"success"`
		Message     string `json:"message"`
		MessageCode string `json:"message_code"`
		Warning     string `json:"warning"`
		WarningCode string `json:"warning_code"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if got.MessageCode != "connection_failed" {
		t.Fatalf("message_code = %q, want connection_failed; body=%s", got.MessageCode, rec.Body.String())
	}
	if strings.Contains(got.Message, "Verbindung fehlgeschlagen") || strings.Contains(got.Warning, "localhost wurde") {
		t.Fatalf("response contains localized backend text: %#v", got)
	}
}

func TestLLMConnectionReturnsStructuredInvalidURLCode(t *testing.T) {
	h := &Handler{}
	body := []byte(`{"backend_type":"openai","api_base":"http://[::1","model_name":"tool-model"}`)
	req := httptest.NewRequest(http.MethodPost, "/admin/llm-config/test", bytes.NewReader(body))
	rec := httptest.NewRecorder()

	h.TestLLMConnection(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s, want 200", rec.Code, rec.Body.String())
	}
	var got struct {
		Message     string `json:"message"`
		MessageCode string `json:"message_code"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if got.MessageCode != "invalid_url" {
		t.Fatalf("message_code = %q, want invalid_url; body=%s", got.MessageCode, rec.Body.String())
	}
	if strings.Contains(got.Message, "Ungueltige URL") || strings.Contains(got.Message, "Ungültige URL") {
		t.Fatalf("response contains localized backend text: %#v", got)
	}
}

func TestLLMConnectionReturnsStructuredLocalhostRewriteWarning(t *testing.T) {
	h := &Handler{}
	body := []byte(`{"backend_type":"llama_server","api_base":"http://localhost:8000","model_name":"tool-model"}`)
	req := httptest.NewRequest(http.MethodPost, "/admin/llm-config/test", bytes.NewReader(body))
	rec := httptest.NewRecorder()

	h.TestLLMConnection(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s, want 200", rec.Code, rec.Body.String())
	}
	var got struct {
		Warning     string `json:"warning"`
		WarningCode string `json:"warning_code"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if got.WarningCode != "localhost_rewritten_for_container" {
		t.Fatalf("warning_code = %q, want localhost_rewritten_for_container; body=%s", got.WarningCode, rec.Body.String())
	}
	if strings.Contains(got.Warning, "localhost wurde") {
		t.Fatalf("response contains localized backend warning: %#v", got)
	}
}

func TestPutLLMConfigRoleRejectsUnresolvableHost(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	h.Config = &HandlerConfig{
		LLMEndpointPolicy: (&model.LLMEndpointPolicy{}).WithLookupHost(func(context.Context, string) ([]string, error) {
			return nil, errors.New("no such host")
		}),
	}

	body := []byte(`{"backend_type":"openai","api_base":"https://unresolvable.example.invalid/v1","model_name":"m1","api_key_state":"unchanged","enabled":true}`)
	req := llmRoleRequest(t, http.MethodPut, "/admin/llm-config/tool_agent", "tool_agent", body)
	rec := httptest.NewRecorder()
	h.PutLLMConfigRole(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s, want 400 for unresolvable host", rec.Code, rec.Body.String())
	}
}

func TestPostLLMModelsRejectsBlockedEndpointAndGetNeverReusesStoredKey(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	h.Config = &HandlerConfig{Secrets: testSecrets}

	// POST rejects blocked internal endpoint before making outbound calls.
	body := []byte(`{"role":"tool_agent","backend_type":"openai","api_base":"http://169.254.169.254/v1"}`)
	req := httptest.NewRequest(http.MethodPost, "/admin/llm-config/models", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	h.PostLLMModels(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("PostLLMModels blocked URL status = %d body=%s, want 400", rec.Code, rec.Body.String())
	}

	// GET rejects blocked endpoint and never accepts or reuses stored credentials.
	getReq := httptest.NewRequest(http.MethodGet, "/admin/llm-config/models?backend=openai&api_base=http://[::ffff:a9fe:a9fe]/v1", nil)
	getRec := httptest.NewRecorder()
	h.GetLLMModels(getRec, getReq)
	if getRec.Code != http.StatusBadRequest {
		t.Fatalf("GetLLMModels blocked URL status = %d body=%s, want 400", getRec.Code, getRec.Body.String())
	}
}

func TestGetLLMUserOptionsAndPatchNormalization(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	h.Config = &HandlerConfig{LLMContextWindow: 8000}
	userID := insertTestUser(t, pool)

	reportRaw, err := json.Marshal(map[string]any{
		"model_evals": []any{
			map[string]any{
				"status": model.LLMEvalStatusPassed,
				"identity": map[string]any{
					"role":           model.LLMRoleToolAgent,
					"backend_type":   model.LLMBackendOpenAI,
					"api_base_host":  "api.example.test",
					"api_base_path":  "/v1",
					"model_name":     "approved-alt",
					"context_window": 32000,
					"suite_id":       model.LLMEvalSuiteID,
					"suite_hash":     model.LLMEvalSuiteHash,
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("marshal eval report: %v", err)
	}

	if _, err := pool.Exec(context.Background(), `
		INSERT INTO llm_system_config (role, backend_type, api_base, model_name, context_window, api_key_enc, enabled, eval_status, eval_report)
		VALUES ('tool_agent', 'openai', 'https://api.example.test/v1', 'primary-model', 32000, 'secret-cipher', true, 'passed', $1::jsonb)
		ON CONFLICT (role) DO UPDATE SET
			backend_type = EXCLUDED.backend_type,
			api_base = EXCLUDED.api_base,
			model_name = EXCLUDED.model_name,
			context_window = EXCLUDED.context_window,
			api_key_enc = EXCLUDED.api_key_enc,
			enabled = EXCLUDED.enabled,
			eval_status = EXCLUDED.eval_status,
			eval_report = EXCLUDED.eval_report
	`, string(reportRaw)); err != nil {
		t.Fatalf("seed tool_agent: %v", err)
	}

	// Non-tool_agent roles are rejected for user overrides.
	rec := httptest.NewRecorder()
	h.PatchLLMUserConfig(rec, llmUserRequest(t, userID, []byte(`{"role":"vision","model_name":"approved-alt"}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("non-tool_agent status = %d, want 400", rec.Code)
	}

	// Selecting the default model normalizes to NULL.
	rec = httptest.NewRecorder()
	h.PatchLLMUserConfig(rec, llmUserRequest(t, userID, []byte(`{"role":"tool_agent","model_name":" primary-model "}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("default model status = %d body=%s, want 200", rec.Code, rec.Body.String())
	}
	userConfigs, err := h.DB.GetLLMUserConfig(context.Background(), userID)
	if err != nil {
		t.Fatalf("GetLLMUserConfig: %v", err)
	}
	if len(userConfigs) != 1 || userConfigs[0].ModelName != nil {
		t.Fatalf("expected default selection to normalize to nil, got %#v", userConfigs)
	}

	// Seed a stale override directly to verify GetLLMUserOptions reports selected_model_valid=false
	// and never leaks secrets or endpoints.
	stale := "revoked-model"
	if err := h.DB.UpsertLLMUserConfig(context.Background(), userID, model.LLMRoleToolAgent, &stale); err != nil {
		t.Fatalf("seed stale override: %v", err)
	}

	optReq := httptest.NewRequest(http.MethodGet, "/user/llm-config/options", nil)
	optReq = optReq.WithContext(context.WithValue(optReq.Context(), middleware.UserIDKey, userID))
	optRec := httptest.NewRecorder()
	h.GetLLMUserOptions(optRec, optReq)
	if optRec.Code != http.StatusOK {
		t.Fatalf("GetLLMUserOptions status = %d body=%s, want 200", optRec.Code, optRec.Body.String())
	}
	bodyStr := optRec.Body.String()
	for _, forbidden := range []string{"api_base", "api_key", "secret-cipher", "eval_report", "backend_type"} {
		if strings.Contains(bodyStr, forbidden) {
			t.Fatalf("GetLLMUserOptions leaked %q in body: %s", forbidden, bodyStr)
		}
	}
	var opts []model.UserLLMRoleOption
	if err := json.Unmarshal(optRec.Body.Bytes(), &opts); err != nil {
		t.Fatalf("decode options: %v", err)
	}
	if len(opts) != 1 {
		t.Fatalf("len(opts) = %d, want 1", len(opts))
	}
	if opts[0].Role != model.LLMRoleToolAgent || opts[0].DefaultModel != "primary-model" {
		t.Fatalf("unexpected option: %#v", opts[0])
	}
	if opts[0].SelectedModel == nil || *opts[0].SelectedModel != "revoked-model" || opts[0].SelectedModelValid {
		t.Fatalf("expected invalid stale selected_model, got %#v", opts[0])
	}
	if len(opts[0].ApprovedModels) != 1 || opts[0].ApprovedModels[0] != "approved-alt" {
		t.Fatalf("approved_models = %#v, want [approved-alt]", opts[0].ApprovedModels)
	}

	// Clearing override via empty string stores nil.
	rec = httptest.NewRecorder()
	h.PatchLLMUserConfig(rec, llmUserRequest(t, userID, []byte(`{"role":"tool_agent","model_name":"  "}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("clear override status = %d, want 200", rec.Code)
	}
	userConfigs, err = h.DB.GetLLMUserConfig(context.Background(), userID)
	if err != nil {
		t.Fatalf("GetLLMUserConfig after clear: %v", err)
	}
	if len(userConfigs) != 1 || userConfigs[0].ModelName != nil {
		t.Fatalf("expected cleared override to be nil, got %#v", userConfigs)
	}
}

func TestDeleteLLMModelEvalAndPostEvalValidation(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	h.Config = &HandlerConfig{}

	reportRaw, err := json.Marshal(map[string]any{
		"identity":     legacyLLMFailureIdentity("primary-model"),
		"failed_cases": []string{"tool"},
		"model_evals": []any{
			map[string]any{
				"status": model.LLMEvalStatusPassed,
				"identity": map[string]any{
					"role":          model.LLMRoleToolAgent,
					"backend_type":  model.LLMBackendLlamaServer,
					"api_base_host": "llm.example",
					"api_base_path": "/v1",
					"model_name":    "alt-model",
					"suite_id":      model.LLMEvalSuiteID,
					"suite_hash":    model.LLMEvalSuiteHash,
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("marshal report: %v", err)
	}

	if _, err := pool.Exec(context.Background(), `
		INSERT INTO llm_system_config (role, backend_type, api_base, model_name, context_window, enabled, eval_status, eval_report)
		VALUES ('tool_agent', 'llama_server', 'http://llm.example/v1', 'primary-model', NULL, true, 'failed', $1::jsonb)
		ON CONFLICT (role) DO UPDATE SET
			backend_type = EXCLUDED.backend_type,
			api_base = EXCLUDED.api_base,
			model_name = EXCLUDED.model_name,
			context_window = NULL,
			reasoning_effort = NULL,
			enabled = EXCLUDED.enabled,
			eval_status = EXCLUDED.eval_status,
			eval_report = EXCLUDED.eval_report
	`, string(reportRaw)); err != nil {
		t.Fatalf("seed tool_agent: %v", err)
	}

	// Waiver must preserve existing model_evals.
	waiverReq := llmRoleRequest(t, http.MethodPatch, "/admin/llm-config/tool_agent/eval-waiver", "tool_agent", []byte(`{"admin_reason":"reviewed"}`))
	waiverRec := httptest.NewRecorder()
	h.PatchLLMConfigEvalWaiver(waiverRec, waiverReq)
	if waiverRec.Code != http.StatusOK {
		t.Fatalf("waiver status = %d body=%s, want 200", waiverRec.Code, waiverRec.Body.String())
	}

	// GetLLMConfig populates approved_override_models.
	getRec := httptest.NewRecorder()
	h.GetLLMConfig(getRec, httptest.NewRequest(http.MethodGet, "/admin/llm-config", nil))
	var cfgs []model.LLMSystemConfig
	if err := json.Unmarshal(getRec.Body.Bytes(), &cfgs); err != nil {
		t.Fatalf("decode GetLLMConfig: %v", err)
	}
	foundAlt := false
	for _, cfg := range cfgs {
		if cfg.Role == model.LLMRoleToolAgent && len(cfg.ApprovedOverrideModels) == 1 && cfg.ApprovedOverrideModels[0] == "alt-model" {
			foundAlt = true
		}
	}
	if !foundAlt {
		t.Fatalf("GetLLMConfig did not include approved_override_models=[alt-model]: %#v", cfgs)
	}

	// PostLLMConfigEval rejects >200 char model_name BEFORE flushing headers.
	longName := strings.Repeat("a", 201)
	evalReq := llmRoleRequest(t, http.MethodPost, "/admin/llm-config/tool_agent/eval?flush=1", "tool_agent", []byte(`{"model_name":"`+longName+`"}`))
	evalRec := httptest.NewRecorder()
	h.PostLLMConfigEval(evalRec, evalReq)
	if evalRec.Code != http.StatusBadRequest {
		t.Fatalf("long model_name status = %d body=%s, want 400", evalRec.Code, evalRec.Body.String())
	}

	// DeleteLLMModelEval removes alt-model.
	delReq := llmRoleRequest(t, http.MethodDelete, "/admin/llm-config/tool_agent/model-evals?model_name=alt-model", "tool_agent", nil)
	delRec := httptest.NewRecorder()
	h.DeleteLLMModelEval(delRec, delReq)
	if delRec.Code != http.StatusOK {
		t.Fatalf("DeleteLLMModelEval status = %d body=%s, want 200", delRec.Code, delRec.Body.String())
	}

	getRec2 := httptest.NewRecorder()
	h.GetLLMConfig(getRec2, httptest.NewRequest(http.MethodGet, "/admin/llm-config", nil))
	var cfgs2 []model.LLMSystemConfig
	if err := json.Unmarshal(getRec2.Body.Bytes(), &cfgs2); err != nil {
		t.Fatalf("decode GetLLMConfig after delete: %v", err)
	}
	for _, cfg := range cfgs2 {
		if cfg.Role == model.LLMRoleToolAgent && len(cfg.ApprovedOverrideModels) != 0 {
			t.Fatalf("expected approved_override_models empty after delete, got %#v", cfg.ApprovedOverrideModels)
		}
	}
}

func llmRoleRequest(t *testing.T, method, target, role string, body []byte) *http.Request {
	t.Helper()
	req := httptest.NewRequest(method, target, bytes.NewReader(body))
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("role", role)
	return req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
}

func llmUserRequest(t *testing.T, userID string, body []byte) *http.Request {
	t.Helper()
	req := httptest.NewRequest(http.MethodPatch, "/api/v1/settings/llm", bytes.NewReader(body))
	ctx := context.WithValue(req.Context(), middleware.UserIDKey, userID)
	return req.WithContext(ctx)
}

func TestLLMSettingsRevisionAndEffort(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	h.Config = &HandlerConfig{LLMEndpointPolicy: testPublicLLMEndpointPolicy()}
	const role = "vision"
	const path = "/admin/llm-config/vision"
	const update = `{"backend_type":"openai","api_base":"https://model.example/v1","model_name":"probe","api_key_state":"clear","enabled":true,"reasoning_effort":"medium"}`
	call := func(method, url, body string, fn http.HandlerFunc, want int) {
		t.Helper()
		rec := httptest.NewRecorder()
		fn(rec, llmRoleRequest(t, method, url, role, []byte(body)))
		if rec.Code != want {
			t.Fatalf("%s %s got %d %s", method, url, rec.Code, rec.Body.String())
		}
	}
	call("PUT", path, strings.Replace(update, "medium", "auto", 1), h.PutLLMConfigRole, 400)
	call("PUT", path, strings.Replace(update, "openai", "anthropic", 1), h.PutLLMConfigRole, 400)
	call("PUT", path, update, h.PutLLMConfigRole, 200)
	cfg, _, err := h.DB.GetLLMRole(t.Context(), role)
	if err != nil || cfg.EffectiveReasoningEffort() != "medium" {
		t.Fatalf("missing effort: %v", err)
	}
	rev := strconv.FormatInt(cfg.Revision, 10)
	body := strings.TrimSuffix(update, "}") + `,"revision":"` + rev + `"}`
	call("PUT", path, body, h.PutLLMConfigRole, 200)
	call("PUT", path, body, h.PutLLMConfigRole, 409)
	call("PATCH", path+"/eval-waiver", `{"admin_reason":"reviewed","revision":"`+rev+`"}`, h.PatchLLMConfigEvalWaiver, 409)
	call("DELETE", path+"/model-evals?model_name=alt&revision="+rev, "", h.DeleteLLMModelEval, 409)
}

func TestPatchLLMConfigEvalWaiverRejectsStaleIdentity(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	legacy := legacyLLMFailureIdentity("candidate")
	oldSuite := legacy
	oldSuite.SuiteHash = "old-suite"
	for _, tc := range []struct {
		label    string
		identity any
		fallback int
	}{
		{"changed fallback", legacy, 16000},
		{"changed suite", oldSuite, 8000},
		{"missing identity", nil, 8000},
	} {
		t.Run(tc.label, func(t *testing.T) {
			h.Config = &HandlerConfig{LLMContextWindow: tc.fallback}
			var revision int64
			err := pool.QueryRow(t.Context(), `UPDATE llm_system_config SET
				backend_type='llama_server',api_base='http://llm.example/v1',model_name='candidate',
				context_window=NULL, reasoning_effort=NULL, enabled=true,eval_status='failed',eval_report=$1::jsonb
				WHERE role='tool_agent' RETURNING revision`, map[string]any{"identity": tc.identity}).Scan(&revision)
			if err != nil {
				t.Fatal(err)
			}
			body := []byte(`{"admin_reason":"reviewed","revision":"` + strconv.FormatInt(revision, 10) + `"}`)
			req := llmRoleRequest(t, http.MethodPatch, "/admin/llm-config/tool_agent/eval-waiver", model.LLMRoleToolAgent, body)
			rec := httptest.NewRecorder()
			h.PatchLLMConfigEvalWaiver(rec, req)
			cfg, _, err := h.DB.GetLLMRole(t.Context(), model.LLMRoleToolAgent)
			if err != nil || rec.Code != http.StatusConflict || cfg.Revision != revision || cfg.EvalStatus != model.LLMEvalStatusFailed {
				t.Fatalf("stale waiver returned %d, revision %d, status %q (%v)", rec.Code, cfg.Revision, cfg.EvalStatus, err)
			}
		})
	}
}

func TestGetLLMConfigMarksOnlyCurrentAlternateResults(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	h.Config = &HandlerConfig{LLMContextWindow: 8000}
	legacy := legacyLLMFailureIdentity("candidate")
	current := legacy
	current.ContextWindow = 8000
	otherWindow, otherEffort, otherSuite := current, current, current
	otherWindow.ContextWindow = 16000
	otherEffort.ReasoningEffort = "high"
	otherSuite.SuiteHash = "old-suite"
	older := legacyLLMFailureIdentity("legacy")
	var items []any
	for _, id := range []model.LLMEvalIdentity{legacy, current, otherWindow, otherEffort, otherSuite, older} {
		items = append(items, map[string]any{"identity": id, "status": "failed", "error": "private text"})
	}
	if _, err := pool.Exec(t.Context(), `UPDATE llm_system_config SET
		backend_type='llama_server',api_base='http://llm.example/v1',model_name='primary',
		context_window=NULL, reasoning_effort=NULL, enabled=true,eval_status='untested',eval_report=$1::jsonb
		WHERE role='tool_agent'`, map[string]any{"model_evals": items}); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	h.GetLLMConfig(rec, httptest.NewRequest(http.MethodGet, "/admin/llm-config", nil))
	var configs []model.LLMSystemConfig
	if err := json.Unmarshal(rec.Body.Bytes(), &configs); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("GET config returned %d (%v)", rec.Code, err)
	}
	stored, _, err := h.DB.GetLLMRole(t.Context(), model.LLMRoleToolAgent)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := stored.EvalReport["model_evals"].([]any)
	var got []any
	for _, cfg := range configs {
		if cfg.Role == model.LLMRoleToolAgent {
			got, _ = cfg.EvalReport["model_evals"].([]any)
		}
	}
	if len(got) != len(items) || len(raw) != len(items) {
		t.Fatalf("alternate reports missing: %v", got)
	}
	for i, want := range []bool{false, true, false, false, false, true} {
		report := got[i].(map[string]any)
		if current, ok := report["is_current"].(bool); !ok || current != want || report["error"] != nil {
			t.Errorf("projection %d = %v, want is_current=%t without raw errors", i, report, want)
		}
		if _, ok := raw[i].(map[string]any)["is_current"]; ok {
			t.Errorf("marker persisted for item %d", i)
		}
	}
}
