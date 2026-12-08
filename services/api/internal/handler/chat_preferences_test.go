package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestChatPreferencesDefaultsAndPut(t *testing.T) {
	pool := fusionTestPool(t)
	userID := insertTestUser(t, pool)
	h := newTestHandler(t, pool)
	enableMLServiceForTest(t)

	req := chatPrefsRequest(t, http.MethodGet, "/preferences", userID, nil)
	w := httptest.NewRecorder()
	h.ChatRoutes().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET status = %d body=%s", w.Code, w.Body.String())
	}
	var defaults chatPreferencesResponse
	if err := json.NewDecoder(w.Body).Decode(&defaults); err != nil {
		t.Fatalf("decode defaults: %v", err)
	}
	if defaults.ChatExposeDocumentExtractedData || defaults.ChatWriteToolsEnabled || len(defaults.ChatAllowedWriteTools) != 0 {
		t.Fatalf("unexpected defaults: %#v", defaults)
	}

	body := []byte(`{
		"chat_expose_document_extracted_data": true,
		"chat_write_tools_enabled": true,
		"chat_allowed_write_tools": ["rename_activity", "set_activity_gear", "rename_activity"]
	}`)
	req = chatPrefsRequest(t, http.MethodPut, "/preferences", userID, body)
	w = httptest.NewRecorder()
	h.ChatRoutes().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT status = %d body=%s", w.Code, w.Body.String())
	}
	var saved chatPreferencesResponse
	if err := json.NewDecoder(w.Body).Decode(&saved); err != nil {
		t.Fatalf("decode saved: %v", err)
	}
	if !saved.ChatExposeDocumentExtractedData || !saved.ChatWriteToolsEnabled {
		t.Fatalf("saved flags not set: %#v", saved)
	}
	if got := saved.ChatAllowedWriteTools; len(got) != 2 || got[0] != "rename_activity" || got[1] != "set_activity_gear" {
		t.Fatalf("saved allowed tools = %#v", got)
	}
}

func TestChatPreferencesAcceptRoutingProfileVariantWriteTool(t *testing.T) {
	got, err := validateChatAllowedWriteTools([]string{"create_routing_profile_variant"})
	if err != nil {
		t.Fatalf("validateChatAllowedWriteTools: %v", err)
	}
	if len(got) != 1 || got[0] != "create_routing_profile_variant" {
		t.Fatalf("allowed tools = %#v", got)
	}
}

func TestChatPreferencesRejectsUnknownWriteTool(t *testing.T) {
	pool := fusionTestPool(t)
	userID := insertTestUser(t, pool)
	h := newTestHandler(t, pool)

	body := []byte(`{
		"chat_write_tools_enabled": true,
		"chat_allowed_write_tools": ["rename_activity", "delete_activity"]
	}`)
	req := chatPrefsRequest(t, http.MethodPut, "/preferences", userID, body)
	w := httptest.NewRecorder()
	h.ChatRoutes().ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("PUT status = %d body=%s, want 400", w.Code, w.Body.String())
	}
}

func TestChatPreferencesRejectDocumentExposureWhenDocumentMLUnavailable(t *testing.T) {
	pool := fusionTestPool(t)
	userID := insertTestUser(t, pool)
	h := newTestHandler(t, pool)
	h.Config = &HandlerConfig{DeploymentProfile: "full"}

	body := []byte(`{
		"chat_expose_document_extracted_data": true,
		"chat_write_tools_enabled": false,
		"chat_allowed_write_tools": []
	}`)
	req := chatPrefsRequest(t, http.MethodPut, "/preferences", userID, body)
	w := httptest.NewRecorder()
	h.ChatRoutes().ServeHTTP(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("PUT status = %d body=%s, want 503", w.Code, w.Body.String())
	}
	if got := w.Body.String(); !strings.Contains(got, `"code":"feature_unavailable"`) {
		t.Fatalf("response body %q missing feature_unavailable", got)
	}
}

func TestChatPreferencesDoNotConsumeChatSendRateLimit(t *testing.T) {
	pool := fusionTestPool(t)
	userID := insertTestUser(t, pool)
	h := newTestHandler(t, pool)

	for i := 0; i < 10; i++ {
		req := chatPrefsRequest(t, http.MethodGet, "/preferences", userID, nil)
		w := httptest.NewRecorder()
		h.ChatRoutes().ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("GET preferences #%d status = %d body=%s", i+1, w.Code, w.Body.String())
		}
	}

	session, err := h.DB.CreateSession(context.Background(), userID)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	body := []byte(`{"message_id":"msg-1","message":"Hallo"}`)
	req := chatPrefsRequest(t, http.MethodPost, "/sessions/"+session.ID+"/send", userID, body)
	w := httptest.NewRecorder()
	h.ChatRoutes().ServeHTTP(w, req)
	if w.Code == http.StatusTooManyRequests {
		t.Fatalf("chat send was rate-limited by preferences requests: body=%s", w.Body.String())
	}
}

