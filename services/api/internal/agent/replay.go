package agent

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
)

// replayResultMaxRunes bounds a stored model result. It matches the bound of
// stored tool summaries in the chat handler.
const replayResultMaxRunes = 4096

func truncateRunes(value string, limit int) string {
	if limit <= 0 {
		return ""
	}
	count := 0
	for idx := range value {
		if count == limit {
			return value[:idx]
		}
		count++
	}
	return value
}

// A legacy payload is opaque even if its own keys resemble metadata.
func historicalProjection(call HistoryToolCall) toolProjection {
	var p toolProjection
	if call.Structured {
		dec := json.NewDecoder(strings.NewReader(call.Result))
		dec.UseNumber()
		if dec.Decode(&p) != nil {
			p = toolProjection{}
		}
	}
	if p.Outcome == "" {
		p = newProjection(call.Tool, call.Result, ResultStatus{Outcome: OutcomeUnknown})
		if call.NotExecuted {
			p.Outcome = OutcomeSkipped
		}
		if strings.HasPrefix(call.Result, "Error:") {
			p.Outcome = OutcomeFailed
		}
	}
	if data, ok := p.Data.(map[string]any); ok {
		switch call.Tool {
		case weatherTool:
			p.describePastWeather(data)
		case "plan_route", "plan_route_between":
			describePastRoute(data)
		}
	}
	p.PriorAction = p.Source == SourcePriorAction
	p.Source = SourceReplay
	return p.fitBudget(call.Tool, replayResultMaxRunes)
}

// replayOptions selects the stored tool steps replayed into a request.
type replayOptions struct {
	// Turns is the number of most recent assistant turns whose steps are
	// replayed (ModelProfile.ReplayTurns).
	Turns int
	// Allowed reports whether the result of a call may be replayed now: the
	// tool is visible to the user, not marked NoReplay, and the user's rights
	// still allow the call.
	Allowed func(tool string, args json.RawMessage) bool
}

// replayedSteps turns the stored steps of one assistant turn into valid
// call/result pairs. A step is replayed only when every call of it has a
// result in a current form and is allowed; otherwise the whole step is left
// out. Call IDs are generated, so they are stable and independent of the
// provider that made the original calls.
func replayedSteps(turn int, steps [][]HistoryToolCall, allowed func(string, json.RawMessage) bool) []conversationMessage {
	var out []conversationMessage
	for stepIdx, step := range steps {
		projections, ok := replayableStep(step, allowed)
		if !ok {
			continue
		}
		assistant := conversationMessage{Role: "assistant", IsReplay: true}
		results := make([]conversationMessage, 0, len(step))
		for callIdx, call := range step {
			id := fmt.Sprintf("replay_%d_%d_%d", turn, stepIdx+1, callIdx+1)
			args := strings.TrimSpace(string(call.Args))
			if args == "" {
				args = "{}"
			}
			assistant.ToolCalls = append(assistant.ToolCalls, pendingToolCall{Index: int64(callIdx), ID: id, Name: call.Tool, Args: args})
			p := projections[callIdx]
			results = append(results, conversationMessage{Role: "tool", Content: marshalReplay(p), IsError: p.failed(), ToolCallID: id, IsReplay: true})
		}
		out = append(out, assistant)
		out = append(out, results...)
	}
	return out
}

// replayableStep returns the stored results of a step, or false when one of
// its calls may not be shown again.
func replayableStep(step []HistoryToolCall, allowed func(string, json.RawMessage) bool) ([]toolProjection, bool) {
	if len(step) == 0 {
		return nil, false
	}
	projections := make([]toolProjection, len(step))
	for i, call := range step {
		if call.Tool == "" || call.Result == "" || allowed == nil || !allowed(call.Tool, call.Args) || !replayWorkshopManifest(call, allowed) {
			return nil, false
		}
		projections[i] = historicalProjection(call)
		if !currentResultForm(call, projections[i]) {
			return nil, false
		}
	}
	return projections, true
}

// trimReplayToContext drops replayed steps, oldest first, until the request
// fits. Replayed results are the first thing to go (before history, loaded
// tools and the results of the running turn).
func trimReplayToContext(messages []conversationMessage, tools []llmwire.ToolDefinition, maxTokens int, contextWindow int) []conversationMessage {
	if contextWindow <= 0 {
		return messages
	}
	for estimatedRequestTokens(messages, tools, maxTokens) > contextWindow {
		start := -1
		for idx, msg := range messages {
			if msg.IsReplay && msg.Role == "assistant" {
				start = idx
				break
			}
		}
		if start == -1 {
			return messages
		}
		end := start + 1
		for end < len(messages) && messages[end].Role == "tool" && messages[end].IsReplay {
			end++
		}
		messages = append(append([]conversationMessage(nil), messages[:start]...), messages[end:]...)
	}
	return messages
}
