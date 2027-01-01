package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/rules"
)

func TestAgentStreamExecutesToolCallThenStreamsFinalAnswer(t *testing.T) {
	runtime := &fakeToolRuntime{
		result: ToolRuntimeResult{Result: map[string]any{"ok": true}, Summary: `{"ok":true}`},
	}
	streams := []ChatStream{
		&fakeStream{events: []llmwire.ChatStreamEvent{{
			ToolCalls: []llmwire.ToolCallDelta{{
				Index: 0,
				ID:    "call-1",
				Name:  "query_activities",
				Args:  `{"limit":1}`,
			}},
			FinishReason: "tool_calls",
		}}},
		&fakeStream{events: []llmwire.ChatStreamEvent{{
			Delta:        "Fertig.",
			FinishReason: "stop",
		}}},
	}
	agent := New(Config{
		LLMResolver: NewLLMResolver(fakeLLMConfigStore{}, LLMResolverConfig{BaseURL: "http://llm.test/v1", APIKey: "key", Model: "model"}),
		Tools:       runtime,
		StreamChat: func(ctx context.Context, cfg LLMConfig, params llmwire.ChatRequest) ChatStream {
			if len(streams) == 0 {
				t.Fatal("unexpected extra stream call")
			}
			next := streams[0]
			streams = streams[1:]
			return next
		},
	})
	sink := &captureSink{}

	if err := agent.Stream(context.Background(), ChatRequest{
		UserID:    "user-1",
		SessionID: "session-1",
		MessageID: "message-1",
		Message:   "analysiere mein training",
	}, sink); err != nil {
		t.Fatalf("Stream: %v", err)
	}

	assertEventOrder(t, sink.events, []string{EventThinking, EventToolsLoaded, EventToolCall, EventToolResult, EventThinking, EventChunk, EventDone})
	if got := runtime.calls[0].ToolCallID; got != "call-1" {
		t.Fatalf("tool_call_id = %q, want call-1", got)
	}
}

func TestAgentStreamUserQuestionHardStopsAfterToolResult(t *testing.T) {
	runtime := &fakeToolRuntime{result: ToolRuntimeResult{AskUser: true, Question: "Tag anlegen?"}, writes: []string{"tag_activity"}}
	agent := New(Config{
		LLMResolver: NewLLMResolver(fakeLLMConfigStore{}, LLMResolverConfig{BaseURL: "http://llm.test/v1", APIKey: "key", Model: "model"}),
		Tools:       runtime,
		StreamChat: func(ctx context.Context, cfg LLMConfig, params llmwire.ChatRequest) ChatStream {
			return &fakeStream{events: []llmwire.ChatStreamEvent{{
				ToolCalls: []llmwire.ToolCallDelta{{
					Index: 0,
					ID:    "call-tag",
					Name:  "tag_activity",
					Args:  `{"activity_id":"a1","tag_name":"Gravel"}`,
				}},
				FinishReason: "tool_calls",
			}}}
		},
	})
	sink := &captureSink{}

	if err := agent.Stream(context.Background(), ChatRequest{UserID: "user-1", SessionID: "session-1", MessageID: "message-1", Message: "tagge aktivität"}, sink); err != nil {
		t.Fatalf("Stream: %v", err)
	}

	assertEventOrder(t, sink.events, []string{EventThinking, EventToolsLoaded, EventToolCall, EventUserQuestion})
}

func TestAgentStreamUserQuestionSkipsRemainingSameTurnToolCalls(t *testing.T) {
	runtime := &fakeToolRuntime{result: ToolRuntimeResult{AskUser: true, Question: "Tag anlegen?"}, writes: []string{"tag_activity"}}
	streamCalls := 0
	agent := New(Config{
		LLMResolver: NewLLMResolver(fakeLLMConfigStore{}, LLMResolverConfig{BaseURL: "http://llm.test/v1", APIKey: "key", Model: "model"}),
		Tools:       runtime,
		StreamChat: func(ctx context.Context, cfg LLMConfig, params llmwire.ChatRequest) ChatStream {
			streamCalls++
			if streamCalls > 1 {
				t.Fatal("unexpected follow-up model stream after user question")
			}
			return &fakeStream{events: []llmwire.ChatStreamEvent{{
				ToolCalls: []llmwire.ToolCallDelta{
					{Index: 0, ID: "call-tag", Name: "tag_activity", Args: `{"activity_id":"a1","tag_name":"Gravel"}`},
					{Index: 1, ID: "call-route", Name: "suggest_route", Args: `{"sport_type":"cycling"}`},
				},
				FinishReason: "tool_calls",
			}}}
		},
	})
	sink := &captureSink{}

	if err := agent.Stream(context.Background(), ChatRequest{UserID: "user-1", SessionID: "session-1", MessageID: "message-1", Message: "tagge und plane"}, sink); err != nil {
		t.Fatalf("Stream: %v", err)
	}
	if len(runtime.calls) != 1 || runtime.calls[0].ToolName != "tag_activity" {
		t.Fatalf("runtime calls = %#v, want only first ask_user tool call", runtime.calls)
	}
	assertEventOrder(t, sink.events, []string{EventThinking, EventToolsLoaded, EventToolCall, EventUserQuestion})
}

func TestAgentStreamStopsBeforeLLMWhenChatProfileDisabled(t *testing.T) {
	streamCalls := 0
	agent := New(Config{
		LLMResolver:  NewLLMResolver(fakeLLMConfigStore{}, LLMResolverConfig{BaseURL: "http://llm.test/v1", APIKey: "key", Model: "model"}),
		ProfileStore: fakeProfileStore{value: []byte(`{"enabled": false, "base_profile": "small"}`)},
		StreamChat: func(ctx context.Context, cfg LLMConfig, params llmwire.ChatRequest) ChatStream {
			streamCalls++
			return &fakeStream{}
		},
	})
	sink := &captureSink{}

	err := agent.Stream(context.Background(), ChatRequest{
		UserID:    "user-1",
		SessionID: "session-1",
		MessageID: "message-1",
		Message:   "analysiere mein training",
	}, sink)
	if err == nil {
		t.Fatal("Stream returned nil for disabled chat profile")
	}
	if streamCalls != 0 {
		t.Fatalf("StreamChat calls = %d, want 0", streamCalls)
	}
	assertEventOrder(t, sink.events, []string{EventError})
}

func TestAgentStreamEmitsLoadedToolsBeforeModelCall(t *testing.T) {
	runtime := &fakeToolRuntime{
		defs: []llmwire.ToolDefinition{
			{Name: "geocode_place", Description: "Orte suchen.", InputSchema: json.RawMessage(`{"type":"object"}`)},
			{Name: "analyze_route_points", Description: "Distanz messen.", InputSchema: json.RawMessage(`{"type":"object"}`)},
		},
	}
	streamCalled := false
	agent := New(Config{
		LLMResolver: NewLLMResolver(fakeLLMConfigStore{}, LLMResolverConfig{BaseURL: "http://llm.test/v1", APIKey: "key", Model: "model"}),
		Tools:       runtime,
		StreamChat: func(ctx context.Context, cfg LLMConfig, params llmwire.ChatRequest) ChatStream {
			streamCalled = true
			return &fakeStream{events: []llmwire.ChatStreamEvent{{
				Delta:        "Fertig.",
				FinishReason: "stop",
			}}}
		},
	})
	sink := &captureSink{}

	if err := agent.Stream(context.Background(), ChatRequest{
		UserID:    "user-1",
		SessionID: "session-1",
		MessageID: "message-1",
		Message:   "wie weit ist Beispielort A von Beispielort B entfernt?",
	}, sink); err != nil {
		t.Fatalf("Stream: %v", err)
	}
	if !streamCalled {
		t.Fatal("StreamChat was not called")
	}
	var loaded *SSEEvent
	for idx := range sink.events {
		if sink.events[idx].Type == EventToolsLoaded {
			loaded = &sink.events[idx]
			break
		}
	}
	if loaded == nil {
		t.Fatalf("events = %#v, want tools_loaded", sink.events)
	}
	if got := strings.Join(loaded.Tools, ","); got != "analyze_route_points,geocode_place" || loaded.Mode != ExposureFull {
		t.Fatalf("loaded tools = %#v", loaded.Tools)
	}
}

func TestAgentStreamEmitsLoadedToolsAfterContextFit(t *testing.T) {
	runtime := &fakeToolRuntime{
		defsByName: map[string]llmwire.ToolDefinition{
			"get_agent_service_status": {Name: "get_agent_service_status", Description: strings.Repeat("status ", 20), InputSchema: json.RawMessage(`{"type":"object"}`)},
			"geocode_place":            {Name: "geocode_place", Description: strings.Repeat("geocode ", 20), InputSchema: json.RawMessage(`{"type":"object"}`)},
			"resolve_user_location":    {Name: "resolve_user_location", Description: strings.Repeat("location ", 20), InputSchema: json.RawMessage(`{"type":"object"}`)},
			"resolve_route_place":      {Name: "resolve_route_place", Description: strings.Repeat("place ", 20), InputSchema: json.RawMessage(`{"type":"object"}`)},
			"analyze_route_points":     {Name: "analyze_route_points", Description: strings.Repeat("analysis ", 20), InputSchema: json.RawMessage(`{"type":"object"}`)},
			"query_geo_features":       {Name: "query_geo_features", Description: strings.Repeat("optional ", 900), InputSchema: json.RawMessage(`{"type":"object"}`)},
			"search_routes":            {Name: "search_routes", Description: strings.Repeat("optional ", 900), InputSchema: json.RawMessage(`{"type":"object"}`)},
		},
	}
	var captured llmwire.ChatRequest
	agent := New(Config{
		// The fixture answers on the first request. Exercise the fitted tool
		// offer directly, regardless of whether a separate choice step fits.
		FirstStep:   FirstStepTool,
		LLMResolver: NewLLMResolver(fakeLLMConfigStore{}, LLMResolverConfig{BaseURL: "http://llm.test/v1", APIKey: "key", Model: "model"}),
		ProfileStore: fakeProfileStore{value: []byte(`{
			"base_profile": "small",
			"overrides": {
				"max_context_tokens": 3300,
				"max_response_tokens": 750,
				"max_tools": 7
			}
		}`)},
		Tools: runtime,
		StreamChat: func(ctx context.Context, cfg LLMConfig, params llmwire.ChatRequest) ChatStream {
			captured = params
			return &fakeStream{events: []llmwire.ChatStreamEvent{{Delta: "Fertig.", FinishReason: "stop"}}}
		},
	})
	sink := &captureSink{}
	if err := agent.Stream(context.Background(), ChatRequest{
		AccountZone: new("UTC"),
		UserID:      "user-1",
		SessionID:   "session-1",
		MessageID:   "message-1",
		Message:     "Wie weit ist synthetischer Ort A von synthetischem Ort B entfernt?",
	}, sink); err != nil {
		t.Fatalf("Stream: %v", err)
	}
	var loaded *SSEEvent
	for idx := range sink.events {
		if sink.events[idx].Type == EventToolsLoaded {
			loaded = &sink.events[idx]
			break
		}
	}
	if loaded == nil {
		t.Fatalf("events = %#v, want tools_loaded", sink.events)
	}
	for _, name := range loaded.Tools {
		if !hasLLMToolDefinition(captured.Tools, name) {
			t.Fatalf("tools_loaded included %q but request tools were %#v", name, captured.Tools)
		}
	}
	for _, want := range []string{"get_agent_service_status", "geocode_place", "resolve_user_location", "resolve_route_place", "analyze_route_points"} {
		if !slices.Contains(loaded.Tools, want) {
			t.Fatalf("loaded tools = %#v, want required tool %q", loaded.Tools, want)
		}
	}
}

