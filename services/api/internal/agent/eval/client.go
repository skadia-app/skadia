package eval

import (
	"context"
	"fmt"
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
	evalMaxTokens    = 1024
)

func (c WireClient) RunCase(ctx context.Context, candidate Candidate, tc Case) (Transcript, error) {
	backendType := strings.TrimSpace(candidate.BackendType)
	if backendType == "" {
		backendType = model.LLMBackendOpenAI
	}
	client, err := llmwire.NewProviderClient(backendType, candidate.APIBase, candidate.APIKey, c.HTTPClient, llmwire.Policy{ReasoningEffort: candidate.ReasoningEffort})
	if err != nil {
		return Transcript{}, err
	}
	message := llmwire.ChatMessage{
		Role:    "user",
		Content: tc.Prompt,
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
		Tools:     evalToolDefinitions(tc),
		MaxTokens: intPtr(evalMaxTokens),
	})
	var out Transcript
	acc := llmwire.NewToolCallAccumulator(maxEvalToolCalls)
	for stream.Next() {
		event := stream.Current()
		if event.Error != nil {
			return out, fmt.Errorf("provider stream error: %s", event.Error.Message)
		}
		out.Content += event.Delta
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
	return out, stream.Err()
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

func intPtr(v int) *int { return &v }
