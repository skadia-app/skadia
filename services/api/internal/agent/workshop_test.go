package agent

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestWorkshopPageFitsWholeRows(t *testing.T) {
	row := strings.Repeat("ü", 400)
	raw := marshalReplay(map[string]any{"entries": []string{row, row, row}, "total": 7, "count": 3, "offset": 4, "revision": "5", "totals": []string{"12.42"}})
	for _, name := range workshopReads {
		p := newProjection(name, raw, ResultStatus{Outcome: OutcomeSucceeded})
		cut := p.fitBudget(name, 700)
		if !cut.DetailsLimited {
			t.Fatal(cut)
		}
		external, ok := FitWorkshopPage(raw, 700)
		if !ok {
			t.Fatal("no external page")
		}
		for _, data := range []any{cut.Data, decodeResult(external)} {
			got := data.(map[string]any)
			if resultCount(got["count"]) != 1 || resultCount(got["next_offset"]) != 5 || got["revision"] != "5" || got["entries"].([]any)[0] != row || got["totals"].([]any)[0] != "12.42" {
				t.Fatal(got)
			}
		}
		if limited := p.fitBudget(name, 300); limited.Data.(map[string]any)["status"] != "result_too_large" {
			t.Fatal(limited)
		}
		if _, ok := FitWorkshopPage(raw, 300); ok {
			t.Fatal("partial row")
		}
	}
}

func TestWorkshopReplayAfterProfileChange(t *testing.T) {
	const manifest = "get_agent_capability_manifest"
	s := exposureState{catalog: ToolCatalog{Visible: []ToolInfo{{Name: manifest}}}}
	step := [][]HistoryToolCall{{{Tool: manifest, Structured: true, Result: `{"outcome":"succeeded","data":{"capabilities":[{"read_tools":["workshop_parts"]}]}}`}}}
	if len(replayedSteps(1, step, s.replayAllowed)) != 0 {
		t.Fatal("replayed a hidden tool")
	}
	loaded := s.loadTools(`{"names":["workshop_parts","unknown"]}`)
	if len(loaded.Unavailable) != 2 || loaded.Unavailable[0].Reason != ToolUnavailableUnknown || loaded.Unavailable[1].Reason != ToolUnavailableUnknown {
		t.Fatal(loaded)
	}
	s.catalog.Visible = append(s.catalog.Visible, ToolInfo{Name: "workshop_parts"})
	if len(replayedSteps(1, step, s.replayAllowed)) != 2 {
		t.Fatal("lost allowed manifest")
	}
	if !replayWorkshopManifest(HistoryToolCall{Tool: manifest, Result: `{"read_tools":["gear_list"]}`}, func(string, json.RawMessage) bool { return false }) {
		t.Fatal("lost prior manifest")
	}
}

func TestWorkshopCardsAndEarlierPages(t *testing.T) {
	const name = "workshop_parts"
	var messages []conversationMessage
	for i := range 3 {
		raw := marshalReplay(map[string]any{"entries": []string{strings.Repeat("x", 800)}, "offset": i, "count": 1, "total": 3})
		p := newProjection(name, raw, ResultStatus{Outcome: OutcomeSucceeded})
		card := p.resultCard(name, p)
		if len(card.cardText()) > 500 || card.Coverage != "complete" || resultCount(card.Data.(map[string]any)["count"]) != 1 {
			t.Fatal(card)
		}
		messages = append(messages, conversationMessage{Role: "assistant", ToolCalls: []pendingToolCall{{Name: name}}},
			conversationMessage{Role: "tool", tool: name, projection: &p, Content: marshalReplay(p)})
	}
	compressOldToolResults(messages)
	first := messages[1]
	if !first.usable() || !strings.Contains(first.Content, strings.Repeat("x", 800)) {
		t.Fatal(first)
	}
	first.reduce(350)
	if first.usable() || first.projection.Coverage != "unknown" || !strings.Contains(first.Content, "result_too_large") {
		t.Fatal(first)
	}
}