func TestAgentStreamRejectsUnplannedToolCallBeforeRuntime(t *testing.T) {
	runtime := &fakeToolRuntime{
		defsByName: map[string]llmwire.ToolDefinition{
			"query_activities": {Name: "query_activities", Description: "Activities.", InputSchema: json.RawMessage(`{"type":"object"}`)},
		},
	}
	streamCalls := 0
	agent := New(Config{
		LLMResolver: NewLLMResolver(fakeLLMConfigStore{}, LLMResolverConfig{BaseURL: "http://llm.test/v1", APIKey: "key", Model: "model"}),
		Tools:       runtime,
		StreamChat: func(ctx context.Context, cfg LLMConfig, params llmwire.ChatRequest) ChatStream {
			streamCalls++
			if streamCalls == 1 {
				return &fakeStream{events: []llmwire.ChatStreamEvent{{
					ToolCalls:    []llmwire.ToolCallDelta{{Index: 0, ID: "call-write", Name: "tag_activity", Args: `{"activity_id":"a1","tag_name":"x"}`}},
					FinishReason: "tool_calls",
				}}}
			}
			return &fakeStream{events: []llmwire.ChatStreamEvent{{Delta: "Fertig.", FinishReason: "stop"}}}
		},
	})
	sink := &captureSink{}
	if err := agent.Stream(context.Background(), ChatRequest{
		UserID:    "user-1",
		SessionID: "session-1",
		MessageID: "message-1",
		Message:   "zeige meine letzte aktivität",
	}, sink); err != nil {
		t.Fatalf("Stream: %v", err)
	}
	if len(runtime.calls) != 0 {
		t.Fatalf("runtime calls = %#v, want none", runtime.calls)
	}
	if !eventSummaryContains(sink.events, EventToolResult, `tool "tag_activity" is not available`) {
		t.Fatalf("events = %#v, want rejected tool result", sink.events)
	}
}

func TestAgentChatParamsUsesProviderSpecificOptionalFlags(t *testing.T) {
	// tiny allows one registry call per step, so parallel calls are disabled.
	profile := defaultProfiles["tiny"]
	fit := fittedChatRequest{Tools: []llmwire.ToolDefinition{{Name: "query_activities"}}}

	openAIParams := fit.chatParams(LLMConfig{Model: "model", BackendType: model.LLMBackendOpenAI}, &profile, "")
	if !openAIParams.IncludeUsage {
		t.Fatal("OpenAI chat params did not request streaming usage")
	}
	if !openAIParams.DisableParallelToolCalls {
		t.Fatal("OpenAI chat params did not disable parallel tool calls when tools are allowed")
	}

	anthropicParams := fit.chatParams(LLMConfig{Model: "model", BackendType: model.LLMBackendAnthropic}, &profile, "")
	if !anthropicParams.IncludeUsage || !anthropicParams.DisableParallelToolCalls {
		t.Fatal("Anthropic chat params did not enable usage and parallel tool control")
	}
	if anthropicParams.PresencePenalty != nil {
		t.Fatal("Anthropic chat params must omit presence_penalty")
	}

	llamaParams := fit.chatParams(LLMConfig{Model: "model", BackendType: model.LLMBackendLlamaServer}, &profile, "")
	if llamaParams.IncludeUsage {
		t.Fatal("llama_server chat params requested provider-specific streaming usage")
	}
	if llamaParams.DisableParallelToolCalls {
		t.Fatal("llama_server chat params sent provider-specific parallel tool control")
	}
}

func TestAgentChatParamsDisablesParallelToolCallsOnlyForOneCallPerStep(t *testing.T) {
	fit := fittedChatRequest{Tools: []llmwire.ToolDefinition{{Name: "query_activities"}}}
	for _, tc := range []struct {
		name            string
		maxToolsPerTurn int
		backend         string
		toolChoice      string
		want            bool
	}{
		{name: "one call openai", maxToolsPerTurn: 1, backend: model.LLMBackendOpenAI, want: true},
		{name: "one call anthropic", maxToolsPerTurn: 1, backend: model.LLMBackendAnthropic, want: true},
		{name: "unset limit counts as one", maxToolsPerTurn: 0, backend: model.LLMBackendOpenAI, want: true},
		{name: "two calls openai", maxToolsPerTurn: 2, backend: model.LLMBackendOpenAI, want: false},
		{name: "five calls anthropic", maxToolsPerTurn: 5, backend: model.LLMBackendAnthropic, want: false},
		{name: "one call tool choice none", maxToolsPerTurn: 1, backend: model.LLMBackendOpenAI, toolChoice: "none", want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			profile := defaultProfiles["small"]
			profile.MaxToolsPerTurn = tc.maxToolsPerTurn
			params := fit.chatParams(LLMConfig{Model: "model", BackendType: tc.backend}, &profile, tc.toolChoice)
			if params.DisableParallelToolCalls != tc.want {
				t.Fatalf("DisableParallelToolCalls = %v, want %v", params.DisableParallelToolCalls, tc.want)
			}
		})
	}
	for _, preset := range []string{"small", "medium", "large"} {
		profile := defaultProfiles[preset]
		params := fit.chatParams(LLMConfig{Model: "model", BackendType: model.LLMBackendOpenAI}, &profile, "")
		if params.DisableParallelToolCalls {
			t.Fatalf("%s preset disabled parallel tool calls", preset)
		}
	}
}

func TestAgentChatParamsCanRequireToolChoice(t *testing.T) {
	profile := defaultProfiles["small"]
	fit := fittedChatRequest{Tools: []llmwire.ToolDefinition{{Name: "query_activities"}}}
	params := fit.chatParams(LLMConfig{Model: "model", BackendType: model.LLMBackendLlamaServer}, &profile, "required")
	if params.ToolChoice != "required" {
		t.Fatalf("ToolChoice = %q, want required", params.ToolChoice)
	}
}

func TestNewLLMClientUsesLongTimeoutForLocalStreams(t *testing.T) {
	client, err := NewLLMClient(LLMConfig{BaseURL: "http://llm.test/v1"})
	if err != nil {
		t.Fatalf("NewLLMClient: %v", err)
	}
	openAIClient, ok := client.(*llmwire.ChatCompletionsClient)
	if !ok {
		t.Fatalf("client type = %T, want *llmwire.ChatCompletionsClient", client)
	}
	if openAIClient.HTTPClient == nil {
		t.Fatal("HTTPClient is nil")
	}
	if openAIClient.HTTPClient.Timeout < 10*time.Minute {
		t.Fatalf("HTTPClient.Timeout = %s, want at least 10m for local LLM streams", openAIClient.HTTPClient.Timeout)
	}
}

func TestAgentStreamFitsPromptToConfiguredContextWindow(t *testing.T) {
	runtime := &fakeToolRuntime{
		defs: []llmwire.ToolDefinition{{
			Name:        "query_activities",
			Description: "Aktivitäten lesen.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"limit":{"type":"integer"}}}`),
		}},
	}
	var captured llmwire.ChatRequest
	agent := New(Config{
		LLMResolver: NewLLMResolver(fakeLLMConfigStore{}, LLMResolverConfig{BaseURL: "http://llm.test/v1", APIKey: "key", Model: "model"}),
		ProfileStore: fakeProfileStore{value: []byte(`{
			"base_profile": "small",
			"overrides": {
				"max_context_tokens": 3500,
				"history_messages": 20,
				"max_response_tokens": 1500
			}
		}`)},
		Tools: runtime,
		StreamChat: func(ctx context.Context, cfg LLMConfig, params llmwire.ChatRequest) ChatStream {
			captured = params
			return &fakeStream{events: []llmwire.ChatStreamEvent{{
				Delta:        "Fertig.",
				FinishReason: "stop",
			}}}
		},
	})
	history := make([]ChatHistoryMessage, 0, 20)
	for range 20 {
		history = append(history, ChatHistoryMessage{
			Role:    "user",
			Content: "old-marker " + strings.Repeat("lange Historie ", 120),
		})
	}

	if err := agent.Stream(context.Background(), ChatRequest{
		UserID:    "user-1",
		SessionID: "session-1",
		MessageID: "message-1",
		Message:   "Wann war ich zuletzt Radfahren?",
		History:   history,
	}, &captureSink{}); err != nil {
		t.Fatalf("Stream: %v", err)
	}
	if got := estimateLLMRequestTokens(captured); got > 3500 {
		t.Fatalf("estimated request tokens = %d, want <= 3500", got)
	}
	if captured.MaxTokens == nil || *captured.MaxTokens >= 1500 {
		t.Fatalf("max_tokens = %v, want capped below profile response tokens", captured.MaxTokens)
	}
	oldHistoryMessages := 0
	for _, message := range captured.Messages {
		if strings.Contains(message.Content, "old-marker") {
			oldHistoryMessages++
		}
	}
	if oldHistoryMessages >= len(history) {
		t.Fatalf("captured all old history despite tight context budget: %#v", captured.Messages)
	}
}

func TestAgentStreamFitsPromptAfterToolResults(t *testing.T) {
	runtime := &fakeToolRuntime{
		defs: []llmwire.ToolDefinition{{
			Name:        "query_activities",
			Description: "Aktivitäten lesen.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"limit":{"type":"integer"}}}`),
		}},
		result: ToolRuntimeResult{Summary: strings.Repeat("sehr langes Tool-Ergebnis ", 180)},
	}
	var secondCall llmwire.ChatRequest
	streamCalls := 0
	agent := New(Config{
		LLMResolver: NewLLMResolver(fakeLLMConfigStore{}, LLMResolverConfig{BaseURL: "http://llm.test/v1", APIKey: "key", Model: "model"}),
		ProfileStore: fakeProfileStore{value: []byte(`{
			"base_profile": "small",
			"overrides": {
				"max_context_tokens": 2600,
				"max_response_tokens": 1200,
				"tool_result_limit": 40
			}
		}`)},
		Tools: runtime,
		StreamChat: func(ctx context.Context, cfg LLMConfig, params llmwire.ChatRequest) ChatStream {
			streamCalls++
			if streamCalls == 2 {
				secondCall = params
				return &fakeStream{events: []llmwire.ChatStreamEvent{{Delta: "Fertig.", FinishReason: "stop"}}}
			}
			return &fakeStream{events: []llmwire.ChatStreamEvent{{
				ToolCalls:    []llmwire.ToolCallDelta{{Index: 0, ID: "call-1", Name: "query_activities", Args: `{"limit":10}`}},
				FinishReason: "tool_calls",
			}}}
		},
	})

	if err := agent.Stream(context.Background(), ChatRequest{
		UserID:    "user-1",
		SessionID: "session-1",
		MessageID: "message-1",
		Message:   "Wann war ich zuletzt Radfahren?",
	}, &captureSink{}); err != nil {
		t.Fatalf("Stream: %v", err)
	}
	if streamCalls != 2 {
		t.Fatalf("stream calls = %d, want 2", streamCalls)
	}
	if got := estimateLLMRequestTokens(secondCall); got > 2600 {
		t.Fatalf("estimated second request tokens = %d, want <= 2600", got)
	}
}

