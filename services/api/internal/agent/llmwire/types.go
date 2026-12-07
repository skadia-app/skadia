package llmwire

import (
	"context"
	"encoding/json"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// ProviderClient is the common wire-protocol interface implemented by all
// direct LLM adapters (OpenAI-compatible and native Anthropic Messages API).
type ProviderClient interface {
	Stream(ctx context.Context, req ChatRequest) ChatStream
	Complete(ctx context.Context, req ChatRequest) (ChatResponse, error)
	ListModels(ctx context.Context) ([]model.LLMModelInfo, error)
	CheckConnection(ctx context.Context) (ConnectionCheckResult, error)
}

type ChatResponse struct {
	Content      string     `json:"content"`
	FinishReason string     `json:"finish_reason,omitempty"`
	Usage        *ChatUsage `json:"usage,omitempty"`
}

type ConnectionCheckResult struct {
	Success     bool
	StatusCode  int
	MessageCode string
	Message     string
}

type ChatRequest struct {
	Model                    string           `json:"model"`
	Messages                 []ChatMessage    `json:"messages"`
	Tools                    []ToolDefinition `json:"tools,omitempty"`
	ToolChoice               string           `json:"tool_choice,omitempty"`
	Temperature              *float64         `json:"temperature,omitempty"`
	TopP                     *float64         `json:"top_p,omitempty"`
	PresencePenalty          *float64         `json:"presence_penalty,omitempty"`
	MaxTokens                *int             `json:"max_tokens,omitempty"`
	IncludeUsage             bool             `json:"include_usage,omitempty"`
	DisableParallelToolCalls bool             `json:"disable_parallel_tool_calls,omitempty"`
}

type ChatMessage struct {
	Role             string            `json:"role"`
	Content          string            `json:"content,omitempty"`
	ContentParts     []ChatContentPart `json:"content_parts,omitempty"`
	ToolCallID       string            `json:"tool_call_id,omitempty"`
	ToolCalls        []ChatToolCall    `json:"tool_calls,omitempty"`
	IsError          bool              `json:"is_error,omitempty"`
	ReasoningContent string            `json:"reasoning_content,omitempty"`
	ReasoningDetails json.RawMessage   `json:"reasoning_details,omitempty"`
}

type ChatContentPart struct {
	Type     string        `json:"type"`
	Text     string        `json:"text,omitempty"`
	ImageURL *ChatImageURL `json:"image_url,omitempty"`
}

type ChatImageURL struct {
	URL    string `json:"url"`
	Detail string `json:"detail,omitempty"`
}

type ChatToolCall struct {
	ID           string          `json:"id"`
	Name         string          `json:"name"`
	Args         string          `json:"arguments"`
	ExtraContent json.RawMessage `json:"extra_content,omitempty"`
}

type ToolDefinition struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"input_schema"`
}

type ToolCallDelta struct {
	Index        int64           `json:"index"`
	ID           string          `json:"id,omitempty"`
	Name         string          `json:"name,omitempty"`
	Args         string          `json:"arguments,omitempty"`
	ExtraContent json.RawMessage `json:"extra_content,omitempty"`
}

type ChatStreamEvent struct {
	Delta            string          `json:"delta,omitempty"`
	ReasoningDelta   string          `json:"reasoning_delta,omitempty"`
	ReasoningField   string          `json:"reasoning_field,omitempty"`
	ReasoningDetails json.RawMessage `json:"reasoning_details,omitempty"`
	ToolCalls        []ToolCallDelta `json:"tool_calls,omitempty"`
	FinishReason     string          `json:"finish_reason,omitempty"`
	Usage            *ChatUsage      `json:"usage,omitempty"`
	Error            *ChatError      `json:"error,omitempty"`
	Done             bool            `json:"done,omitempty"`
}

type ChatUsage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

type ChatError struct {
	Message string `json:"message"`
	Type    string `json:"type,omitempty"`
	Code    string `json:"code,omitempty"`
}

type ChatStream interface {
	Next() bool
	Current() ChatStreamEvent
	Err() error
}
