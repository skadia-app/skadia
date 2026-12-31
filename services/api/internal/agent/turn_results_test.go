package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
)

// Exercise the actual tool loop with controlled runtime outcomes. Neither
// tool payloads nor assistant text tell the loop whether a read succeeded.
type resultRuntime struct {
	fakeToolRuntime
	replies  []ToolRuntimeResult
	failures []error
}

func (r *resultRuntime) ToolCatalog(context.Context, ToolCatalogRequest) ToolCatalog {
	var c ToolCatalog
	for _, name := range []string{"run_sql", "find_gear", "gear_component_detail", "preview_activity_selection", "retire_gear", "query_weather_at_point_time", "plan_route", "search_documents"} {
		c.Visible = append(c.Visible, ToolInfo{Name: name, Area: "other", Preview: name == "preview_activity_selection" || name == "plan_route", NoReplay: name == "search_documents", Write: name == "retire_gear", Definition: llmwire.ToolDefinition{Name: name, InputSchema: json.RawMessage(`{"type":"object"}`)}})
	}
	return c
}

func (r *resultRuntime) Execute(_ context.Context, req ToolRuntimeRequest, _ SSESink) (ToolRuntimeResult, error) {
	i := len(r.calls)
	r.calls = append(r.calls, req)
	if i < len(r.failures) && r.failures[i] != nil {
		return ToolRuntimeResult{}, r.failures[i]
	}
	if i < len(r.replies) {
		return r.replies[i], nil
	}
	return ToolRuntimeResult{Outcome: OutcomeSucceeded, Summary: `{"components":[],"count":0}`}, nil
}

func resultAgent(runtime *resultRuntime, stream ChatStreamFunc) *Agent {
	return New(Config{LLMResolver: NewLLMResolver(fakeLLMConfigStore{}, LLMResolverConfig{ContextWindow: 32000}), DefaultProfile: "medium", Tools: runtime, StreamChat: stream})
}

