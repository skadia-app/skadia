package handler

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestPreviousTurnToolsUsesMostRecentAssistantTurn(t *testing.T) {
	calls := func(names ...string) json.RawMessage {
		out := []persistedToolCall{}
		for _, name := range names {
			out = append(out, persistedToolCall{ID: "c-" + name, Tool: name})
		}
		raw, _ := json.Marshal(out)
		return raw
	}
	history := []*model.ChatMessage{
		{Role: "user", Content: "first"},
		{Role: "assistant", Content: "a1", ToolCalls: calls("query_activities")},
		{Role: "user", Content: "check my bike"},
		{Role: "assistant", Content: "a2", ToolCalls: calls("find_gear", "gear_component_detail", "find_gear")},
		{Role: "user", Content: "can you correct any of that?"},
	}
	if got := previousTurnTools(history); !slices.Equal(got, []string{"find_gear", "gear_component_detail"}) {
		t.Errorf("previousTurnTools = %v", got)
	}

	// The previous turn used no tools: nothing is carried over from older turns.
	history = append(history, &model.ChatMessage{Role: "assistant", Content: "hello"}, &model.ChatMessage{Role: "user", Content: "next"})
	if got := previousTurnTools(history); len(got) != 0 {
		t.Errorf("previousTurnTools after a tool-free turn = %v", got)
	}
	if got := previousTurnTools(nil); got != nil {
		t.Errorf("previousTurnTools(nil) = %v", got)
	}
}
