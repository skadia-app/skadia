package llmwire

import (
	"encoding/json"
	"fmt"
	"sort"
)

// AccumulatedToolCall holds a reconstructed tool call from streamed deltas.
type AccumulatedToolCall struct {
	Index        int64
	ID           string
	Name         string
	Args         string
	ExtraContent json.RawMessage
}

// ToolCallAccumulator safely reassembles streamed ToolCallDelta fragments across
// OpenAI-compatible (including Gemini's repeated index-0 quirk) and Anthropic
// streams.
type ToolCallAccumulator struct {
	maxSlots int
	slots    []*AccumulatedToolCall
	byIndex  map[int64]*AccumulatedToolCall
	byID     map[callKey]*AccumulatedToolCall
}

// NewToolCallAccumulator creates a new accumulator. When maxSlots > 0, adding
// beyond maxSlots (or a negative index) returns an error.
func NewToolCallAccumulator(maxSlots int) *ToolCallAccumulator {
	return &ToolCallAccumulator{
		maxSlots: maxSlots,
		byIndex:  make(map[int64]*AccumulatedToolCall),
		byID:     make(map[callKey]*AccumulatedToolCall),
	}
}

func (a *ToolCallAccumulator) Add(tc ToolCallDelta) error {
	if tc.Index < 0 {
		return fmt.Errorf("provider tool call index %d is negative", tc.Index)
	}
	entry, err := a.resolveSlot(tc)
	if err != nil {
		return err
	}
	if tc.Name != "" {
		if entry.Name == "" {
			entry.Name = tc.Name
		} else if entry.Name != tc.Name {
			// Some providers repeat the complete tool name on every delta;
			// ignore exact duplicates while still concatenating streamed chunks.
			entry.Name += tc.Name
		}
	}
	if tc.Args != "" {
		entry.Args += tc.Args
	}
	if len(tc.ExtraContent) > 0 && string(tc.ExtraContent) != "null" {
		entry.ExtraContent = append(json.RawMessage(nil), tc.ExtraContent...)
	}
	return nil
}

// IDs may be reused at separate positions in the same response.
type callKey struct {
	index int64
	id    string
}

func (a *ToolCallAccumulator) resolveSlot(tc ToolCallDelta) (*AccumulatedToolCall, error) {
	if tc.ID != "" {
		if existing := a.byID[callKey{tc.Index, tc.ID}]; existing != nil {
			a.byIndex[tc.Index] = existing
			return existing, nil
		}
		if existing := a.byIndex[tc.Index]; existing != nil && existing.ID == "" {
			existing.ID = tc.ID
			a.byID[callKey{tc.Index, tc.ID}] = existing
			return existing, nil
		}
		if a.maxSlots > 0 && len(a.slots) >= a.maxSlots {
			return nil, fmt.Errorf("provider tool call count exceeds limit %d", a.maxSlots)
		}
		entry := &AccumulatedToolCall{Index: tc.Index, ID: tc.ID}
		a.slots = append(a.slots, entry)
		a.byIndex[tc.Index] = entry
		a.byID[callKey{tc.Index, tc.ID}] = entry
		return entry, nil
	}
	if existing := a.byIndex[tc.Index]; existing != nil {
		return existing, nil
	}
	if a.maxSlots > 0 && len(a.slots) >= a.maxSlots {
		return nil, fmt.Errorf("provider tool call count exceeds limit %d", a.maxSlots)
	}
	entry := &AccumulatedToolCall{Index: tc.Index}
	a.slots = append(a.slots, entry)
	a.byIndex[tc.Index] = entry
	return entry, nil
}

// Finalize returns all accumulated tool calls ordered stably by Index.
func (a *ToolCallAccumulator) Finalize() []AccumulatedToolCall {
	if len(a.slots) == 0 {
		return nil
	}
	ordered := make([]*AccumulatedToolCall, len(a.slots))
	copy(ordered, a.slots)
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].Index < ordered[j].Index })
	out := make([]AccumulatedToolCall, 0, len(ordered))
	for _, slot := range ordered {
		out = append(out, *slot)
	}
	return out
}
