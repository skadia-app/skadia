package agent

import (
	"context"
	"encoding/json"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
)

type ChatRequest struct {
	UserID    string               `json:"user_id"`
	SessionID string               `json:"session_id"`
	MessageID string               `json:"message_id"`
	Message   string               `json:"message"`
	History   []ChatHistoryMessage `json:"history,omitempty"`
	IsAdmin   bool                 `json:"-"`
	// PreviousTurnTools lists the tools called in the session's previous
	// assistant turn; index and domains mode preload them.
	PreviousTurnTools []string `json:"-"`
}

type ChatHistoryMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

const (
	EventThinking           = "chat.thinking"
	EventProgress           = "chat.progress"
	EventChunk              = "chat.chunk"
	EventToolsLoaded        = "chat.tools_loaded"
	EventToolCall           = "chat.tool_call"
	EventToolResult         = "chat.tool_result"
	EventToolConfirmRequest = "chat.tool_confirm_request"
	EventToolConfirmed      = "chat.tool_confirmed"
	EventToolDeclined       = "chat.tool_declined"
	EventUserQuestion       = "chat.user_question"
	EventDone               = "chat.done"
	EventError              = "chat.error"
)

// Stop reasons of chat.done. A turn that ends with chat.error, a user
// question, or a cancellation carries no stop reason.
const (
	// StopReasonCompleted: the model answered in a round in which tools were
	// still allowed (it requested no further tool calls, or it chose
	// answer_without_tools).
	StopReasonCompleted = "completed"
	// StopReasonHopLimit: the round limit (ModelProfile.MaxHops) ended the
	// tool loop. Either the answer came from the last round, which offers no
	// tools and is only reached when every earlier counted round ended with
	// tool calls, or the model still returned tool calls in that last round.
	// It says that the answer was written without further tool access, not
	// that the model would necessarily have called more tools.
	StopReasonHopLimit = "hop_limit"
)

type SSEEvent struct {
	Type       string          `json:"type"`
	ID         string          `json:"id"`
	Step       string          `json:"step,omitempty"`
	Delta      string          `json:"delta,omitempty"`
	ToolCallID string          `json:"tool_call_id,omitempty"`
	Tool       string          `json:"tool,omitempty"`
	Tools      []string        `json:"tools,omitempty"`
	Args       json.RawMessage `json:"args,omitempty"`
	Summary    string          `json:"summary,omitempty"`
	Preview    any             `json:"preview,omitempty"`
	Question   string          `json:"question,omitempty"`
	ExpiresAt  *time.Time      `json:"expires_at_iso,omitempty"`
	Reason     string          `json:"reason,omitempty"`
	// Mode, PreselectedFrom and Evicted describe the tool offer in
	// chat.tools_loaded.
	Mode            string            `json:"mode,omitempty"`
	PreselectedFrom map[string]string `json:"preselected_from,omitempty"`
	Evicted         []string          `json:"evicted,omitempty"`
	Sources         []string          `json:"sources,omitempty"`
	Hops            int               `json:"hops,omitempty"`
	// StopReason tells in chat.done why the tool loop ended
	// (StopReasonCompleted or StopReasonHopLimit).
	StopReason    string      `json:"stop_reason,omitempty"`
	ContextWindow int         `json:"context_window,omitempty"`
	Usage         *TokenUsage `json:"usage,omitempty"`
	ContextUsage  *TokenUsage `json:"context_usage,omitempty"`
	Error         string      `json:"error,omitempty"`
}

type TokenUsage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

type ToolRuntime interface {
	AddEnabledWriteTools(filter []string, prefs *ChatPreferences) []string
	Definitions(filter []string, prefs *ChatPreferences) []llmwire.ToolDefinition
	Execute(ctx context.Context, req ToolRuntimeRequest, sink SSESink) (ToolRuntimeResult, error)
}

type ToolRuntimeRequest struct {
	UserID       string
	SessionID    string
	MessageID    string
	ToolCallID   string
	ToolName     string
	Args         json.RawMessage
	AllowedTools []string
	EnforceTools bool
	IsAdmin      bool
}

type ToolRuntimeResult struct {
	Result   any
	Summary  string
	AskUser  bool
	Question string
}

type ChatStream interface {
	Next() bool
	Current() llmwire.ChatStreamEvent
	Err() error
}

type ChatStreamFunc func(ctx context.Context, cfg LLMConfig, params llmwire.ChatRequest) ChatStream
