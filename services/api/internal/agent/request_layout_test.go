package agent

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func layoutTestSkills() map[string]*Skill {
	return map[string]*Skill{
		"gear": {Name: "gear", Description: "gear skill", SchemaExcerpt: "gear schema",
			FewShotExamples: []map[string]any{{"q": "gear question", "tool": "get_gear", "args": map[string]any{}}}},
		"activities": {Name: "activities", Description: "activities skill", SchemaExcerpt: "activities schema",
			FewShotExamples: []map[string]any{{"q": "activity question", "tool": "query_activities", "args": map[string]any{}}}},
	}
}

func splitSystem(t *testing.T, req llmwire.ChatRequest) (fixed, variable string) {
	t.Helper()
	if len(req.Messages) == 0 || req.Messages[0].Role != "system" {
		t.Fatalf("request does not start with a system message: %#v", req.Messages)
	}
	sys := req.Messages[0]
	if sys.StablePrefixLen <= 0 || sys.StablePrefixLen > len(sys.Content) {
		t.Fatalf("system message stable prefix %d of %d bytes", sys.StablePrefixLen, len(sys.Content))
	}
	return sys.Content[:sys.StablePrefixLen], sys.Content[sys.StablePrefixLen:]
}

// TestFullModeFixedPartIsStableAcrossTurnsAndSteps runs two turns on
// different days, each with a tool step and an answer step, and checks that
// the tool definitions and the fixed system part are byte-identical in all
// four requests, while the date is only in the variable part.
func TestFullModeFixedPartIsStableAcrossTurnsAndSteps(t *testing.T) {
	days := []time.Time{
		time.Date(2026, 12, 7, 23, 59, 0, 0, time.UTC),
		time.Date(2026, 12, 8, 0, 1, 0, 0, time.UTC),
	}
	var requests []llmwire.ChatRequest
	var modes []string
	for turn, day := range days {
		lm := &loopModel{steps: [][]llmwire.ToolCallDelta{{loopCall("c", "query_activities", `{}`)}}}
		a := New(Config{
			LLMResolver:  NewLLMResolver(backendLLMConfigStore{backend: model.LLMBackendAnthropic, baseURL: "https://llm.test/v1"}, LLMResolverConfig{}),
			ProfileStore: fakeProfileStore{value: []byte(`{"base_profile":"small","overrides":{"tool_exposure":"full","few_shot_count":2,"max_context_tokens":64000}}`)},
			Tools:        &fakeToolRuntime{result: ToolRuntimeResult{Summary: `{"activities":[]}`}},
			Skills:       layoutTestSkills(),
			StreamChat:   lm.stream,
			Now:          func() time.Time { return day },
		})
		sink := &captureSink{}
		if err := a.Stream(context.Background(), ChatRequest{UserID: "u1", SessionID: "s1", MessageID: "m1", Message: "zeige meine aktivitaeten", AccountZone: new("UTC")}, sink); err != nil {
			t.Fatalf("turn %d: %v", turn, err)
		}
		if len(lm.requests) != 2 {
			t.Fatalf("turn %d: %d model requests, want 2", turn, len(lm.requests))
		}
		requests = append(requests, lm.requests...)
		for _, event := range sink.events {
			if event.Type == EventToolsLoaded {
				modes = append(modes, event.Mode)
			}
		}
	}
	for _, mode := range modes {
		if mode != ExposureFull {
			t.Fatalf("offer modes %v, want full", modes)
		}
	}

	wantFixed, _ := splitSystem(t, requests[0])
	wantTools, _ := json.Marshal(requests[0].Tools)
	if len(requests[0].Tools) == 0 {
		t.Fatal("first request offers no tools")
	}
	if !strings.Contains(wantFixed, "## Context: activities skill") || !strings.Contains(wantFixed, "## Examples") {
		t.Fatalf("full mode fixed part lacks skills or examples:\n%s", wantFixed)
	}
	for idx, req := range requests {
		fixed, variable := splitSystem(t, req)
		if fixed != wantFixed {
			t.Errorf("request %d: fixed system part differs:\n%q\nwant\n%q", idx, fixed, wantFixed)
		}
		tools, _ := json.Marshal(req.Tools)
		if string(tools) != string(wantTools) {
			t.Errorf("request %d: tool definitions differ", idx)
		}
		if !req.PromptCache {
			t.Errorf("request %d: prompt cache not requested", idx)
		}
		day := days[idx/2]
		date := day.Format("2006-01-02")
		if !strings.Contains(variable, date) {
			t.Errorf("request %d: variable part %q lacks date %s", idx, variable, date)
		}
		for _, other := range days {
			if d := other.Format("2006-01-02"); strings.Contains(fixed, d) {
				t.Errorf("request %d: fixed part contains date %s", idx, d)
			}
		}
	}
	names := toolDefinitionNames(requests[0].Tools)
	if !slices.IsSorted(names) {
		t.Errorf("full mode tool order %v, want sorted by name", names)
	}
}

