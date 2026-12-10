package llmwire

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

const (
	cacheTestFixed    = "fixed rules and directory"
	cacheTestVariable = "## Current context\nToday is Tuesday, 2026-12-08."
)

func promptCacheTestRequest(cache bool) ChatRequest {
	return ChatRequest{
		Model: "model",
		Tools: []ToolDefinition{
			{Name: "a_tool", Description: "first", InputSchema: json.RawMessage(`{"type":"object"}`)},
			{Name: "b_tool", Description: "second", InputSchema: json.RawMessage(`{"type":"object"}`)},
		},
		Messages: []ChatMessage{
			{Role: "system", Content: cacheTestFixed + "\n\n" + cacheTestVariable, StablePrefixLen: len(cacheTestFixed)},
			{Role: "user", Content: "question"},
			{Role: "assistant", ToolCalls: []ChatToolCall{{ID: "t1", Name: "a_tool", Args: `{}`}}},
			{Role: "tool", ToolCallID: "t1", Content: "result"},
		},
		PromptCache: cache,
	}
}

// countCacheControl counts cache_control keys anywhere in a decoded body.
func countCacheControl(value any) int {
	switch v := value.(type) {
	case map[string]any:
		n := 0
		for key, child := range v {
			if key == "cache_control" {
				n++
			}
			n += countCacheControl(child)
		}
		return n
	case []any:
		n := 0
		for _, child := range v {
			n += countCacheControl(child)
		}
		return n
	default:
		return 0
	}
}

func anthropicTestServer(t *testing.T, body *map[string]any, events string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(body); err != nil {
			t.Errorf("decode body: %v", err)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, events)
	}))
}

const anthropicCacheTestEvents = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":50,\"cache_creation_input_tokens\":100,\"cache_read_input_tokens\":800,\"output_tokens\":1}}}\n\n" +
	"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
	"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"ok\"}}\n\n" +
	"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
	"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":20}}\n\n" +
	"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"

func streamAnthropic(t *testing.T, req ChatRequest, events string) (map[string]any, *ChatUsage) {
	t.Helper()
	var body map[string]any
	server := anthropicTestServer(t, &body, events)
	defer server.Close()
	client, err := NewProviderClient(model.LLMBackendAnthropic, server.URL+"/v1", "key", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	stream := client.Stream(context.Background(), req)
	var usage *ChatUsage
	for stream.Next() {
		if ev := stream.Current(); ev.Usage != nil {
			usage = ev.Usage
		}
	}
	if err := stream.Err(); err != nil {
		t.Fatalf("stream: %v", err)
	}
	return body, usage
}

func TestAnthropicPromptCacheMarksToolsAndFixedSystemPart(t *testing.T) {
	body, usage := streamAnthropic(t, promptCacheTestRequest(true), anthropicCacheTestEvents)

	system, ok := body["system"].([]any)
	if !ok || len(system) != 2 {
		t.Fatalf("system = %#v, want two text blocks", body["system"])
	}
	fixed := system[0].(map[string]any)
	variable := system[1].(map[string]any)
	if fixed["type"] != "text" || fixed["text"] != cacheTestFixed {
		t.Fatalf("fixed block = %#v", fixed)
	}
	if cc, _ := fixed["cache_control"].(map[string]any); cc == nil || cc["type"] != "ephemeral" || len(cc) != 1 {
		t.Fatalf("fixed block cache_control = %#v, want {type: ephemeral}", fixed["cache_control"])
	}
	if variable["type"] != "text" || variable["text"] != cacheTestVariable || variable["cache_control"] != nil {
		t.Fatalf("variable block = %#v", variable)
	}

	tools := body["tools"].([]any)
	if first := tools[0].(map[string]any); first["cache_control"] != nil {
		t.Fatalf("first tool carries a cache marker: %#v", first)
	}
	last := tools[len(tools)-1].(map[string]any)
	if cc, _ := last["cache_control"].(map[string]any); cc == nil || cc["type"] != "ephemeral" {
		t.Fatalf("last tool cache_control = %#v", last["cache_control"])
	}
	if n := countCacheControl(body); n != 2 {
		t.Fatalf("request carries %d cache markers, want 2 (last tool, fixed system part)", n)
	}

	// input_tokens excludes cache reads and writes; the prompt is their sum.
	want := ChatUsage{PromptTokens: 950, CompletionTokens: 20, TotalTokens: 970, CachedPromptTokens: 800}
	if usage == nil || *usage != want {
		t.Fatalf("usage = %#v, want %#v", usage, want)
	}
}

func TestAnthropicWithoutPromptCacheKeepsStringSystem(t *testing.T) {
	body, _ := streamAnthropic(t, promptCacheTestRequest(false), anthropicCacheTestEvents)
	if body["system"] != cacheTestFixed+"\n\n"+cacheTestVariable {
		t.Fatalf("system = %#v, want one string", body["system"])
	}
	if n := countCacheControl(body); n != 0 {
		t.Fatalf("request carries %d cache markers, want none", n)
	}
}

func TestAnthropicPromptCacheWithoutStablePrefixOrTools(t *testing.T) {
	req := promptCacheTestRequest(true)
	req.Tools = nil
	req.Messages[0].StablePrefixLen = 0
	built, err := buildAnthropicRequest(req, true)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(built)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	if body["system"] != cacheTestFixed+"\n\n"+cacheTestVariable {
		t.Fatalf("system = %#v, want one string without a stable prefix", body["system"])
	}
	if n := countCacheControl(body); n != 0 {
		t.Fatalf("request carries %d cache markers, want none", n)
	}

	// Only the first system message gets a breakpoint.
	req = promptCacheTestRequest(true)
	req.Messages = append([]ChatMessage{req.Messages[0], {Role: "system", Content: "second", StablePrefixLen: 3}}, req.Messages[1:]...)
	built, err = buildAnthropicRequest(req, true)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ = json.Marshal(built)
	body = nil
	_ = json.Unmarshal(raw, &body)
	if n := countCacheControl(body); n != 2 {
		t.Fatalf("request carries %d cache markers, want 2", n)
	}
	if blocks := body["system"].([]any); len(blocks) != 3 || blocks[2].(map[string]any)["text"] != "second" {
		t.Fatalf("system blocks = %#v", blocks)
	}
}

func TestAnthropicMessageDeltaCumulativeCacheCounts(t *testing.T) {
	events := strings.Replace(anthropicCacheTestEvents,
		`"usage":{"output_tokens":20}`,
		`"usage":{"input_tokens":60,"cache_creation_input_tokens":0,"cache_read_input_tokens":900,"output_tokens":20}`, 1)
	_, usage := streamAnthropic(t, promptCacheTestRequest(true), events)
	want := ChatUsage{PromptTokens: 960, CompletionTokens: 20, TotalTokens: 980, CachedPromptTokens: 900}
	if usage == nil || *usage != want {
		t.Fatalf("usage = %#v, want %#v", usage, want)
	}
}

func TestAnthropicCompleteReportsCacheReads(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":5,"cache_read_input_tokens":300,"cache_creation_input_tokens":0}}`)
	}))
	defer server.Close()
	client := NewAnthropicMessagesClient(server.URL+"/v1", "key", server.Client())
	resp, err := client.Complete(context.Background(), promptCacheTestRequest(true))
	if err != nil {
		t.Fatal(err)
	}
	want := ChatUsage{PromptTokens: 310, CompletionTokens: 5, TotalTokens: 315, CachedPromptTokens: 300}
	if resp.Usage == nil || *resp.Usage != want {
		t.Fatalf("usage = %#v, want %#v", resp.Usage, want)
	}
}

