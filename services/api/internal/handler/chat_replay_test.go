package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestChatPersistSinkStoresModelFieldsWithoutStreamingThem(t *testing.T) {
	rec := httptest.NewRecorder()
	sink := &chatPersistSink{SSESink: agent.NewHTTPSSESink(rec, rec)}
	modelArgs := json.RawMessage(`{"limit":3}`)
	modelResult := `{"activities":[{"activity_id":"a-secret-1"}]}`
	_ = sink.Send(agent.SSEEvent{Type: agent.EventToolCall, ID: "m1", ToolCallID: "tc-1", Tool: "query_activities", Args: modelArgs, ToolStep: 1, ModelArgs: modelArgs})
	_ = sink.Send(agent.SSEEvent{Type: agent.EventToolResult, ID: "m1", ToolCallID: "tc-1", Tool: "query_activities", Summary: "1 row", ToolStep: 1, ModelResult: modelResult})
	// A result without a call event (tool not loaded) keeps its step.
	_ = sink.Send(agent.SSEEvent{Type: agent.EventToolResult, ID: "m1", ToolCallID: "tc-2", Tool: "gear_list", Summary: "load it first", ToolStep: 2, ModelArgs: json.RawMessage(`{}`), ModelResult: "load it first"})

	snap := sink.snapshot()
	if len(snap.toolCalls) != 2 {
		t.Fatalf("tool calls = %+v", snap.toolCalls)
	}
	first := snap.toolCalls[0]
	if first.Step != 1 || string(first.ModelArgs) != `{"limit":3}` || first.ModelResult != modelResult || first.Result != "1 row" {
		t.Fatalf("stored call = %+v", first)
	}
	if second := snap.toolCalls[1]; second.Step != 2 || second.ModelResult != "load it first" {
		t.Fatalf("upserted call = %+v", second)
	}
	if strings.Contains(rec.Body.String(), "a-secret-1") || strings.Contains(rec.Body.String(), "model_result") {
		t.Fatalf("SSE stream carries the model result: %s", rec.Body.String())
	}
}

func TestHistoryToolStepsGroupsByStepAndSkipsUnnumberedCalls(t *testing.T) {
	raw, _ := json.Marshal([]persistedToolCall{
		{ID: "legacy", Tool: "gear_list", Result: "old"},
		{ID: "c3", Tool: "aggregate_stats", Step: 2, ModelArgs: json.RawMessage(`{"x":1}`), ModelResult: `{"s":1}`},
		{ID: "c1", Tool: "query_activities", Step: 1, ModelArgs: json.RawMessage(`{}`), ModelResult: `{"a":1}`},
		{ID: "c2", Tool: "find_gear", Step: 1, ModelResult: ""},
	})
	steps := historyToolSteps(raw)
	if len(steps) != 2 || len(steps[0]) != 2 || len(steps[1]) != 1 {
		t.Fatalf("steps = %+v", steps)
	}
	if steps[0][0].Tool != "query_activities" || steps[0][1].Tool != "find_gear" || steps[0][1].Result != "" {
		t.Fatalf("step 1 = %+v", steps[0])
	}
	if steps[1][0].Tool != "aggregate_stats" || string(steps[1][0].Args) != `{"x":1}` || steps[1][0].Result != `{"s":1}` {
		t.Fatalf("step 2 = %+v", steps[1])
	}
	if historyToolSteps(json.RawMessage(`not json`)) != nil {
		t.Fatal("invalid JSON should yield no steps")
	}
}

func TestChatHistoryPayloadPassesToolStepsOfAssistantMessages(t *testing.T) {
	raw, _ := json.Marshal([]persistedToolCall{{ID: "c1", Tool: "query_activities", Step: 1, ModelResult: `{"a":1}`}})
	history := []*model.ChatMessage{
		{Role: "user", Content: "Zeig mir meine Aktivitäten"},
		{Role: "assistant", Content: "Hier sind sie.", ToolCalls: raw},
		{Role: "user", Content: "Benenne die erste um"},
	}
	payload := chatHistoryPayload(history, "Benenne die erste um")
	if len(payload) != 2 || len(payload[1].ToolSteps) != 1 || payload[1].ToolSteps[0][0].Result != `{"a":1}` {
		t.Fatalf("payload = %+v", payload)
	}
}

