package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

type fakeAIBrokerResolver struct {
	cfg agent.LLMConfig
	err error
}

func (r fakeAIBrokerResolver) Resolve(ctx context.Context, userID, role string) (agent.LLMConfig, error) {
	if r.err != nil {
		return agent.LLMConfig{}, r.err
	}
	return r.cfg, nil
}

func TestAIBrokerRequiresMLServiceToken(t *testing.T) {
	h := &Handler{
		Config:      &HandlerConfig{MLCallbackSecret: "secret"},
		LLMResolver: fakeAIBrokerResolver{},
	}

	req := httptest.NewRequest(http.MethodPost, "/internal/ai-broker/chat", strings.NewReader(`{"role":"document_extract","task_type":"document_extract","messages":[]}`))
	rec := httptest.NewRecorder()

	h.HandleAIBrokerChat(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusUnauthorized)
	}
}

func TestAIBrokerUsesDedicatedBrokerTokenWhenConfigured(t *testing.T) {
	h := &Handler{
		Config:      &HandlerConfig{MLCallbackSecret: "callback-secret", MLLLMBrokerToken: "broker-secret"},
		LLMResolver: fakeAIBrokerResolver{},
	}

	req := httptest.NewRequest(http.MethodPost, "/internal/ai-broker/chat", strings.NewReader(`{"role":"document_extract","task_type":"document_extract","messages":[]}`))
	req.Header.Set("X-ML-Service-Token", "callback-secret")
	rec := httptest.NewRecorder()
	h.HandleAIBrokerChat(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("callback token status = %d, want %d", rec.Code, http.StatusUnauthorized)
	}

	req = httptest.NewRequest(http.MethodPost, "/internal/ai-broker/chat", strings.NewReader(`{"role":"document_extract","task_type":"document_extract","messages":[]}`))
	req.Header.Set("X-ML-Service-Token", "broker-secret")
	rec = httptest.NewRecorder()
	h.HandleAIBrokerChat(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("broker token status = %d, want request to reach validation with %d", rec.Code, http.StatusBadRequest)
	}
}

func TestAIBrokerRejectsProviderURLInRequest(t *testing.T) {
	h := &Handler{
		Config:      &HandlerConfig{MLCallbackSecret: "secret"},
		LLMResolver: fakeAIBrokerResolver{},
	}

	req := httptest.NewRequest(http.MethodPost, "/internal/ai-broker/chat", strings.NewReader(`{"role":"document_extract","task_type":"document_extract","provider_url":"http://attacker","messages":[]}`))
	req.Header.Set("X-ML-Service-Token", "secret")
	rec := httptest.NewRecorder()

	h.HandleAIBrokerChat(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusBadRequest)
	}
}

