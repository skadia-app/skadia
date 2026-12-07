package llmwire

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestOpenAICompatExtraContentAndReasoningRoundTrip(t *testing.T) {
	var gotBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Fatalf("decode request: %v", err)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"reasoning_content":"step 1","reasoning_details":[{"type":"thought","signature":"sig-or"}]},"finish_reason":null}]}`+"\n\n")
		fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"get_activities","arguments":"{\"limit\":5}"},"extra_content":{"google":{"thought_signature":"sig-gemini-4"}}}]},"finish_reason":"tool_calls"}]}`+"\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer server.Close()

	client := NewChatCompletionsClient(server.URL+"/v1beta/openai", "gemini-key", server.Client())
	stream := client.Stream(context.Background(), ChatRequest{
		Model: "gemini-model",
		Messages: []ChatMessage{
			{Role: "user", Content: "Show activities"},
			{
				Role:             "assistant",
				ReasoningContent: "prior thought",
				ReasoningDetails: json.RawMessage(`[{"type":"thought","signature":"prev"}]`),
				ToolCalls: []ChatToolCall{{
					ID:           "prev_call",
					Name:         "ping",
					Args:         `{}`,
					ExtraContent: json.RawMessage(`{"google":{"thought_signature":"prev-sig"}}`),
				}},
			},
			{Role: "tool", ToolCallID: "prev_call", Content: "ok"},
		},
	})

	var reasoning strings.Builder
	var gotDetails json.RawMessage
	acc := NewToolCallAccumulator(16)
	for stream.Next() {
		ev := stream.Current()
		reasoning.WriteString(ev.ReasoningDelta)
		if len(ev.ReasoningDetails) > 0 {
			gotDetails = ev.ReasoningDetails
		}
		for _, tc := range ev.ToolCalls {
			if err := acc.Add(tc); err != nil {
				t.Fatalf("acc.Add: %v", err)
			}
		}
	}
	if err := stream.Err(); err != nil {
		t.Fatalf("stream.Err: %v", err)
	}
	if reasoning.String() != "step 1" {
		t.Fatalf("reasoning = %q, want step 1", reasoning.String())
	}
	if !strings.Contains(string(gotDetails), "sig-or") {
		t.Fatalf("reasoning_details = %s, want sig-or", string(gotDetails))
	}
	calls := acc.Finalize()
	if len(calls) != 1 || !strings.Contains(string(calls[0].ExtraContent), "sig-gemini-4") {
		t.Fatalf("calls = %#v, want extra_content thought_signature", calls)
	}

	// Verify outbound request preserved extra_content, reasoning_content, and reasoning_details.
	msgs := gotBody["messages"].([]any)
	assistantMsg := msgs[1].(map[string]any)
	if assistantMsg["reasoning_content"] != "prior thought" {
		t.Fatalf("outbound reasoning_content = %#v", assistantMsg["reasoning_content"])
	}
	if assistantMsg["reasoning_details"] == nil {
		t.Fatal("outbound reasoning_details missing")
	}
	tc := assistantMsg["tool_calls"].([]any)[0].(map[string]any)
	extra := tc["extra_content"].(map[string]any)["google"].(map[string]any)
	if extra["thought_signature"] != "prev-sig" {
		t.Fatalf("outbound extra_content.google.thought_signature = %#v", extra["thought_signature"])
	}
}

