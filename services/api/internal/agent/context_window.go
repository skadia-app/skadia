package agent

import (
	"encoding/json"
	"unicode/utf8"

	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
)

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
			messages[i].reduce(400)
		}
	}
}