func TestReadGateUsesCurrentEvidence(t *testing.T) {
	success := ResultStatus{Outcome: OutcomeSucceeded}
	for _, tc := range []struct {
		name, tool, args string
		second           ToolRuntimeResult
		status           string
	}{
		{"empty gear", "gear_component_detail", "{}", ToolRuntimeResult{ResultStatus: success, Summary: `{"components":[],"count":0}`}, "mixed"},
		{"only helper", "find_gear", "{}", ToolRuntimeResult{ResultStatus: success, Summary: `{"gear":[]}`}, "failed"},
		{"constant", "run_sql", `{"sql":"SELECT 1"}`, ToolRuntimeResult{ResultStatus: success, Summary: `{"rows":[{"v":1}],"count":1,"visible_count":1,"has_more":false}`}, "failed"},
		{"empty SQL", "run_sql", `{"sql":"SELECT id FROM gear"}`, ToolRuntimeResult{ResultStatus: success, Summary: `{"rows":[],"count":0,"visible_count":0,"has_more":false}`}, "mixed"},
		{"hidden SQL", "run_sql", `{"sql":"SELECT id FROM gear"}`, ToolRuntimeResult{ResultStatus: success, Summary: `{"rows":[],"count":1,"visible_count":0,"has_more":false}`}, "failed"},
		{"unknown", "gear_component_detail", "{}", ToolRuntimeResult{Summary: `{"outcome":"succeeded","components":[]}`}, "failed"},
		{"invalid SQL count", "run_sql", `{"sql":"SELECT id FROM gear"}`, ToolRuntimeResult{ResultStatus: success, Summary: `{"rows":[],"count":0,"visible_count":"zero","has_more":false}`}, "failed"},
		{"plain SQL", "run_sql", `{"sql":"SELECT id FROM gear"}`, ToolRuntimeResult{ResultStatus: success, Summary: "map[rows:NaN]"}, "failed"},
		{"route preview", "plan_route", "{}", ToolRuntimeResult{ResultStatus: success, Summary: `{"route":"preview"}`}, "failed"},
		{"disabled documents", "search_documents", "{}", ToolRuntimeResult{Outcome: OutcomeBlocked, Summary: `{"documents":[]}`}, "failed"},
		{"empty documents", "search_documents", "{}", ToolRuntimeResult{ResultStatus: success, Summary: `{"documents":[]}`}, "mixed"},
		{"preview", "preview_activity_selection", "{}", ToolRuntimeResult{ResultStatus: success, Summary: "preview"}, "failed"},
		{"write", "retire_gear", "{}", ToolRuntimeResult{ResultStatus: success, Summary: "done"}, "failed"},
		{"prior action", "retire_gear", "{}", ToolRuntimeResult{Outcome: OutcomeSucceeded, Source: SourcePriorAction, Summary: "done"}, "failed"},
		{"declined", "query_weather_at_point_time", "{}", ToolRuntimeResult{Outcome: OutcomeDeclined, Summary: "refused"}, "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rt := &resultRuntime{failures: []error{sqlField}, replies: []ToolRuntimeResult{{}, tc.second}}
			var requests []llmwire.ChatRequest
			a := resultAgent(rt, func(_ context.Context, _ LLMConfig, params llmwire.ChatRequest) ChatStream {
				requests = append(requests, params)
				event := llmwire.ChatStreamEvent{FinishReason: "tool_calls", Usage: &llmwire.ChatUsage{PromptTokens: 10, CompletionTokens: 5}}
				switch len(requests) {
				case 1:
					event.ToolCalls = []llmwire.ToolCallDelta{loopCall("x", "run_sql", `{"sql":"SELECT missing FROM gear"}`)}
				case 2:
					event.Delta = "suppressed"
					event.ToolCalls = []llmwire.ToolCallDelta{loopCall("x", tc.tool, tc.args)}
				case 3:
					event.Delta = "answer"
					event.FinishReason = "stop"
				default:
					t.Fatal("unexpected extra request")
				}
				return &fakeStream{events: []llmwire.ChatStreamEvent{event}}
			})
			sink := runLoopTest(t, a)
			done := doneEvent(t, sink.events)
			raw, _ := json.Marshal(requests)
			if strings.Contains(string(raw), "suppressed") || done.ReadStatus != tc.status || done.Hops != 2 || done.Usage.TotalTokens != 45 || done.ContextUsage.TotalTokens != 15 {
				t.Fatalf("done=%+v requests=%s", done, raw)
			}
			var chunks []string
			for _, e := range sink.events {
				if e.Type == EventChunk {
					chunks = append(chunks, e.Delta)
				}
				if e.Type == EventToolResult && e.Tool == "plan_route" && !e.PreviewOnly {
					t.Fatal("missing route preview flag")
				}
				if e.Tool == "search_documents" && (len(e.ModelArgs) > 0 || e.ModelResult != "") {
					t.Fatal("document search became replayable")
				}
			}
			want := "answer"
			if tc.status == "failed" {
				want = done.CodeText
				if want == "" {
					t.Fatal("no controlled fallback")
				}
			}
			if !slices.Equal(chunks, []string{want}) {
				t.Fatalf("chunks %v, want %s", chunks, want)
			}
		})
	}
}

func TestInputErrorReasons(t *testing.T) {
	for err, want := range map[ToolInputError]string{"name is required": "invalid_input", ErrRoutePreviewGone: "route_preview_gone"} {
		var result ToolRuntimeResult
		result.setFailure(fmt.Errorf("saving: %w", err))
		if result.Outcome != OutcomeFailed || result.ReasonCode != want || result.Summary != string(err) {
			t.Errorf("%q: %+v", err, result)
		}
	}
}

