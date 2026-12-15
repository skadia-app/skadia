package agent

import (
	"encoding/json"
	"strings"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
)

var rawToolMarkupMarkers = []string{"<tool_call>", "<function="}

// Providers may repeat cumulative counts or report prompt and completion
// tokens separately. Keep the highest counts within this request.
func (u *TokenUsage) observe(event llmwire.ChatUsage) {
	total := event.TotalTokens
	if total == 0 && (event.PromptTokens > 0 || event.CompletionTokens > 0) {
		total = event.PromptTokens + event.CompletionTokens
	}
	if total <= 0 {
		return
	}
	u.PromptTokens = max(u.PromptTokens, event.PromptTokens)
	u.CompletionTokens = max(u.CompletionTokens, event.CompletionTokens)
	u.CachedPromptTokens = max(u.CachedPromptTokens, event.CachedPromptTokens)
	u.TotalTokens = max(u.TotalTokens, total, u.PromptTokens+u.CompletionTokens)
}

// visibleText holds a potential marker prefix across chunk boundaries.
// Once raw tool markup starts, the rest of the text stays hidden.
type visibleText struct {
	pending    string
	suppressed bool
}

func (v *visibleText) push(delta string) string {
	if v.suppressed {
		return ""
	}
	text := v.pending + delta
	if idx := firstMarkerIndex(text, rawToolMarkupMarkers); idx >= 0 {
		v.pending = ""
		v.suppressed = true
		return text[:idx]
	}
	end := len(text) - trailingMarkerPrefixLen(text, rawToolMarkupMarkers)
	v.pending = text[end:]
	return text[:end]
}

func pendingCalls(rawCalls []llmwire.AccumulatedToolCall) []pendingToolCall {
	calls := make([]pendingToolCall, 0, len(rawCalls))
	for _, slot := range rawCalls {
		callID := slot.ID
		if callID == "" {
			callID = uuid.NewString()
		}
		calls = append(calls, pendingToolCall{
			Index:        slot.Index,
			ID:           callID,
			Name:         slot.Name,
			Args:         slot.Args,
			ExtraContent: slot.ExtraContent,
		})
	}
	return calls
}

// mergeReasoningDetails merges streamed reasoning_details payloads. When both
// existing and incoming values are JSON arrays (e.g. OpenRouter streaming
// reasoning blocks across chunks), their elements are concatenated in order.
func mergeReasoningDetails(existing, incoming json.RawMessage) json.RawMessage {
	if len(existing) == 0 {
		return append(json.RawMessage(nil), incoming...)
	}
	var prevArr []json.RawMessage
	var nextArr []json.RawMessage
	if json.Unmarshal(existing, &prevArr) == nil && json.Unmarshal(incoming, &nextArr) == nil {
		combined := append(prevArr, nextArr...)
		if raw, err := json.Marshal(combined); err == nil {
			return raw
		}
	}
	return append(json.RawMessage(nil), incoming...)
}

func firstMarkerIndex(text string, markers []string) int {
	best := -1
	for _, marker := range markers {
		if idx := strings.Index(text, marker); idx >= 0 && (best < 0 || idx < best) {
			best = idx
		}
	}
	return best
}

func trailingMarkerPrefixLen(text string, markers []string) int {
	best := 0
	for _, marker := range markers {
		maxLen := min(len(text), len(marker)-1)
		for n := maxLen; n > best; n-- {
			if strings.HasSuffix(text, marker[:n]) {
				best = n
				break
			}
		}
	}
	return best
}
