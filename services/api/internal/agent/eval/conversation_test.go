package eval

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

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
		answer := suite.Answers[language]
		if turn.Answers != nil {
			answer = turn.Answers[language]
		}
		scripted := newScriptedModel(turn.Script, answer)
		return scripted.stream, scripted
	}
}

// runDeterministicMatrix plays every scenario in every UI language and preset
// with the scripted model and the default first-step policy.
func runDeterministicMatrix(t *testing.T) []scenarioOutcome {
	t.Helper()
	return runDeterministicMatrixWith(t, "")
}

func runDeterministicMatrixWith(t *testing.T, firstStep string) []scenarioOutcome {
	t.Helper()
	suite := loadConversationSuite(t)
	reg := newFixtureRegistry()
	skills := loadHarnessSkills(t)
	outcomes := []scenarioOutcome{}
	for _, preset := range deterministicPresets {
		for _, scenario := range suite.Scenarios {
			for _, lang := range model.SupportedUserLocales {
				run := harnessRun{
					Now:        scenarioDay,
					Connection: harnessConnection{BackendType: model.LLMBackendOpenAI, BaseURL: "https://llm.example.invalid/v1", ModelName: "scripted-model", ContextWindow: presetContextWindow(t, preset)},
					Profile:    preset,
					Access:     scenarioAccess(reg, scenario),
					IsAdmin:    false,
					Skills:     skills,
					Runtime:    newFixtureToolRuntime(reg, suite.resultsFor(scenario)),
					StreamFor:  scriptedStreamFor(suite),
					FirstStep:  firstStep,
				}
				outcomes = append(outcomes, runScenario(context.Background(), run, scenario, lang))
			}
		}
	}
	return outcomes
}