// TestIndexModeKeepsFewShotsAndSkillsInVariablePart checks that preselected
// skills and their examples follow the turn context, after the fixed part.
func TestIndexModeKeepsFewShotsAndSkillsInVariablePart(t *testing.T) {
	catalog := testCatalog(200)
	profile := testProfile(6)
	profile.FewShotCount = 2
	profile.ToolExposure = ExposureIndex
	turn := TurnContext{Today: time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)}
	state, err := selectExposure(catalog, layoutTestSkills(), profile, 64000, "rules", turn, FirstStepTool)
	if err != nil || state.mode != ExposureIndex {
		t.Fatalf("mode %v err %v, want index", state, err)
	}
	state.preselect(preselection{PreviousTurn: []string{"gear_read_1"}})
	msg := state.systemMessage()
	if strings.Contains(msg.Content, "gear skill") || strings.Contains(msg.Content, "## Examples") || strings.Contains(msg.Content, "2026-12-08") {
		t.Fatalf("index fixed part holds per-turn content:\n%s", msg.Content)
	}
	if !strings.Contains(msg.Content, "## Tool directory") {
		t.Fatalf("index fixed part lacks the directory:\n%s", msg.Content)
	}
	if !strings.HasPrefix(msg.SystemSuffix, turn.Prompt()) || !strings.Contains(msg.SystemSuffix, "gear skill") || !strings.Contains(msg.SystemSuffix, "## Examples") {
		t.Fatalf("index variable part = %q", msg.SystemSuffix)
	}
	if got, want := state.systemPrompt(), msg.Content+"\n\n"+msg.SystemSuffix; got != want {
		t.Fatalf("systemPrompt does not join fixed and variable part")
	}
}

// TestToolOrderIsStableWithinATurn checks the order of offered definitions:
// sorted by name in full mode; in index and domains mode meta tools, basic
// kit, preselection, then load order, unchanged by steps that only call
// tools.
func TestToolOrderIsStableWithinATurn(t *testing.T) {
	t.Run("full", func(t *testing.T) {
		catalog := testCatalog(10)
		slices.Reverse(catalog.Visible)
		state, err := selectExposure(catalog, nil, testProfile(6), 64000, "rules", TurnContext{}, FirstStepTool)
		if err != nil || state.mode != ExposureFull {
			t.Fatalf("mode %v err %v, want full", state, err)
		}
		names := toolDefinitionNames(state.activeDefs())
		if !slices.IsSorted(names) || len(names) != len(catalog.Visible) {
			t.Fatalf("full order %v, want all tools sorted by name", names)
		}
		state.markCalled(names[3])
		if again := toolDefinitionNames(state.activeDefs()); !slices.Equal(again, names) {
			t.Fatalf("full order changed after a step: %v", again)
		}
	})
	for _, mode := range []string{ExposureIndex, ExposureDomains} {
		t.Run(mode, func(t *testing.T) {
			profile := testProfile(8)
			profile.ToolExposure = mode
			state, err := selectExposure(testCatalog(10), nil, profile, 64000, "rules", TurnContext{}, FirstStepTool)
			if err != nil || state.mode != mode {
				t.Fatalf("mode %v err %v, want %s", state, err, mode)
			}
			state.preselect(preselection{
				PreviousTurn: []string{"gear_read_3", "activity_read_5", "activity_read_1"},
				CoreFill:     []string{"gear_read_0"},
			})
			// update_gear_metadata is the follow-up write tool of the gear area.
			want := []string{MetaToolLoadTools, MetaToolAnswerWithoutTools, "resolve_entity", "gear_read_3", "activity_read_5", "activity_read_1", "update_gear_metadata", "gear_read_0"}
			if got := toolDefinitionNames(state.activeDefs()); !slices.Equal(got, want) {
				t.Fatalf("order %v, want %v", got, want)
			}
			// A step that calls tools changes nothing.
			state.markCalled("activity_read_1")
			state.markCalled("resolve_entity")
			if got := toolDefinitionNames(state.activeDefs()); !slices.Equal(got, want) {
				t.Fatalf("order after a step %v, want %v", got, want)
			}
			// load_tools appends at the end.
			state.loadTools(`{"names":["activity_read_7"]}`)
			want = append(want, "activity_read_7")
			if got := toolDefinitionNames(state.activeDefs()); !slices.Equal(got, want) {
				t.Fatalf("order after load_tools %v, want %v", got, want)
			}
		})
	}
}

