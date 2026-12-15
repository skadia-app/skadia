package agent

import (
	"encoding/json"
	"io"
	"strings"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
)

type errorChatStream struct {
	err error
}

func (s *errorChatStream) Next() bool                       { return false }
func (s *errorChatStream) Current() llmwire.ChatStreamEvent { return llmwire.ChatStreamEvent{} }
func (s *errorChatStream) Err() error                       { return s.err }

var rawToolMarkupMarkers = []string{"<tool_call>", "<function="}

type collectedStreamResult struct {
	toolCalls        []pendingToolCall
	content          string
	reasoningContent string
	hasReasoning     bool
	reasoningDetails json.RawMessage
	finishReason     string
	streamed         bool
	usage            TokenUsage
}

func collectLLMStream(messageID string, stream ChatStream, sink SSESink, usage *TokenUsage) (collectedStreamResult, error) {
	return collectStream(messageID, stream, sink, usage, false)
}

func collectStream(messageID string, stream ChatStream, sink SSESink, usage *TokenUsage, suppressText bool) (collectedStreamResult, error) {
	if closer, ok := stream.(io.Closer); ok {
		defer closer.Close()
	}
	acc := llmwire.NewToolCallAccumulator(0)
	var res collectedStreamResult
	var visibleContent, reasoningContent strings.Builder
	text := visibleText{suppressed: suppressText}
	emit := func(chunk string) error {
		if chunk == "" {
			return nil
		}
		visibleContent.WriteString(chunk)
		res.streamed = true
		return sink.Send(SSEEvent{Type: EventChunk, ID: messageID, Delta: chunk})
	}
	result := func() collectedStreamResult {
		res.content = visibleContent.String()
		res.reasoningContent = reasoningContent.String()
		return res
	}

	for stream.Next() {
		event := stream.Current()
		if event.Error != nil {
			return result(), llmwire.NewUpstreamStreamError("chat", event.Error)
		}
		if event.Usage != nil {
			res.usage.observe(*event.Usage)
		}
		if event.FinishReason != "" {
			res.finishReason = event.FinishReason
		}
		if event.ReasoningDelta != "" {
			// Only echo back reasoning_content when the provider emitted that
			// specific field (e.g. DeepSeek); avoid fabricating reasoning_content
			// from providers that stream under "reasoning" (Groq/OpenRouter/Ollama).
			if event.ReasoningField == "" || event.ReasoningField == "reasoning_content" {
				reasoningContent.WriteString(event.ReasoningDelta)
			}
			if !res.hasReasoning {
				res.hasReasoning = true
				if err := sink.Send(SSEEvent{Type: EventThinking, ID: messageID, Code: CodeReasoning, Step: ThinkingReasoning}); err != nil {
					return result(), err
				}
			}
		}
		if len(event.ReasoningDetails) > 0 && string(event.ReasoningDetails) != "null" {
			res.reasoningDetails = mergeReasoningDetails(res.reasoningDetails, event.ReasoningDetails)
		}
		for _, tc := range event.ToolCalls {
			if err := acc.Add(tc); err != nil {
				return result(), err
			}
		}
		if event.Delta != "" {
			if err := emit(text.push(event.Delta)); err != nil {
				return result(), err
			}
		}
	}
	if err := stream.Err(); err != nil {
		return result(), err
	}
	if err := emit(text.pending); err != nil {
		return result(), err
	}
	res.toolCalls = pendingCalls(acc.Finalize())
	if usage != nil && res.usage.TotalTokens > 0 {
		usage.PromptTokens += res.usage.PromptTokens
		usage.CompletionTokens += res.usage.CompletionTokens
		usage.TotalTokens += res.usage.TotalTokens
		usage.CachedPromptTokens += res.usage.CachedPromptTokens
	}
	return result(), nil
}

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
