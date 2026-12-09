package agent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"unicode/utf8"

	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
)

// replayResultMaxRunes bounds a stored model result. It matches the bound of
// stored tool summaries in the chat handler.
const replayResultMaxRunes = 4096

// replayOmittedKey marks list entries dropped by condenseForReplay.
const replayOmittedKey = "_omitted"

// condenseForReplay shortens a tool result for storage and replay to at most
// replayResultMaxRunes runes. JSON results stay valid JSON: very long strings
// are shortened first, then lists lose entries from the end (the last entry
// becomes {"_omitted": n}), then remaining strings are shortened further.
// The first entries of a list and short values such as IDs stay complete.
func condenseForReplay(result string) string {
	if utf8.RuneCountInString(result) <= replayResultMaxRunes {
		return result
	}
	dec := json.NewDecoder(strings.NewReader(result))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil || dec.More() {
		const suffix = "…"
		return truncateRunes(result, replayResultMaxRunes-utf8.RuneCountInString(suffix)) + suffix
	}
	fits := func() (string, bool) {
		raw := marshalReplay(value)
		return raw, utf8.RuneCountInString(raw) <= replayResultMaxRunes
	}
	value = shortenReplayStrings(value, 1000)
	if raw, ok := fits(); ok {
		return raw
	}
	for {
		raw := marshalReplay(value)
		excess := utf8.RuneCountInString(raw) - replayResultMaxRunes
		if excess <= 0 {
			return raw
		}
		if !dropFromLargestList(&value, excess) {
			break
		}
	}
	for _, limit := range []int{200, 80} {
		value = shortenReplayStrings(value, limit)
		if raw, ok := fits(); ok {
			return raw
		}
	}
	// Deeply nested results without long lists: keep a valid JSON preview.
	preview := marshalReplay(value)
	for size := replayResultMaxRunes / 2; size > 0; size /= 2 {
		raw := marshalReplay(map[string]any{"_truncated": true, "preview": truncateRunes(preview, size)})
		if utf8.RuneCountInString(raw) <= replayResultMaxRunes {
			return raw
		}
	}
	return `{"_truncated":true}`
}

func marshalReplay(value any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(value); err != nil {
		return ""
	}
	return strings.TrimSuffix(buf.String(), "\n")
}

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

func shortenReplayStrings(value any, limit int) any {
	switch v := value.(type) {
	case string:
		if utf8.RuneCountInString(v) > limit {
			return truncateRunes(v, limit) + "…"
		}
		return v
	case map[string]any:
		for key, child := range v {
			v[key] = shortenReplayStrings(child, limit)
		}
		return v
	case []any:
		for idx, child := range v {
			v[idx] = shortenReplayStrings(child, limit)
		}
		return v
	default:
		return value
	}
}

// replayListRef addresses a list inside a decoded JSON value.
type replayListRef struct {
	get func() []any
	set func([]any)
}

func collectReplayLists(value any, get func() any, set func(any), out *[]replayListRef) {
	switch v := value.(type) {
	case map[string]any:
		for key, child := range v {
			collectReplayLists(child, func() any { return v[key] }, func(n any) { v[key] = n }, out)
		}
	case []any:
		*out = append(*out, replayListRef{
			get: func() []any { list, _ := get().([]any); return list },
			set: func(list []any) { set(list) },
		})
		for idx, child := range v {
			collectReplayLists(child, func() any { return v[idx] }, func(n any) { v[idx] = n }, out)
		}
	}
}

// omittedMarker reports whether an entry is the {"_omitted": n} marker.
func omittedMarker(entry any) (int, bool) {
	m, ok := entry.(map[string]any)
	if !ok || len(m) != 1 {
		return 0, false
	}
	switch n := m[replayOmittedKey].(type) {
	case json.Number:
		v, err := n.Int64()
		return int(v), err == nil
	case int:
		return n, true
	}
	return 0, false
}

// dropFromLargestList removes entries from the end of the largest list that
// still has more than one entry, about as many as the excess runes need.
func dropFromLargestList(value *any, excess int) bool {
	var lists []replayListRef
	collectReplayLists(*value, func() any { return *value }, func(n any) { *value = n }, &lists)
	best := -1
	bestSize := 0
	for idx, ref := range lists {
		list := ref.get()
		real := len(list)
		if real > 0 {
			if _, ok := omittedMarker(list[real-1]); ok {
				real--
			}
		}
		if real <= 1 {
			continue
		}
		if size := utf8.RuneCountInString(marshalReplay(list)); size > bestSize {
			best, bestSize = idx, size
		}
	}
	if best == -1 {
		return false
	}
	list := lists[best].get()
	omitted := 0
	real := list
	if n, ok := omittedMarker(list[len(list)-1]); ok {
		omitted = n
		real = list[:len(list)-1]
	}
	perEntry := float64(bestSize) / float64(len(real))
	drop := int(math.Ceil(float64(excess) / perEntry))
	drop = max(1, min(drop, len(real)-1))
	kept := append([]any(nil), real[:len(real)-drop]...)
	kept = append(kept, map[string]any{replayOmittedKey: omitted + drop})
	lists[best].set(kept)
	return true
}

// replayOptions selects the stored tool steps replayed into a request.
type replayOptions struct {
	// Turns is the number of most recent assistant turns whose steps are
	// replayed (ModelProfile.ReplayTurns).
	Turns int
	// Allowed reports whether a tool's results may be replayed now: the tool
	// is visible to the user and not marked NoReplay.
	Allowed func(tool string) bool
}

// replayedSteps turns the stored steps of one assistant turn into valid
// call/result pairs. A step is replayed only when every call of it has a
// result and is allowed; otherwise the whole step is left out. Call IDs are
// generated, so they are stable and independent of the provider that made
// the original calls.
func replayedSteps(turn int, steps [][]HistoryToolCall, allowed func(string) bool) []conversationMessage {
	var out []conversationMessage
	for stepIdx, step := range steps {
		if !replayableStep(step, allowed) {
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
			results = append(results, conversationMessage{Role: "tool", Content: call.Result, ToolCallID: id, IsReplay: true})
		}
		out = append(out, assistant)
		out = append(out, results...)
	}
	return out
}

func replayableStep(step []HistoryToolCall, allowed func(string) bool) bool {
	if len(step) == 0 {
		return false
	}
	for _, call := range step {
		if call.Tool == "" || call.Result == "" || allowed == nil || !allowed(call.Tool) {
			return false
		}
	}
	return true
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
