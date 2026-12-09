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
	// Locale is the user's interface language (users.locale); the model uses
	// it as the default answer language.
	Locale string `json:"-"`
}

type ChatHistoryMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
	// ToolSteps are the stored tool calls of an assistant message, one slice
	// per step in step order. The agent replays complete steps of the last
	// ModelProfile.ReplayTurns assistant turns.
	ToolSteps [][]HistoryToolCall `json:"tool_steps,omitempty"`
}

// HistoryToolCall is a stored tool call with the arguments and the condensed
// result the model saw.
type HistoryToolCall struct {
	Tool string          `json:"tool"`
	Args json.RawMessage `json:"args,omitempty"`
	// Result is empty when the call has no result (user question, abort).
	Result string `json:"result,omitempty"`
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
	// SummaryParams are the variable parts of a write confirmation's summary
	// (chat.tool_confirm_request); Summary is its English fallback.
	SummaryParams map[string]any `json:"summary_params,omitempty"`
	Preview       any            `json:"preview,omitempty"`
	Question      string         `json:"question,omitempty"`
	ExpiresAt     *time.Time     `json:"expires_at_iso,omitempty"`
	Reason        string         `json:"reason,omitempty"`
	// Mode, PreselectedFrom and Evicted describe the tool offer in
	// chat.tools_loaded.
	Mode            string            `json:"mode,omitempty"`
	PreselectedFrom map[string]string `json:"preselected_from,omitempty"`
	Evicted         []string          `json:"evicted,omitempty"`
	// FirstStep is the first-step policy in effect (index/domains), which
	// can fall back from route to tool when the window is tight.
	FirstStep string   `json:"first_step,omitempty"`
	Sources   []string `json:"sources,omitempty"`
	Hops      int      `json:"hops,omitempty"`
	// ToolStep, ModelArgs and ModelResult are for storing a tool call for
	// replay (chat.tool_call / chat.tool_result); they never reach the
	// browser. ToolStep counts the turn's steps with registry calls from 1.
	// Both model fields stay empty for tools that are never replayed.
	ToolStep    int             `json:"-"`
	ModelArgs   json.RawMessage `json:"-"`
	ModelResult string          `json:"-"`
	// StopReason tells in chat.done why the tool loop ended
	// (StopReasonCompleted or StopReasonHopLimit).
	StopReason    string      `json:"stop_reason,omitempty"`
	ContextWindow int         `json:"context_window,omitempty"`
	Usage         *TokenUsage `json:"usage,omitempty"`
	ContextUsage  *TokenUsage `json:"context_usage,omitempty"`
	Error         string      `json:"error,omitempty"`
	// Code and Params let the browser render the event in the interface
	// language (chatPage.codes.<code>); the text fields above stay the
	// English fallback. Params values are strings or numbers.
	Code   string         `json:"code,omitempty"`
	Params map[string]any `json:"params,omitempty"`
}

type TokenUsage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
	// CachedPromptTokens is the part of PromptTokens the provider read from
	// its prompt cache, when the provider reports it.
	CachedPromptTokens int `json:"cached_prompt_tokens,omitempty"`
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
	// QuestionCode and QuestionParams are the code of the question
	// (CodeCreateMissingObject); Question is its English fallback.
	QuestionCode   string
	QuestionParams map[string]any
}

type ChatStream interface {
	Next() bool
	Current() llmwire.ChatStreamEvent
	Err() error
}

type ChatStreamFunc func(ctx context.Context, cfg LLMConfig, params llmwire.ChatRequest) ChatStream