func TestAgentStreamStopsWhenBaseRequestCannotFitContext(t *testing.T) {
	streamCalls := 0
	agent := New(Config{
		LLMResolver: NewLLMResolver(fakeLLMConfigStore{}, LLMResolverConfig{BaseURL: "http://llm.test/v1", APIKey: "key", Model: "model"}),
		ProfileStore: fakeProfileStore{value: []byte(`{
			"base_profile": "small",
			"overrides": {
				"max_context_tokens": 1024,
				"max_response_tokens": 1000
			}
		}`)},
		StreamChat: func(ctx context.Context, cfg LLMConfig, params llmwire.ChatRequest) ChatStream {
			streamCalls++
			return &fakeStream{}
		},
	})

	err := agent.Stream(context.Background(), ChatRequest{
		UserID:    "user-1",
		SessionID: "session-1",
		MessageID: "message-1",
		Message:   strings.Repeat("lange aktuelle Frage ", 600),
	}, &captureSink{})
	if err == nil {
		t.Fatal("Stream returned nil, want context budget error")
	}
	if streamCalls != 0 {
		t.Fatalf("stream calls = %d, want 0", streamCalls)
	}
}

type closeTrackingStream struct {
	fakeStream
	closes int
}

func (s *closeTrackingStream) Close() error {
	s.closes++
	return nil
}

type failingEventSink struct {
	captureSink
	err error
}

func (s *failingEventSink) Send(SSEEvent) error { return s.err }

func TestCollectLLMStreamClosesOnEarlyReturn(t *testing.T) {
	collect := func(t *testing.T, event llmwire.ChatStreamEvent, sink SSESink) error {
		t.Helper()
		stream := &closeTrackingStream{}
		stream.events = []llmwire.ChatStreamEvent{event, {Delta: "unread"}}
		_, err := collectLLMStream("m", stream, sink, nil)
		if stream.idx != 1 || stream.closes != 1 {
			t.Errorf("events read = %d, closes = %d, want one of each", stream.idx, stream.closes)
		}
		return err
	}

	t.Run("sink failure", func(t *testing.T) {
		sendErr := errors.New("client disconnected")
		err := collect(t, llmwire.ChatStreamEvent{Delta: "answer"}, &failingEventSink{err: sendErr})
		if !errors.Is(err, sendErr) {
			t.Fatalf("collection error = %v, want %v", err, sendErr)
		}
	})
	t.Run("invalid tool index", func(t *testing.T) {
		event := llmwire.ChatStreamEvent{ToolCalls: []llmwire.ToolCallDelta{{Index: -1}}}
		if err := collect(t, event, &captureSink{}); err == nil {
			t.Fatal("expected invalid tool index error")
		}
	})
}

func TestCollectLLMStreamAccumulatesSplitToolDeltasAndGeneratesMissingIDs(t *testing.T) {
	stream := &fakeStream{events: []llmwire.ChatStreamEvent{
		{ToolCalls: []llmwire.ToolCallDelta{
			{Index: 1, Name: "tag_", Args: `{"activity_`},
			{Index: 0, Name: "query_", Args: `{"limit":`},
		}},
		{ToolCalls: []llmwire.ToolCallDelta{
			{Index: 0, ID: "late-call-0", Name: "activities", Args: `1}`},
			{Index: 1, Name: "activity", Args: `id":"a1"}`},
		}, FinishReason: "tool_calls"},
	}}

	res, err := collectLLMStream("message-1", stream, &captureSink{}, &TokenUsage{})
	if err != nil {
		t.Fatalf("collectLLMStream: %v", err)
	}
	calls, finishReason, streamed := res.toolCalls, res.finishReason, res.streamed
	if streamed {
		t.Fatal("streamed = true, want false for tool-only chunks")
	}
	if finishReason != "tool_calls" {
		t.Fatalf("finishReason = %q, want tool_calls", finishReason)
	}
	if len(calls) != 2 {
		t.Fatalf("len(calls) = %d, want 2: %#v", len(calls), calls)
	}
	if calls[0].ID != "late-call-0" || calls[0].Name != "query_activities" || calls[0].Args != `{"limit":1}` {
		t.Fatalf("call[0] = %#v", calls[0])
	}
	if calls[1].Name != "tag_activity" || calls[1].Args != `{"activity_id":"a1"}` {
		t.Fatalf("call[1] = %#v", calls[1])
	}
	if _, err := uuid.Parse(calls[1].ID); err != nil {
		t.Fatalf("call[1].ID = %q, want generated UUID: %v", calls[1].ID, err)
	}
}

func TestCollectLLMStreamDoesNotExecuteTextFallbackToolEnvelope(t *testing.T) {
	stream := &fakeStream{events: []llmwire.ChatStreamEvent{{
		Delta:        `{"name":"run_sql","arguments":{"sql":"SELECT * FROM activities"}}`,
		FinishReason: "stop",
	}}}
	sink := &captureSink{}

	res, err := collectLLMStream("message-1", stream, sink, &TokenUsage{})
	if err != nil {
		t.Fatalf("collectLLMStream: %v", err)
	}
	calls, finishReason, streamed := res.toolCalls, res.finishReason, res.streamed
	if len(calls) != 0 {
		t.Fatalf("calls = %#v, want no free-text fallback tool execution", calls)
	}
	if finishReason != "stop" {
		t.Fatalf("finishReason = %q, want stop", finishReason)
	}
	if !streamed || len(sink.events) != 1 || sink.events[0].Type != EventChunk {
		t.Fatalf("streamed=%v events=%#v, want plain assistant text streamed", streamed, sink.events)
	}
}

func TestCollectLLMStreamDoesNotDuplicateRepeatedFullToolNames(t *testing.T) {
	stream := &fakeStream{events: []llmwire.ChatStreamEvent{
		{ToolCalls: []llmwire.ToolCallDelta{{Index: 0, ID: "call-1", Name: "run_sql", Args: `{"sql":`}}},
		{ToolCalls: []llmwire.ToolCallDelta{{Index: 0, Name: "run_sql", Args: `"SELECT 1"}`}}, FinishReason: "tool_calls"},
	}}
	res, err := collectLLMStream("message-1", stream, &captureSink{}, &TokenUsage{})
	if err != nil {
		t.Fatalf("collectLLMStream: %v", err)
	}
	calls := res.toolCalls
	if len(calls) != 1 || calls[0].Name != "run_sql" {
		t.Fatalf("calls = %#v, want one run_sql call", calls)
	}
}

func TestCollectLLMStreamPreservesRepeatedSubstringChunksInToolName(t *testing.T) {
	stream := &fakeStream{events: []llmwire.ChatStreamEvent{
		{ToolCalls: []llmwire.ToolCallDelta{{Index: 0, ID: "call-1", Name: "get", Args: `{`}}},
		{ToolCalls: []llmwire.ToolCallDelta{{Index: 0, Name: "_"}}},
		{ToolCalls: []llmwire.ToolCallDelta{{Index: 0, Name: "activity"}}},
		{ToolCalls: []llmwire.ToolCallDelta{{Index: 0, Name: "_"}}},
		{ToolCalls: []llmwire.ToolCallDelta{{Index: 0, Name: "detail", Args: `"id":"a1"}`}}, FinishReason: "tool_calls"},
	}}
	res, err := collectLLMStream("message-1", stream, &captureSink{}, &TokenUsage{})
	if err != nil {
		t.Fatalf("collectLLMStream: %v", err)
	}
	calls := res.toolCalls
	if len(calls) != 1 || calls[0].Name != "get_activity_detail" {
		t.Fatalf("calls = %#v, want get_activity_detail", calls)
	}
}

func TestCollectLLMStreamSplitsDistinctIDsSharingIndexZero(t *testing.T) {
	stream := &fakeStream{events: []llmwire.ChatStreamEvent{
		{ToolCalls: []llmwire.ToolCallDelta{{Index: 0, ID: "call-a", Name: "query_activities", Args: `{"limit":1}`}}},
		{ToolCalls: []llmwire.ToolCallDelta{{Index: 0, ID: "call-b", Name: "get_gear_stats", Args: `{}`}}, FinishReason: "tool_calls"},
	}}
	res, err := collectLLMStream("message-1", stream, &captureSink{}, &TokenUsage{})
	if err != nil {
		t.Fatalf("collectLLMStream: %v", err)
	}
	calls := res.toolCalls
	if len(calls) != 2 {
		t.Fatalf("len(calls) = %d, want 2: %#v", len(calls), calls)
	}
	if calls[0].ID != "call-a" || calls[0].Name != "query_activities" || calls[0].Args != `{"limit":1}` {
		t.Fatalf("call[0] = %#v", calls[0])
	}
	if calls[1].ID != "call-b" || calls[1].Name != "get_gear_stats" || calls[1].Args != `{}` {
		t.Fatalf("call[1] = %#v", calls[1])
	}
}

func TestCollectLLMStreamSuppressesSplitRawToolMarkupAndPreservesPrefix(t *testing.T) {
	stream := &fakeStream{events: []llmwire.ChatStreamEvent{
		{Delta: "Ich schaue nach. <to"},
		{Delta: "ol_call>{\"name\":\"run_sql\"}</tool_call>", FinishReason: "stop"},
	}}
	sink := &captureSink{}
	res, err := collectLLMStream("message-1", stream, sink, &TokenUsage{})
	if err != nil {
		t.Fatalf("collectLLMStream: %v", err)
	}
	if !res.streamed {
		t.Fatal("streamed = false, want true for clean prefix")
	}
	if res.content != "Ich schaue nach. " {
		t.Fatalf("content = %q, want %q", res.content, "Ich schaue nach. ")
	}
	var emitted strings.Builder
	for _, ev := range sink.events {
		if ev.Type == EventChunk {
			emitted.WriteString(ev.Delta)
		}
	}
	if emitted.String() != "Ich schaue nach. " {
		t.Fatalf("emitted = %q, want %q", emitted.String(), "Ich schaue nach. ")
	}
}

func TestTrimConversationToContextRemovesToolPairsAtomicallyAndDropsLeadingAssistant(t *testing.T) {
	msgs := []conversationMessage{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: "turn 1 " + strings.Repeat("a", 200)},
		{Role: "assistant", ToolCalls: []pendingToolCall{{ID: "c1", Name: "query", Args: `{}`}}},
		{Role: "tool", ToolCallID: "c1", Content: strings.Repeat("b", 200)},
		{Role: "user", Content: "turn 2"},
	}
	trimmed := trimConversationToContext(msgs, nil, 50, 120)
	if len(trimmed) < 2 || trimmed[0].Role != "system" || trimmed[1].Role != "user" {
		t.Fatalf("trimmed = %#v, want system followed by user without orphaned tool messages", trimmed)
	}
	for _, m := range trimmed {
		if m.Role == "tool" {
			t.Fatalf("trimmed left orphaned tool message: %#v", trimmed)
		}
	}
}

func TestBuildConversationDropsLeadingAssistantHistory(t *testing.T) {
	msgs := buildConversation("sys", []ChatHistoryMessage{
		{Role: "assistant", Content: "stale assistant"},
		{Role: "user", Content: "u1"},
		{Role: "assistant", Content: "a1"},
	}, "u2", 3, replayOptions{})
	if len(msgs) != 4 || msgs[1].Role != "user" || msgs[1].Content != "u1" {
		t.Fatalf("msgs = %#v, want leading assistant dropped", msgs)
	}
}