func TestAIBrokerResolvesRoleAndForwardsWithoutProviderURLFromML(t *testing.T) {
	var providerBody map[string]any
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer resolved-key" {
			t.Fatalf("Authorization = %q", got)
		}
		if err := json.NewDecoder(r.Body).Decode(&providerBody); err != nil {
			t.Fatalf("decode provider body: %v", err)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]any{"content": `{"products":[]}`}},
			},
		})
	}))
	defer provider.Close()

	h := &Handler{
		Config:             &HandlerConfig{MLCallbackSecret: "secret"},
		AIBrokerHTTPClient: provider.Client(),
		LLMResolver: fakeAIBrokerResolver{cfg: agent.LLMConfig{
			BaseURL: provider.URL + "/v1",
			APIKey:  "resolved-key",
			Model:   "resolved-model",
		}},
	}

	body := `{"role":"document_extract","task_type":"document_extract","messages":[{"role":"user","content":"invoice"}]}`
	req := httptest.NewRequest(http.MethodPost, "/internal/ai-broker/chat", strings.NewReader(body))
	req.Header.Set("X-ML-Service-Token", "secret")
	rec := httptest.NewRecorder()

	h.HandleAIBrokerChat(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if providerBody["model"] != "resolved-model" {
		t.Fatalf("provider model = %v, want resolved-model", providerBody["model"])
	}
	if _, ok := providerBody["provider_url"]; ok {
		t.Fatalf("provider body leaked provider_url: %#v", providerBody)
	}
	var out struct {
		Status string `json:"status"`
		Role   string `json:"role"`
		Text   string `json:"text"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&out); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if out.Status != "ok" || out.Role != "document_extract" || out.Text != `{"products":[]}` {
		t.Fatalf("response = %#v", out)
	}
}

func TestAIBrokerRejectsTaskRoleMismatch(t *testing.T) {
	h := &Handler{
		Config:      &HandlerConfig{MLCallbackSecret: "secret"},
		LLMResolver: fakeAIBrokerResolver{},
	}

	tests := []struct {
		name     string
		role     string
		taskType string
	}{
		{name: "document role cannot run markdown extraction", role: "document_extract", taskType: "markdown_extract"},
		{name: "markdown role cannot run document extraction", role: "markdown_extract", taskType: "document_extract"},
		{name: "document role cannot run document page vision", role: "document_extract", taskType: "document_page"},
		{name: "document role cannot run structured document vision", role: "document_extract", taskType: "document_vision"},
		{name: "document role cannot run invoice page vision", role: "document_extract", taskType: "invoice_page"},
		{name: "vision role cannot run text document extraction", role: "vision", taskType: "document_extract"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := `{"role":"` + tt.role + `","task_type":"` + tt.taskType + `","messages":[{"role":"user","content":"x"}]}`
			req := httptest.NewRequest(http.MethodPost, "/internal/ai-broker/chat", strings.NewReader(body))
			req.Header.Set("X-ML-Service-Token", "secret")
			rec := httptest.NewRecorder()

			h.HandleAIBrokerChat(rec, req)

			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, body = %s, want %d", rec.Code, rec.Body.String(), http.StatusBadRequest)
			}
		})
	}
}

func TestAIBrokerAppliesTaskSpecificTokenLimits(t *testing.T) {
	tests := []struct {
		name      string
		role      string
		taskType  string
		maxTokens float64
	}{
		{name: "document extraction", role: "document_extract", taskType: "document_extract", maxTokens: 2048},
		{name: "markdown extraction", role: "markdown_extract", taskType: "markdown_extract", maxTokens: 2048},
		{name: "vision document image", role: "vision", taskType: "vision", maxTokens: 2048},
		{name: "document page vision", role: "vision", taskType: "document_page", maxTokens: 4096},
		{name: "structured document vision", role: "vision", taskType: "document_vision", maxTokens: 4096},
		{name: "invoice page vision", role: "vision", taskType: "invoice_page", maxTokens: 4096},
		{name: "invoice parts vision", role: "vision", taskType: "invoice_parts", maxTokens: 2048},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var providerBody map[string]any
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if err := json.NewDecoder(r.Body).Decode(&providerBody); err != nil {
					t.Fatalf("decode provider body: %v", err)
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"choices": []map[string]any{
						{"message": map[string]any{"content": "ok"}},
					},
				})
			}))
			defer provider.Close()

			h := &Handler{
				Config:             &HandlerConfig{MLCallbackSecret: "secret"},
				AIBrokerHTTPClient: provider.Client(),
				LLMResolver: fakeAIBrokerResolver{cfg: agent.LLMConfig{
					BaseURL: provider.URL + "/v1",
					Model:   "resolved-model",
				}},
			}
			body := `{"role":"` + tt.role + `","task_type":"` + tt.taskType + `","messages":[{"role":"user","content":"x"}]}`
			req := httptest.NewRequest(http.MethodPost, "/internal/ai-broker/chat", strings.NewReader(body))
			req.Header.Set("X-ML-Service-Token", "secret")
			rec := httptest.NewRecorder()

			h.HandleAIBrokerChat(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, body = %s, want %d", rec.Code, rec.Body.String(), http.StatusOK)
			}
			if providerBody["max_tokens"] != tt.maxTokens {
				t.Fatalf("max_tokens = %v, want %v", providerBody["max_tokens"], tt.maxTokens)
			}
		})
	}
}

func TestAIBrokerUsesLongerTimeoutForVisionPageTasks(t *testing.T) {
	if got := aiBrokerTimeoutForTask("document_page"); got != 330*time.Second {
		t.Fatalf("document_page timeout = %s, want 330s", got)
	}
	if got := aiBrokerTimeoutForTask("document_vision"); got != 330*time.Second {
		t.Fatalf("document_vision timeout = %s, want 330s", got)
	}
	if got := aiBrokerTimeoutForTask("invoice_page"); got != 110*time.Second {
		t.Fatalf("invoice_page timeout = %s, want 110s", got)
	}
	if got := aiBrokerTimeoutForTask("markdown_extract"); got != 110*time.Second {
		t.Fatalf("markdown_extract timeout = %s, want 110s", got)
	}
}

func TestAIBrokerForwardsVisionPayloadToNativeAnthropicBackend(t *testing.T) {
	var gotAPIKey string
	var gotPath string
	var gotBody map[string]any
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAPIKey = r.Header.Get("x-api-key")
		gotPath = r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"content":     []map[string]any{{"type": "text", "text": `{"products":[]}`}},
			"stop_reason": "end_turn",
		})
	}))
	defer provider.Close()

	h := &Handler{
		Config:             &HandlerConfig{MLCallbackSecret: "secret"},
		AIBrokerHTTPClient: provider.Client(),
		LLMResolver: fakeAIBrokerResolver{cfg: agent.LLMConfig{
			BackendType: model.LLMBackendAnthropic,
			BaseURL:     provider.URL + "/v1",
			APIKey:      "sk-ant-broker",
			Model:       "claude-vision",
		}},
	}
	body := `{"role":"vision","task_type":"invoice_page","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/jpeg;base64,AAAA"}},{"type":"text","text":"extract"}]}]}`
	req := httptest.NewRequest(http.MethodPost, "/internal/ai-broker/chat", strings.NewReader(body))
	req.Header.Set("X-ML-Service-Token", "secret")
	rec := httptest.NewRecorder()

	h.HandleAIBrokerChat(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s, want 200", rec.Code, rec.Body.String())
	}
	if gotAPIKey != "sk-ant-broker" || gotPath != "/v1/messages" {
		t.Fatalf("key=%q path=%q, want sk-ant-broker + /v1/messages", gotAPIKey, gotPath)
	}
	var resp aiBrokerChatResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.Text != `{"products":[]}` {
		t.Fatalf("Text = %q, want JSON output", resp.Text)
	}
	msgs := gotBody["messages"].([]any)
	blocks := msgs[0].(map[string]any)["content"].([]any)
	if blocks[0].(map[string]any)["type"] != "image" {
		t.Fatalf("first block = %#v, want anthropic image block", blocks[0])
	}
}

func TestAIBrokerClassifiesGermanResolveErrorsAsNotConfigured(t *testing.T) {
	resolver := agent.NewLLMResolver(fakeAIBrokerConfigStore{}, agent.LLMResolverConfig{})
	_, resolveErr := resolver.Resolve(context.Background(), aiBrokerServiceUserID, "document_extract")
	if resolveErr == nil {
		t.Fatal("expected resolve error for disabled role")
	}

	h := &Handler{
		Config:      &HandlerConfig{MLCallbackSecret: "secret"},
		LLMResolver: resolver,
	}
	body := `{"role":"document_extract","task_type":"document_extract","messages":[{"role":"user","content":"invoice"}]}`
	req := httptest.NewRequest(http.MethodPost, "/internal/ai-broker/chat", strings.NewReader(body))
	req.Header.Set("X-ML-Service-Token", "secret")
	rec := httptest.NewRecorder()

	h.HandleAIBrokerChat(rec, req)

	if rec.Code != http.StatusFailedDependency {
		t.Fatalf("status = %d, want %d; body = %s", rec.Code, http.StatusFailedDependency, rec.Body.String())
	}
	var resp aiBrokerChatResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.Status != "not_configured" {
		t.Fatalf("status field = %q, want not_configured", resp.Status)
	}
}

type fakeAIBrokerConfigStore struct{}

func (fakeAIBrokerConfigStore) GetLLMRole(context.Context, string) (model.LLMSystemConfig, string, error) {
	return model.LLMSystemConfig{}, "", nil
}
func (fakeAIBrokerConfigStore) GetLLMUserConfig(context.Context, string) ([]model.LLMUserConfig, error) {
	return nil, nil
}

func TestAIBrokerQuotaErrorIsSafe(t *testing.T) {
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["reasoning_effort"] != "medium" {
			t.Error("missing effort")
		}
		w.WriteHeader(429)
		_, _ = w.Write([]byte(`{"error":{"code":"insufficient_quota","message":"private response"}}`))
	}))
	defer provider.Close()
	h := &Handler{Config: &HandlerConfig{MLCallbackSecret: "secret"}, AIBrokerHTTPClient: provider.Client(), LLMResolver: fakeAIBrokerResolver{cfg: agent.LLMConfig{BaseURL: provider.URL + "/v1", Model: "probe", ReasoningEffort: "medium"}}}
	req := httptest.NewRequest(http.MethodPost, "/internal/ai-broker/chat", strings.NewReader(`{"role":"document_extract","task_type":"document_extract","messages":[{"role":"user","content":"invoice"}]}`))
	req.Header.Set("X-ML-Service-Token", "secret")
	rec := httptest.NewRecorder()
	h.HandleAIBrokerChat(rec, req)
	if rec.Code != 502 || !strings.Contains(rec.Body.String(), "quota_exhausted") || strings.Contains(rec.Body.String(), "private") {
		t.Fatalf("broker response: %s", rec.Body)
	}
}
