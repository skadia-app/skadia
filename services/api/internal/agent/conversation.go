package agent

import (
	"encoding/json"
	"fmt"

	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
)

type conversationMessage struct {
	tool            string
	projection      *toolProjection
	replayIndex     int // pending until first included in a fitted request
	read, auxiliary bool
	Role            string
	Content         string
	// SystemSuffix is, for the system message, the variable part of the
	// system prompt; Content is then the fixed part.
	SystemSuffix    string
	ToolCallID      string
	ToolCalls       []pendingToolCall
	IsError         bool
	IsSummaryPrompt bool
	// IsMeta marks results of load_tools and answer_without_tools; they are
	// neither truncated nor compressed.
	IsMeta bool
	// IsReplay marks tool call/result pairs replayed from earlier turns.
	// They are already condensed and are trimmed first when space runs out.
	IsReplay         bool
	ReasoningContent string
	ReasoningDetails json.RawMessage
}

type pendingToolCall struct {
	Index        int64
	ID           string
	Name         string
	Args         string
	ExtraContent json.RawMessage
}

func buildConversation(systemPrompt string, history []ChatHistoryMessage, message string, limit int, replay replayOptions) []conversationMessage {
	if limit <= 0 {
		limit = 10
	}
	msgs := []conversationMessage{{Role: "system", Content: systemPrompt}}
	if len(history) > limit {
		history = history[len(history)-limit:]
	}
	// Ensure conversation history after the system prompt begins with a user turn.
	for len(history) > 0 && history[0].Role != "user" {
		history = history[1:]
	}
	// The stored tool steps of the last replay.Turns assistant turns are
	// replayed before the turn's answer.
	replayFrom := len(history)
	for idx, remaining := len(history)-1, replay.Turns; idx >= 0 && remaining > 0; idx-- {
		if history[idx].Role == "assistant" {
			replayFrom = idx
			remaining--
		}
	}
	// Keep history turns separate until wire serialization (toLLMMessages) so
	// trimConversationToContext can drop oldest turns individually without ever
	// discarding the active user message.
	for idx, item := range history {
		if item.Content == "" || (item.Role != "user" && item.Role != "assistant") {
			continue
		}
		if item.Role == "assistant" && idx >= replayFrom {
			msgs = append(msgs, replayedSteps(idx, item.ToolSteps, replay.Allowed)...)
		}
		msgs = append(msgs, conversationMessage{Role: item.Role, Content: item.Content})
	}
	msgs = append(msgs, conversationMessage{Role: "user", Content: message})
	return msgs
}

func toLLMMessages(messages []conversationMessage) []llmwire.ChatMessage {
	out := make([]llmwire.ChatMessage, 0, len(messages))
	// Coalesce consecutive same-role text-only messages (e.g. after filtering out
	// persisted error replies) at wire-serialization time so strict chat templates
	// (llama-server --jinja, Mistral, Gemma, DeepSeek, Anthropic) always see
	// alternating roles while trimConversationToContext can still drop old turns.
	appendText := func(role, content string) {
		if len(out) > 0 && out[len(out)-1].Role == role && len(out[len(out)-1].ToolCalls) == 0 {
			out[len(out)-1].Content += "\n\n" + content
			return
		}
		out = append(out, llmwire.ChatMessage{Role: role, Content: content})
	}
	for _, msg := range messages {
		switch msg.Role {
		case "system":
			// The fixed part leads, so it is a stable prefix for caching.
			out = append(out, llmwire.ChatMessage{
				Role:            "system",
				Content:         joinSystemPrompt(msg.Content, msg.SystemSuffix),
				StablePrefixLen: len(msg.Content),
			})
		case "assistant":
			if len(msg.ToolCalls) > 0 {
				out = append(out, llmwire.ChatMessage{
					Role:             "assistant",
					Content:          msg.Content,
					ToolCalls:        toLLMToolCalls(msg.ToolCalls),
					ReasoningContent: msg.ReasoningContent,
					ReasoningDetails: msg.ReasoningDetails,
				})
			} else {
				appendText("assistant", msg.Content)
			}
		case "tool":
			out = append(out, llmwire.ChatMessage{
				Role:       "tool",
				Content:    msg.Content,
				ToolCallID: msg.ToolCallID,
				IsError:    msg.IsError,
			})
		default:
			appendText("user", msg.Content)
		}
	}
	uniqueModelCallIDs(out)
	return out
}

// The model pairs results by ID. The stream loop and replay both place
// results directly after their calls in delivery order. Rename collisions
// only in the wire copy, leaving execution, confirmations and audit intact.
func uniqueModelCallIDs(messages []llmwire.ChatMessage) {
	used := make(map[string]bool)
	for _, msg := range messages {
		for _, call := range msg.ToolCalls {
			used[call.ID] = false // Reserve original IDs, even in later steps.
		}
	}
	next := 0
	for i, msg := range messages {
		for j := range msg.ToolCalls {
			call := &msg.ToolCalls[j]
			if !used[call.ID] {
				used[call.ID] = true
				continue
			}
			k := i + 1 + j
			if k >= len(messages) || messages[k].Role != "tool" || messages[k].ToolCallID != call.ID {
				continue
			}
			for {
				next++
				id := fmt.Sprintf("call_%d", next)
				if _, reserved := used[id]; reserved {
					continue
				}
				used[id] = true
				call.ID, messages[k].ToolCallID = id, id
				break
			}
		}
	}
}

func toLLMToolCalls(calls []pendingToolCall) []llmwire.ChatToolCall {
	out := make([]llmwire.ChatToolCall, 0, len(calls))
	for _, call := range calls {
		out = append(out, llmwire.ChatToolCall{
			ID:           call.ID,
			Name:         call.Name,
			Args:         call.Args,
			ExtraContent: call.ExtraContent,
		})
	}
	return out
}

func conversationHasToolHistory(messages []conversationMessage) bool {
	for _, msg := range messages {
		if msg.Role == "tool" || len(msg.ToolCalls) > 0 {
			return true
		}
	}
	return false
}