func TestCollectLLMStreamEmitsSingleReasoningThinkingIndicatorAndPreservesExtraContent(t *testing.T) {
	stream := &fakeStream{events: []llmwire.ChatStreamEvent{
		{ReasoningDelta: "thinking part 1"},
		{ReasoningDelta: "thinking part 2"},
		{ToolCalls: []llmwire.ToolCallDelta{{
			Index:        0,
			ID:           "call-gem",
			Name:         "query_activities",
			Args:         `{}`,
			ExtraContent: json.RawMessage(`{"google":{"thought_signature":"sig-123"}}`),
		}}, FinishReason: "tool_calls"},
	}}
	sink := &captureSink{}
	res, err := collectLLMStream("msg-1", stream, sink, &TokenUsage{})
	if err != nil {
		t.Fatalf("collectLLMStream: %v", err)
	}
	thinkingCount := 0
	for _, ev := range sink.events {
		if ev.Type == EventThinking && ev.Step == ThinkingReasoning {
			thinkingCount++
		}
	}
	if thinkingCount != 1 {
		t.Fatalf("ThinkingReasoning count = %d, want 1", thinkingCount)
	}
	if res.reasoningContent != "thinking part 1thinking part 2" {
		t.Fatalf("reasoningContent = %q", res.reasoningContent)
	}
	if len(res.toolCalls) != 1 || !strings.Contains(string(res.toolCalls[0].ExtraContent), "sig-123") {
		t.Fatalf("toolCalls = %#v, want preserved ExtraContent", res.toolCalls)
	}
}

func TestTruncateIsRuneSafeForUTF8(t *testing.T) {
	input := "Höhenmeter: äöüß🚴"
	got := truncate(input, 15)
	if !strings.HasPrefix(input, got) || len([]rune(got)) != 15 {
		t.Fatalf("truncate(%q, 15) = %q (runes=%d), want valid 15-rune prefix", input, got, len([]rune(got)))
	}
	for _, r := range got {
		if r == '\uFFFD' {
			t.Fatalf("truncate produced invalid UTF-8 replacement rune in %q", got)
		}
	}
}

func TestAgentStreamOmitsToolCallArgsWhenRuntimeMarksThemPrivate(t *testing.T) {
	runtime := &fakeToolRuntime{
		result:          ToolRuntimeResult{Result: map[string]any{"ok": true}, Summary: `{"ok":true}`},
		publicArgsAllow: false,
	}
	streams := []ChatStream{
		&fakeStream{events: []llmwire.ChatStreamEvent{{
			ToolCalls: []llmwire.ToolCallDelta{{
				Index: 0,
				ID:    "call-write",
				Name:  "create_gear",
				Args:  `{"name":"Secret Bike","api_key":"secret"}`,
			}},
			FinishReason: "tool_calls",
		}}},
		&fakeStream{events: []llmwire.ChatStreamEvent{{
			Delta:        "Fertig.",
			FinishReason: "stop",
		}}},
	}
	agent := New(Config{
		LLMResolver: NewLLMResolver(fakeLLMConfigStore{}, LLMResolverConfig{BaseURL: "http://llm.test/v1", APIKey: "key", Model: "model"}),
		Tools:       runtime,
		StreamChat: func(ctx context.Context, cfg LLMConfig, params llmwire.ChatRequest) ChatStream {
			next := streams[0]
			streams = streams[1:]
			return next
		},
	})
	sink := &captureSink{}

	if err := agent.Stream(context.Background(), ChatRequest{
		UserID:    "user-1",
		SessionID: "session-1",
		MessageID: "message-1",
		Message:   "lege gear an",
	}, sink); err != nil {
		t.Fatalf("Stream: %v", err)
	}

	for _, event := range sink.events {
		if event.Type == EventToolCall && len(event.Args) > 0 {
			t.Fatalf("tool_call event leaked args: %s", event.Args)
		}
	}
}

func TestAgentStreamOmitsToolCallArgsWhenRuntimeHasNoPublicArgsGate(t *testing.T) {
	runtime := &fakeToolRuntimeNoPublicArgs{result: ToolRuntimeResult{Result: map[string]any{"ok": true}, Summary: `{"ok":true}`}}
	streams := []ChatStream{
		&fakeStream{events: []llmwire.ChatStreamEvent{{
			ToolCalls: []llmwire.ToolCallDelta{{
				Index: 0,
				ID:    "call-write",
				Name:  "create_gear",
				Args:  `{"name":"Secret Bike"}`,
			}},
			FinishReason: "tool_calls",
		}}},
		&fakeStream{events: []llmwire.ChatStreamEvent{{
			Delta:        "Fertig.",
			FinishReason: "stop",
		}}},
	}
	agent := New(Config{
		LLMResolver: NewLLMResolver(fakeLLMConfigStore{}, LLMResolverConfig{BaseURL: "http://llm.test/v1", APIKey: "key", Model: "model"}),
		Tools:       runtime,
		StreamChat: func(ctx context.Context, cfg LLMConfig, params llmwire.ChatRequest) ChatStream {
			next := streams[0]
			streams = streams[1:]
			return next
		},
	})
	sink := &captureSink{}
	if err := agent.Stream(context.Background(), ChatRequest{
		UserID:    "user-1",
		SessionID: "session-1",
		MessageID: "message-1",
		Message:   "lege gear an",
	}, sink); err != nil {
		t.Fatalf("Stream: %v", err)
	}
	for _, event := range sink.events {
		if event.Type == EventToolCall && len(event.Args) > 0 {
			t.Fatalf("tool_call event leaked args: %s", event.Args)
		}
	}
}

type fakeToolRuntime struct {
	result          ToolRuntimeResult
	calls           []ToolRuntimeRequest
	publicArgsAllow bool
	defs            []llmwire.ToolDefinition
	defsByName      map[string]llmwire.ToolDefinition
	// writes are the write tools the user enabled.
	writes []string
}

// ToolCatalog offers defsByName, else defs, else the core read tools and the
// write tools the user enabled.
func (r *fakeToolRuntime) ToolCatalog(_ context.Context, req ToolCatalogRequest) ToolCatalog {
	defs := r.defs
	if r.defsByName != nil {
		defs = slices.Collect(maps.Values(r.defsByName))
	} else if len(defs) == 0 {
		for _, name := range append(unroutedCoreReadTools(&ModelProfile{EnableSQLAgent: true}), r.writes...) {
			defs = append(defs, llmwire.ToolDefinition{Name: name, Description: name, InputSchema: json.RawMessage(`{"type":"object"}`)})
		}
	}
	return plainCatalog(defs, req)
}

// plainCatalog lists definitions without areas or rights.
func plainCatalog(defs []llmwire.ToolDefinition, req ToolCatalogRequest) ToolCatalog {
	catalog := ToolCatalog{Unavailable: map[string]string{}, Areas: []ToolArea{{Name: "other", Description: "Tools"}}}
	for _, def := range defs {
		if def.Name == "run_sql" && !req.SQLEnabled {
			catalog.Unavailable[def.Name] = ToolUnavailableDisabledByUser
			continue
		}
		catalog.Visible = append(catalog.Visible, ToolInfo{Name: def.Name, Area: "other", Summary: truncate(def.Description, 90), Definition: def})
	}
	slices.SortFunc(catalog.Visible, func(x, y ToolInfo) int { return strings.Compare(x.Name, y.Name) })
	return catalog
}

func (r *fakeToolRuntime) Execute(ctx context.Context, req ToolRuntimeRequest, sink SSESink) (ToolRuntimeResult, error) {
	r.calls = append(r.calls, req)
	return r.result, nil
}

func (r *fakeToolRuntime) PublicToolCallArgs(toolName string, args json.RawMessage) (json.RawMessage, bool) {
	if r.publicArgsAllow {
		return args, true
	}
	return nil, false
}

type fakeToolRuntimeNoPublicArgs struct {
	result ToolRuntimeResult
}

func (r *fakeToolRuntimeNoPublicArgs) ToolCatalog(ctx context.Context, req ToolCatalogRequest) ToolCatalog {
	return (&fakeToolRuntime{writes: []string{"create_gear"}}).ToolCatalog(ctx, req)
}

func (r *fakeToolRuntimeNoPublicArgs) Execute(ctx context.Context, req ToolRuntimeRequest, sink SSESink) (ToolRuntimeResult, error) {
	return r.result, nil
}

type fakeStream struct {
	events []llmwire.ChatStreamEvent
	idx    int
}

func (s *fakeStream) Next() bool {
	return s.idx < len(s.events)
}

func (s *fakeStream) Current() llmwire.ChatStreamEvent {
	event := s.events[s.idx]
	s.idx++
	return event
}

func (s *fakeStream) Err() error { return nil }

type captureSink struct {
	events []SSEEvent
	raw    []string
	taps   []func(string)
}

func (s *captureSink) Send(event SSEEvent) error {
	s.events = append(s.events, event)
	if event.Type == EventChunk {
		for _, tap := range s.taps {
			tap(event.Delta)
		}
	}
	return nil
}

func (s *captureSink) StoreModelResult(index int, result string) {
	for i := range s.events {
		if s.events[i].Type == EventToolResult && s.events[i].CallIndex == index {
			s.events[i].ModelResult = result
			return
		}
	}
}

func (s *captureSink) WriteRaw(frame string) error {
	s.raw = append(s.raw, frame)
	return nil
}

func (s *captureSink) OnChunk(fn func(delta string)) {
	s.taps = append(s.taps, fn)
}

func eventSummaryContains(events []SSEEvent, eventType, needle string) bool {
	for _, event := range events {
		if event.Type == eventType && strings.Contains(event.Summary, needle) {
			return true
		}
	}
	return false
}

type fakeLLMConfigStore struct{}

func (fakeLLMConfigStore) GetLLMRole(context.Context, string) (model.LLMSystemConfig, string, error) {
	baseURL := "http://llm.test/v1"
	modelName := "model"
	return model.LLMSystemConfig{
		Role:        model.LLMRoleToolAgent,
		BackendType: "llama_server",
		APIBase:     &baseURL,
		ModelName:   &modelName,
		Enabled:     true,
		EvalStatus:  model.LLMEvalStatusPassed,
		EvalReport: map[string]any{"identity": map[string]any{
			"role":          model.LLMRoleToolAgent,
			"backend_type":  "llama_server",
			"api_base_host": "llm.test",
			"model_name":    "model",
			"suite_id":      model.LLMEvalSuiteID,
			"suite_hash":    model.LLMEvalSuiteHash,
		}},
	}, "", nil
}

func (fakeLLMConfigStore) GetLLMUserConfig(ctx context.Context, userID string) ([]model.LLMUserConfig, error) {
	return nil, nil
}

func assertEventOrder(t *testing.T, events []SSEEvent, want []string) {
	t.Helper()
	got := make([]string, len(events))
	for idx, event := range events {
		got[idx] = event.Type
	}
	rawGot, _ := json.Marshal(got)
	rawWant, _ := json.Marshal(want)
	if string(rawGot) != string(rawWant) {
		t.Fatalf("events = %s, want %s", rawGot, rawWant)
	}
}

