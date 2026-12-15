package agent

import (
	"context"
	"fmt"

	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
)

// chatTurn owns the state shared by successive requests for one user message.
type chatTurn struct {
	req    ChatRequest
	sink   SSESink
	cfg    LLMConfig
	stream ChatStreamFunc

	reads        readAssessment
	usage        TokenUsage
	lastHopUsage TokenUsage
}

// streamResponse counts usage once per request, including the optional summary.
func (t *chatTurn) streamResponse(ctx context.Context, params llmwire.ChatRequest) (collectedStreamResult, error) {
	stream := t.stream(ctx, t.cfg, params)
	res, err := collectStream(t.req.MessageID, stream, t.sink, &t.usage, t.reads.status == "failed")
	if err == nil {
		if res.usage.TotalTokens > 0 {
			t.lastHopUsage = res.usage
		}
		err = res.checkFinish(len(params.Tools) > 0 && params.ToolChoice != "none")
	}
	if err != nil {
		sendChatError(t.sink, t.req.MessageID, err)
	}
	return res, err
}

// checkFinish filters tool calls by the request policy and finish reason.
// Some providers finish a valid call with "stop" or omit the reason.
func (r *collectedStreamResult) checkFinish(callable bool) error {
	if callable && len(r.toolCalls) > 0 {
		switch r.finishReason {
		case "", "stop", "tool_calls":
			return nil
		case "length":
			return fmt.Errorf("tool call aborted (%s): %w", r.finishReason, ErrTruncatedMaxTokens)
		case "content_filter":
			return fmt.Errorf("tool call aborted (%s): %w", r.finishReason, ErrContentFiltered)
		}
	}
	r.toolCalls = nil
	if !r.streamed && r.finishReason == "length" && r.hasReasoning {
		return ErrTruncatedReasoning
	}
	return nil
}