func TestClientToolCallsRemovesReplayFields(t *testing.T) {
	raw, _ := json.Marshal([]persistedToolCall{{ID: "c1", Tool: "query_activities", Args: json.RawMessage(`{"limit":3}`), Result: "3 rows", Step: 1, ModelArgs: json.RawMessage(`{"limit":3}`), ModelResult: `{"a":1}`}})
	got := string(clientToolCalls(raw))
	for _, field := range []string{"model_args", "model_result", "step"} {
		if strings.Contains(got, field) {
			t.Fatalf("client tool calls contain %s: %s", field, got)
		}
	}
	if !strings.Contains(got, `"result":"3 rows"`) || !strings.Contains(got, `"args":{"limit":3}`) {
		t.Fatalf("client tool calls lost visible fields: %s", got)
	}
	if clientToolCalls(nil) != nil {
		t.Fatal("empty tool calls should stay empty")
	}
}

// Messages stored before the cards left out the keys still contain them.
func TestClientToolCallsLeaveOutRouteKeys(t *testing.T) {
	const id = "0f8b1c2d-3e4f-4a5b-8c6d-7e8f9a0b1c2d"
	raw, _ := json.Marshal([]persistedToolCall{{
		ID: "c1", Tool: "plan_route_between", Args: json.RawMessage(`{"from":{"ref":"route-ref:` + id + `"}}`),
		Result: `{"distance_m":1200,"route_preview_token":"` + id + `"`,
	}})
	if got := string(clientToolCalls(raw)); strings.Contains(got, id) || !strings.Contains(got, "1200") {
		t.Fatalf("client tool calls = %s", got)
	}
}

type readTestConfig struct{ fakeAIBrokerConfigStore }

func (readTestConfig) GetLLMRole(context.Context, string) (model.LLMSystemConfig, string, error) {
	base, name := "http://llm.test/v1", "model"
	return model.LLMSystemConfig{Role: model.LLMRoleToolAgent, BackendType: "llama_server", APIBase: &base, ModelName: &name, Enabled: true}, "", nil
}

type failedReadRuntime struct {
	calls int
}

func (r *failedReadRuntime) ToolCatalog(context.Context, agent.ToolCatalogRequest) agent.ToolCatalog {
	return singleToolCatalog("run_sql", false)
}

func (r *failedReadRuntime) Execute(context.Context, agent.ToolRuntimeRequest, agent.SSESink) (agent.ToolRuntimeResult, error) {
	r.calls++
	return agent.ToolRuntimeResult{}, agent.ErrSQLArguments
}

func TestFailedReadsSuppressModelTextThroughPersistenceAndNextRequest(t *testing.T) {
	runtime := &failedReadRuntime{}
	var requests []llmwire.ChatRequest
	const claim = "I verified all 73 components."
	a := agent.New(agent.Config{
		DefaultProfile: "medium", Tools: runtime,
		LLMResolver: agent.NewLLMResolver(readTestConfig{}, agent.LLMResolverConfig{BaseURL: "http://llm.test/v1", APIKey: "key", Model: "model", ContextWindow: 32000}),
		StreamChat: func(_ context.Context, _ agent.LLMConfig, p llmwire.ChatRequest) agent.ChatStream {
			requests = append(requests, p)
			event := llmwire.ChatStreamEvent{FinishReason: "stop", Delta: claim}
			switch len(requests) {
			case 1, 2:
				event.FinishReason = "tool_calls"
				event.ToolCalls = []llmwire.ToolCallDelta{{ID: "reused", Name: "run_sql", Args: "{}"}}
				if len(requests) == 1 {
					event.Delta = "Checking."
				}
			case 4:
				event.Delta = "What do you want to check?"
			case 3:
			default:
				t.Fatal("unexpected summary call")
			}
			return &handlerFakeStream{events: []llmwire.ChatStreamEvent{event}}
		},
	})
	rec := httptest.NewRecorder()
	sink := &chatPersistSink{SSESink: agent.NewHTTPSSESink(rec, rec)}
	req := agent.ChatRequest{UserID: "u", SessionID: "s", MessageID: "m1", Message: "Check maintenance."}
	if err := a.Stream(t.Context(), req, sink); err != nil {
		t.Fatal(err)
	}
	snap := sink.snapshot()
	if len(requests) != 3 || runtime.calls != 2 || len(snap.toolCalls) != 2 || snap.readStatus != "failed" || snap.isError || snap.code != agent.CodeReadFailed || snap.content != "Checking.\n\n"+snap.codeText || strings.Count(snap.content, snap.codeText) != 1 {
		t.Fatalf("requests=%d calls=%d snapshot=%+v", len(requests), runtime.calls, snap)
	}
	for i, c := range snap.toolCalls {
		if c.CallIndex != i+1 || c.ID != "reused" || c.Outcome != "failed" || c.ReasonCode != "sql_arguments" {
			t.Fatal(c)
		}
	}
	raw, err := json.Marshal(snap.toolCalls)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(clientToolCalls(raw)), "model_result") || !strings.Contains(string(snap.metadataJSON()), `"read_status":"failed"`) {
		t.Fatal("missing status or private projection exposed")
	}
	history := []*model.ChatMessage{{Role: "user", Content: req.Message}, {Role: "assistant", Content: snap.content, ToolCalls: raw, Metadata: snap.metadataJSON()}}
	req.MessageID, req.Message = "m2", "Again?"
	req.History = chatHistoryPayload(history, req.Message)
	next := &chatPersistSink{SSESink: agent.NewHTTPSSESink(rec, rec)}
	if err := a.Stream(t.Context(), req, next); err != nil {
		t.Fatal(err)
	}
	outgoing, _ := json.Marshal(requests)
	if strings.Contains(string(outgoing), claim) || strings.Contains(rec.Body.String(), claim) || strings.Contains(snap.content, claim) {
		t.Fatal("suppressed text escaped")
	}
	replayed := 0
	for _, m := range requests[3].Messages {
		if m.Role == "tool" {
			replayed++
			if !m.IsError || !strings.Contains(m.Content, `"source":"replay"`) || !strings.Contains(m.Content, `"outcome":"failed"`) {
				t.Fatal(m)
			}
		}
	}
	if replayed != 2 || next.snapshot().readStatus != "none" {
		t.Fatalf("replayed=%d, next=%+v", replayed, next.snapshot())
	}
}