func TestToLLMMessagesMarksFixedSystemPart(t *testing.T) {
	msgs := toLLMMessages([]conversationMessage{
		{Role: "system", Content: "fixed rules", SystemSuffix: "## Current context\nToday is Tuesday, 2026-12-08."},
		{Role: "user", Content: "hi"},
	})
	sys := msgs[0]
	if sys.Content != "fixed rules\n\n## Current context\nToday is Tuesday, 2026-12-08." || sys.StablePrefixLen != len("fixed rules") {
		t.Fatalf("system message = %#v", sys)
	}
	plain := toLLMMessages([]conversationMessage{{Role: "system", Content: "only fixed"}, {Role: "user", Content: "hi"}})
	if plain[0].Content != "only fixed" || plain[0].StablePrefixLen != len("only fixed") {
		t.Fatalf("system message without variable part = %#v", plain[0])
	}
}

func TestCollectLLMStreamSumsCachedPromptTokens(t *testing.T) {
	var total TokenUsage
	for _, cached := range []int{0, 900} {
		stream := &fakeStream{events: []llmwire.ChatStreamEvent{
			{Delta: "a", Usage: &llmwire.ChatUsage{PromptTokens: 1000, CompletionTokens: 5, TotalTokens: 1005, CachedPromptTokens: cached}},
			{FinishReason: "stop", Usage: &llmwire.ChatUsage{PromptTokens: 1000, CompletionTokens: 10, TotalTokens: 1010, CachedPromptTokens: cached}},
		}}
		res, err := collectLLMStream("m", stream, &captureSink{}, &total)
		if err != nil {
			t.Fatal(err)
		}
		if res.usage.CachedPromptTokens != cached {
			t.Fatalf("hop cached tokens = %d, want %d", res.usage.CachedPromptTokens, cached)
		}
	}
	want := TokenUsage{PromptTokens: 2000, CompletionTokens: 20, TotalTokens: 2020, CachedPromptTokens: 900}
	if total != want {
		t.Fatalf("total usage = %+v, want %+v", total, want)
	}
	raw, _ := json.Marshal(TokenUsage{PromptTokens: 1})
	if strings.Contains(string(raw), "cached_prompt_tokens") {
		t.Fatalf("zero cache count is not omitted: %s", raw)
	}
}

// TestChoiceStepOfferIsStable checks the offer of the default first step in
// index and domains mode: the meta tools, then the carried-over tools in load
// order, the same in every turn with the same previous answer, so the start
// of the request can be reused.
func TestChoiceStepOfferIsStable(t *testing.T) {
	for _, mode := range []string{ExposureIndex, ExposureDomains} {
		var first []string
		for range 2 {
			profile := testProfile(8)
			profile.ToolExposure = mode
			state, err := selectExposure(testCatalog(10), nil, profile, 64000, "rules", TurnContext{}, "")
			if err != nil || state.mode != mode || state.firstStep() != FirstStepRoute {
				t.Fatalf("%s: state %v err %v, want the choice step", mode, state, err)
			}
			state.preselect(preselection{PreviousTurn: []string{"gear_read_3", "activity_read_5"}, CoreFill: []string{"gear_read_0"}})
			got := toolDefinitionNames(state.choiceDefs())
			want := []string{MetaToolLoadTools, MetaToolAnswerWithoutTools, "gear_read_3", "activity_read_5", "update_gear_metadata"}
			if !slices.Equal(got, want) {
				t.Fatalf("%s: choice offer %v, want %v", mode, got, want)
			}
			if first != nil && !slices.Equal(first, got) {
				t.Fatalf("%s: choice offer changed between turns: %v, then %v", mode, first, got)
			}
			first = got
		}
	}
}
