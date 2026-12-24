package eval

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/agent/tools"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func suiteRuntime(reg *tools.Registry, suite conversationSuite, scenario conversationScenario) *fixtureToolRuntime {
	runtime := newFixtureToolRuntime(reg, suite.resultsFor(scenario))
	if suite.Version == 2 {
		runtime.gear = newGearFixture(scenario.ConfirmStatus)
	}
	return runtime
}

func TestGearConversationMatrix(t *testing.T) {
	suite := loadSuiteVersion(t, 2)
	reg := newFixtureRegistry()
	skills := loadHarnessSkills(t)
	var tasks []string
	for _, scenario := range suite.Scenarios {
		for _, turn := range scenario.Turns {
			tasks = append(tasks, turn.Expect.Task)
		}
	}
	if !slices.Equal(tasks, []string{"inspect", "clarify", "retire", "overdue", "overdue"}) {
		t.Fatalf("missing gear checks: %v", tasks)
	}
	for _, preset := range deterministicPresets {
		for _, mode := range []string{agent.ExposureAuto, agent.ExposureFull, agent.ExposureIndex, agent.ExposureDomains} {
			actual := map[string]int{}
			setting, _ := json.Marshal(map[string]any{"base_profile": preset, "overrides": map[string]string{"tool_exposure": mode}})
			for _, scenario := range suite.Scenarios {
				for _, lang := range model.SupportedUserLocales {
					run := harnessRun{
						Profile: preset, ProfileJSON: setting,
						Connection: harnessConnection{
							BaseURL: "https://llm.example.invalid/v1", ModelName: "scripted-model",
							ContextWindow: presetContextWindow(t, preset),
						},
						Access: scenarioAccess(reg, scenario), Skills: skills,
						Runtime: suiteRuntime(reg, suite, scenario), StreamFor: scriptedStreamFor(suite),
					}
					outcome := runScenario(t.Context(), run, scenario, lang)
					for _, turn := range outcome.Turns {
						actual[turn.Exposure]++
						where := fmt.Sprintf("%s/%s/%s/%s turn %d", preset, mode, lang, scenario.ID, turn.Turn)
						if !turn.Passed || !turn.ScriptDone || turn.AnswerReview != "unrated" || turn.Reference == "" ||
							turn.Message == "" || turn.Answer != scenario.Turns[turn.Turn].Answers[lang] || turn.ModelCalls == 0 || turn.FirstTextMS == nil {
							t.Errorf("%s: actual mode %s, missing %v, failures %v, calls %v", where, turn.Exposure, turn.Missing, turn.Failures, len(turn.Calls))
						}
					}
				}
			}
			t.Logf("%s requested %s, observed %v", preset, mode, actual)
		}
	}
}

