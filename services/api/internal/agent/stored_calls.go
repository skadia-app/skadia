package agent

import (
	"encoding/json"
	"slices"
	"strings"
)

// Card events are sent immediately. Persist replay content only after the
// next request fits its context window. A call followed by an interruption
// before that request has no replay partner.
func storeFirstProjections(sink SSESink, messages []conversationMessage) {
	recorder, ok := sink.(interface{ StoreModelResult(int, string) })
	if !ok {
		return
	}
	for i := range messages {
		m := &messages[i]
		if m.replayIndex == 0 {
			continue
		}
		first := m.projection.fitBudget(m.tool, replayResultMaxRunes)
		recorder.StoreModelResult(m.replayIndex, marshalReplay(first))
		m.replayIndex = 0
	}
}

// StoredToolCall includes internal replay fields. Never expose it directly.
type StoredToolCall struct {
	ResultStatus
	CallIndex int             `json:"call_index,omitempty"`
	ID        string          `json:"id,omitempty"`
	Tool      string          `json:"tool"`
	Args      json.RawMessage `json:"args,omitempty"`
	Result    string          `json:"result,omitempty"`
	// Step numbers the turn's steps with tool calls from 1; calls stored
	// before steps were recorded have none and are never replayed.
	Step int `json:"step,omitempty"`
	// ModelArgs and ModelResult are what the model sent and saw (result
	// condensed to at most 4096 runes). They are replayed in later turns and
	// are removed from the messages API (see clientToolCalls).
	ModelArgs   json.RawMessage `json:"model_args,omitempty"`
	ModelResult string          `json:"model_result,omitempty"`
	// NotExecuted marks a call that never reached the tool runtime (see
	// agent.SSEEvent.NotExecuted); the write-trust check skips it. Removed
	// from the messages API like the replay fields.
	NotExecuted bool `json:"not_executed,omitempty"`
}

// StoreToolEvent is shared by persistence and offline conversations. A
// result without its own start must never replace a completed earlier call.
func StoreToolEvent(calls []StoredToolCall, e SSEEvent) []StoredToolCall {
	if e.Type != EventToolCall && e.Type != EventToolResult {
		return calls
	}
	call := StoredToolCall{ID: e.ToolCallID, CallIndex: e.CallIndex, Tool: e.Tool, Args: slices.Clone(e.Args), Step: e.ToolStep, ModelArgs: slices.Clone(e.ModelArgs)}
	if e.Type == EventToolCall {
		return append(calls, call)
	}
	call.ResultStatus = e.ResultStatus
	call.Result = sanitizePersistedToolSummary(e.Summary)
	call.ModelResult = sanitizePersistedToolSummary(e.ModelResult)
	call.NotExecuted = e.NotExecuted
	for i := len(calls) - 1; i >= 0; i-- {
		c := &calls[i]
		if c.CallIndex != e.CallIndex || c.Tool != e.Tool || c.ID != e.ToolCallID {
			continue
		}
		if c.Outcome != "" || c.Result != "" || c.ModelResult != "" {
			break
		}
		c.ResultStatus, c.Result, c.ModelResult = call.ResultStatus, call.Result, call.ModelResult
		c.NotExecuted = e.NotExecuted && (e.ToolCallID != "" || e.CallIndex != 0)
		return calls
	}
	return append(calls, call)
}

// StoredToolSteps retains incomplete partners for all-or-nothing replay.
func StoredToolSteps(calls []StoredToolCall) [][]HistoryToolCall {
	byStep := map[int][]HistoryToolCall{}
	steps := []int{}
	for _, call := range calls {
		if call.Step <= 0 {
			continue
		}
		if _, seen := byStep[call.Step]; !seen {
			steps = append(steps, call.Step)
		}
		byStep[call.Step] = append(byStep[call.Step], HistoryToolCall{Structured: call.Outcome != "", Tool: call.Tool, Args: call.ModelArgs, Result: call.ModelResult, NotExecuted: call.NotExecuted})
	}
	slices.Sort(steps)
	out := make([][]HistoryToolCall, 0, len(steps))
	for _, step := range steps {
		out = append(out, byStep[step])
	}
	return out
}

func sanitizePersistedToolSummary(value string) string {
	trimmed := strings.TrimSpace(value)
	if strings.HasPrefix(trimmed, "Error:") {
		lower := strings.ToLower(trimmed)
		switch {
		case strings.Contains(lower, "sqlstate"),
			strings.Contains(lower, "pgx"),
			strings.Contains(lower, "dial tcp"),
			strings.Contains(lower, "connection refused"),
			strings.Contains(lower, "pq:"),
			strings.Contains(lower, "stack"):
			return "Error: tool execution failed"
		}
	}
	return value
}