func estimateLLMRequestTokens(req llmwire.ChatRequest) int {
	raw, _ := json.Marshal(struct {
		Messages []llmwire.ChatMessage    `json:"messages"`
		Tools    []llmwire.ToolDefinition `json:"tools,omitempty"`
	}{
		Messages: req.Messages,
		Tools:    req.Tools,
	})
	total := (len(raw) + 2) / 3
	if req.MaxTokens != nil {
		total += *req.MaxTokens
	}
	return total
}

func hasLLMToolDefinition(tools []llmwire.ToolDefinition, name string) bool {
	for _, tool := range tools {
		if tool.Name == name {
			return true
		}
	}
	return false
}

func TestFitChatRequestPreservesCurrentUserMessageOnMultiHopTightContext(t *testing.T) {
	profile := GetProfile("small", "", nil)
	msgs := []conversationMessage{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: "current user question"},
		{Role: "assistant", ToolCalls: []pendingToolCall{{ID: "c1", Name: "query", Args: `{}`}}},
		{Role: "tool", ToolCallID: "c1", Content: strings.Repeat("x", 4000)},
		{Role: "assistant", ToolCalls: []pendingToolCall{{ID: "c2", Name: "query", Args: `{}`}}},
		{Role: "tool", ToolCallID: "c2", Content: strings.Repeat("y", 4000)},
	}
	// Tight context where shrinking tool results makes the request fit while preserving user question.
	fit, ok := fitChatRequest(msgs, nil, &profile, 600)
	if !ok {
		t.Fatalf("expected fitChatRequest to shrink tool results and succeed")
	}
	if len(fit.Messages) < 2 || fit.Messages[1].Role != "user" || fit.Messages[1].Content != "current user question" {
		t.Fatalf("fit.Messages lost current user message: %#v", fit.Messages)
	}

	// Impossibly tight context must return ok=false rather than dropping current user message into [system, tool].
	if badFit, ok := fitChatRequest(msgs, nil, &profile, 50); ok {
		t.Fatalf("expected ok=false for impossibly tight context, got %#v", badFit.Messages)
	}
}

type backendLLMConfigStore struct {
	backend string
	baseURL string
}

func (s backendLLMConfigStore) GetLLMRole(context.Context, string) (model.LLMSystemConfig, string, error) {
	base := s.baseURL
	modelName := "model"
	return model.LLMSystemConfig{
		Role:        model.LLMRoleToolAgent,
		BackendType: s.backend,
		APIBase:     &base,
		ModelName:   &modelName,
		Enabled:     true,
		EvalStatus:  model.LLMEvalStatusUntested,
	}, "", nil
}

func (backendLLMConfigStore) GetLLMUserConfig(context.Context, string) ([]model.LLMUserConfig, error) {
	return nil, nil
}

func TestAgentFinalHopSetsToolChoiceNoneForAnthropicAndOmitsToolsForOllama(t *testing.T) {
	for _, tc := range []struct {
		name           string
		backend        string
		baseURL        string
		wantTools      bool
		wantToolChoice string
	}{
		{name: "anthropic", backend: model.LLMBackendAnthropic, baseURL: "https://api.anthropic.com/v1", wantTools: true, wantToolChoice: "none"},
		{name: "ollama", backend: model.LLMBackendOllama, baseURL: "http://ollama:11434/v1", wantTools: false, wantToolChoice: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const maxHops = 4
			var requests []llmwire.ChatRequest
			hopCount := 0
			runtime := &fakeToolRuntime{
				result: ToolRuntimeResult{Result: map[string]any{"activities": []any{}}, Summary: `{"activities":[]}`},
			}
			a := New(Config{
				LLMResolver:  NewLLMResolver(backendLLMConfigStore{backend: tc.backend, baseURL: tc.baseURL}, LLMResolverConfig{}),
				ProfileStore: fakeProfileStore{value: fmt.Appendf(nil, `{"base_profile":"small","overrides":{"max_hops":%d}}`, maxHops)},
				Tools:        runtime,
				StreamChat: func(_ context.Context, _ LLMConfig, params llmwire.ChatRequest) ChatStream {
					requests = append(requests, params)
					hopCount++
					if hopCount < maxHops {
						return &fakeStream{events: []llmwire.ChatStreamEvent{{
							ToolCalls:    []llmwire.ToolCallDelta{{Index: 0, ID: fmt.Sprintf("c%d", hopCount), Name: "query_activities", Args: `{}`}},
							FinishReason: "tool_calls",
						}}}
					}
					return &fakeStream{events: []llmwire.ChatStreamEvent{{Delta: "Done", FinishReason: "stop"}}}
				},
			})

			sink := &captureSink{}
			if err := a.Stream(context.Background(), ChatRequest{
				UserID:    "u1",
				MessageID: "m1",
				Message:   "analysiere mein training",
			}, sink); err != nil {
				t.Fatalf("Stream: %v", err)
			}
			if len(requests) != maxHops {
				t.Fatalf("hops = %d, want %d", len(requests), maxHops)
			}
			finalReq := requests[len(requests)-1]
			if (len(finalReq.Tools) > 0) != tc.wantTools {
				t.Fatalf("final hop len(Tools)=%d, wantTools=%v", len(finalReq.Tools), tc.wantTools)
			}
			if finalReq.ToolChoice != tc.wantToolChoice {
				t.Fatalf("final hop ToolChoice=%q, want %q", finalReq.ToolChoice, tc.wantToolChoice)
			}
		})
	}
}

func TestAgentErrorsWhenLengthTruncatedDuringReasoning(t *testing.T) {
	a := New(Config{
		LLMResolver: NewLLMResolver(fakeLLMConfigStore{}, LLMResolverConfig{}),
		StreamChat: func(context.Context, LLMConfig, llmwire.ChatRequest) ChatStream {
			return &fakeStream{events: []llmwire.ChatStreamEvent{
				{ReasoningDelta: "long chain of thought...", ReasoningField: "reasoning"},
				{FinishReason: "length"},
			}}
		},
	})
	sink := &captureSink{}
	err := a.Stream(context.Background(), ChatRequest{UserID: "u1", MessageID: "m1", Message: "Hallo"}, sink)
	if err == nil || !strings.Contains(err.Error(), "reasoning phase") {
		t.Fatalf("err = %v, want reasoning phase truncation error", err)
	}
}

func TestCollectLLMStreamMergesReasoningDetailsArraysAndPreservesReasoningField(t *testing.T) {
	stream := &fakeStream{events: []llmwire.ChatStreamEvent{
		{ReasoningDelta: "groq thought", ReasoningField: "reasoning"},
		{ReasoningDetails: json.RawMessage(`[{"type":"reasoning.text","text":"part1"}]`)},
		{ReasoningDetails: json.RawMessage(`[{"type":"reasoning.encrypted","data":"sig"}]`)},
		{Delta: "Antwort", FinishReason: "stop"},
	}}
	sink := &captureSink{}
	res, err := collectLLMStream("m1", stream, sink, &TokenUsage{})
	if err != nil {
		t.Fatalf("collectLLMStream: %v", err)
	}
	if !res.hasReasoning {
		t.Fatal("expected hasReasoning=true")
	}
	if res.reasoningContent != "" {
		t.Fatalf("reasoningContent = %q, want empty when provider emitted 'reasoning' field", res.reasoningContent)
	}
	var merged []map[string]any
	if err := json.Unmarshal(res.reasoningDetails, &merged); err != nil || len(merged) != 2 {
		t.Fatalf("merged reasoningDetails = %s (err=%v), want 2-element array", string(res.reasoningDetails), err)
	}
}

