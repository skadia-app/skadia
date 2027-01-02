package handler

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/agent"
)

func TestChatPersistSinkStoresAutoConfirmedWrites(t *testing.T) {
	rec := httptest.NewRecorder()
	sink := &chatPersistSink{SSESink: agent.NewHTTPSSESink(rec, rec)}
	_ = sink.Send(agent.SSEEvent{
		Type:               agent.EventToolAutoConfirmed,
		ID:                 "m1",
		ToolCallID:         "tc-auto",
		Tool:               "rename_activity",
		Summary:            "Rename activity",
		SummaryParams:      map[string]any{"title": "Loop"},
		Preview:            map[string]any{"tool": "rename_activity"},
		ConfirmationSource: agent.ConfirmSourceAutoSingle,
	})
	_ = sink.Send(agent.SSEEvent{
		Type:                    agent.EventToolConfirmRequest,
		ID:                      "m1",
		ToolCallID:              "tc-ask",
		Tool:                    "bulk_tag_activities",
		Summary:                 "Tag activities",
		AutoConfirmReason:       agent.AutoConfirmNotSingleObject,
		SessionAutoConfirmOffer: false,
	})
	_ = sink.Send(agent.SSEEvent{Type: agent.EventToolConfirmed, ID: "m1", ToolCallID: "tc-ask", Tool: "bulk_tag_activities"})

	snap := sink.snapshot()
	if len(snap.confirmations) != 2 {
		t.Fatalf("confirmations = %+v", snap.confirmations)
	}
	auto := snap.confirmations[0]
	if auto.Status != "confirmed" || auto.Source != agent.ConfirmSourceAutoSingle || auto.Summary != "Rename activity" || auto.Preview == nil || auto.ToolCallID != "tc-auto" {
		t.Fatalf("auto confirmation = %+v", auto)
	}
	if user := snap.confirmations[1]; user.Status != "confirmed" || user.Source != "" {
		t.Fatalf("user confirmation = %+v", user)
	}
	meta := string(snap.metadataJSON())
	if !strings.Contains(meta, `"source":"auto_single"`) {
		t.Fatalf("metadata lacks the source: %s", meta)
	}
	body := rec.Body.String()
	for _, want := range []string{`"type":"chat.tool_auto_confirmed"`, `"confirmation_source":"auto_single"`, `"auto_confirm_reason":"not_single_object"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("SSE stream lacks %s: %s", want, body)
		}
	}
}

func TestHistoryToolCallsListsEveryStoredCall(t *testing.T) {
	raw, _ := json.Marshal([]persistedToolCall{
		{ID: "legacy", Tool: "get_gear_documents", Args: json.RawMessage(`{"gear_id":"g1"}`)},
		{ID: "c1", Tool: "resolve_entity", Step: 1, Args: json.RawMessage(`{"entity_type":"gear"}`), ModelArgs: json.RawMessage(`{"entity_type":"segment"}`)},
	})
	calls := historyToolCalls(raw)
	if len(calls) != 2 || calls[0].Tool != "get_gear_documents" || string(calls[0].Args) != `{"gear_id":"g1"}` {
		t.Fatalf("calls = %+v", calls)
	}
	if string(calls[1].Args) != `{"entity_type":"segment"}` {
		t.Fatalf("model args should win over public args: %+v", calls[1])
	}
	if got := historyToolCalls(json.RawMessage(`not json`)); len(got) != 1 || got[0].Tool != unreadableHistoryTool {
		t.Fatalf("unreadable calls = %+v, want one unknown tool", got)
	}
	if historyToolCalls(nil) != nil {
		t.Fatal("no stored calls should yield nil")
	}
}

// What the result of a call was found to be free of is stored with it for the
// next turn, but never with a call it cannot be tied to, and the browser does
// not get it.
func TestChatPersistSinkStoresFindings(t *testing.T) {
	rec := httptest.NewRecorder()
	sink := &chatPersistSink{SSESink: agent.NewHTTPSSESink(rec, rec)}
	want := map[string]bool{"gear_list": true, "find_gear": false, "get_gear_stats": false}
	for i, e := range []agent.SSEEvent{
		{ToolCallID: "c1", Tool: "gear_list", NoForeignText: true},
		{ToolCallID: "c2", Tool: "find_gear"},
		{Tool: "get_gear_stats", NoForeignText: true},
	} {
		e.ID, e.ToolStep = "m1", i+1
		e.Type = agent.EventToolCall
		_ = sink.Send(e)
		e.Type, e.Summary = agent.EventToolResult, "rows"
		_ = sink.Send(e)
	}
	// A result without its call and without an ID.
	_ = sink.Send(agent.SSEEvent{ID: "m1", Type: agent.EventToolResult, Tool: "gear_service_events", ToolStep: 4, Summary: "rows", NoForeignText: true})
	want["gear_service_events"] = false
	raw, err := json.Marshal(sink.snapshot().toolCalls)
	if err != nil {
		t.Fatal(err)
	}
	calls := historyToolCalls(raw)
	for _, step := range historyToolSteps(raw) {
		calls = append(calls, step...)
	}
	if len(calls) != 2*len(want) {
		t.Fatalf("calls: %+v", calls)
	}
	for _, call := range calls {
		if call.NoForeignText != want[call.Tool] {
			t.Errorf("history: %+v", call)
		}
	}
	if sent := rec.Body.String() + string(clientToolCalls(raw)); strings.Contains(sent, "foreign") {
		t.Errorf("sent to the browser: %s", sent)
	}
}

// TestChatPersistSinkStoresNotExecutedCalls: a call that never reached the
// tool runtime is stored as not executed, and the history for the next turn
// carries the marker; a reused call ID never relabels an executed call.
func TestChatPersistSinkStoresNotExecutedCalls(t *testing.T) {
	rec := httptest.NewRecorder()
	sink := &chatPersistSink{SSESink: agent.NewHTTPSSESink(rec, rec)}
	// Executed external call.
	_ = sink.Send(agent.SSEEvent{Type: agent.EventToolCall, ID: "m1", ToolCallID: "c1", Tool: "get_gear_documents", ToolStep: 1})
	_ = sink.Send(agent.SSEEvent{Type: agent.EventToolResult, ID: "m1", ToolCallID: "c1", Tool: "get_gear_documents", Summary: "doc text", ToolStep: 1})
	// Unknown tool name: only a result event.
	_ = sink.Send(agent.SSEEvent{Type: agent.EventToolResult, ID: "m1", ToolCallID: "c2", Tool: "invented_tool", Summary: "not available", ToolStep: 1, NotExecuted: true})
	// Over the per-step limit: call and result.
	_ = sink.Send(agent.SSEEvent{Type: agent.EventToolCall, ID: "m1", ToolCallID: "c3", Tool: "search_documents", ToolStep: 2})
	_ = sink.Send(agent.SSEEvent{Type: agent.EventToolResult, ID: "m1", ToolCallID: "c3", Tool: "search_documents", Summary: "not_executed", ToolStep: 2, NotExecuted: true})
	// A not-executed result reusing the executed call's ID.
	_ = sink.Send(agent.SSEEvent{Type: agent.EventToolResult, ID: "m1", ToolCallID: "c1", Tool: "invented_tool", Summary: "not available", ToolStep: 2, NotExecuted: true})
	// Without a call ID the result cannot be tied to its call.
	_ = sink.Send(agent.SSEEvent{Type: agent.EventToolCall, ID: "m1", Tool: "query_segments", ToolStep: 3})
	_ = sink.Send(agent.SSEEvent{Type: agent.EventToolResult, ID: "m1", Tool: "query_segments", Summary: "not_executed", ToolStep: 3, NotExecuted: true})

	snap := sink.snapshot()
	want := []struct {
		id, tool    string
		notExecuted bool
	}{
		{"c1", "get_gear_documents", false},
		{"c2", "invented_tool", true},
		{"c3", "search_documents", true},
		{"c1", "invented_tool", true},
		{"", "query_segments", false},
	}
	if len(snap.toolCalls) != len(want) {
		t.Fatalf("tool calls = %+v, want %d entries", snap.toolCalls, len(want))
	}
	for i, w := range want {
		got := snap.toolCalls[i]
		if got.ID != w.id || got.Tool != w.tool || got.NotExecuted != w.notExecuted {
			t.Fatalf("tool call %d = %+v, want id %q tool %q not_executed %v", i, got, w.id, w.tool, w.notExecuted)
		}
	}
	if snap.toolCalls[0].Result != "doc text" {
		t.Fatalf("executed call result = %q, want it kept", snap.toolCalls[0].Result)
	}

	raw, _ := json.Marshal(snap.toolCalls)
	calls := historyToolCalls(raw)
	for i, w := range want {
		if calls[i].Tool != w.tool || calls[i].NotExecuted != w.notExecuted {
			t.Fatalf("history call %d = %+v, want tool %q not_executed %v", i, calls[i], w.tool, w.notExecuted)
		}
	}
	for _, step := range historyToolSteps(raw) {
		for _, call := range step {
			if call.NotExecuted != (call.Tool == "invented_tool" || call.Tool == "search_documents") {
				t.Fatalf("history step call = %+v, marker does not match the stored call", call)
			}
		}
	}
	if client := string(clientToolCalls(raw)); strings.Contains(client, `"not_executed":`) {
		t.Fatalf("messages API exposes the not_executed marker: %s", client)
	}
}
