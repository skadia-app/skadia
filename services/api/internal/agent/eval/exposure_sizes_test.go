package eval

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
)

// exposureRequestSize is the size of the first request of a turn in tokens,
// estimated like the agent does ((bytes + 2) / 3).
type exposureRequestSize struct {
	System int
	Tools  int
	Meta   int
}

func tokensOf(raw []byte) int { return (len(raw) + 2) / 3 }

// measureExposure runs one greeting turn with only the basic kit loaded and
// returns the sizes of the system prompt, all tool definitions and the meta
// tool definitions of the first request.
func measureExposure(t *testing.T, mode, promptMode string) exposureRequestSize {
	t.Helper()
	reg := newFixtureRegistry()
	setting, _ := json.Marshal(map[string]any{
		"base_profile": "custom",
		"overrides": map[string]any{
			"tool_exposure":      mode,
			"max_tools":          1,
			"few_shot_count":     0,
			"system_prompt_mode": promptMode,
		},
	})
	var captured llmwire.ChatRequest
	stream := func(_ context.Context, _ agent.LLMConfig, params llmwire.ChatRequest) agent.ChatStream {
		if len(captured.Messages) == 0 {
			captured = params
		}
		return &sliceStream{events: []llmwire.ChatStreamEvent{{Delta: "ok", FinishReason: "stop"}}}
	}
	run := harnessRun{
		Connection:  harnessConnection{BaseURL: "http://llm.test/v1", ModelName: "model", ContextWindow: 1_000_000},
		ProfileJSON: setting,
		Access:      allWrites(reg),
		IsAdmin:     true,
		Skills:      loadHarnessSkills(t),
		Runtime:     newFixtureToolRuntime(reg, nil),
	}
	a := newHarnessAgent(run, stream)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := a.Stream(ctx, agent.ChatRequest{UserID: "u", SessionID: "s", MessageID: "m", Message: "hi", AccountZone: new("UTC")}, &captureSink{}); err != nil {
		t.Fatalf("%s/%s: %v", mode, promptMode, err)
	}
	if len(captured.Messages) == 0 || captured.Messages[0].Role != "system" {
		t.Fatalf("%s/%s: no system message captured", mode, promptMode)
	}
	size := exposureRequestSize{System: tokensOf([]byte(captured.Messages[0].Content))}
	tools, _ := json.Marshal(captured.Tools)
	size.Tools = tokensOf(tools)
	meta := []llmwire.ToolDefinition{}
	for _, def := range captured.Tools {
		if def.Name == agent.MetaToolLoadTools || def.Name == agent.MetaToolAnswerWithoutTools {
			meta = append(meta, def)
		}
	}
	metaRaw, _ := json.Marshal(meta)
	size.Meta = tokensOf(metaRaw)
	return size
}

// TestExposureSizes measures the fixed part F of each exposure mode with the
// real registry (admin, all write tools enabled) and guards the directory
// sizes the budget equation was designed for.
func TestExposureSizes(t *testing.T) {
	// The first request also carries the turn context in the variable part
	// of the system prompt; it counts as base, not as directory.
	base := tokensOf([]byte(agent.BaseSystemPrompt(agent.ModelProfile{SystemPromptMode: "compact"}) + "\n\n" + agent.TurnContext{Today: time.Now()}.Prompt()))
	full := measureExposure(t, agent.ExposureFull, "compact")
	index := measureExposure(t, agent.ExposureIndex, "compact")
	domains := measureExposure(t, agent.ExposureDomains, "compact")
	t.Logf("compact base prompt: %d tokens", base)
	for _, row := range []struct {
		name string
		size exposureRequestSize
	}{{"full", full}, {"index", index}, {"domains", domains}} {
		t.Logf("%s: system %d (directory %d), tools %d (meta %d), F = %d", row.name, row.size.System, row.size.System-base, row.size.Tools, row.size.Meta, row.size.System+row.size.Tools)
	}
	areaDirectory := domains.System - base
	toolDirectory := index.System - base
	checks := []struct {
		name  string
		value int
		max   int
	}{
		{"area directory", areaDirectory, 550},
		{"tool directory", toolDirectory, 3500},
		{"meta tools", index.Meta, 320},
	}
	for _, check := range checks {
		if check.value > check.max {
			t.Errorf("%s has %d tokens, budget %d", check.name, check.value, check.max)
		}
	}
	if domains.System+domains.Tools >= index.System+index.Tools || index.System+index.Tools >= full.System+full.Tools {
		t.Errorf("fixed parts are not ordered domains < index < full: %s", fmt.Sprint(domains, index, full))
	}
}