func TestGearStatusOutcomes(t *testing.T) {
	suite := loadSuiteVersion(t, 2)
	scenario := suite.Scenarios[1]
	reg := newFixtureRegistry()
	for _, tc := range []struct {
		name          string
		confirm, fail bool
		outcome       string
	}{{"declined", false, false, "declined"}, {"confirmed but failed", true, true, "failed"}, {"executed", true, false, "succeeded"}} {
		t.Run(tc.name, func(t *testing.T) {
			runtime := suiteRuntime(reg, suite, scenario)
			runtime.setAccess(allWrites(reg))
			runtime.gear.confirmStatus, runtime.gear.failStatus = tc.confirm, tc.fail
			sink := &captureSink{}
			for i, step := range scenario.Turns[0].Script {
				runtime.modelCall = i + 1
				call := step[0]
				_, err := runtime.Execute(context.Background(), agent.ToolRuntimeRequest{ToolName: call.Tool, Args: call.Args, ToolCallID: fmt.Sprintf("call-%d", i)}, sink)
				if (err != nil) != (tc.fail && call.Tool == statusTool) {
					t.Fatalf("%s: %v", call.Tool, err)
				}
			}
			calls := runtime.takeCalls()
			for _, c := range calls[1:] {
				if c.Confirmed != tc.confirm || c.Outcome != tc.outcome || ((len(c.Result) > 0) != (tc.outcome == "succeeded")) {
					t.Fatalf("unexpected call: %+v", c)
				}
			}
			for _, status := range runtime.gear.status {
				if (status == "retired") != (tc.outcome == "succeeded") {
					t.Fatalf("state after %s: %s", tc.name, status)
				}
			}
			turn := turnOutcome{Calls: calls, Requests: []modelRequest{{}, {Results: []string{string(calls[0].Result)}}}}
			if got := checkGearTask("retire", turn); (got == nil) != (tc.outcome == "succeeded") {
				t.Fatalf("scoring %s: %v", tc.name, got)
			}
			if tc.outcome != "succeeded" {
				return
			}
			duplicate := calls[1]
			duplicate.ToolCallID = calls[2].ToolCallID
			reused := calls[2]
			reused.ToolCallID = calls[1].ToolCallID
			prior := calls[2]
			prior.Source = agent.SourcePriorAction
			wrong := calls[2]
			wrong.Result = calls[1].Result
			batched := calls[1]
			batched.ModelCall = calls[0].ModelCall
			for name, invalid := range map[string][]recordedToolCall{
				"duplicate target":          {calls[0], calls[1], duplicate},
				"reused ID":                 {calls[0], calls[1], reused},
				"prior action":              {calls[0], calls[1], prior},
				"extra":                     {calls[0], calls[1], calls[2], calls[1]},
				"late inspection":           {calls[1], calls[0], calls[2]},
				"wrong result":              {calls[0], calls[1], wrong},
				"guessed before inspection": {calls[0], batched, calls[2]},
			} {
				if checkGearTask("retire", turnOutcome{Calls: invalid, Requests: turn.Requests}) == nil {
					t.Errorf("%s scored as success", name)
				}
			}
			turn.Requests[1].Results = nil
			if checkGearTask("retire", turn) == nil {
				t.Error("unseen targets scored as success")
			}
			if checkGearTask("clarify", turn) == nil {
				t.Error("a vague correction rewarded a write")
			}
		})
	}
}

func TestGearWriteCallIDs(t *testing.T) {
	suite := loadSuiteVersion(t, 2)
	scenario := suite.Scenarios[1]
	reg := newFixtureRegistry()
	for _, tc := range []struct {
		name          string
		confirm, fail bool
		want          string
	}{
		{"executed", true, false, agent.OutcomeSucceeded},
		{"declined", false, false, agent.OutcomeDeclined},
		{"failed", true, true, agent.OutcomeFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runtime := suiteRuntime(reg, suite, scenario)
			runtime.setAccess(allWrites(reg))
			runtime.gear.confirmStatus, runtime.gear.failStatus = tc.confirm, tc.fail
			sink := &captureSink{}
			req := agent.ToolRuntimeRequest{
				UserID: "u", SessionID: "s", MessageID: "first", ToolName: statusTool, ToolCallID: "reused",
				Args: scenario.Turns[0].Script[1][0].Args,
			}
			if _, err := runtime.Execute(t.Context(), req, sink); (err != nil) != tc.fail {
				t.Fatalf("initial write: %v", err)
			}
			events := len(sink.events)
			runtime.gear.confirmStatus, runtime.gear.failStatus = true, false
			req.Args = scenario.Turns[0].Script[2][0].Args
			if _, err := runtime.Execute(t.Context(), req, sink); err == nil || runtime.gear.status[oldTire] != "active" {
				t.Error("reused ID allowed a different target")
			}
			runtime.takeCalls()
			req.MessageID = "next"
			req.Args = json.RawMessage(fmt.Sprintf(`{"status":"stored","component_id":%q}`, oldChain))
			if _, err := runtime.Execute(t.Context(), req, sink); err == nil {
				t.Error("reused ID allowed a different status across turns")
			}
			req.Args = json.RawMessage(fmt.Sprintf(`{"status":"retired","component_id":%q}`, oldChain))
			prior, err := runtime.Execute(t.Context(), req, sink)
			if err != nil || prior.Source != agent.SourcePriorAction || prior.Outcome != tc.want || len(sink.events) != events {
				t.Fatalf("expected prior action without another confirmation: %+v, %v", prior, err)
			}
			calls := runtime.takeCalls()
			if len(calls) != 2 || calls[1].Source != agent.SourcePriorAction || calls[1].Confirmed ||
				calls[1].AutoConfirm != "" || calls[1].Outcome != tc.want {
				t.Fatalf("misreported prior action: %+v", calls)
			}
			if (runtime.gear.status[oldChain] == "retired") != (tc.want == agent.OutcomeSucceeded) {
				t.Fatal("duplicate changed the original outcome")
			}
			req.SessionID = "another"
			if result, err := runtime.Execute(t.Context(), req, sink); err != nil || result.Source == agent.SourcePriorAction || result.Outcome != agent.OutcomeSucceeded {
				t.Fatalf("independent session: %+v, %v", result, err)
			}
		})
	}
}