func TestChatCompletionsBodyIgnoresPromptCache(t *testing.T) {
	withCache, _ := json.Marshal(chatCompletionRequestBody(promptCacheTestRequest(true), true))
	without, _ := json.Marshal(chatCompletionRequestBody(promptCacheTestRequest(false), true))
	if string(withCache) != string(without) {
		t.Fatalf("prompt cache changes the chat completions body:\n%s\n%s", withCache, without)
	}
	for _, needle := range []string{"cache_control", "prompt_cache", "stable_prefix"} {
		if strings.Contains(string(withCache), needle) {
			t.Fatalf("chat completions body contains %q: %s", needle, withCache)
		}
	}
	var body struct {
		Messages []struct {
			Role    string `json:"role"`
			Content any    `json:"content"`
		} `json:"messages"`
	}
	_ = json.Unmarshal(withCache, &body)
	if body.Messages[0].Role != "system" || body.Messages[0].Content != cacheTestFixed+"\n\n"+cacheTestVariable {
		t.Fatalf("system message = %#v, want one string", body.Messages[0])
	}
}

func TestChatCompletionsUsageReadsCachedTokens(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
		want ChatUsage
	}{
		{"cached", `{"choices":[],"usage":{"prompt_tokens":2000,"completion_tokens":30,"total_tokens":2030,"prompt_tokens_details":{"cached_tokens":1536}}}`,
			ChatUsage{PromptTokens: 2000, CompletionTokens: 30, TotalTokens: 2030, CachedPromptTokens: 1536}},
		{"no details", `{"choices":[],"usage":{"prompt_tokens":20,"completion_tokens":3,"total_tokens":23}}`,
			ChatUsage{PromptTokens: 20, CompletionTokens: 3, TotalTokens: 23}},
		{"null details", `{"choices":[],"usage":{"prompt_tokens":20,"completion_tokens":3,"total_tokens":23,"prompt_tokens_details":null}}`,
			ChatUsage{PromptTokens: 20, CompletionTokens: 3, TotalTokens: 23}},
		{"malformed details", `{"choices":[],"usage":{"prompt_tokens":20,"completion_tokens":3,"total_tokens":23,"prompt_tokens_details":{"cached_tokens":"many"}}}`,
			ChatUsage{PromptTokens: 20, CompletionTokens: 3, TotalTokens: 23}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			event, err := parseChatStreamEvent([]byte(tc.raw))
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			if event.Usage == nil || *event.Usage != tc.want {
				t.Fatalf("usage = %#v, want %#v", event.Usage, tc.want)
			}
		})
	}
}

func TestChatCompletionsCompleteReadsCachedTokens(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1200,"completion_tokens":4,"total_tokens":1204,"prompt_tokens_details":{"cached_tokens":1024}}}`)
	}))
	defer server.Close()
	client := NewChatCompletionsClient(server.URL+"/v1", "", server.Client())
	resp, err := client.Complete(context.Background(), ChatRequest{Model: "m", Messages: []ChatMessage{{Role: "user", Content: "hi"}}})
	if err != nil {
		t.Fatal(err)
	}
	want := ChatUsage{PromptTokens: 1200, CompletionTokens: 4, TotalTokens: 1204, CachedPromptTokens: 1024}
	if resp.Usage == nil || *resp.Usage != want {
		t.Fatalf("usage = %#v, want %#v", resp.Usage, want)
	}
}