func TestSQLFailureBudgetPerMessage(t *testing.T) {
	q1 := loopCall("a", "run_sql", `{"sql":"SELECT a FROM gear"}`)
	q2 := loopCall("b", "run_sql", `{"sql":"SELECT b FROM gear"}`)
	q3 := loopCall("c", "run_sql", `{"sql":"SELECT c FROM gear"}`)
	missing := loopCall("d", "run_sql", "{}")
	for _, tc := range []struct {
		name     string
		calls    []llmwire.ToolCallDelta
		failures []error
		codes    []string
		executed int
	}{
		{"duplicate", []llmwire.ToolCallDelta{q1, q1, q3}, []error{sqlField}, []string{"sql_field", "sql_repeat", "sql_limit"}, 1},
		{"arguments", []llmwire.ToolCallDelta{missing, missing, q1}, []error{ErrSQLArguments, ErrSQLArguments}, []string{"sql_arguments", "sql_arguments", "sql_limit"}, 2},
		{"different", []llmwire.ToolCallDelta{q1, q2, q3}, []error{sqlField, sqlSource}, []string{"sql_field", "sql_source", "sql_limit"}, 2},
		{"corrected column", []llmwire.ToolCallDelta{
			loopCall("e", "run_sql", `{"sql":"SELECT duration_s FROM activities"}`),
			loopCall("f", "run_sql", `{"sql":"SELECT elapsed_time_s FROM activities"}`),
		}, []error{sqlField, nil}, []string{"sql_field", ""}, 2},
		{"success does not reset", []llmwire.ToolCallDelta{q1, q2, q1, q3}, []error{sqlField, nil}, []string{"sql_field", "", "sql_repeat", "sql_limit"}, 2},
		{"transient", []llmwire.ToolCallDelta{q1, q1, q1, q1}, []error{context.DeadlineExceeded, ErrReadAuditConflict, errors.New("connection failed"), nil}, []string{"timeout", "call_conflict", "execution_failed", ""}, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for i := range tc.calls {
				tc.calls[i].Index = int64(i)
			}
			rt := &resultRuntime{failures: tc.failures}
			lm := &loopModel{steps: [][]llmwire.ToolCallDelta{tc.calls}}
			a := resultAgent(rt, lm.stream)
			sink := runLoopTest(t, a)
			var got []string
			for _, e := range sink.events {
				if e.Type == EventToolResult {
					got = append(got, e.ReasonCode)
					if e.CallIndex != len(got) || e.ModelResult == "" || !json.Valid([]byte(e.ModelResult)) {
						t.Fatal(e)
					}
				}
			}
			if !slices.Equal(got, tc.codes) || len(rt.calls) != tc.executed {
				t.Fatalf("reasons=%v executions=%d", got, len(rt.calls))
			}
			lm.steps = append(lm.steps, nil, []llmwire.ToolCallDelta{q1})
			runLoopTest(t, a)
			if len(rt.calls) != tc.executed+1 {
				t.Fatal("failure budget persisted into next message")
			}
		})
	}
}

// A call the rights refuse tells the model which area is closed, not just that
// something failed. A wrapped refusal counts too.
func TestRefusedCallNamesTheClosedArea(t *testing.T) {
	for _, tc := range []struct {
		name, tool, args string
		err              error
		want, not        string
	}{
		{"area", "find_gear", `{}`, &AccessDeniedError{Tool: "find_gear", Reason: ToolUnavailableDisabledByUser, Areas: []ReadScope{ScopeGear}}, "switched off what it needs: gear.", "temporary"},
		{"wrapped", "find_gear", `{}`, fmt.Errorf("read: %w", &AccessDeniedError{Reason: ToolUnavailableDisabledByUser, Areas: []ReadScope{ScopeGear, ScopeActivities}}), "gear, activities.", "temporary"},
		{"free query", "run_sql", `{"sql":"SELECT a FROM health_sleep"}`, &AccessDeniedError{Tool: "run_sql", Reason: ToolUnavailableDisabledByUser, Areas: []ReadScope{ScopeHealth}}, "switched off what it needs: health.", "query failed"},
		{"write", "retire_gear", `{}`, &AccessDeniedError{Tool: "retire_gear", Reason: ToolUnavailableDisabledByUser, WriteDisabled: true}, "this change is disabled", "switched off"},
		{"rights unreadable", "find_gear", `{}`, &AccessDeniedError{Reason: ToolUnavailableRights, Areas: []ReadScope{ScopeGear}}, "temporary problem", "switched off"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lm := &loopModel{steps: [][]llmwire.ToolCallDelta{{loopCall("a", tc.tool, tc.args)}}}
			sink := runLoopTest(t, resultAgent(&resultRuntime{failures: []error{tc.err}}, lm.stream))
			for _, e := range sink.events {
				if e.Type == EventToolResult && (e.Outcome != OutcomeBlocked || e.ReasonCode != "unavailable") {
					t.Errorf("event = %s/%s, want a blocked call", e.Outcome, e.ReasonCode)
				}
			}
			sent := lm.requests[1].Messages
			answer := sent[len(sent)-1]
			if answer.Role != "tool" || !strings.Contains(answer.Content, tc.want) || strings.Contains(answer.Content, tc.not) {
				t.Errorf("the model reads %s: %s", answer.Role, answer.Content)
			}
		})
	}
}

