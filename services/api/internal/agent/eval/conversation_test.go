package eval

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/agent/tools"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// deterministicPresets are the profile presets of the deterministic matrix,
// each run with its preset's default context window.
var deterministicPresets = []string{"tiny", "small", "medium", "large"}

func presetContextWindow(t testing.TB, preset string) int {
	t.Helper()
	profile, ok := agent.ChatProfileDefaults("auto").Presets[preset]
	if !ok {
		t.Fatalf("unknown preset %q", preset)
	}
	return profile.MaxContextTokens
}

func loadHarnessSkills(t testing.TB) map[string]*agent.Skill {
	t.Helper()
	skills, err := agent.LoadSkills("")
	if err != nil {
		t.Fatalf("load skills: %v", err)
	}
	return skills
}

func TestConversationFixturesAreValid(t *testing.T) {
	suite := loadConversationSuite(t)
	reg := newFixtureRegistry()
	if len(suite.Scenarios) == 0 {
		t.Fatal("no scenarios")
	}
	for name := range suite.ToolResults {
		if _, ok := reg.Get(name); !ok {
			t.Errorf("tool_results: unknown tool %q", name)
		}
	}
	seen := map[string]bool{}
	for _, scenario := range suite.Scenarios {
		if seen[scenario.ID] {
			t.Errorf("duplicate scenario id %s", scenario.ID)
		}
		seen[scenario.ID] = true
		if scenario.WriteTools != "all" && scenario.WriteTools != "none" {
			t.Errorf("%s: write_tools must be all or none, got %q", scenario.ID, scenario.WriteTools)
		}
		for idx, turn := range scenario.Turns {
			for step, calls := range turn.Script {
				for _, call := range calls {
					tool, ok := reg.Get(call.Tool)
					if !ok {
						t.Errorf("%s turn %d step %d: unknown tool %q", scenario.ID, idx, step, call.Tool)
						continue
					}
					if err := tools.ValidateToolArgs(tool, call.Args); err != nil {
						t.Errorf("%s turn %d step %d: invalid args for %s: %v", scenario.ID, idx, step, call.Tool, err)
					}
				}
			}
			names := append([]string(nil), turn.Expect.AnyTool...)
			for name := range turn.Expect.MinCalls {
				names = append(names, name)
			}
			for _, name := range names {
				if _, ok := reg.Get(name); !ok {
					t.Errorf("%s turn %d: expectation names unknown tool %q", scenario.ID, idx, name)
				}
			}
		}
	}
}

func scriptedStreamFor(suite conversationSuite) func(conversationTurn, string) (agent.ChatStreamFunc, *scriptedModel) {
	return func(turn conversationTurn, language string) (agent.ChatStreamFunc, *scriptedModel) {
		scripted := newScriptedModel(turn.Script, suite.Answers[language])
		return scripted.stream, scripted
	}
}

// runDeterministicMatrix plays every scenario in every UI language and preset
// with the scripted model.
func runDeterministicMatrix(t *testing.T) []scenarioOutcome {
	t.Helper()
	suite := loadConversationSuite(t)
	reg := newFixtureRegistry()
	skills := loadHarnessSkills(t)
	outcomes := []scenarioOutcome{}
	for _, preset := range deterministicPresets {
		for _, scenario := range suite.Scenarios {
			for _, lang := range model.SupportedUserLocales {
				run := harnessRun{
					Connection: harnessConnection{BackendType: model.LLMBackendOpenAI, BaseURL: "https://llm.example.invalid/v1", ModelName: "scripted-model", ContextWindow: presetContextWindow(t, preset)},
					Profile:    preset,
					Prefs:      scenarioPrefs(reg, scenario),
					IsAdmin:    false,
					Skills:     skills,
					Runtime:    newFixtureToolRuntime(reg, suite.resultsFor(scenario)),
					StreamFor:  scriptedStreamFor(suite),
				}
				outcomes = append(outcomes, runScenario(context.Background(), run, scenario, lang))
			}
		}
	}
	return outcomes
}

