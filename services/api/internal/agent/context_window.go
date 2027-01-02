package agent

import (
	"encoding/json"
	"unicode/utf8"

	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
)

const (
	defaultContextWindow = 8000
	minResponseTokens    = 256
)

func effectiveContextWindow(profile *ModelProfile, cfg LLMConfig) int {
	if cfg.ContextWindow > 0 {
		window := cfg.ContextWindow
		if profile != nil && profile.HasContextTokenOverride && profile.MaxContextTokens > 0 && profile.MaxContextTokens < window {
			window = profile.MaxContextTokens
		}
		return window
	}
	if profile != nil && profile.MaxContextTokens > 0 {
		if profile.HasContextTokenOverride && profile.MaxContextTokens > defaultProfiles["large"].MaxContextTokens {
			return defaultProfiles["large"].MaxContextTokens
		}
		return profile.MaxContextTokens
	}
	return defaultContextWindow
}

func responseTokenBudget(profile *ModelProfile, contextWindow int) int {
	maxTokens := 1000
	if profile != nil && profile.MaxResponseTokens > 0 {
		maxTokens = profile.MaxResponseTokens
	}
	if contextWindow <= 0 {
		return maxTokens
	}
	return min(maxTokens, max(contextWindow/4, minResponseTokens))
}

type fittedChatRequest struct {
	Messages  []conversationMessage
	Tools     []llmwire.ToolDefinition
	MaxTokens int
}

// fitChatRequest fits a request with a fixed tool list (the summary step).
func fitChatRequest(messages []conversationMessage, tools []llmwire.ToolDefinition, profile *ModelProfile, contextWindow int) (fittedChatRequest, bool) {
	offer := func() []llmwire.ToolDefinition { return tools }
	return fitRequest(messages, profile, contextWindow, offer, nil)
}

// fitRequest trims replay, history, adjustable tools and live results in that
// order before reducing the response budget. A fixed offer cannot evict tools.
func fitRequest(messages []conversationMessage, profile *ModelProfile, contextWindow int, offer func() []llmwire.ToolDefinition, adjustable *exposureState) (fittedChatRequest, bool) {
	maxTokens := responseTokenBudget(profile, contextWindow)
	tools := offer()
	if contextWindow <= 0 {
		return fittedChatRequest{Messages: messages, Tools: tools, MaxTokens: maxTokens}, true
	}

	messages = trimReplayToContext(messages, tools, maxTokens, contextWindow)
	messages = trimConversationToContext(messages, tools, maxTokens, contextWindow)
	if adjustable != nil {
		// Full mode never evicts tools. Switch to index mode first.
		if adjustable.mode == ExposureFull && estimatedRequestTokens(messages, tools, maxTokens) > contextWindow {
			adjustable.switchToIndex()
			messages[0] = adjustable.systemMessage()
			tools = offer()
			messages = trimConversationToContext(messages, tools, maxTokens, contextWindow)
		}
		// A load answer that names an evicted tool gets longer, which can
		// take the room of another one.
		for corrected := true; corrected; {
			for estimatedRequestTokens(messages, tools, maxTokens) > contextWindow {
				if _, ok := adjustable.evictOne(); !ok {
					break
				}
				tools = offer()
			}
			messages, corrected = adjustable.correctLoadAnswers(messages)
		}
	}

	messages = shrinkToolResultsToContext(messages, tools, maxTokens, contextWindow)
	fit := fittedChatRequest{Messages: messages, Tools: tools, MaxTokens: maxTokens}
	available := contextWindow - estimatedRequestTokens(messages, tools, 0)
	if available < maxTokens {
		if available < minResponseTokens {
			return fit, false
		}
		fit.MaxTokens = available
	}
	return fit, true
}

func shrinkToolResultsToContext(messages []conversationMessage, tools []llmwire.ToolDefinition, maxTokens int, contextWindow int) []conversationMessage {
	if contextWindow <= 0 || estimatedRequestTokens(messages, tools, maxTokens) <= contextWindow {
		return messages
	}
	const minKeepRunes = 200
	out := append([]conversationMessage(nil), messages...)
	for estimatedRequestTokens(out, tools, maxTokens) > contextWindow {
		longest := -1
		for i, msg := range out {
			if msg.Role == "tool" && !msg.IsMeta && !msg.IsReplay && utf8.RuneCountInString(msg.Content) > minKeepRunes && (longest < 0 || len(msg.Content) > len(out[longest].Content)) {
				longest = i
			}
		}
		if longest < 0 {
			break
		}
		msg := &out[longest]
		// The token estimate uses bytes, whereas projection budgets use runes.
		size := utf8.RuneCountInString(msg.Content)
		excess := (estimatedRequestTokens(out, tools, maxTokens) - contextWindow) * 3
		cut := max(1, excess*size/len(msg.Content))
		msg.reduce(max(minKeepRunes, size-cut))
		if utf8.RuneCountInString(msg.Content) >= size {
			break
		}
	}
	return out
}

func currentUserAnchorIndex(messages []conversationMessage) int {
	for i := len(messages) - 1; i >= 1; i-- {
		if messages[i].Role == "user" && !messages[i].IsSummaryPrompt {
			return i
		}
	}
	for i := len(messages) - 1; i >= 1; i-- {
		if messages[i].Role == "user" {
			return i
		}
	}
	return -1
}

func trimConversationToContext(messages []conversationMessage, tools []llmwire.ToolDefinition, maxTokens int, contextWindow int) []conversationMessage {
	if contextWindow <= 0 || len(messages) <= 2 {
		return messages
	}
	out := append([]conversationMessage(nil), messages...)
	for estimatedRequestTokens(out, tools, maxTokens) > contextWindow {
		anchorIdx := currentUserAnchorIndex(out)
		if anchorIdx <= 1 {
			break
		}
		// Drop everything through the next user boundary in one operation.
		// This keeps assistant calls and their results together and preserves
		// the current user question even when a summary prompt follows it.
		nextUser := 2
		for nextUser < anchorIdx && out[nextUser].Role != "user" {
			nextUser++
		}
		out = append(out[:1], out[nextUser:]...)
	}
	return out
}

func estimatedRequestTokens(messages []conversationMessage, tools []llmwire.ToolDefinition, maxTokens int) int {
	raw, _ := json.Marshal(struct {
		Messages []llmwire.ChatMessage    `json:"messages"`
		Tools    []llmwire.ToolDefinition `json:"tools,omitempty"`
	}{
		Messages: toLLMMessages(messages),
		Tools:    tools,
	})
	total := (len(raw) + 2) / 3
	if maxTokens > 0 {
		total += maxTokens
	}
	return total
}

func compressOldToolResults(messages []conversationMessage) {
	// Only steps of the running turn count; replayed pairs are condensed.
	boundaries := make([]int, 0)
	for idx, msg := range messages {
		if msg.Role == "assistant" && len(msg.ToolCalls) > 0 && !msg.IsReplay {
			boundaries = append(boundaries, idx)
		}
	}
	if len(boundaries) < 3 {
		return
	}
	cutoff := boundaries[len(boundaries)-2]
	for i := range cutoff {
		if messages[i].Role == "tool" && !messages[i].IsMeta && !messages[i].IsReplay {
			// A workshop page is already bounded by the turn budget. Keep
			// earlier entries while paging unless the context actually fills.
			if !IsWorkshopRead(messages[i].tool) {
				messages[i].reduce(400)
			}
		}
	}
}