func TestFurtherReductionReactivatesReadGate(t *testing.T) {
	failed := newProjection("run_sql", "invalid", ResultStatus{Outcome: OutcomeFailed})
	good := newProjection("gear_component_detail", `{"components":[{"id":"`+strings.Repeat("晴", 300)+`"}]}`, ResultStatus{Outcome: OutcomeSucceeded})
	messages := []conversationMessage{{Role: "tool", read: true, projection: &failed, Content: marshalReplay(failed)}, {Role: "tool", read: true, projection: &good, Content: marshalReplay(good)}}
	if assessReads(messages).status != "mixed" {
		t.Fatal("missing initial success")
	}
	shrunk := shrinkToolResultsToContext(messages, nil, 0, estimatedRequestTokens(messages, nil, 0)-100)
	if assessReads(shrunk).status != "failed" || assessReads(messages).status != "mixed" || !json.Valid([]byte(shrunk[1].Content)) {
		t.Fatal(shrunk)
	}
}

func TestReplayRetainsPriorActionAndRejectsLegacyMetadata(t *testing.T) {
	raw := `{"source":"prior_action","outcome":"succeeded","coverage":"unknown","data":{"id":"a"}}`
	call := HistoryToolCall{Tool: "retire_gear", Result: raw}
	if got := historicalProjection(call); got.Source != SourceReplay || got.Outcome != OutcomeUnknown || got.PriorAction {
		t.Fatal(got)
	}
	call.Structured = true
	if got := historicalProjection(call); got.Source != SourceReplay || got.Outcome != OutcomeSucceeded || !got.PriorAction {
		t.Fatal(got)
	}
}

func TestFailedReadTermination(t *testing.T) {
	for _, end := range []string{"empty", "hop limit", "question", "cancel", "429"} {
		t.Run(end, func(t *testing.T) {
			rt := &resultRuntime{failures: []error{sqlField}, replies: []ToolRuntimeResult{{}, {AskUser: true, Question: "Which part?"}}}
			calls := 0
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			a := resultAgent(rt, func(_ context.Context, _ LLMConfig, params llmwire.ChatRequest) ChatStream {
				calls++
				if calls == 1 {
					return &fakeStream{events: []llmwire.ChatStreamEvent{{Delta: "Checking.", ToolCalls: []llmwire.ToolCallDelta{loopCall("x", "run_sql", `{"sql":"SELECT missing FROM gear"}`)}, FinishReason: "tool_calls"}}}
				}
				if calls != 2 {
					t.Fatal("extra summary request")
				}
				switch end {
				case "question":
					return &fakeStream{events: []llmwire.ChatStreamEvent{{Delta: "unverified", ToolCalls: []llmwire.ToolCallDelta{loopCall("y", "gear_component_detail", "{}")}, FinishReason: "tool_calls"}}}
				case "429":
					return &errorChatStream{err: &llmwire.UpstreamHTTPError{Status: 429, Body: "private"}}
				case "cancel":
					cancel()
				case "hop limit":
					if len(params.Tools) != 0 {
						t.Fatal("last hop offers tools")
					}
				}
				return &fakeStream{events: []llmwire.ChatStreamEvent{{FinishReason: "stop"}}}
			})
			if end == "hop limit" {
				a.profileStore = fakeProfileStore{value: []byte(`{"base_profile":"medium","overrides":{"max_hops":2}}`)}
			}
			sink := &captureSink{}
			err := a.Stream(ctx, ChatRequest{UserID: "u1", SessionID: "s1", MessageID: "m1", Message: "Check the data."}, sink)
			if (err != nil) != (end == "429" || end == "cancel") {
				t.Fatalf("stream error: %v", err)
			}
			var chunks []string
			var terminal []SSEEvent
			for _, e := range sink.events {
				switch e.Type {
				case EventChunk:
					chunks = append(chunks, e.Delta)
				case EventDone, EventError, EventUserQuestion:
					terminal = append(terminal, e)
				}
			}
			if calls != 2 || len(chunks) == 0 || chunks[0] != "Checking." {
				t.Fatalf("requests=%d chunks=%v", calls, chunks)
			}
			if end == "cancel" {
				if !errors.Is(err, context.Canceled) || len(chunks) != 1 || len(terminal) > 0 && terminal[0].Type == EventDone {
					t.Fatal(sink.events)
				}
				return
			}
			if len(terminal) != 1 {
				t.Fatal(terminal)
			}
			e := terminal[0]
			switch end {
			case "429":
				if len(chunks) != 1 || e.Type != EventError || e.Code != CodeRateLimited {
					t.Fatal(sink.events)
				}
			case "question":
				if len(chunks) != 1 || e.Type != EventUserQuestion || e.Question != "Which part?" || e.CallIndex != 2 {
					t.Fatal(sink.events)
				}
			default:
				if e.Type != EventDone || e.ReadStatus != "failed" || e.Code != CodeReadFailed || (e.StopReason == StopReasonHopLimit) != (end == "hop limit") || !slices.Equal(chunks, []string{"Checking.", "\n\n" + e.CodeText}) {
					t.Fatal(sink.events)
				}
			}
		})
	}
}