func TestChatPreferencesRequiresUser(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)

	req := httptest.NewRequest(http.MethodGet, "/preferences", nil)
	w := httptest.NewRecorder()
	h.ChatRoutes().ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("GET status = %d body=%s, want 401", w.Code, w.Body.String())
	}
}

func TestConfirmChatToolCallResolvesPending(t *testing.T) {
	pool := fusionTestPool(t)
	userID := insertTestUser(t, pool)
	h := newTestHandler(t, pool)
	h.Confirm = agent.NewConfirmationManager(time.Minute)
	session, err := h.DB.CreateSession(context.Background(), userID)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	ch, err := h.Confirm.Register(context.Background(), &agent.PendingConfirm{
		UserID:     userID,
		SessionID:  session.ID,
		ToolCallID: "call-1",
		Tool:       "create_gear",
	})
	if err != nil {
		t.Fatalf("Register: %v", err)
	}

	req := chatPrefsRequest(t, http.MethodPost, "/sessions/"+session.ID+"/confirm", userID, []byte(`{"tool_call_id":"call-1","confirmed":true}`))
	w := httptest.NewRecorder()
	h.ChatRoutes().ServeHTTP(w, req)
	if w.Code != http.StatusNoContent {
		t.Fatalf("confirm status = %d body=%s", w.Code, w.Body.String())
	}
	resp := <-ch
	if !resp.Confirmed || resp.Source != "user" {
		t.Fatalf("confirm response = %#v", resp)
	}
}

func TestConfirmChatToolCallRejectsArgsOverrides(t *testing.T) {
	pool := fusionTestPool(t)
	userID := insertTestUser(t, pool)
	h := newTestHandler(t, pool)
	h.Confirm = agent.NewConfirmationManager(time.Minute)
	session, err := h.DB.CreateSession(context.Background(), userID)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, err := h.Confirm.Register(context.Background(), &agent.PendingConfirm{
		UserID:     userID,
		SessionID:  session.ID,
		ToolCallID: "call-1",
		Tool:       "create_gear",
	}); err != nil {
		t.Fatalf("Register: %v", err)
	}

	req := chatPrefsRequest(t, http.MethodPost, "/sessions/"+session.ID+"/confirm", userID, []byte(`{"tool_call_id":"call-1","confirmed":true,"args_overrides":{"name":"Forged"}}`))
	w := httptest.NewRecorder()
	h.ChatRoutes().ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("confirm status = %d body=%s, want 400", w.Code, w.Body.String())
	}
}

func TestConfirmChatToolCallRejectsForeignSession(t *testing.T) {
	pool := fusionTestPool(t)
	userA := insertTestUser(t, pool)
	userB := insertTestUser(t, pool)
	h := newTestHandler(t, pool)
	h.Confirm = agent.NewConfirmationManager(time.Minute)
	session, err := h.DB.CreateSession(context.Background(), userA)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	req := chatPrefsRequest(t, http.MethodPost, "/sessions/"+session.ID+"/confirm", userB, []byte(`{"tool_call_id":"call-1","confirmed":true}`))
	w := httptest.NewRecorder()
	h.ChatRoutes().ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("confirm status = %d body=%s, want 403", w.Code, w.Body.String())
	}
}

func TestConfirmChatToolCallUnknownReturns404(t *testing.T) {
	pool := fusionTestPool(t)
	userID := insertTestUser(t, pool)
	h := newTestHandler(t, pool)
	h.Confirm = agent.NewConfirmationManager(time.Minute)
	session, err := h.DB.CreateSession(context.Background(), userID)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	req := chatPrefsRequest(t, http.MethodPost, "/sessions/"+session.ID+"/confirm", userID, []byte(`{"tool_call_id":"missing","confirmed":true}`))
	w := httptest.NewRecorder()
	h.ChatRoutes().ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("confirm status = %d body=%s, want 404", w.Code, w.Body.String())
	}
}

