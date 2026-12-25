package eval

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func replayRun(t *testing.T, preset string, scenario conversationScenario) harnessRun {
	t.Helper()
	suite := loadConversationSuite(t)
	reg := newFixtureRegistry()
	return harnessRun{
		Connection: harnessConnection{BackendType: model.LLMBackendOpenAI, BaseURL: "https://llm.example.invalid/v1", ModelName: "scripted-model", ContextWindow: presetContextWindow(t, preset)},
		Profile:    preset,
		Access:     scenarioAccess(reg, scenario),
		Skills:     loadHarnessSkills(t),
		Runtime:    newFixtureToolRuntime(reg, suite.resultsFor(scenario)),
		StreamFor:  scriptedStreamFor(suite),
	}
}

func scenarioByID(t *testing.T, id string) conversationScenario {
	t.Helper()
	for _, scenario := range loadConversationSuite(t).Scenarios {
		if scenario.ID == id {
			return scenario
		}
	}
	t.Fatalf("scenario %s missing", id)
	return conversationScenario{}
}

// TestReplayCarriesPreviousResultsIntoFollowUp: in S2 the follow-up names
// "the first one". With replay the activity ID from the earlier search is in
// the follow-up request, so the model needs no new search. tiny replays no
// turns.
func TestReplayCarriesPreviousResultsIntoFollowUp(t *testing.T) {
	const firstActivityID = "44444444-4444-4444-8444-000000000001"
	scenario := scenarioByID(t, "S2")
	for _, preset := range deterministicPresets {
		for _, lang := range model.SupportedUserLocales {
			outcome := runScenario(context.Background(), replayRun(t, preset, scenario), scenario, lang)
			if len(outcome.Turns) != 2 || len(outcome.Turns[1].Requests) == 0 {
				t.Fatalf("%s/%s: unexpected outcome %+v", preset, lang, outcome)
			}
			first := outcome.Turns[1].Requests[0].body
			replayed := strings.Contains(first, firstActivityID) && strings.Contains(first, `"query_activities"`)
			if want := preset != "tiny"; replayed != want {
				t.Errorf("%s/%s: follow-up request contains the replayed search = %v, want %v", preset, lang, replayed, want)
			}
			if !outcome.Turns[1].ScriptDone {
				t.Errorf("%s/%s: follow-up script not completed: missing %v", preset, lang, outcome.Turns[1].Missing)
			}
		}
	}
}

// TestReplayNeverSendsDocumentContent: results of tools whose content depends
// on the document sharing setting are never replayed, so revoking the
// setting cannot be bypassed by an earlier answer. A replayable step of the
// same turn is still replayed.
func TestReplayNeverSendsDocumentContent(t *testing.T) {
	gearArgs := json.RawMessage(`{"gear_id":"11111111-1111-4111-8111-000000000001"}`)
	scenario := conversationScenario{
		ID: "replay-documents",
		Turns: []conversationTurn{
			{
				Messages: map[string]string{"de": "Zeig mir meine Ausrüstung und die Rechnungen zum Rad."},
				Script: [][]scriptedCall{
					{{Tool: "gear_list", Args: json.RawMessage(`{}`)}},
					{{Tool: "get_gear_documents", Args: gearArgs}},
				},
			},
			{Messages: map[string]string{"de": "Danke, und was war das Wichtigste davon?"}},
		},
	}
	outcome := runScenario(context.Background(), replayRun(t, "large", scenario), scenario, "de")
	if len(outcome.Turns) != 2 || !outcome.Turns[0].ScriptDone {
		t.Fatalf("first turn did not run its script: %+v", outcome.Turns)
	}
	// Content of the fixture document; "extracted_data" alone also appears
	// in the tool description.
	const documentText, documentID = "Chain X11-Pro", "33333333-3333-4333-8333-000000000001"
	if !strings.Contains(outcome.Turns[0].Requests[len(outcome.Turns[0].Requests)-1].body, documentText) {
		t.Fatal("fixture: the first turn never saw the document content")
	}
	for idx, req := range outcome.Turns[1].Requests {
		if strings.Contains(req.body, documentText) || strings.Contains(req.body, documentID) {
			t.Fatalf("follow-up request %d contains document content", idx)
		}
		if !strings.Contains(req.body, "replay_") || !strings.Contains(req.body, `"gear_list"`) {
			t.Fatalf("follow-up request %d lacks the replayed gear_list step", idx)
		}
	}
	// The stored history carries no model result for the document tool.
	for _, step := range storedToolSteps(outcome.Turns[0].Events) {
		for _, call := range step {
			if call.Tool == "get_gear_documents" && (call.Result != "" || len(call.Args) > 0) {
				t.Fatalf("document tool stored for replay: %+v", call)
			}
		}
	}
}