func TestOpenAICompatTargetedFallbackForReasoningModelParams(t *testing.T) {
	var attempts atomic.Int32
	var secondBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if n == 1 {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":{"message":"Unsupported parameter: 'max_tokens' is not supported with this model. Use 'max_completion_tokens' instead. Unsupported value: 'temperature' and 'presence_penalty'."}}`)
			return
		}
		secondBody = body
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`)
	}))
	defer server.Close()

	temp := 0.3
	penalty := 0.5
	maxTok := 1024
	client := NewChatCompletionsClient(server.URL+"/v1", "key", server.Client())
	resp, err := client.Complete(context.Background(), ChatRequest{
		Model:           "o-reasoning",
		Messages:        []ChatMessage{{Role: "user", Content: "Hi"}},
		Temperature:     &temp,
		PresencePenalty: &penalty,
		MaxTokens:       &maxTok,
	})
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if resp.Content != "ok" {
		t.Fatalf("Content = %q, want ok", resp.Content)
	}
	if attempts.Load() != 2 {
		t.Fatalf("attempts = %d, want 2", attempts.Load())
	}
	if _, hasMaxTokens := secondBody["max_tokens"]; hasMaxTokens {
		t.Fatal("second attempt still sent max_tokens")
	}
	if secondBody["max_completion_tokens"] != float64(1024) {
		t.Fatalf("max_completion_tokens = %#v, want 1024", secondBody["max_completion_tokens"])
	}
	if _, hasTemp := secondBody["temperature"]; hasTemp {
		t.Fatal("second attempt still sent temperature")
	}
	if _, hasPenalty := secondBody["presence_penalty"]; hasPenalty {
		t.Fatal("second attempt still sent presence_penalty")
	}
}

func TestRetryAbortsImmediatelyWhenRetryAfterExceedsCap(t *testing.T) {
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		w.Header().Set("Retry-After", "120")
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprint(w, `{"error":"rate limited"}`)
	}))
	defer server.Close()

	client := NewChatCompletionsClient(server.URL+"/v1", "key", server.Client())
	client.MaxRetryAfter = 30 * time.Second
	client.InitialBackoff = time.Millisecond

	start := time.Now()
	_, err := client.Complete(context.Background(), ChatRequest{
		Model:    "m",
		Messages: []ChatMessage{{Role: "user", Content: "hi"}},
	})
	if err == nil {
		t.Fatal("expected error for 429 with Retry-After > MaxRetryAfter")
	}
	if attempts.Load() != 1 {
		t.Fatalf("attempts = %d, want 1 (must abort immediately when Retry-After > MaxRetryAfter)", attempts.Load())
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("aborted too slowly: %v", time.Since(start))
	}
}

func TestCheckConnectionFlagsRedirectsAsFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://other.example/models", http.StatusFound)
	}))
	defer server.Close()

	httpClient := server.Client()
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	client := NewChatCompletionsClient(server.URL+"/v1", "", httpClient)
	res, err := client.CheckConnection(context.Background())
	if err != nil {
		t.Fatalf("CheckConnection: %v", err)
	}
	if res.Success || res.MessageCode != "redirect_not_followed" {
		t.Fatalf("result = %#v, want Success=false MessageCode=redirect_not_followed", res)
	}
}

func TestAnthropicMessagesClientStreamToolUseZeroArgAndSanitization(t *testing.T) {
	var gotAPIKey string
	var gotVersion string
	var gotBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAPIKey = r.Header.Get("x-api-key")
		gotVersion = r.Header.Get("anthropic-version")
		if r.URL.Path != "/v1/messages" {
			t.Fatalf("path = %q, want /v1/messages", r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Fatalf("decode body: %v", err)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":42}}}\n\n")
		fmt.Fprint(w, "event: ping\ndata: {\"type\":\"ping\"}\n\n")
		fmt.Fprint(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"thinking\",\"thinking\":\"\"}}\n\n")
		fmt.Fprint(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"checking...\"}}\n\n")
		fmt.Fprint(w, "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n")
		// Tool 1 (block index 1 -> dense tool index 0) with zero params (empty partial_json)
		fmt.Fprint(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"tool_use\",\"id\":\"toolu_1\",\"name\":\"get_status\",\"input\":{}}}\n\n")
		fmt.Fprint(w, "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":1}\n\n")
		// Tool 2 (block index 2 -> dense tool index 1) with streamed JSON
		fmt.Fprint(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":2,\"content_block\":{\"type\":\"tool_use\",\"id\":\"toolu_2\",\"name\":\"get_activity\",\"input\":{}}}\n\n")
		fmt.Fprint(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":2,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"limit\\\":\"}}\n\n")
		fmt.Fprint(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":2,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"3}\"}}\n\n")
		fmt.Fprint(w, "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":2}\n\n")
		fmt.Fprint(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\"},\"usage\":{\"output_tokens\":18}}\n\n")
		fmt.Fprint(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	}))
	defer server.Close()

	temp := 0.2
	topP := 0.9
	client, err := NewProviderClient(model.LLMBackendAnthropic, server.URL+"/v1", "sk-ant-test", server.Client())
	if err != nil {
		t.Fatalf("NewProviderClient: %v", err)
	}

	stream := client.Stream(context.Background(), ChatRequest{
		Model:       "claude-test",
		Temperature: &temp,
		TopP:        &topP, // must be omitted when temperature is set
		Tools: []ToolDefinition{
			{Name: "get_status", InputSchema: json.RawMessage(`{"type":"object"}`)},
			{Name: "get_activity", InputSchema: json.RawMessage(`{"type":"object"}`)},
		},
		ToolChoice:               "required",
		DisableParallelToolCalls: true,
		Messages: []ChatMessage{
			{Role: "system", Content: "System rule"},
			{Role: "assistant", Content: "leading assistant should be dropped"},
			{Role: "user", Content: "Run checks"},
			{Role: "assistant", ToolCalls: []ChatToolCall{{ID: "t1", Name: "get_status", Args: `{}`}, {ID: "t2", Name: "get_status", Args: `{}`}}},
			// Consecutive tool results must merge into a single user message; orphan must be dropped.
			{Role: "tool", ToolCallID: "t1", Content: "ok"},
			{Role: "tool", ToolCallID: "t2", Content: "boom", IsError: true},
			{Role: "tool", ToolCallID: "orphan_id", Content: "drop me"},
		},
	})

	acc := NewToolCallAccumulator(16)
	var finishReason string
	var reasoning string
	var usage *ChatUsage
	for stream.Next() {
		ev := stream.Current()
		reasoning += ev.ReasoningDelta
		if ev.FinishReason != "" {
			finishReason = ev.FinishReason
		}
		if ev.Usage != nil {
			usage = ev.Usage
		}
		for _, tc := range ev.ToolCalls {
			if err := acc.Add(tc); err != nil {
				t.Fatalf("acc.Add: %v", err)
			}
		}
	}
	if err := stream.Err(); err != nil {
		t.Fatalf("stream.Err: %v", err)
	}
	if gotAPIKey != "sk-ant-test" || gotVersion != anthropicAPIVersion {
		t.Fatalf("headers = (%q, %q)", gotAPIKey, gotVersion)
	}
	if _, hasTopP := gotBody["top_p"]; hasTopP {
		t.Fatal("Anthropic request sent both temperature and top_p")
	}
	if gotBody["system"] != "System rule" {
		t.Fatalf("system = %#v, want System rule", gotBody["system"])
	}
	msgs := gotBody["messages"].([]any)
	if len(msgs) != 3 {
		t.Fatalf("messages len = %d (%#v), want 3 (user, assistant, merged user tool_results)", len(msgs), msgs)
	}
	if msgs[0].(map[string]any)["role"] != "user" {
		t.Fatalf("first message role = %#v, want user", msgs[0])
	}
	mergedBlocks := msgs[2].(map[string]any)["content"].([]any)
	if len(mergedBlocks) != 2 {
		t.Fatalf("merged tool_result blocks = %d (%#v), want 2 (orphan dropped)", len(mergedBlocks), mergedBlocks)
	}
	if mergedBlocks[1].(map[string]any)["is_error"] != true {
		t.Fatalf("second tool_result missing is_error:true: %#v", mergedBlocks[1])
	}

	if finishReason != "tool_calls" {
		t.Fatalf("finishReason = %q, want tool_calls", finishReason)
	}
	if reasoning != "checking..." {
		t.Fatalf("reasoning = %q, want checking...", reasoning)
	}
	if usage == nil || usage.PromptTokens != 42 || usage.CompletionTokens != 18 || usage.TotalTokens != 60 {
		t.Fatalf("usage = %#v, want 42/18/60", usage)
	}
	calls := acc.Finalize()
	if len(calls) != 2 {
		t.Fatalf("calls = %#v, want 2", calls)
	}
	if calls[0].Index != 0 || calls[0].Name != "get_status" || calls[0].Args != "{}" {
		t.Fatalf("call[0] = %#v, want dense index 0 with {} args", calls[0])
	}
	if calls[1].Index != 1 || calls[1].Name != "get_activity" || calls[1].Args != `{"limit":3}` {
		t.Fatalf("call[1] = %#v", calls[1])
	}
}

func TestAnthropicSSEDetectsTruncatedStreamWithoutMessageStop(t *testing.T) {
	stream := NewAnthropicSSEStream(strings.NewReader(
		"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":5}}}\n\n" +
			"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"partial\"}}\n\n",
	))
	var out string
	for stream.Next() {
		out += stream.Current().Delta
	}
	if out != "partial" {
		t.Fatalf("delta = %q, want partial", out)
	}
	if stream.Err() == nil || !strings.Contains(stream.Err().Error(), "message_stop") {
		t.Fatalf("Err() = %v, want unexpected EOF before message_stop", stream.Err())
	}
}

func TestAnthropicCompleteMultimodalVisionAndPaginatedModels(t *testing.T) {
	var gotImageBlock map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/messages":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			blocks := body["messages"].([]any)[0].(map[string]any)["content"].([]any)
			gotImageBlock = blocks[1].(map[string]any)
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"content":[{"type":"text","text":"Invoice #123"}],"stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":4}}`)
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Query().Get("after_id") == "" {
				fmt.Fprint(w, `{"data":[{"id":"claude-a","display_name":"Claude A"}],"has_more":true,"last_id":"claude-a"}`)
			} else {
				fmt.Fprint(w, `{"data":[{"id":"claude-b","display_name":"Claude B"}],"has_more":false,"last_id":"claude-b"}`)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	client := NewAnthropicMessagesClient(server.URL+"/v1", "sk-ant", server.Client())
	resp, err := client.Complete(context.Background(), ChatRequest{
		Model: "claude-vision",
		Messages: []ChatMessage{{
			Role: "user",
			ContentParts: []ChatContentPart{
				{Type: "text", Text: "Read invoice"},
				{Type: "image_url", ImageURL: &ChatImageURL{URL: "data:image/jpeg;base64,AAAA"}},
			},
		}},
	})
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if resp.Content != "Invoice #123" || resp.FinishReason != "stop" {
		t.Fatalf("resp = %#v", resp)
	}
	src := gotImageBlock["source"].(map[string]any)
	if gotImageBlock["type"] != "image" || src["type"] != "base64" || src["media_type"] != "image/jpeg" || src["data"] != "AAAA" {
		t.Fatalf("image block = %#v", gotImageBlock)
	}

	// Unsupported MIME type returns a clear error.
	_, err = client.Complete(context.Background(), ChatRequest{
		Model: "claude-vision",
		Messages: []ChatMessage{{
			Role: "user",
			ContentParts: []ChatContentPart{
				{Type: "image_url", ImageURL: &ChatImageURL{URL: "data:image/heic;base64,AAAA"}},
			},
		}},
	})
	if err == nil || !strings.Contains(err.Error(), "unsupported image media type") {
		t.Fatalf("unsupported MIME error = %v, want clear unsupported media type error", err)
	}

	models, err := client.ListModels(context.Background())
	if err != nil {
		t.Fatalf("ListModels: %v", err)
	}
	if len(models) != 2 || models[0].Name != "claude-a" || models[1].Name != "claude-b" {
		t.Fatalf("models = %#v, want 2 paginated models", models)
	}
}