func TestSendChatMessageUsesGoAgentAndPersistsAssistant(t *testing.T) {
	pool := fusionTestPool(t)
	userID := insertTestUser(t, pool)
	h := newTestHandler(t, pool)
	evalReport := fmt.Sprintf(`{"identity":{"role":"tool_agent","backend_type":"llama_server","api_base_host":"llm.test","model_name":"model","suite_id":%q,"suite_hash":%q}}`, model.LLMEvalSuiteID, model.LLMEvalSuiteHash)
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO llm_system_config (role, backend_type, api_base, model_name, enabled, eval_status, eval_report)
		VALUES ('tool_agent', 'llama_server', 'http://llm.test/v1', 'model', true, 'passed', $1::jsonb)
		ON CONFLICT (role) DO UPDATE SET
			backend_type = EXCLUDED.backend_type,
			api_base = EXCLUDED.api_base,
			model_name = EXCLUDED.model_name,
			api_key_enc = NULL,
			enabled = EXCLUDED.enabled,
			eval_status = EXCLUDED.eval_status,
			eval_report = EXCLUDED.eval_report
	`, evalReport); err != nil {
		t.Fatalf("seed tool_agent config: %v", err)
	}
	h.Agent = agent.New(agent.Config{
		LLMResolver: agent.NewLLMResolver(h.DB, agent.LLMResolverConfig{BaseURL: "http://llm.test/v1", APIKey: "key", Model: "model"}),
		StreamChat: func(ctx context.Context, cfg agent.LLMConfig, params llmwire.ChatRequest) agent.ChatStream {
			return &handlerFakeStream{events: []llmwire.ChatStreamEvent{{
				Delta:        "Hallo.",
				FinishReason: "stop",
			}}}
		},
	})
	session, err := h.DB.CreateSession(context.Background(), userID)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	req := chatPrefsRequest(t, http.MethodPost, "/sessions/"+session.ID+"/send", userID, []byte(`{"message_id":"msg-1","message":"analysiere training"}`))
	w := httptest.NewRecorder()
	h.ChatRoutes().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("send status = %d body=%s", w.Code, w.Body.String())
	}
	if body := w.Body.String(); !strings.Contains(body, `"type":"chat.chunk"`) || !strings.Contains(body, `"delta":"Hallo."`) {
		t.Fatalf("SSE body missing assistant chunk: %s", body)
	}

	messages, err := h.DB.GetMessages(context.Background(), session.ID, 10)
	if err != nil {
		t.Fatalf("GetMessages: %v", err)
	}
	if len(messages) != 2 || messages[0].Role != "user" || messages[1].Role != "assistant" || messages[1].Content != "Hallo." {
		t.Fatalf("messages = %#v", messages)
	}
}

func TestSendChatMessagePersistsUserQuestionAsAssistantContext(t *testing.T) {
	pool := fusionTestPool(t)
	userID := insertTestUser(t, pool)
	h := newTestHandler(t, pool)
	evalReport := fmt.Sprintf(`{"identity":{"role":"tool_agent","backend_type":"llama_server","api_base_host":"llm.test","model_name":"model","suite_id":%q,"suite_hash":%q}}`, model.LLMEvalSuiteID, model.LLMEvalSuiteHash)
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO llm_system_config (role, backend_type, api_base, model_name, enabled, eval_status, eval_report)
		VALUES ('tool_agent', 'llama_server', 'http://llm.test/v1', 'model', true, 'passed', $1::jsonb)
		ON CONFLICT (role) DO UPDATE SET
			backend_type = EXCLUDED.backend_type,
			api_base = EXCLUDED.api_base,
			model_name = EXCLUDED.model_name,
			api_key_enc = NULL,
			enabled = EXCLUDED.enabled,
			eval_status = EXCLUDED.eval_status,
			eval_report = EXCLUDED.eval_report
	`, evalReport); err != nil {
		t.Fatalf("seed tool_agent config: %v", err)
	}
	question := `The tag "Intervalle" does not exist yet. Should I create it first?`
	h.Agent = agent.New(agent.Config{
		LLMResolver: agent.NewLLMResolver(h.DB, agent.LLMResolverConfig{BaseURL: "http://llm.test/v1", APIKey: "key", Model: "model"}),
		Preferences: &agent.PreferenceLoader{Defaults: agent.ChatPreferences{
			ChatWriteToolsEnabled: true,
			ChatAllowedWriteTools: []string{"tag_activity"},
		}},
		Tools: handlerAskUserRuntime{question: question},
		StreamChat: func(ctx context.Context, cfg agent.LLMConfig, params llmwire.ChatRequest) agent.ChatStream {
			return &handlerFakeStream{events: []llmwire.ChatStreamEvent{{
				ToolCalls:    []llmwire.ToolCallDelta{{Index: 0, ID: "call-tag", Name: "tag_activity", Args: `{"tag_name":"Intervalle"}`}},
				FinishReason: "tool_calls",
			}}}
		},
	})
	session, err := h.DB.CreateSession(context.Background(), userID)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	req := chatPrefsRequest(t, http.MethodPost, "/sessions/"+session.ID+"/send", userID, []byte(`{"message_id":"msg-ask","message":"tagge das"}`))
	w := httptest.NewRecorder()
	h.ChatRoutes().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("send status = %d body=%s", w.Code, w.Body.String())
	}
	if body := w.Body.String(); !strings.Contains(body, `"type":"chat.user_question"`) {
		t.Fatalf("SSE body missing user question: %s", body)
	}
	messages, err := h.DB.GetMessages(context.Background(), session.ID, 10)
	if err != nil {
		t.Fatalf("GetMessages: %v", err)
	}
	if len(messages) != 2 || messages[1].Role != "assistant" || messages[1].Content != question {
		t.Fatalf("messages = %#v, want persisted assistant question", messages)
	}
	var meta persistedChatMetadata
	if err := json.Unmarshal(messages[1].Metadata, &meta); err != nil {
		t.Fatalf("metadata JSON %s: %v", messages[1].Metadata, err)
	}
	if meta.Code != agent.CodeCreateMissingObject || meta.Params[agent.ParamName] != "Intervalle" || meta.CodeText != question {
		t.Fatalf("metadata = %+v, want create_missing_object with name and the question as code_text", meta)
	}
}