func TestConversationHarnessRunsAllScenarios(t *testing.T) {
	outcomes := runDeterministicMatrix(t)
	suite := loadConversationSuite(t)
	wantRuns := len(deterministicPresets) * len(suite.Scenarios) * len(model.SupportedUserLocales)
	if len(outcomes) != wantRuns {
		t.Fatalf("got %d scenario runs, want %d", len(outcomes), wantRuns)
	}
	reached := map[string]int{}
	total := map[string]int{}
	noModelCall := map[string]int{}
	for _, outcome := range outcomes {
		for _, turn := range outcome.Turns {
			terminal := false
			for _, event := range turn.Events {
				if event.Type == agent.EventDone || event.Type == agent.EventError || event.Type == agent.EventUserQuestion {
					terminal = true
				}
			}
			if !terminal {
				t.Errorf("%s/%s/%s turn %d: stream ended without done, error, or question event", outcome.Profile, outcome.Scenario, outcome.Language, turn.Turn)
			}
			if len(turn.Requests) == 0 {
				// Not a harness failure: the agent may reject a request
				// before the first model call (e.g. context window too small).
				noModelCall[outcome.Profile+": "+turn.Error]++
			}
			key := outcome.Profile + "/" + outcome.Language
			total[key]++
			if turn.ScriptDone {
				reached[key]++
			} else {
				t.Logf("not reached: %s/%s/%s turn %d: missing %v, error %q, hops %d, stop_reason %q", outcome.Profile, outcome.Scenario, outcome.Language, turn.Turn, turn.Missing, turn.Error, turn.Hops, turn.StopReason)
			}
		}
	}
	// Lower bound per preset, checked for every UI language: a change to the
	// loop or the tool offer must not make a scripted turn unreachable.
	// tiny misses S5 (four tool rounds, one call per step) and S7 (the bulk
	// write tool with its required preview tool does not fit 4096 tokens).
	minReached := map[string]int{"tiny": 10, "small": 12, "medium": 12, "large": 12}
	for _, preset := range deterministicPresets {
		for _, lang := range model.SupportedUserLocales {
			key := preset + "/" + lang
			if reached[key] < minReached[preset] {
				t.Errorf("%s: %d/%d scripted turns reachable, want at least %d", key, reached[key], total[key], minReached[preset])
			}
		}
	}
	keys := make([]string, 0, len(total))
	for key := range total {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	lines := []string{}
	for _, key := range keys {
		lines = append(lines, fmt.Sprintf("%s %d/%d", key, reached[key], total[key]))
	}
	t.Logf("scripted turns whose tools were all reachable: %s", strings.Join(lines, ", "))
	for key, count := range noModelCall {
		t.Logf("turns without a model call: %d x %s", count, key)
	}
}

// TestFollowUpTurnOffersWriteToolsOfThePreviousArea checks the follow-up
// turns of S1 and S2 in every preset that does not offer all tools: the write
// tool for the usual change is part of the first offer, in every UI language.
func TestFollowUpTurnOffersWriteToolsOfThePreviousArea(t *testing.T) {
	want := map[string]string{"S1": "update_gear_component_status", "S2": "rename_activity"}
	checked := 0
	for _, outcome := range runDeterministicMatrix(t) {
		tool, ok := want[outcome.Scenario]
		if !ok || len(outcome.Turns) < 2 || len(outcome.Turns[1].Requests) == 0 {
			continue
		}
		first := outcome.Turns[1].Requests[0]
		if !slices.Contains(first.Tools, agent.MetaToolLoadTools) {
			continue // full mode offers everything
		}
		checked++
		if !slices.Contains(first.Tools, tool) {
			t.Errorf("%s/%s/%s: follow-up turn offers %v, want %s", outcome.Profile, outcome.Scenario, outcome.Language, first.Tools, tool)
		}
	}
	if checked == 0 {
		t.Fatal("no follow-up turn ran in index or domains mode")
	}
}
