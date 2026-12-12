package eval

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

type WireClient struct {
	HTTPClient *http.Client
}

const (
	maxEvalToolCalls = 32
	evalMaxTokens    = 4096
)

func (c WireClient) RunCase(ctx context.Context, candidate Candidate, tc Case) (Transcript, error) {
	backendType := strings.TrimSpace(candidate.BackendType)
	if backendType == "" {
		backendType = model.LLMBackendOpenAI
	}
	policy := candidate.policy
	policy.Evaluation = true
	policy.ReasoningEffort = candidate.ReasoningEffort
	client, err := llmwire.NewProviderClient(backendType, candidate.APIBase, candidate.APIKey, c.HTTPClient, policy)
	if err != nil {
		return Transcript{}, err
	}
	message := llmwire.ChatMessage{
		Role:    "user",
		Content: tc.Prompt,
	}
	tools := evalToolDefinitions(tc)
	budget, err := probeBudget(candidate.ContextWindow, message, tools, tc.ImageDataURL != "")
	if err != nil {
		return Transcript{}, err
	}
	if tc.ImageDataURL != "" {
		message.Content = ""
		message.ContentParts = []llmwire.ChatContentPart{
			{Type: "text", Text: tc.Prompt},
			{Type: "image_url", ImageURL: &llmwire.ChatImageURL{URL: tc.ImageDataURL}},
		}
	}
	stream := client.Stream(ctx, llmwire.ChatRequest{
		Model:     candidate.ModelName,
		Messages:  []llmwire.ChatMessage{message},
		Tools:     tools,
		MaxTokens: &budget,
	})
	if closer, ok := stream.(io.Closer); ok {
		defer closer.Close()
	}
	var content strings.Builder
	var out Transcript
	acc := llmwire.NewToolCallAccumulator(maxEvalToolCalls)
	for stream.Next() {
		event := stream.Current()
		if event.Error != nil {
			return out, llmwire.NewUpstreamStreamError("eval", event.Error)
		}
		content.WriteString(event.Delta)
		if event.FinishReason != "" {
			out.FinishReason = event.FinishReason
		}
		for _, call := range event.ToolCalls {
			if call.Index < 0 || call.Index > maxEvalToolCalls {
				return out, fmt.Errorf("provider tool call index %d is outside eval bounds", call.Index)
			}
			if err := acc.Add(call); err != nil {
				return out, err
			}
		}
	}
	out.Content = content.String()
	if err := stream.Err(); err != nil {
		return out, err
	}
	for _, call := range acc.Finalize() {
		out.ToolCalls = append(out.ToolCalls, ToolCall{
			Name:      call.Name,
			Arguments: call.Args,
		})
	}
	// Normalize OpenAI-compatible servers that stream valid tool calls but end
	// with finish_reason="stop" or empty. Never promote truncated/filtered
	// responses ("length" / "content_filter") to "tool_calls".
	if len(out.ToolCalls) > 0 && (out.FinishReason == "" || out.FinishReason == "stop") {
		out.FinishReason = "tool_calls"
	}
	return out, nil
}

func evalToolDefinitions(tc Case) []llmwire.ToolDefinition {
	if tc.Expectations.RequireToolCall == "" {
		return nil
	}
	return []llmwire.ToolDefinition{{
		Name:        tc.Expectations.RequireToolCall,
		Description: "Evaluation probe tool",
		InputSchema: evalToolSchema(tc),
	}}
}

func evalToolSchema(tc Case) []byte {
	if len(tc.Expectations.ToolArgsSchema) == 0 {
		return []byte(`{"type":"object","additionalProperties":true}`)
	}
	return tc.Expectations.ToolArgsSchema
}

// Estimate input before encoding the image. Base64 length is not a token count.
func probeBudget(window int, message llmwire.ChatMessage, tools []llmwire.ToolDefinition, image bool) (int, error) {
	if window <= 0 {
		window = 8000
	}
	raw, err := json.Marshal(struct {
		Messages []llmwire.ChatMessage    `json:"messages"`
		Tools    []llmwire.ToolDefinition `json:"tools,omitempty"`
	}{[]llmwire.ChatMessage{message}, tools})
	if err != nil {
		return 0, err
	}
	remaining := window - (len(raw)+2)/3 - 256
	if image {
		remaining -= 512
	}
	if remaining < 128 {
		return 0, &llmwire.InterruptedError{Code: "context_budget"}
	}
	return min(remaining, evalMaxTokens), nil
}