func TestConversationHarnessRunsAllScenarios(t *testing.T) {
	outcomes := runDeterministicMatrix(t)
	checkReachabilityV1(t, outcomes)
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
// tool for the usual change is part of the first offer, in every UI language
// and with both first-step policies. In the tiny preset the choice-step
// instruction takes the room of the preloaded write tool; there it must be
// offered in a later request of the turn (loaded in the choice step).
func TestFollowUpTurnOffersWriteToolsOfThePreviousArea(t *testing.T) {
	want := map[string]string{"S1": "update_gear_component_status", "S2": "rename_activity"}
	checked := 0
	for _, firstStep := range []string{agent.FirstStepTool, agent.FirstStepRoute} {
		for _, outcome := range runDeterministicMatrixWith(t, firstStep) {
			tool, ok := want[outcome.Scenario]
			if !ok || len(outcome.Turns) < 2 || len(outcome.Turns[1].Requests) == 0 {
				continue
			}
			first := outcome.Turns[1].Requests[0]
			if !slices.Contains(first.Tools, agent.MetaToolLoadTools) {
				continue // full mode offers everything
			}
			if firstStep == agent.FirstStepRoute && outcome.Profile == "tiny" {
				checked++
				if !slices.ContainsFunc(outcome.Turns[1].Requests, func(r modelRequest) bool { return slices.Contains(r.Tools, tool) }) {
					t.Errorf("%s/%s/%s/%s: follow-up turn never offers %s", firstStep, outcome.Profile, outcome.Scenario, outcome.Language, tool)
				}
				continue
			}
			checked++
			if !slices.Contains(first.Tools, tool) {
				t.Errorf("%s/%s/%s/%s: follow-up turn offers %v, want %s", firstStep, outcome.Profile, outcome.Scenario, outcome.Language, first.Tools, tool)
			}
		}
	}
	if checked == 0 {
		t.Fatal("no follow-up turn ran in index or domains mode")
	}
}

// firstToolsLoaded returns the tools of a turn's first tools_loaded event.
func firstToolsLoaded(events []agent.SSEEvent) []string {
	for _, event := range events {
		if event.Type == agent.EventToolsLoaded {
			return event.Tools
		}
	}
	return nil
}

// TestToolChoiceStepInConversations plays the matrix with the route policy:
// outside full mode the first request of a turn offers the meta tools (in a
// follow-up turn also the tools carried over) and requires a call, the
// request after a load_tools call requires a call from the whole offer, and
// the scripted turns stay as reachable as with the plain required first
// call.
func TestToolChoiceStepInConversations(t *testing.T) {
	reachedPlain := map[string]int{}
	plain := runDeterministicMatrixWith(t, agent.FirstStepTool)
	checkReachabilityV1(t, plain)
	for _, outcome := range plain {
		for _, turn := range outcome.Turns {
			if turn.ScriptDone {
				reachedPlain[outcome.Profile+"/"+outcome.Language]++
			}
		}
	}
	reached := map[string]int{}
	routed := 0
	route := runDeterministicMatrixWith(t, agent.FirstStepRoute)
	checkReachabilityV1(t, route)
	for _, outcome := range route {
		for _, turn := range outcome.Turns {
			where := fmt.Sprintf("%s/%s/%s turn %d", outcome.Profile, outcome.Scenario, outcome.Language, turn.Turn)
			if turn.ScriptDone {
				reached[outcome.Profile+"/"+outcome.Language]++
			}
			if len(turn.Requests) < 2 {
				continue
			}
			first, second := turn.Requests[0], turn.Requests[1]
			if !slices.Contains(first.Tools, agent.MetaToolLoadTools) {
				continue // full mode has no choice step
			}
			routed++
			// The choice step offers the meta tools first; only a follow-up
			// turn adds the tools carried over from the previous answer.
			meta := []string{agent.MetaToolLoadTools, agent.MetaToolAnswerWithoutTools}
			if len(first.Tools) < 2 || !slices.Equal(first.Tools[:2], meta) || first.ToolChoice != "required" ||
				(turn.Turn == 0 && len(first.Tools) != 2) {
				t.Errorf("%s: choice step offers %v with tool_choice %q", where, first.Tools, first.ToolChoice)
			}
			if second.ToolChoice == "none" || len(second.Tools) == 0 {
				continue // after answer_without_tools no tool can be called
			}
			if len(second.Tools) <= 2 {
				t.Errorf("%s: step after the choice offers %v, want the whole offer", where, second.Tools)
			}
			// Only a choice step that called meta tools alone leaves the
			// required call to the next step.
			metaOnly := !slices.ContainsFunc(first.Called, func(name string) bool { return !slices.Contains(meta, name) })
			if want := map[bool]string{true: "required", false: ""}[metaOnly]; second.ToolChoice != want {
				t.Errorf("%s: choice step called %v, next step has tool_choice %q, want %q", where, first.Called, second.ToolChoice, want)
			}
			// The choice step is reported only when it offers more than the
			// meta tools, and then with exactly its offer.
			for _, event := range turn.Events {
				if event.Type != agent.EventToolsLoaded {
					continue
				}
				if slices.Equal(event.Tools, meta) {
					t.Errorf("%s: a choice step with only the meta tools was reported as the tool offer", where)
				}
				break
			}
			if len(first.Tools) > 2 {
				if got := firstToolsLoaded(turn.Events); !slices.Equal(got, first.Tools) {
					t.Errorf("%s: first tools_loaded %v, want the choice offer %v", where, got, first.Tools)
				}
			}
		}
	}
	if routed == 0 {
		t.Fatal("no turn ran with a choice step")
	}
	for key, want := range reachedPlain {
		if reached[key] < want {
			t.Errorf("%s: %d scripted turns reachable with the choice step, %d without", key, reached[key], want)
		}
	}
}

func scenarioDay() time.Time {
	return time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
}

// Default rights add the disabled-write hint to an already tight window.
func TestActivityCalendarTinyDefaultRights(t *testing.T) {
	for _, name := range []string{"aggregate_stats", "aggregate_time_series", "compare_periods"} {
		scenario := scenarioByID(t, "S8")
		scenario.WriteTools = "none"
		turn := &scenario.Turns[0]
		switch name {
		case "aggregate_time_series":
			turn.Script[0][0] = scriptedCall{Tool: name, Args: json.RawMessage(`{"sport_query":"cycling","metric":"total_distance","bucket":"month","date_from":"2026-01-01","date_to":"2026-12-28"}`)}
		case "compare_periods":
			turn.Script[0][0] = scriptedCall{Tool: name, Args: json.RawMessage(`{"sport_query":"cycling","period1_start":"2026-01-01","period1_end":"2026-12-28","period2_start":"2025-01-01","period2_end":"2025-12-31"}`)}
		}
		turn.Expect.AnyTool = []string{name}
		for _, lang := range model.SupportedUserLocales {
			run := replayRun(t, "tiny", scenario)
			run.Now = scenarioDay
			run.Connection.ContextWindow = 4096
			got := runScenario(t.Context(), run, scenario, lang).Turns[0]
			if !got.ScriptDone || !got.Passed || len(got.Calls) != 1 || !got.Calls[0].Admitted || got.Calls[0].Tool != name {
				t.Errorf("%s/%s: missing %v, failures %v, error %s", lang, name, got.Missing, got.Failures, got.Error)
				continue
			}
			if !strings.Contains(got.Requests[0].body, "thisYear=2026-01-01") || !strings.Contains(got.Requests[0].body, "2026-12-28") {
				t.Errorf("%s/%s: missing account dates", lang, name)
			}
			if name == "aggregate_stats" {
				var args struct {
					From string `json:"date_from"`
					To   string `json:"date_to"`
				}
				if json.Unmarshal(got.Calls[0].Args, &args) != nil || args.From != "2026-01-01" || args.To != "2026-12-28" {
					t.Errorf("%s: wrong year to date: %s", lang, got.Calls[0].Args)
				}
			}
		}
	}
}