func TestAnthropicBuilderDegradesToolHistoryToTextWhenNoTools(t *testing.T) {
	req, err := buildAnthropicRequest(ChatRequest{
		Model: "claude-test",
		Messages: []ChatMessage{
			{Role: "user", Content: "Hi"},
			{Role: "assistant", ToolCalls: []ChatToolCall{{ID: "t1", Name: "query", Args: `{"a":1}`}}},
			{Role: "tool", ToolCallID: "t1", Content: "42"},
			{Role: "user", Content: "Summarize"},
		},
	}, false)
	if err != nil {
		t.Fatalf("buildAnthropicRequest: %v", err)
	}
	for _, m := range req.Messages {
		for _, b := range m.Content {
			if b.Type == "tool_use" || b.Type == "tool_result" {
				t.Fatalf("found %s block when Tools was empty: %#v", b.Type, req.Messages)
			}
		}
	}
}

func TestOpenAICompatFallbackPenaltyArrayDeltaContentAndEmptyEOFError(t *testing.T) {
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if n == 1 {
			if _, ok := body["presence_penalty"]; !ok {
				t.Fatalf("attempt 1 missing presence_penalty")
			}
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":{"message":"Penalty is not enabled for models/gemini-3-flash"}}`)
			return
		}
		if _, ok := body["presence_penalty"]; ok {
			t.Fatalf("attempt 2 still sent presence_penalty after fallback")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		// Array-shaped delta.content (Mistral reasoning / multimodal chunks)
		fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"content":[{"type":"text","text":"Hallo "},{"type":"text","text":"Welt"}]},"finish_reason":"stop"}]}`+"\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer server.Close()

	client := NewChatCompletionsClient(server.URL, "k", server.Client())
	pen := 0.2
	stream := client.Stream(context.Background(), ChatRequest{
		Model:           "gemini-3-flash",
		Messages:        []ChatMessage{{Role: "user", Content: "hi"}},
		PresencePenalty: &pen,
	})
	var got strings.Builder
	for stream.Next() {
		got.WriteString(stream.Current().Delta)
	}
	if err := stream.Err(); err != nil {
		t.Fatalf("stream.Err() = %v", err)
	}
	if got.String() != "Hallo Welt" {
		t.Fatalf("delta = %q, want %q", got.String(), "Hallo Welt")
	}

	// Empty EOF stream with no events must surface an error once retries exhaust.
	eofServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
	}))
	defer eofServer.Close()
	eofClient := NewChatCompletionsClient(eofServer.URL, "k", eofServer.Client())
	eofClient.MaxRetries = 0
	eofStream := eofClient.Stream(context.Background(), ChatRequest{
		Model:    "m",
		Messages: []ChatMessage{{Role: "user", Content: "hi"}},
	})
	for eofStream.Next() {
	}
	if eofStream.Err() == nil {
		t.Fatal("expected non-nil error when stream closes with zero events")
	}
}

func TestAnthropicMalformedToolArgsUnpairedBlocksAndNullInputSchema(t *testing.T) {
	req, err := buildAnthropicRequest(ChatRequest{
		Model: "claude-sonnet-4",
		Tools: []ToolDefinition{{Name: "ping", InputSchema: json.RawMessage(`null`)}},
		Messages: []ChatMessage{
			{Role: "user", Content: "first"},
			// Malformed/truncated tool args + unanswered tool_use (followed by user message instead of tool result)
			{Role: "assistant", ToolCalls: []ChatToolCall{{ID: "tu_unmatched", Name: "ping", Args: `{"broken":`}}},
			{Role: "user", Content: "interrupted by user"},
			// Orphaned tool_result after user message
			{Role: "tool", ToolCallID: "tu_unmatched", Content: "stale"},
		},
	}, true)
	if err != nil {
		t.Fatalf("buildAnthropicRequest failed on malformed/unpaired history: %v", err)
	}
	if string(req.Tools[0].InputSchema) != `{"type":"object","properties":{}}` {
		t.Fatalf("null input_schema = %s, want default object schema", string(req.Tools[0].InputSchema))
	}
	for _, m := range req.Messages {
		for _, b := range m.Content {
			if b.Type == "tool_use" || b.Type == "tool_result" {
				t.Fatalf("expected unpaired %s block to degrade to text, got %#v", b.Type, req.Messages)
			}
		}
	}
}

func TestRetryBackoffJitterClientTimeoutAndRetryAfter(t *testing.T) {
	cfg := retryConfig{
		MaxRetries:     3,
		InitialBackoff: 100 * time.Millisecond,
		MaxBackoff:     1 * time.Second,
		MaxRetryAfter:  10 * time.Second,
	}
	// Backoff attempt 1 must be within jitter bounds [50ms, 150ms].
	for range 10 {
		d, ok := cfg.computeDelay(1, "")
		if !ok || d < 50*time.Millisecond || d > 150*time.Millisecond {
			t.Fatalf("jitter delay = (%v, %v), want [50ms, 150ms]", d, ok)
		}
	}
	// Short Retry-After honored; overly long Retry-After rejected.
	if d, ok := cfg.computeDelay(1, "2"); !ok || d != 2*time.Second {
		t.Fatalf("short Retry-After = (%v, %v), want (2s, true)", d, ok)
	}
	if _, ok := cfg.computeDelay(1, "30"); ok {
		t.Fatal("Retry-After: 30s should not be retried when maxRetryAfter=10s")
	}
	// Client timeout (context.DeadlineExceeded) must never retry.
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	if isRetryableTransportError(ctx, context.DeadlineExceeded) {
		t.Fatal("client context.DeadlineExceeded must not be retryable")
	}
}