func TestReplayBoundedByFirstFittedRequest(t *testing.T) {
	const tool = "query_activities"
	raw := marshalReplay(map[string]any{"activities": []any{map[string]any{"id": "hidden", "title": strings.Repeat("晴", 2100)}}})
	runtime := &fakeToolRuntime{
		defs:   []llmwire.ToolDefinition{{Name: tool, InputSchema: json.RawMessage(`{"type":"object"}`)}},
		result: ToolRuntimeResult{ResultStatus: ResultStatus{Outcome: OutcomeSucceeded}, Summary: raw},
	}
	lm := &loopModel{steps: [][]llmwire.ToolCallDelta{{loopCall("x", tool, "{}")}}}
	a := newLoopTestAgent(`{"max_context_tokens":2600,"max_response_tokens":1200}`, runtime, lm)
	sink := runLoopTest(t, a)
	var stored []StoredToolCall
	for _, e := range sink.events {
		stored = StoreToolEvent(stored, e)
	}
	if len(lm.requests) != 2 || len(stored) != 1 {
		t.Fatalf("requests=%d stored=%d", len(lm.requests), len(stored))
	}
	sent := lm.requests[1].Messages
	first := sent[len(sent)-1]
	if first.Role != "tool" || !strings.Contains(first.Content, `"details_limited":true`) || strings.Contains(first.Content, "hidden") {
		t.Fatalf("expected tight first request, got %.160s", first.Content)
	}
	if stored[0].ModelResult != first.Content {
		t.Fatalf("stored evidence differs from first request: %.160s vs %.160s", stored[0].ModelResult, first.Content)
	}
	history := []ChatHistoryMessage{{Role: "user", Content: "Check."}, {Role: "assistant", Content: "Done.", ToolSteps: StoredToolSteps(stored)}}
	larger := buildConversation("", history, "Again?", 10, replayOptions{Turns: 1, Allowed: func(name string, _ json.RawMessage) bool { return name == tool }})
	for _, msg := range larger {
		if msg.Role == "tool" {
			if !msg.IsReplay || !strings.Contains(msg.Content, `"source":"replay"`) || strings.Contains(msg.Content, "hidden") {
				t.Fatal(msg.Content)
			}
			return
		}
	}
	t.Fatal("missing replay")
}

// The keys of places and route previews are for the model. The card shows
// neither the arguments nor the result with them.
func TestCardsLeaveOutRouteKeys(t *testing.T) {
	const tool, id = "plan_route_between", "0f8b1c2d-3e4f-4a5b-8c6d-7e8f9a0b1c2d"
	runtime := &fakeToolRuntime{
		defs:            []llmwire.ToolDefinition{{Name: tool, InputSchema: json.RawMessage(`{"type":"object"}`)}},
		result:          ToolRuntimeResult{ResultStatus: ResultStatus{Outcome: OutcomeSucceeded}, Summary: `{"preview":true,"distance_m":1200,"route_preview_token":"` + id + `"}`},
		publicArgsAllow: true,
	}
	lm := &loopModel{steps: [][]llmwire.ToolCallDelta{{loopCall("x", tool, `{"from":{"ref":"route-ref:`+id+`"},"profile_key":"synthetic"}`)}}}
	sink := runLoopTest(t, newLoopTestAgent(`{}`, runtime, lm))
	var stored []StoredToolCall
	for _, e := range sink.events {
		stored = StoreToolEvent(stored, e)
	}
	if len(stored) != 1 || len(lm.requests) != 2 {
		t.Fatalf("stored = %+v, %d requests", stored, len(lm.requests))
	}
	card := string(stored[0].Args) + stored[0].Result
	if strings.Contains(card, id) || !strings.Contains(card, "synthetic") || !strings.Contains(card, "1200") {
		t.Errorf("card = %s", card)
	}
	if !strings.Contains(string(stored[0].ModelArgs), id) || !strings.Contains(stored[0].ModelResult, id) {
		t.Errorf("the model lost the keys: %s, %s", stored[0].ModelArgs, stored[0].ModelResult)
	}
}