func TestReusedCallIDsKeepDecisionsAndOrphanResultsSeparate(t *testing.T) {
	rec := httptest.NewRecorder()
	sink := &chatPersistSink{SSESink: agent.NewHTTPSSESink(rec, rec)}
	for i, events := range [][]string{
		{agent.EventToolCall, agent.EventToolConfirmRequest, agent.EventToolConfirmed, agent.EventToolResult},
		{agent.EventToolCall, agent.EventToolConfirmRequest, agent.EventToolDeclined, agent.EventToolResult},
		{agent.EventToolCall, agent.EventToolAutoConfirmed, agent.EventToolResult},
		{agent.EventToolResult},
	} {
		for _, kind := range events {
			e := agent.SSEEvent{Type: kind, ID: "m1", Tool: "tool", ToolCallID: "same", CallIndex: i + 1, Summary: fmt.Sprint(i)}
			if err := sink.Send(e); err != nil {
				t.Fatal(err)
			}
		}
	}
	snap := sink.snapshot()
	if len(snap.toolCalls) != 4 || len(snap.confirmations) != 3 {
		t.Fatal(snap)
	}
	for i, c := range snap.toolCalls {
		if c.Result != fmt.Sprint(i) || c.CallIndex != i+1 {
			t.Fatal(c)
		}
	}
	for i, c := range snap.confirmations {
		if c.CallIndex != i+1 || c.Status != []string{"confirmed", "declined", "confirmed"}[i] {
			t.Fatal(c)
		}
	}
}

func TestRuleSampleHistoricalCards(t *testing.T) {
	for _, args := range []string{`{"rule_body":{"name":"private"}}`, `{"Rule_body":"private"}`, `{"rule_body":"private","rule_body":{}}`, `{"rule_id":"00000000-0000-4000-8000-000000000001","filter":{"unknown":"private"}}`} {
		raw := json.RawMessage(`[{"tool":"dry_run_rule","step":1,"args":` + args + `,"model_args":{"rule_body":"private"},"model_result":"private","result":"historical decision"}]`)
		public := string(clientToolCalls(raw))
		if strings.Contains(public, "private") || !strings.Contains(public, "historical decision") {
			t.Fatal(public)
		}
		steps := historyToolSteps(raw)
		if len(steps) != 1 || len(steps[0]) != 1 || len(steps[0][0].Args) > 0 || steps[0][0].Result != "" {
			t.Fatal(steps)
		}
		if calls := historyToolCalls(raw); len(calls) != 1 || strings.Contains(string(calls[0].Args), "private") {
			t.Fatal(calls)
		}
	}
}
