package llmwire

import (
	"encoding/json"
	"testing"
)

func TestToolCallAccumulatorReassemblesIndexedAndGeminiRepeatedIndexZeroCalls(t *testing.T) {
	acc := NewToolCallAccumulator(4)

	// Two distinct Gemini tool calls both streamed with index=0 and distinct IDs.
	if err := acc.Add(ToolCallDelta{
		Index:        0,
		ID:           "call_1",
		Name:         "get_activities",
		Args:         `{"limit":`,
		ExtraContent: json.RawMessage(`{"google":{"thought_signature":"sig-1"}}`),
	}); err != nil {
		t.Fatalf("Add call_1 part 1: %v", err)
	}
	if err := acc.Add(ToolCallDelta{
		Index: 0,
		Name:  "get_activities", // repeated full name must not be doubled
		Args:  `5}`,
	}); err != nil {
		t.Fatalf("Add call_1 part 2: %v", err)
	}
	if err := acc.Add(ToolCallDelta{
		Index:        0,
		ID:           "call_2",
		Name:         "get_training_status",
		Args:         `{}`,
		ExtraContent: json.RawMessage(`{"google":{"thought_signature":"sig-2"}}`),
	}); err != nil {
		t.Fatalf("Add call_2: %v", err)
	}
	// Streamed name fragment on index 1.
	if err := acc.Add(ToolCallDelta{Index: 1, ID: "call_3", Name: "list_"}); err != nil {
		t.Fatalf("Add call_3 part 1: %v", err)
	}
	if err := acc.Add(ToolCallDelta{Index: 1, Name: "gear", Args: `{"active":true}`}); err != nil {
		t.Fatalf("Add call_3 part 2: %v", err)
	}

	got := acc.Finalize()
	if len(got) != 3 {
		t.Fatalf("len(Finalize) = %d, want 3: %#v", len(got), got)
	}
	if got[0].ID != "call_1" || got[0].Name != "get_activities" || got[0].Args != `{"limit":5}` {
		t.Fatalf("slot 0 = %#v", got[0])
	}
	if string(got[0].ExtraContent) != `{"google":{"thought_signature":"sig-1"}}` {
		t.Fatalf("slot 0 ExtraContent = %s", string(got[0].ExtraContent))
	}
	if got[1].ID != "call_2" || got[1].Name != "get_training_status" || got[1].Args != `{}` {
		t.Fatalf("slot 1 = %#v", got[1])
	}
	if got[2].ID != "call_3" || got[2].Name != "list_gear" || got[2].Args != `{"active":true}` {
		t.Fatalf("slot 2 = %#v", got[2])
	}
}

func TestToolCallAccumulatorRejectsNegativeIndexAndExceedingMaxSlots(t *testing.T) {
	acc := NewToolCallAccumulator(1)
	if err := acc.Add(ToolCallDelta{Index: -1, ID: "bad"}); err == nil {
		t.Fatal("expected error for negative index")
	}
	if err := acc.Add(ToolCallDelta{Index: 0, ID: "c1", Name: "t1"}); err != nil {
		t.Fatalf("first slot failed: %v", err)
	}
	if err := acc.Add(ToolCallDelta{Index: 1, ID: "c2", Name: "t2"}); err == nil {
		t.Fatal("expected error when exceeding maxSlots")
	}
}

func TestReusedProviderIDAtDifferentPositions(t *testing.T) {
	a := NewToolCallAccumulator(2)
	for _, delta := range []ToolCallDelta{
		{ID: "same", Index: 0, Name: "first", Args: `{"a":`},
		{ID: "same", Index: 1, Name: "second", Args: `{"b":`},
		{ID: "same", Index: 0, Args: "1}"}, {Index: 1, Args: "2}"},
	} {
		if err := a.Add(delta); err != nil {
			t.Fatal(err)
		}
	}
	got := a.Finalize()
	if len(got) != 2 || got[0].Args != `{"a":1}` || got[1].Args != `{"b":2}` || got[0].ID != got[1].ID {
		t.Fatal(got)
	}
}