func TestCaptureFirstFittedResult(t *testing.T) {
	sink := &captureSink{events: []agent.SSEEvent{
		{Type: agent.EventToolResult, ToolCallID: "repeat", CallIndex: 1},
		{Type: agent.EventToolCall, ToolCallID: "repeat", CallIndex: 2},
		{Type: agent.EventToolResult, ToolCallID: "repeat", CallIndex: 2},
	}}
	sink.StoreModelResult(2, "first fit")
	sink.StoreModelResult(2, "later fit")
	if sink.events[0].ModelResult != "" || sink.events[1].ModelResult != "" || sink.events[2].ModelResult != "first fit" {
		t.Fatalf("unexpected stored results: %+v", sink.events)
	}
}

func TestConversationHistorySeparatesRepeatedIDs(t *testing.T) {
	events := []agent.SSEEvent{
		{Type: agent.EventToolCall, ToolStep: 1, ToolCallID: "repeat", Tool: detailTool, ModelArgs: json.RawMessage(`{"gear_id":"first"}`)},
		{Type: agent.EventToolResult, ToolStep: 1, ToolCallID: "repeat", Tool: detailTool, ModelResult: "first"},
		{Type: agent.EventToolResult, ToolStep: 1, ToolCallID: "repeat", Tool: detailTool, ModelResult: "skipped", NotExecuted: true},
		{Type: agent.EventToolCall, ToolStep: 2, ToolCallID: "repeat", Tool: detailTool, ModelArgs: json.RawMessage(`{"gear_id":"second"}`)},
		{Type: agent.EventToolResult, ToolStep: 2, ToolCallID: "repeat", Tool: detailTool, ModelResult: "second"},
		{Type: agent.EventToolCall, ToolStep: 3, ToolCallID: "repeat", Tool: "get_gear_documents", Args: json.RawMessage(`{}`)},
	}
	calls, steps := storedHistory(events)
	if len(calls) != 4 || len(steps) != 3 || len(steps[0]) != 2 ||
		steps[0][0].Result != "first" || steps[0][0].NotExecuted || !calls[1].NotExecuted || !steps[0][1].NotExecuted ||
		steps[1][0].Result != "second" || len(calls[3].Args) == 0 || len(steps[2][0].Args) > 0 {
		t.Fatalf("calls %+v, steps %+v", calls, steps)
	}
}

func TestGearSnapshotFilters(t *testing.T) {
	f := newGearFixture(false)
	for _, tc := range []struct {
		args  string
		count int
	}{
		{`{"gear_id":"11111111-1111-4111-8111-000000000003"}`, 0},
		{`{"gear_id":"11111111-1111-4111-8111-000000000001","component_type":"chain"}`, 1},
	} {
		raw, err := f.execute(detailTool, json.RawMessage(tc.args))
		var detail struct{ Count int }
		if err != nil || json.Unmarshal(raw, &detail) != nil || detail.Count != tc.count {
			t.Fatalf("%s: %s (%v)", tc.args, raw, err)
		}
	}
	if _, err := f.execute(maintenanceTool, json.RawMessage(`{"gear_id":"11111111-1111-4111-8111-000000000001","limit":1}`)); err == nil {
		t.Fatal("wrong bike received maintenance counts")
	}
	if _, err := f.execute(maintenanceTool, json.RawMessage(fmt.Sprintf(`{"gear_id":%q,"limit":1,"interval_offset":0}`, maintenanceBike))); err == nil {
		t.Fatal("explicit zero interval offset accepted without a component")
	}
}
