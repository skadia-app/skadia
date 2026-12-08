package handler

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/agent"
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