func TestSendChatMessagePassesInterfaceLanguageToPrompt(t *testing.T) {
	pool := fusionTestPool(t)
	userID := insertTestUser(t, pool)
	if _, err := pool.Exec(context.Background(), `UPDATE users SET locale = 'fr' WHERE id = $1`, userID); err != nil {
		t.Fatalf("set locale: %v", err)
	}
	h := newTestHandler(t, pool)
	evalReport := fmt.Sprintf(`{"identity":{"role":"tool_agent","backend_type":"llama_server","api_base_host":"llm.test","model_name":"model","suite_id":%q,"suite_hash":%q}}`, model.LLMEvalSuiteID, model.LLMEvalSuiteHash)
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO llm_system_config (role, backend_type, api_base, model_name, enabled, eval_status, eval_report)
		VALUES ('tool_agent', 'llama_server', 'http://llm.test/v1', 'model', true, 'passed', $1::jsonb)
		ON CONFLICT (role) DO UPDATE SET
			backend_type = EXCLUDED.backend_type,
			api_base = EXCLUDED.api_base,
			model_name = EXCLUDED.model_name,
			api_key_enc = NULL,
			enabled = EXCLUDED.enabled,
			eval_status = EXCLUDED.eval_status,
			eval_report = EXCLUDED.eval_report
	`, evalReport); err != nil {
		t.Fatalf("seed tool_agent config: %v", err)
	}
	var systemPrompt string
	h.Agent = agent.New(agent.Config{
		LLMResolver: agent.NewLLMResolver(h.DB, agent.LLMResolverConfig{BaseURL: "http://llm.test/v1", APIKey: "key", Model: "model"}),
		Preferences: &agent.PreferenceLoader{Defaults: agent.ChatPreferences{}},
		StreamChat: func(ctx context.Context, cfg agent.LLMConfig, params llmwire.ChatRequest) agent.ChatStream {
			if systemPrompt == "" && len(params.Messages) > 0 {
				systemPrompt = params.Messages[0].Content
			}
			return &handlerFakeStream{events: []llmwire.ChatStreamEvent{{Delta: "ok", FinishReason: "stop"}}}
		},
	})
	session, err := h.DB.CreateSession(context.Background(), userID)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	req := chatPrefsRequest(t, http.MethodPost, "/sessions/"+session.ID+"/send", userID, []byte(`{"message_id":"msg-locale","message":"bonjour"}`))
	w := httptest.NewRecorder()
	h.ChatRoutes().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("send status = %d body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(systemPrompt, `The user's interface language is French (fr). Reply in it unless the current message is in another language.`) {
		t.Fatalf("system prompt lacks the interface language:\n%s", systemPrompt)
	}
}

func TestChatHistoryPayloadDropsOnlyCurrentMessage(t *testing.T) {
	got := chatHistoryPayload([]*model.ChatMessage{
		{Role: "user", Content: "gleicher Text"},
		{Role: "assistant", Content: "alte Antwort"},
		{Role: "tool", Content: "ignorieren"},
		{Role: "user", Content: "gleicher Text"},
	}, "gleicher Text")

	if len(got) != 2 {
		t.Fatalf("history len = %d, want 2: %#v", len(got), got)
	}
	if got[0].Role != "user" || got[0].Content != "gleicher Text" {
		t.Fatalf("first history item = %#v", got[0])
	}
	if got[1].Role != "assistant" || got[1].Content != "alte Antwort" {
		t.Fatalf("second history item = %#v", got[1])
	}
}