func TestEffectiveContextWindowSemantics(t *testing.T) {
	tiny := GetProfile("tiny", "", nil)
	large := GetProfile("large", "", nil)
	customCap := GetProfile("custom", "", map[string]any{"max_context_tokens": 16000})
	customAboveAdmin := GetProfile("custom", "", map[string]any{"max_context_tokens": 64000})
	customHuge := GetProfile("custom", "", map[string]any{"max_context_tokens": 500000})

	tests := []struct {
		name    string
		profile *ModelProfile
		cfg     LLMConfig
		want    int
	}{
		{name: "admin authoritative for tiny preset", profile: &tiny, cfg: LLMConfig{ContextWindow: 32000}, want: 32000},
		{name: "admin authoritative for large preset", profile: &large, cfg: LLMConfig{ContextWindow: 65536}, want: 65536},
		{name: "custom downward cap respected", profile: &customCap, cfg: LLMConfig{ContextWindow: 32000}, want: 16000},
		{name: "custom override cannot exceed admin window", profile: &customAboveAdmin, cfg: LLMConfig{ContextWindow: 32000}, want: 32000},
		{name: "preset fallback when admin window unset", profile: &tiny, cfg: LLMConfig{ContextWindow: 0}, want: 4096},
		{name: "large fallback when admin window unset", profile: &large, cfg: LLMConfig{ContextWindow: 0}, want: 128000},
		{name: "custom override bounded when admin window unset", profile: &customHuge, cfg: LLMConfig{ContextWindow: 0}, want: 128000},
		{name: "default fallback when both nil/zero", profile: nil, cfg: LLMConfig{ContextWindow: 0}, want: defaultContextWindow},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := effectiveContextWindow(tc.profile, tc.cfg); got != tc.want {
				t.Fatalf("effectiveContextWindow() = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestAgentStreamAutoProfileUsesResolvedModelAndDisabledShortCircuits(t *testing.T) {
	t.Run("disabled profile returns before resolving LLM", func(t *testing.T) {
		a := New(Config{
			ProfileStore: fakeProfileStore{value: []byte(`{"enabled":false,"base_profile":"auto"}`)},
			// Nil LLMResolver would fail if resolveLLM were called first.
		})
		sink := &captureSink{}
		err := a.Stream(context.Background(), ChatRequest{UserID: "u1", MessageID: "m1", Message: "Hallo"}, sink)
		if !errors.Is(err, ErrChatProfileDisabled) {
			t.Fatalf("err = %v, want ErrChatProfileDisabled", err)
		}
	})

	t.Run("auto profile resolves from LLM model name", func(t *testing.T) {
		var seenReq llmwire.ChatRequest
		apiBase := "http://llm.test/v1"
		modelName := "claude-3-7-sonnet"
		cw := 64000
		a := New(Config{
			LLMResolver: NewLLMResolver(fakeLLMStore{
				system: []model.LLMSystemConfig{{
					Role:          model.LLMRoleToolAgent,
					BackendType:   model.LLMBackendOpenAI,
					APIBase:       &apiBase,
					ModelName:     &modelName,
					ContextWindow: &cw,
					Enabled:       true,
					EvalStatus:    model.LLMEvalStatusPassed,
				}},
			}, LLMResolverConfig{}),
			StreamChat: func(_ context.Context, _ LLMConfig, params llmwire.ChatRequest) ChatStream {
				seenReq = params
				return &fakeStream{events: []llmwire.ChatStreamEvent{{Delta: "Hi", FinishReason: "stop"}}}
			},
		})
		if a.DefaultProfile() != "auto" {
			t.Fatalf("DefaultProfile() = %q, want auto", a.DefaultProfile())
		}
		sink := &captureSink{}
		if err := a.Stream(context.Background(), ChatRequest{UserID: "u1", MessageID: "m1", Message: "Hallo"}, sink); err != nil {
			t.Fatalf("Stream: %v", err)
		}
		if seenReq.Temperature == nil || *seenReq.Temperature != defaultProfiles["large"].Temperature {
			t.Fatalf("Temperature = %v, want large preset temperature %v", seenReq.Temperature, defaultProfiles["large"].Temperature)
		}
	})
}

func TestAgentErrorsWhenToolCallTruncatedByLengthOrContentFilter(t *testing.T) {
	tests := []struct {
		name        string
		events      []llmwire.ChatStreamEvent
		wantErrPart string
	}{
		{
			name: "length without prior text",
			events: []llmwire.ChatStreamEvent{{
				ToolCalls:    []llmwire.ToolCallDelta{{Index: 0, ID: "c1", Name: "query_activities", Args: `{"limit":`}},
				FinishReason: "length",
			}},
			wantErrPart: "tool call aborted (length)",
		},
		{
			name: "length after streamed prefix",
			events: []llmwire.ChatStreamEvent{
				{Delta: "Ich schaue nach..."},
				{
					ToolCalls:    []llmwire.ToolCallDelta{{Index: 0, ID: "c2", Name: "query_activities", Args: `{"limit":`}},
					FinishReason: "length",
				},
			},
			wantErrPart: "tool call aborted (length)",
		},
		{
			name: "content_filter with tool call",
			events: []llmwire.ChatStreamEvent{{
				ToolCalls:    []llmwire.ToolCallDelta{{Index: 0, ID: "c3", Name: "query_activities", Args: `{}`}},
				FinishReason: "content_filter",
			}},
			wantErrPart: "tool call aborted (content_filter)",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			runtime := &fakeToolRuntime{}
			a := New(Config{
				LLMResolver: NewLLMResolver(fakeLLMConfigStore{}, LLMResolverConfig{}),
				Tools:       runtime,
				StreamChat: func(context.Context, LLMConfig, llmwire.ChatRequest) ChatStream {
					return &fakeStream{events: tc.events}
				},
			})
			sink := &captureSink{}
			err := a.Stream(context.Background(), ChatRequest{UserID: "u1", MessageID: "m1", Message: "zeige aktivitaeten"}, sink)
			if err == nil || !strings.Contains(err.Error(), tc.wantErrPart) {
				t.Fatalf("err = %v, want substring %q", err, tc.wantErrPart)
			}
			if len(runtime.calls) != 0 {
				t.Fatalf("aborted tool call must not be executed, got %d calls", len(runtime.calls))
			}
		})
	}
}

func TestCollectLLMStreamDeduplicatesCumulativeStreamingUsageChunks(t *testing.T) {
	stream := &fakeStream{events: []llmwire.ChatStreamEvent{
		{Delta: "Part 1", Usage: &llmwire.ChatUsage{PromptTokens: 1000, CompletionTokens: 10, TotalTokens: 1010}},
		{Delta: " Part 2", Usage: &llmwire.ChatUsage{PromptTokens: 1000, CompletionTokens: 25, TotalTokens: 1025}},
		{FinishReason: "stop", Usage: &llmwire.ChatUsage{PromptTokens: 1000, CompletionTokens: 40, TotalTokens: 1040}},
	}}
	var totalUsage TokenUsage
	res, err := collectLLMStream("msg-usage", stream, &captureSink{}, &totalUsage)
	if err != nil {
		t.Fatalf("collectLLMStream: %v", err)
	}
	if res.usage.PromptTokens != 1000 || res.usage.CompletionTokens != 40 || res.usage.TotalTokens != 1040 {
		t.Fatalf("hop usage = %+v, want {1000 40 1040}", res.usage)
	}
	if totalUsage != res.usage {
		t.Fatalf("total usage = %+v, want %+v", totalUsage, res.usage)
	}
}

func TestAgentStreamEmitsCumulativeUsageAndLastHopContextUsage(t *testing.T) {
	hop := 0
	runtime := &fakeToolRuntime{result: ToolRuntimeResult{Summary: `{"count":1}`}}
	a := New(Config{
		LLMResolver: NewLLMResolver(fakeLLMConfigStore{}, LLMResolverConfig{}),
		Tools:       runtime,
		StreamChat: func(context.Context, LLMConfig, llmwire.ChatRequest) ChatStream {
			hop++
			if hop == 1 {
				return &fakeStream{events: []llmwire.ChatStreamEvent{{
					ToolCalls:    []llmwire.ToolCallDelta{{Index: 0, ID: "tc-1", Name: "query_activities", Args: `{}`}},
					FinishReason: "tool_calls",
					Usage:        &llmwire.ChatUsage{PromptTokens: 1000, CompletionTokens: 100, TotalTokens: 1100},
				}}}
			}
			return &fakeStream{events: []llmwire.ChatStreamEvent{{
				Delta:        "Fertig.",
				FinishReason: "stop",
				Usage:        &llmwire.ChatUsage{PromptTokens: 1500, CompletionTokens: 200, TotalTokens: 1700},
			}}}
		},
	})
	sink := &captureSink{}
	if err := a.Stream(context.Background(), ChatRequest{UserID: "u1", MessageID: "m1", Message: "zeige aktivitaeten"}, sink); err != nil {
		t.Fatalf("Stream: %v", err)
	}
	var done *SSEEvent
	for i := range sink.events {
		if sink.events[i].Type == EventDone {
			done = &sink.events[i]
		}
	}
	if done == nil || done.Usage == nil || done.ContextUsage == nil {
		t.Fatalf("done event missing usage/context_usage: %#v", done)
	}
	if done.Usage.TotalTokens != 2800 || done.Usage.PromptTokens != 2500 || done.Usage.CompletionTokens != 300 {
		t.Fatalf("done.Usage = %+v, want {2500 300 2800}", done.Usage)
	}
	if done.ContextUsage.TotalTokens != 1700 || done.ContextUsage.PromptTokens != 1500 || done.ContextUsage.CompletionTokens != 200 {
		t.Fatalf("done.ContextUsage = %+v, want {1500 200 1700}", done.ContextUsage)
	}
}

func TestAgentStreamSummaryAfterEmptyAnswer(t *testing.T) {
	for _, tc := range []struct {
		name    string
		summary llmwire.ChatStreamEvent
	}{
		{"answer", llmwire.ChatStreamEvent{Delta: "No activities.", FinishReason: "stop", Usage: &llmwire.ChatUsage{TotalTokens: 30}}},
		{"truncated", llmwire.ChatStreamEvent{ReasoningDelta: "thinking", FinishReason: "length"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runtime := &fakeToolRuntime{result: ToolRuntimeResult{
				ResultStatus: ResultStatus{Outcome: OutcomeSucceeded}, Summary: `{"activities":[]}`,
			}}
			steps := []llmwire.ChatStreamEvent{
				{
					Delta: "Checking.", ToolCalls: []llmwire.ToolCallDelta{loopCall("q", "query_activities", "{}")},
					FinishReason: "stop", Usage: &llmwire.ChatUsage{TotalTokens: 10},
				},
				{FinishReason: "stop", Usage: &llmwire.ChatUsage{TotalTokens: 20}},
				tc.summary,
			}
			a := New(Config{
				LLMResolver: NewLLMResolver(backendLLMConfigStore{backend: model.LLMBackendAnthropic, baseURL: "https://api.anthropic.com/v1"}, LLMResolverConfig{}),
				Tools:       runtime,
				StreamChat: func(_ context.Context, _ LLMConfig, req llmwire.ChatRequest) ChatStream {
					if len(steps) == 0 {
						t.Fatal("unexpected request after summary")
					}
					if len(steps) == 1 {
						if req.ToolChoice != "none" || !hasLLMToolDefinition(req.Tools, "query_activities") {
							t.Fatal("summary must keep tool definitions for history and disable calls")
						}
						if last := req.Messages[len(req.Messages)-1]; last.Role != "user" {
							t.Fatalf("summary prompt role = %q", last.Role)
						}
					}
					event := steps[0]
					steps = steps[1:]
					return &fakeStream{events: []llmwire.ChatStreamEvent{event}}
				},
			})
			sink := &captureSink{}
			err := a.Stream(t.Context(), ChatRequest{UserID: "u", MessageID: "m", Message: "Show my activities."}, sink)
			if len(steps) != 0 {
				t.Fatalf("missing summary after empty answer, err = %v", err)
			}
			last := sink.events[len(sink.events)-1]
			if tc.name == "truncated" {
				if !errors.Is(err, ErrTruncatedReasoning) || last.Type != EventError || last.Code != CodeTruncatedReasoning {
					t.Fatalf("summary error = %v, final event = %+v", err, last)
				}
				return
			}
			if err != nil || last.Type != EventDone || last.Hops != 1 || last.StopReason != StopReasonCompleted || last.ReadStatus != "available" {
				t.Fatalf("summary error = %v, final event = %+v", err, last)
			}
			if last.Usage == nil || last.Usage.TotalTokens != 60 || last.ContextUsage == nil || last.ContextUsage.TotalTokens != 30 {
				t.Fatalf("usage = %+v, context usage = %+v", last.Usage, last.ContextUsage)
			}
			if answer := sink.events[len(sink.events)-2]; answer.Type != EventChunk || answer.Delta != "No activities." {
				t.Fatalf("summary chunk = %+v", answer)
			}
		})
	}
}

func TestToLLMMessagesCoalescesConsecutiveSameRoleMessages(t *testing.T) {
	conv := buildConversation("sys", []ChatHistoryMessage{
		{Role: "user", Content: "first question"},
		{Role: "user", Content: "second question after filtered error"},
		{Role: "assistant", Content: "reply a"},
		{Role: "assistant", Content: "reply b"},
		{Role: "user", Content: "third question"},
	}, "current question", 10, replayOptions{})
	if len(conv) != 7 {
		t.Fatalf("len(conv) = %d, want 7 (uncoalesced for context trimming): %#v", len(conv), conv)
	}

	msgs := toLLMMessages(conv)
	if len(msgs) != 4 {
		t.Fatalf("len(msgs) = %d, want 4: %#v", len(msgs), msgs)
	}
	if msgs[0].Role != "system" || msgs[1].Role != "user" || msgs[2].Role != "assistant" || msgs[3].Role != "user" {
		t.Fatalf("roles did not alternate: %#v", msgs)
	}
	if msgs[1].Content != "first question\n\nsecond question after filtered error" {
		t.Fatalf("coalesced user[1] = %q", msgs[1].Content)
	}
	if msgs[2].Content != "reply a\n\nreply b" {
		t.Fatalf("coalesced assistant[2] = %q", msgs[2].Content)
	}
	if msgs[3].Content != "third question\n\ncurrent question" {
		t.Fatalf("coalesced user[3] = %q", msgs[3].Content)
	}

	// Verify serialized Anthropic Messages request receives strictly alternating roles.
	var captured struct {
		Messages []struct {
			Role string `json:"role"`
		} `json:"messages"`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&captured)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"m1","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":2}}`))
	}))
	defer srv.Close()
	client := llmwire.NewAnthropicMessagesClient(srv.URL+"/v1", "sk-test", srv.Client())
	if _, err := client.Complete(context.Background(), llmwire.ChatRequest{
		Model:    "claude-test",
		Messages: msgs,
	}); err != nil {
		t.Fatalf("Anthropic Complete: %v", err)
	}
	if len(captured.Messages) != 3 {
		t.Fatalf("Anthropic messages len = %d, want 3: %+v", len(captured.Messages), captured.Messages)
	}
	if captured.Messages[0].Role != "user" || captured.Messages[1].Role != "assistant" || captured.Messages[2].Role != "user" {
		t.Fatalf("Anthropic messages roles not alternating: %+v", captured.Messages)
	}
}

func TestSafeToolErrorSummaryRedactsInternalErrors(t *testing.T) {
	rawDBErr := errors.New(`pq: SQLSTATE 42P01 relation "secret_table" does not exist`)
	got := FailedCall(Assistant(), "tool", rawDBErr).Summary
	if strings.Contains(got, "SQLSTATE") || strings.Contains(got, "secret_table") {
		t.Fatalf("summary leaked internal DB error: %q", got)
	}
	if got != "Error: tool execution failed" {
		t.Fatalf("summary = %q, want generic safe message", got)
	}
	if got := FailedCall(Assistant(), "tool", context.DeadlineExceeded).Summary; got != "Error: tool execution timed out" {
		t.Fatalf("timeout summary = %q", got)
	}
}

// The summary follows the kind of the error. Words in its text prove nothing.
func TestToolErrorSummaryFollowsTheKind(t *testing.T) {
	const failed, forbidden, arguments = "Error: tool execution failed", "Error: insufficient permissions", "Error: invalid tool arguments"
	for _, tc := range []struct {
		err  error
		want string
	}{
		{errors.New("read administrative areas: connection refused"), failed},
		{errors.New("permission denied for table synthetic"), failed},
		{errors.New("decode answer: invalid character '<'"), failed},
		{errors.New("list gear schema definitions: timeout"), failed},
		{fmt.Errorf("save: %w", ErrToolForbidden), forbidden},
		{fmt.Errorf("save: %w", ErrToolArguments), arguments},
		{fmt.Errorf("save: %w", ArgumentError(errors.New("synthetic-secret"))), arguments},
		{fmt.Errorf("save: %w", &rules.ValidationError{Path: "conditions", Code: "unknown_field"}), arguments},
		{fmt.Errorf("save: %w", database.ErrInvalidRuleSchedule), arguments},
		{fmt.Errorf("read: %w", &pgconn.PgError{Code: "22P02", Message: "invalid input syntax for type uuid"}), arguments},
		{fmt.Errorf("read: %w", &pgconn.PgError{Code: "42501", Message: "permission denied"}), failed},
		{&database.WorkshopInvalidError{Condition: database.WorkshopInvalidTime}, arguments},
		{fmt.Errorf("%w: synthetic", ErrUnknownTool), "Error: unknown tool"},
		{fmt.Errorf("%w: synthetic", ErrToolNotOffered), "Error: tool is not available for this turn"},
	} {
		if got := FailedCall(Assistant(), "tool", tc.err).Summary; got != tc.want {
			t.Errorf("%v: %q, want %q", tc.err, got, tc.want)
		}
	}
}

// --- round limit, per-step limit, stop reason -------------------------------

// loopModel answers each model request with the next scripted step; a step
// is a list of tool calls. Without steps left it answers with text. When
// alwaysCall is set it repeats the last step forever.
type loopModel struct {
	steps      [][]llmwire.ToolCallDelta
	alwaysCall bool
	requests   []llmwire.ChatRequest
}

func (m *loopModel) stream(_ context.Context, _ LLMConfig, params llmwire.ChatRequest) ChatStream {
	m.requests = append(m.requests, params)
	idx := len(m.requests) - 1
	if m.alwaysCall && idx >= len(m.steps) {
		idx = len(m.steps) - 1
	}
	if idx < len(m.steps) {
		calls := slices.Clone(m.steps[idx])
		for i := range calls {
			calls[i].ID = fmt.Sprintf("%s-r%d", calls[i].ID, len(m.requests))
		}
		return &fakeStream{events: []llmwire.ChatStreamEvent{{ToolCalls: calls, FinishReason: "tool_calls"}}}
	}
	return &fakeStream{events: []llmwire.ChatStreamEvent{{Delta: "Fertig.", FinishReason: "stop"}}}
}

func loopCall(id, name, args string) llmwire.ToolCallDelta {
	return llmwire.ToolCallDelta{ID: id, Name: name, Args: args}
}

func repeatStep(n int, step []llmwire.ToolCallDelta) [][]llmwire.ToolCallDelta {
	out := make([][]llmwire.ToolCallDelta, n)
	for i := range out {
		out[i] = step
	}
	return out
}

func newLoopTestAgent(overrides string, runtime *fakeToolRuntime, lm *loopModel) *Agent {
	return New(Config{
		LLMResolver:  NewLLMResolver(backendLLMConfigStore{backend: model.LLMBackendOpenAI, baseURL: "http://llm.test/v1"}, LLMResolverConfig{}),
		ProfileStore: fakeProfileStore{value: []byte(`{"base_profile":"small","overrides":` + overrides + `}`)},
		Tools:        runtime,
		StreamChat:   lm.stream,
	})
}

func runLoopTest(t *testing.T, a *Agent) *captureSink {
	t.Helper()
	sink := &captureSink{}
	if err := a.Stream(context.Background(), ChatRequest{UserID: "u1", SessionID: "s1", MessageID: "m1", Message: "zeige meine aktivitaeten"}, sink); err != nil {
		t.Fatalf("Stream: %v", err)
	}
	return sink
}

func doneEvent(t *testing.T, events []SSEEvent) SSEEvent {
	t.Helper()
	for _, event := range events {
		if event.Type == EventDone {
			return event
		}
	}
	t.Fatalf("no done event in %#v", events)
	return SSEEvent{}
}

func TestAgentStreamRespectsProfileMaxHops(t *testing.T) {
	for _, maxHops := range []int{2, 12} {
		t.Run(fmt.Sprint(maxHops), func(t *testing.T) {
			runtime := &fakeToolRuntime{result: ToolRuntimeResult{Summary: `{"activities":[]}`}}
			// The model asks for a tool in every round that offers tools.
			lm := &loopModel{steps: repeatStep(maxHops-1, []llmwire.ToolCallDelta{loopCall("c", "query_activities", `{}`)})}
			sink := runLoopTest(t, newLoopTestAgent(fmt.Sprintf(`{"max_hops":%d}`, maxHops), runtime, lm))

			if len(lm.requests) != maxHops {
				t.Fatalf("model requests = %d, want %d", len(lm.requests), maxHops)
			}
			for idx, req := range lm.requests[:maxHops-1] {
				if len(req.Tools) == 0 {
					t.Fatalf("request %d offered no tools", idx)
				}
			}
			if last := lm.requests[maxHops-1]; len(last.Tools) != 0 {
				t.Fatalf("last round offered %d tools, want none", len(last.Tools))
			}
			if len(runtime.calls) != maxHops-1 {
				t.Fatalf("runtime calls = %d, want %d", len(runtime.calls), maxHops-1)
			}
			done := doneEvent(t, sink.events)
			if done.Hops != maxHops-1 || done.StopReason != StopReasonHopLimit {
				t.Fatalf("done hops=%d stop_reason=%q, want %d and %q", done.Hops, done.StopReason, maxHops-1, StopReasonHopLimit)
			}
			wantStep := fmt.Sprintf(ThinkingHopFmt, 1, maxHops)
			found := false
			for _, event := range sink.events {
				found = found || (event.Type == EventThinking && event.Step == wantStep)
			}
			if !found {
				t.Fatalf("no thinking step %q", wantStep)
			}
		})
	}
}

func TestMaxHopsForProfileFallsBackWhenUnset(t *testing.T) {
	if got := maxHopsForProfile(&ModelProfile{}); got != defaultMaxHops {
		t.Fatalf("maxHopsForProfile(unset) = %d, want %d", got, defaultMaxHops)
	}
	if got := maxHopsForProfile(nil); got != defaultMaxHops {
		t.Fatalf("maxHopsForProfile(nil) = %d, want %d", got, defaultMaxHops)
	}
	for preset, want := range map[string]int{"tiny": 5, "small": 6, "medium": 8, "large": 12} {
		profile := defaultProfiles[preset]
		if got := maxHopsForProfile(&profile); got != want {
			t.Fatalf("maxHopsForProfile(%s) = %d, want %d", preset, got, want)
		}
	}
}

func TestAgentStreamMetaStepsDoNotCountAsRounds(t *testing.T) {
	runtime := &fakeToolRuntime{result: ToolRuntimeResult{Summary: `{"activities":[]}`}}
	load := []llmwire.ToolCallDelta{loopCall("load", MetaToolLoadTools, `{"names":["query_activities"]}`)}
	lm := &loopModel{steps: [][]llmwire.ToolCallDelta{
		load,
		load,
		{loopCall("q", "query_activities", `{}`)},
	}}
	sink := runLoopTest(t, newLoopTestAgent(`{"max_hops":2,"tool_exposure":"index"}`, runtime, lm))

	// Two meta steps, one counted round with a registry call, then the last
	// round without tools.
	if len(lm.requests) != 4 {
		t.Fatalf("model requests = %d, want 4", len(lm.requests))
	}
	if len(lm.requests[2].Tools) == 0 {
		t.Fatal("third request offered no tools; meta steps were counted as rounds")
	}
	if len(lm.requests[3].Tools) != 0 {
		t.Fatalf("last round offered %d tools, want none", len(lm.requests[3].Tools))
	}
	if len(runtime.calls) != 1 || runtime.calls[0].ToolName != "query_activities" {
		t.Fatalf("runtime calls = %#v, want one query_activities call", runtime.calls)
	}
	done := doneEvent(t, sink.events)
	if done.Hops != 1 || done.StopReason != StopReasonHopLimit {
		t.Fatalf("done hops=%d stop_reason=%q, want 1 and %q", done.Hops, done.StopReason, StopReasonHopLimit)
	}
}

func TestRepeatedIDsAreDisambiguatedOnlyInNextModelRequest(t *testing.T) {
	runtime := &fakeToolRuntime{result: ToolRuntimeResult{Summary: `{"activities":[]}`}}
	second := loopCall("same", "query_activities", `{"limit":2}`)
	second.Index = 1
	lm := &loopModel{steps: [][]llmwire.ToolCallDelta{{
		loopCall("same", "query_activities", `{"limit":1}`), second,
	}}}
	sink := runLoopTest(t, newLoopTestAgent(`{"max_tools_per_turn":1}`, runtime, lm))
	if len(runtime.calls) != 1 || runtime.calls[0].ToolCallID != "same-r1" || len(lm.requests) != 2 {
		t.Fatalf("runtime calls=%v requests=%d", runtime.calls, len(lm.requests))
	}
	var results int
	for _, event := range sink.events {
		if event.Type == EventToolResult {
			results++
			if event.ToolCallID != "same-r1" {
				t.Fatalf("changed provider ID in event: %q", event.ToolCallID)
			}
		}
	}
	raw, err := json.Marshal(lm.requests[1].Messages)
	if err != nil {
		t.Fatal(err)
	}
	var messages []llmwire.ChatMessage
	if err := json.Unmarshal(raw, &messages); err != nil {
		t.Fatal(err)
	}
	if results != 2 || len(messages) < 3 {
		t.Fatalf("results=%d messages=%d", results, len(messages))
	}
	step := messages[len(messages)-3:]
	calls := step[0].ToolCalls
	if len(calls) != 2 || calls[0].ID != "same-r1" || calls[1].ID == "" || calls[1].ID == calls[0].ID {
		t.Fatalf("ambiguous calls: %+v", calls)
	}
	for i, call := range calls {
		if result := step[i+1]; result.Role != "tool" || result.ToolCallID != call.ID ||
			!strings.Contains(result.Content, []string{"activities", "not_executed"}[i]) {
			t.Fatalf("incorrect result for %q: %+v", call.ID, result)
		}
	}
}

func TestModelCallIDsReserveLaterIDsAndLeaveHistoryIntact(t *testing.T) {
	var history []conversationMessage
	for _, id := range []string{"x", "x", "call_1", "x"} {
		history = append(history,
			conversationMessage{Role: "assistant", ToolCalls: []pendingToolCall{{ID: id, Name: "query_activities"}}},
			conversationMessage{Role: "tool", ToolCallID: id})
	}
	wire := toLLMMessages(history)
	seen := map[string]bool{}
	for i, original := range []string{"x", "x", "call_1", "x"} {
		id := wire[2*i].ToolCalls[0].ID
		if id == "" || seen[id] || wire[2*i+1].ToolCallID != id ||
			history[2*i].ToolCalls[0].ID != original || history[2*i+1].ToolCallID != original {
			t.Fatalf("invalid pair at %d: %+v", i, wire)
		}
		seen[id] = true
	}
	if wire[4].ToolCalls[0].ID != "call_1" {
		t.Fatal("a generated ID displaced a distinct original ID")
	}
}

func TestAgentStreamAnswersCallsOverPerStepLimitWithNotExecuted(t *testing.T) {
	runtime := &fakeToolRuntime{result: ToolRuntimeResult{Summary: `{"activities":[]}`}}
	lm := &loopModel{steps: [][]llmwire.ToolCallDelta{{
		loopCall("load", MetaToolLoadTools, `{"names":["query_activities"]}`),
		loopCall("q1", "query_activities", `{"limit":1}`),
		loopCall("q2", "query_activities", `{"limit":2}`),
		loopCall("q3", "query_activities", `{"limit":3}`),
	}}}
	sink := runLoopTest(t, newLoopTestAgent(`{"max_tools_per_turn":2,"tool_exposure":"index"}`, runtime, lm))

	// Meta calls do not count towards the limit: q1 and q2 run, q3 does not.
	if len(runtime.calls) != 2 || runtime.calls[0].ToolCallID != "q1-r1" || runtime.calls[1].ToolCallID != "q2-r1" {
		t.Fatalf("runtime calls = %#v, want q1 and q2 in delivered order", runtime.calls)
	}
	if len(lm.requests) != 2 {
		t.Fatalf("model requests = %d, want 2", len(lm.requests))
	}

	// The next request carries every call with exactly one result, in order.
	msgs := lm.requests[1].Messages
	assistantIdx := -1
	for idx, msg := range msgs {
		if msg.Role == "assistant" && len(msg.ToolCalls) > 0 {
			assistantIdx = idx
		}
	}
	if assistantIdx < 0 {
		t.Fatalf("no assistant tool-call message in %#v", msgs)
	}
	calls := msgs[assistantIdx].ToolCalls
	if len(calls) != 4 || len(msgs) < assistantIdx+1+len(calls) {
		t.Fatalf("assistant calls = %#v, messages = %#v", calls, msgs)
	}
	for i, call := range calls {
		result := msgs[assistantIdx+1+i]
		if result.Role != "tool" || result.ToolCallID != call.ID {
			t.Fatalf("result %d = %#v, want tool result for %s", i, result, call.ID)
		}
	}
	if got := msgs[assistantIdx+4].Content; !strings.Contains(got, `"outcome":"not_executed"`) || !strings.Contains(got, `"reason_code":"per_step_limit"`) {
		t.Fatalf("q3 result = %q, want not_executed", got)
	}

	// The skipped call shows in the event stream like a regular call.
	sawCall, sawResult := false, false
	for _, event := range sink.events {
		if event.ToolCallID != "q3-r1" {
			continue
		}
		switch event.Type {
		case EventToolCall:
			sawCall = event.Tool == "query_activities"
		case EventToolResult:
			sawResult = event.Outcome == OutcomeSkipped && event.ReasonCode == "per_step_limit" && event.NotExecuted
		}
	}
	if !sawCall || !sawResult {
		t.Fatalf("q3 events: call=%v result=%v in %#v", sawCall, sawResult, sink.events)
	}
	if done := doneEvent(t, sink.events); done.StopReason != StopReasonCompleted || done.Hops != 1 {
		t.Fatalf("done hops=%d stop_reason=%q, want 1 and %q", done.Hops, done.StopReason, StopReasonCompleted)
	}
}

func TestRegistryCallsOverLimitSkipsMetaCalls(t *testing.T) {
	calls := []pendingToolCall{
		{Name: "a"}, {Name: MetaToolLoadTools}, {Name: "b"}, {Name: MetaToolAnswerWithoutTools}, {Name: "c"},
	}
	if got, want := registryCallsOverLimit(calls, 1), []bool{false, false, true, false, true}; !slices.Equal(got, want) {
		t.Fatalf("limit 1: %v, want %v", got, want)
	}
	if got, want := registryCallsOverLimit(calls, 0), []bool{false, false, true, false, true}; !slices.Equal(got, want) {
		t.Fatalf("limit 0: %v, want %v", got, want)
	}
	if got, want := registryCallsOverLimit(calls, 3), []bool{false, false, false, false, false}; !slices.Equal(got, want) {
		t.Fatalf("limit 3: %v, want %v", got, want)
	}
}

func TestAgentStreamStopReasonCompletedWhenModelAnswers(t *testing.T) {
	runtime := &fakeToolRuntime{result: ToolRuntimeResult{Summary: `{"activities":[]}`}}
	lm := &loopModel{steps: [][]llmwire.ToolCallDelta{{loopCall("q", "query_activities", `{}`)}}}
	sink := runLoopTest(t, newLoopTestAgent(`{"max_hops":6}`, runtime, lm))
	done := doneEvent(t, sink.events)
	if done.StopReason != StopReasonCompleted || done.Hops != 1 {
		t.Fatalf("done hops=%d stop_reason=%q, want 1 and %q", done.Hops, done.StopReason, StopReasonCompleted)
	}
	raw, err := json.Marshal(done)
	if err != nil || !strings.Contains(string(raw), `"stop_reason":"completed"`) {
		t.Fatalf("done JSON = %s (err %v), want stop_reason", raw, err)
	}
}

func TestAgentStreamStopReasonHopLimitWhenModelKeepsCallingTools(t *testing.T) {
	runtime := &fakeToolRuntime{result: ToolRuntimeResult{Summary: `{"activities":[]}`}}
	// The model returns tool calls even in the last round without tools;
	// those calls are not run.
	lm := &loopModel{steps: [][]llmwire.ToolCallDelta{{loopCall("q", "query_activities", `{}`)}}, alwaysCall: true}
	sink := runLoopTest(t, newLoopTestAgent(`{"max_hops":2}`, runtime, lm))
	done := doneEvent(t, sink.events)
	if done.StopReason != StopReasonHopLimit || done.Hops != 1 {
		t.Fatalf("done hops=%d stop_reason=%q, want 1 and %q", done.Hops, done.StopReason, StopReasonHopLimit)
	}
	if len(runtime.calls) != 1 {
		t.Fatalf("runtime calls = %d, want 1: calls of the tool-free last round must not run", len(runtime.calls))
	}
}

// TestAgentStreamChoosesToolsInAStepOfTheirOwnByDefault checks the default
// first step outside full mode: the first request offers only the meta tools
// and requires a call, the request after load_tools requires a call from the
// whole offer, and the request after the data call leaves the choice to the
// model.
func TestAgentStreamChoosesToolsInAStepOfTheirOwnByDefault(t *testing.T) {
	runtime := &fakeToolRuntime{result: ToolRuntimeResult{Summary: `{"activities":[]}`}}
	lm := &loopModel{steps: [][]llmwire.ToolCallDelta{
		{loopCall("load", MetaToolLoadTools, `{"names":["query_activities"]}`)},
		{loopCall("q", "query_activities", `{"limit":1}`)},
	}}
	sink := runLoopTest(t, newLoopTestAgent(`{"tool_exposure":"index"}`, runtime, lm))

	if len(lm.requests) != 3 {
		t.Fatalf("model requests = %d, want 3", len(lm.requests))
	}
	if got := toolDefinitionNames(lm.requests[0].Tools); !slices.Equal(got, []string{MetaToolLoadTools, MetaToolAnswerWithoutTools}) || lm.requests[0].ToolChoice != "required" {
		t.Fatalf("choice step offers %v with tool_choice %q", got, lm.requests[0].ToolChoice)
	}
	if got := toolDefinitionNames(lm.requests[1].Tools); !slices.Contains(got, "query_activities") || lm.requests[1].ToolChoice != "required" {
		t.Fatalf("step after the choice offers %v with tool_choice %q", got, lm.requests[1].ToolChoice)
	}
	if lm.requests[2].ToolChoice != "" {
		t.Fatalf("step after the data call has tool_choice %q, want none set", lm.requests[2].ToolChoice)
	}
	if len(runtime.calls) != 1 || runtime.calls[0].ToolName != "query_activities" {
		t.Fatalf("runtime calls = %#v, want one query_activities call", runtime.calls)
	}
	for _, event := range sink.events {
		if event.Type == EventToolsLoaded {
			if event.FirstStep != FirstStepRoute {
				t.Fatalf("tools_loaded first_step %q, want %q", event.FirstStep, FirstStepRoute)
			}
			break
		}
	}
}

// TestAgentStreamChoiceStepRunsOnlyItsOffer checks that a call in the choice
// step to a tool that is loaded but not offered there (core fill) is refused
// with a hint to load it, while a tool loaded by load_tools in the same step
// runs.
func TestAgentStreamChoiceStepRunsOnlyItsOffer(t *testing.T) {
	runtime := &fakeToolRuntime{result: ToolRuntimeResult{Summary: `{"activities":[]}`}}
	lm := &loopModel{steps: [][]llmwire.ToolCallDelta{{
		loopCall("fill", "aggregate_stats", `{}`),
		loopCall("load", MetaToolLoadTools, `{"names":["query_activities"]}`),
		loopCall("q", "query_activities", `{"limit":1}`),
	}}}
	sink := runLoopTest(t, newLoopTestAgent(`{"tool_exposure":"index"}`, runtime, lm))

	if got := toolDefinitionNames(lm.requests[0].Tools); slices.Contains(got, "aggregate_stats") {
		t.Fatalf("choice step offers %v; the core fill is not part of it", got)
	}
	if got := toolDefinitionNames(lm.requests[1].Tools); !slices.Contains(got, "aggregate_stats") {
		t.Fatalf("next step offers %v; aggregate_stats must be loaded for this test", got)
	}
	if len(runtime.calls) != 1 || runtime.calls[0].ToolName != "query_activities" {
		t.Fatalf("runtime calls = %#v, want only query_activities", runtime.calls)
	}
	refused := false
	for _, event := range sink.events {
		if event.Type == EventToolResult && event.Tool == "aggregate_stats" && strings.Contains(event.Summary, "load_tools") {
			refused = true
		}
	}
	if !refused {
		t.Fatal("the call to aggregate_stats in the choice step got no hint to load it")
	}
}