func TestSendChatMessageLoadsNewestMessagesBeyond20(t *testing.T) {
	pool := fusionTestPool(t)
	userID := insertTestUser(t, pool)
	h := newTestHandler(t, pool)
	evalReport := fmt.Sprintf(`{"identity":{"role":"tool_agent","backend_type":"llama_server","api_base_host":"llm.test","model_name":"claude-3-7-sonnet","suite_id":%q,"suite_hash":%q}}`, model.LLMEvalSuiteID, model.LLMEvalSuiteHash)
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO llm_system_config (role, backend_type, api_base, model_name, enabled, eval_status, eval_report)
		VALUES ('tool_agent', 'llama_server', 'http://llm.test/v1', 'claude-3-7-sonnet', true, 'passed', $1::jsonb)
		ON CONFLICT (role) DO UPDATE SET
			backend_type = EXCLUDED.backend_type,
			api_base = EXCLUDED.api_base,
			model_name = EXCLUDED.model_name,
			api_key_enc = NULL,
			context_window = NULL,
			enabled = EXCLUDED.enabled,
			eval_status = EXCLUDED.eval_status,
			eval_report = EXCLUDED.eval_report
	`, evalReport); err != nil {
		t.Fatalf("seed tool_agent config: %v", err)
	}

	var seenMessages []llmwire.ChatMessage
	h.Agent = agent.New(agent.Config{
		LLMResolver: agent.NewLLMResolver(h.DB, agent.LLMResolverConfig{BaseURL: "http://llm.test/v1", APIKey: "key", Model: "claude-3-7-sonnet", ContextWindow: 64000}),
		StreamChat: func(ctx context.Context, cfg agent.LLMConfig, params llmwire.ChatRequest) agent.ChatStream {
			seenMessages = params.Messages
			return &handlerFakeStream{events: []llmwire.ChatStreamEvent{{Delta: "OK.", FinishReason: "stop"}}}
		},
	})
	session, err := h.DB.CreateSession(context.Background(), userID)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	// Seed 26 prior messages (13 user/assistant pairs) so >20 messages exist.
	for i := 1; i <= 13; i++ {
		if _, err := h.DB.CreateMessage(context.Background(), &model.ChatMessage{
			SessionID: session.ID,
			Role:      "user",
			Content:   fmt.Sprintf("turn-user-%02d", i),
		}); err != nil {
			t.Fatalf("seed user msg %d: %v", i, err)
		}
		if _, err := h.DB.CreateMessage(context.Background(), &model.ChatMessage{
			SessionID: session.ID,
			Role:      "assistant",
			Content:   fmt.Sprintf("turn-assistant-%02d", i),
		}); err != nil {
			t.Fatalf("seed assistant msg %d: %v", i, err)
		}
	}

	req := chatPrefsRequest(t, http.MethodPost, "/sessions/"+session.ID+"/send", userID, []byte(`{"message_id":"msg-newest","message":"turn-user-14"}`))
	w := httptest.NewRecorder()
	h.ChatRoutes().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("send status = %d body=%s", w.Code, w.Body.String())
	}

	// With a large budget (64000 fallback window, HistoryMessages=30), all 26 prior turns + 1 system + 1 current = 28 messages must reach the LLM.
	if len(seenMessages) != 28 {
		t.Fatalf("seenMessages len = %d, want 28 (all 26 recent history messages + system + current)", len(seenMessages))
	}
	if seenMessages[len(seenMessages)-2].Content != "turn-assistant-13" {
		t.Fatalf("last history message = %q, want turn-assistant-13", seenMessages[len(seenMessages)-2].Content)
	}
	if seenMessages[len(seenMessages)-1].Content != "turn-user-14" {
		t.Fatalf("current user message = %q, want turn-user-14", seenMessages[len(seenMessages)-1].Content)
	}
}

type handlerAskUserRuntime struct {
	question string
}

func (r handlerAskUserRuntime) AddEnabledWriteTools(filter []string, prefs *agent.ChatPreferences) []string {
	return filter
}

func (r handlerAskUserRuntime) Definitions(filter []string, prefs *agent.ChatPreferences) []llmwire.ToolDefinition {
	// Like the registry, an empty filter means every tool.
	if len(filter) == 0 {
		filter = []string{"tag_activity"}
	}
	defs := make([]llmwire.ToolDefinition, 0, len(filter))
	for _, name := range filter {
		if name == "tag_activity" {
			defs = append(defs, llmwire.ToolDefinition{
				Name:        "tag_activity",
				Description: "Tag an activity.",
				InputSchema: json.RawMessage(`{"type":"object"}`),
			})
		}
	}
	return defs
}

func (r handlerAskUserRuntime) Execute(ctx context.Context, req agent.ToolRuntimeRequest, sink agent.SSESink) (agent.ToolRuntimeResult, error) {
	return agent.ToolRuntimeResult{
		AskUser:        true,
		Question:       r.question,
		QuestionCode:   agent.CodeCreateMissingObject,
		QuestionParams: map[string]any{agent.ParamObject: agent.MissingObjectTag, agent.ParamName: "Intervalle"},
	}, nil
}

func chatPrefsRequest(t *testing.T, method, target, userID string, body []byte) *http.Request {
	t.Helper()
	var reader *bytes.Reader
	if body == nil {
		reader = bytes.NewReader(nil)
	} else {
		reader = bytes.NewReader(body)
	}
	req := httptest.NewRequest(method, target, reader)
	if userID != "" {
		ctx := context.WithValue(req.Context(), middleware.UserIDKey, userID)
		req = req.WithContext(ctx)
	}
	return req
}

type handlerFakeStream struct {
	events []llmwire.ChatStreamEvent
	idx    int
}

func (s *handlerFakeStream) Next() bool {
	return s.idx < len(s.events)
}

func (s *handlerFakeStream) Current() llmwire.ChatStreamEvent {
	event := s.events[s.idx]
	s.idx++
	return event
}

func (s *handlerFakeStream) Err() error { return nil }

func TestSendChatMessageAcceptsMultiByteUTF8UpTo4000Runes(t *testing.T) {
	pool := fusionTestPool(t)
	userID := insertTestUser(t, pool)
	h := newTestHandler(t, pool)
	h.Agent = agent.New(agent.Config{
		LLMResolver: agent.NewLLMResolver(fakeAIBrokerConfigStore{}, agent.LLMResolverConfig{}),
		StreamChat: func(ctx context.Context, cfg agent.LLMConfig, params llmwire.ChatRequest) agent.ChatStream {
			return &handlerFakeStream{events: []llmwire.ChatStreamEvent{{Delta: "ok", FinishReason: "stop"}}}
		},
	})
	sess, err := h.DB.CreateSession(context.Background(), userID)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	// Exactly 4000 German umlauts = 8000 UTF-8 bytes (> old 4096 byte cap) must be accepted.
	payload, err := json.Marshal(map[string]string{
		"message_id": "msg-utf8-ok",
		"message":    strings.Repeat("ä", 4000),
	})
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	req := chatPrefsRequest(t, http.MethodPost, "/sessions/"+sess.ID+"/send", userID, payload)
	w := httptest.NewRecorder()
	h.ChatRoutes().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("4000-rune UTF-8 message status = %d body=%s, want 200", w.Code, w.Body.String())
	}

	// 4001 runes must still be rejected with 400.
	tooLong, _ := json.Marshal(map[string]string{
		"message_id": "msg-utf8-too-long",
		"message":    strings.Repeat("ä", 4001),
	})
	req2 := chatPrefsRequest(t, http.MethodPost, "/sessions/"+sess.ID+"/send", userID, tooLong)
	w2 := httptest.NewRecorder()
	h.ChatRoutes().ServeHTTP(w2, req2)
	if w2.Code != http.StatusBadRequest {
		t.Fatalf("4001-rune UTF-8 message status = %d body=%s, want 400", w2.Code, w2.Body.String())
	}

	// Oversized request body (> 64 KiB) must be rejected with 413 Request Entity Too Large.
	oversized, _ := json.Marshal(map[string]string{
		"message_id": "msg-too-large",
		"message":    strings.Repeat("a", 70000),
	})
	req3 := chatPrefsRequest(t, http.MethodPost, "/sessions/"+sess.ID+"/send", userID, oversized)
	w3 := httptest.NewRecorder()
	h.ChatRoutes().ServeHTTP(w3, req3)
	if w3.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body status = %d body=%s, want 413", w3.Code, w3.Body.String())
	}
}

func TestChatHistoryPayloadFiltersIsErrorLegacyErrorAndEmpty(t *testing.T) {
	got := chatHistoryPayload([]*model.ChatMessage{
		{Role: "user", Content: "q1"},
		{Role: "assistant", Content: "Zeitlimit überschritten.", IsError: true},
		{Role: "user", Content: "q2"},
		{Role: "assistant", Content: "(Fehler)\n\nAltlast-Fehler"},
		{Role: "assistant", Content: "   "},
		{Role: "assistant", Content: "Valide Antwort"},
		{Role: "user", Content: "aktuell"},
	}, "aktuell")

	if len(got) != 3 {
		t.Fatalf("history len = %d, want 3: %#v", len(got), got)
	}
	if got[0].Content != "q1" || got[1].Content != "q2" || got[2].Content != "Valide Antwort" {
		t.Fatalf("unexpected filtered history: %#v", got)
	}
}

func TestChatPersistSinkCapturesStructuredMetadataUnplannedResultsAndCleanErrors(t *testing.T) {
	rec := httptest.NewRecorder()
	base := agent.NewHTTPSSESink(rec, rec)
	sink := &chatPersistSink{SSESink: base}

	expiresAt := time.Date(2026, 12, 7, 19, 0, 0, 0, time.UTC)
	_ = sink.Send(agent.SSEEvent{
		Type:            agent.EventToolsLoaded,
		ID:              "m1",
		Tools:           []string{"query_activities"},
		Reason:          "budget",
		Mode:            "index",
		PreselectedFrom: map[string]string{"query_activities": "previous_turn"},
		Evicted:         []string{"run_sql"},
	})
	_ = sink.Send(agent.SSEEvent{Type: agent.EventToolCall, ID: "m1", ToolCallID: "tc-1", Tool: "query_activities", Args: json.RawMessage(`{"limit":5}`)})
	_ = sink.Send(agent.SSEEvent{Type: agent.EventToolResult, ID: "m1", ToolCallID: "tc-1", Tool: "query_activities", Summary: "5 rows"})
	// Unplanned tool result without prior EventToolCall must be upserted.
	_ = sink.Send(agent.SSEEvent{Type: agent.EventToolResult, ID: "m1", ToolCallID: "tc-unplanned", Tool: "unknown_tool", Summary: "Error: not available"})
	_ = sink.Send(agent.SSEEvent{Type: agent.EventToolConfirmRequest, ID: "m1", ToolCallID: "tc-c1", Tool: "query_weather_at_point_time", Summary: "Live weather", ExpiresAt: &expiresAt})
	_ = sink.Send(agent.SSEEvent{Type: agent.EventToolDeclined, ID: "m1", ToolCallID: "tc-c1", Tool: "query_weather_at_point_time", Reason: "timeout"})
	// Pending confirmation left open at stream end must be normalized to declined/cancelled.
	_ = sink.Send(agent.SSEEvent{Type: agent.EventToolConfirmRequest, ID: "m1", ToolCallID: "tc-c2", Tool: "create_gear", Summary: "Create gear", SummaryParams: map[string]any{"gear": "Bike"}})
	_ = sink.Send(agent.SSEEvent{Type: agent.EventChunk, ID: "m1", Delta: "Antwort."})
	_ = sink.Send(agent.SSEEvent{
		Type:          agent.EventDone,
		ID:            "m1",
		Sources:       []string{"llm"},
		Hops:          2,
		ContextWindow: 32768,
		Usage:         &agent.TokenUsage{PromptTokens: 2000, CompletionTokens: 300, TotalTokens: 2300, CachedPromptTokens: 1500},
		ContextUsage:  &agent.TokenUsage{PromptTokens: 1200, CompletionTokens: 150, TotalTokens: 1350, CachedPromptTokens: 900},
	})

	doneSent, errSent := sink.streamTerminated()
	if !doneSent || errSent {
		t.Fatalf("streamTerminated = (%v, %v), want (true, false)", doneSent, errSent)
	}
	snap := sink.snapshot()
	if snap.content != "Antwort." || len(snap.toolCalls) != 2 || snap.toolCalls[1].ID != "tc-unplanned" {
		t.Fatalf("unexpected tool calls/content: %+v", snap)
	}
	if snap.loadedTools == nil || len(snap.loadedTools.Names) != 1 || snap.loadedTools.Mode != "index" ||
		snap.loadedTools.PreselectedFrom["query_activities"] != "previous_turn" || len(snap.loadedTools.Evicted) != 1 {
		t.Fatalf("unexpected loadedTools: %+v", snap.loadedTools)
	}
	if len(snap.confirmations) != 2 || snap.confirmations[0].Status != "expired" || snap.confirmations[1].Status != "declined" || snap.confirmations[1].Reason != "cancelled" {
		t.Fatalf("unexpected confirmations: %+v", snap.confirmations)
	}
	if snap.confirmations[1].SummaryParams["gear"] != "Bike" {
		t.Fatalf("confirmation summary params not kept: %+v", snap.confirmations[1])
	}
	if !strings.Contains(string(snap.metadataJSON()), `"summary_params":{"gear":"Bike"}`) {
		t.Fatalf("summary_params missing from stored metadata: %s", snap.metadataJSON())
	}
	if snap.usage == nil || snap.contextUsage == nil || snap.usage.TotalTokens != 2300 || snap.contextUsage.TotalTokens != 1350 {
		t.Fatalf("unexpected usage snapshot: usage=%+v ctx=%+v", snap.usage, snap.contextUsage)
	}
	// The cache count is stored with the usage in chat_messages.metadata.
	var stored struct {
		Usage        agent.TokenUsage `json:"usage"`
		ContextUsage agent.TokenUsage `json:"context_usage"`
	}
	if err := json.Unmarshal(snap.metadataJSON(), &stored); err != nil {
		t.Fatalf("metadata JSON: %v", err)
	}
	if stored.Usage.CachedPromptTokens != 1500 || stored.ContextUsage.CachedPromptTokens != 900 {
		t.Fatalf("stored cache counts = %d / %d, want 1500 / 900", stored.Usage.CachedPromptTokens, stored.ContextUsage.CachedPromptTokens)
	}

	// EventError preserves specific message cleanly without hardcoded "(Fehler)" prefix.
	errRec := httptest.NewRecorder()
	errSink := &chatPersistSink{SSESink: agent.NewHTTPSSESink(errRec, errRec)}
	_ = errSink.Send(agent.SSEEvent{Type: agent.EventError, ID: "m2", Error: "Chat is currently disabled."})
	errSnap := errSink.snapshot()
	if !errSnap.isError || errSnap.content != "Chat is currently disabled." {
		t.Fatalf("unexpected error snapshot: %+v", errSnap)
	}
}

func TestChatPersistSinkStoresStopReasonAndNotExecutedCalls(t *testing.T) {
	rec := httptest.NewRecorder()
	sink := &chatPersistSink{SSESink: agent.NewHTTPSSESink(rec, rec)}
	notExecuted := `{"status":"not_executed","reason":"per_step_limit"}`
	_ = sink.Send(agent.SSEEvent{Type: agent.EventToolCall, ID: "m1", ToolCallID: "tc-1", Tool: "query_activities"})
	_ = sink.Send(agent.SSEEvent{Type: agent.EventToolResult, ID: "m1", ToolCallID: "tc-1", Tool: "query_activities", Summary: "5 rows"})
	_ = sink.Send(agent.SSEEvent{Type: agent.EventToolCall, ID: "m1", ToolCallID: "tc-2", Tool: "query_activities"})
	_ = sink.Send(agent.SSEEvent{Type: agent.EventToolResult, ID: "m1", ToolCallID: "tc-2", Tool: "query_activities", Summary: notExecuted})
	_ = sink.Send(agent.SSEEvent{Type: agent.EventChunk, ID: "m1", Delta: "Antwort."})
	_ = sink.Send(agent.SSEEvent{Type: agent.EventDone, ID: "m1", Sources: []string{"llm"}, Hops: 6, StopReason: agent.StopReasonHopLimit})

	snap := sink.snapshot()
	if len(snap.toolCalls) != 2 || snap.toolCalls[1].ID != "tc-2" || snap.toolCalls[1].Result != notExecuted {
		t.Fatalf("tool calls = %+v, want the not_executed call stored with its result", snap.toolCalls)
	}
	var meta map[string]any
	if err := json.Unmarshal(snap.metadataJSON(), &meta); err != nil {
		t.Fatalf("metadata JSON: %v", err)
	}
	if meta["stop_reason"] != agent.StopReasonHopLimit || meta["hops"] != float64(6) {
		t.Fatalf("metadata = %v, want stop_reason hop_limit and hops 6", meta)
	}
	if !strings.Contains(rec.Body.String(), `"stop_reason":"hop_limit"`) {
		t.Fatalf("SSE stream = %s, want stop_reason in chat.done", rec.Body.String())
	}

	// A stop reason alone is enough to store metadata; nothing yields nil.
	if raw := (chatPersistSnapshot{stopReason: agent.StopReasonCompleted}).metadataJSON(); string(raw) != `{"stop_reason":"completed"}` {
		t.Fatalf("metadata = %s, want only stop_reason", raw)
	}
	if raw := (chatPersistSnapshot{}).metadataJSON(); raw != nil {
		t.Fatalf("empty metadata = %s, want nil", raw)
	}
}

func TestChatRateLimitSharedAcrossTwoHandlersInPostgres(t *testing.T) {
	pool := fusionTestPool(t)
	userID := insertTestUser(t, pool)
	h1 := newTestHandler(t, pool)
	h2 := newTestHandler(t, pool)

	// Two independent Handler instances sharing Postgres enforce the 10/min send limit together.
	for i := 0; i < 10; i++ {
		target := h1
		if i%2 == 1 {
			target = h2
		}
		allowed, deleted := target.allowChatRateLimit(context.Background(), userID, "chat:send", 10)
		if !allowed || deleted {
			t.Fatalf("call #%d = (allowed=%v, deleted=%v), want (true, false)", i+1, allowed, deleted)
		}
	}
	allowed, deleted := h2.allowChatRateLimit(context.Background(), userID, "chat:send", 10)
	if allowed || deleted {
		t.Fatalf("11th call across replicas = (allowed=%v, deleted=%v), want (false, false)", allowed, deleted)
	}

	// Separate bucket remains unaffected.
	allowedPref, _ := h1.allowChatRateLimit(context.Background(), userID, "chat:preferences", 60)
	if !allowedPref {
		t.Fatal("chat:preferences bucket was unexpectedly blocked by chat:send")
	}
}

func TestChatPersistSinkMismatchedToolCallIDAndSanitizationAndFallbackRateLimitRace(t *testing.T) {
	rec := httptest.NewRecorder()
	sink := &chatPersistSink{SSESink: agent.NewHTTPSSESink(rec, rec)}

	// L6: non-empty mismatched ToolCallID must NOT overwrite an earlier call of same tool name.
	_ = sink.Send(agent.SSEEvent{Type: agent.EventToolCall, ID: "m1", ToolCallID: "tc-1", Tool: "query_activities"})
	_ = sink.Send(agent.SSEEvent{Type: agent.EventToolResult, ID: "m1", ToolCallID: "tc-other", Tool: "query_activities", Summary: "Error: SQLSTATE 42501 permission denied"})
	snap := sink.snapshot()
	if len(snap.toolCalls) != 2 {
		t.Fatalf("len(toolCalls) = %d, want 2 (mismatched ID upserted): %+v", len(snap.toolCalls), snap.toolCalls)
	}
	if snap.toolCalls[0].Result != "" {
		t.Fatalf("earlier tool call overwritten by mismatched ToolCallID: %+v", snap.toolCalls[0])
	}
	if strings.Contains(snap.toolCalls[1].Result, "SQLSTATE") {
		t.Fatalf("raw SQLSTATE leaked into persisted tool result: %q", snap.toolCalls[1].Result)
	}

	// Handler fallback rate limiter (nil DB) must be race-free and bucket-isolated under -race.
	h := &Handler{}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = h.allowChatRateLimit(context.Background(), "u-race", "chat:send", 10)
			_, _ = h.allowChatRateLimit(context.Background(), "u-race", "chat:confirm", 30)
		}()
	}
	wg.Wait()
}
