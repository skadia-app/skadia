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
	// EarlierToolCalls loads every stored tool call of the session, also of
	// messages that History leaves out. Nil means History has them all.
	EarlierToolCalls func(context.Context) ([]HistoryToolCall, error) `json:"-"`
	// PreviousTurnTools lists the tools called in the session's previous
	// assistant turn; index and domains mode preload them.
	PreviousTurnTools []string `json:"-"`
	// Locale is the user's interface language (users.locale); the model uses
	// it as the default answer language.
	Locale string `json:"-"`
	// AccountZone is server supplied. Nil means the profile could not be read.
	AccountZone *string `json:"-"`
}

type ChatHistoryMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
	// ToolSteps are the stored tool calls of an assistant message, one slice
	// per step in step order. The agent replays complete steps of the last
	// ModelProfile.ReplayTurns assistant turns.
	ToolSteps [][]HistoryToolCall `json:"tool_steps,omitempty"`
	// ToolCalls are all persisted tool calls of an assistant message,
	// including calls without a step, with their public arguments; ToolSteps
	// is a subset of them (the calls with a step). They are not sent to the
	// model; the write-trust check reads them to find earlier third-party
	// text. It scans ToolSteps too, so that third-party text still counts
	// when a history source fills only ToolSteps, or fills them with other
	// arguments than ToolCalls (model arguments versus public ones).
	ToolCalls []HistoryToolCall `json:"-"`
}

// HistoryToolCall is a stored tool call with the arguments and the condensed
// result the model saw.
type HistoryToolCall struct {
	// Structured is set only for server-issued model projections.
	Structured bool            `json:"-"`
	Tool       string          `json:"tool"`
	Args       json.RawMessage `json:"args,omitempty"`
	// Result is empty when the call has no result (user question, abort).
	Result string `json:"result,omitempty"`
	// NotExecuted is set when the stored call never reached the tool
	// runtime; its result holds no tool output.
	NotExecuted bool `json:"not_executed,omitempty"`
	// NoForeignText is set when the whole result had no third-party text.
	// Calls stored before this was recorded have none.
	NoForeignText bool `json:"no_foreign_text,omitempty"`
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
	// EventToolAutoConfirmed reports a write that ran without a click under
	// a write-trust level; it carries the summary and preview of the
	// confirmation it replaced.
	EventToolAutoConfirmed = "chat.tool_auto_confirmed"
	EventUserQuestion      = "chat.user_question"
	EventDone              = "chat.done"
	EventError             = "chat.error"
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
	ResultStatus
	CallIndex      int             `json:"call_index,omitempty"`
	ReadStatus     string          `json:"read_status,omitempty"`
	AuxiliaryRead  bool            `json:"auxiliary_read,omitempty"`
	CodeText       string          `json:"code_text,omitempty"`
	Type           string          `json:"type"`
	ID             string          `json:"id"`
	Step           string          `json:"step,omitempty"`
	Delta          string          `json:"delta,omitempty"`
	ConfirmationID string          `json:"confirmation_id,omitempty"`
	ToolCallID     string          `json:"tool_call_id,omitempty"`
	Tool           string          `json:"tool,omitempty"`
	Tools          []string        `json:"tools,omitempty"`
	Args           json.RawMessage `json:"args,omitempty"`
	Summary        string          `json:"summary,omitempty"`
	// SummaryParams are the variable parts of a write confirmation's summary
	// (chat.tool_confirm_request); Summary is its English fallback.
	SummaryParams map[string]any `json:"summary_params,omitempty"`
	Preview       any            `json:"preview,omitempty"`
	Question      string         `json:"question,omitempty"`
	ExpiresAt     *time.Time     `json:"expires_at_iso,omitempty"`
	Reason        string         `json:"reason,omitempty"`
	// ConfirmationSource is the source of chat.tool_auto_confirmed
	// (auto_single, auto_all or auto_session).
	ConfirmationSource string `json:"confirmation_source,omitempty"`
	// AutoConfirmReason says in chat.tool_confirm_request why the write was
	// not confirmed automatically (AutoConfirm* reasons).
	AutoConfirmReason string `json:"auto_confirm_reason,omitempty"`
	// SessionAutoConfirmOffer is true in chat.tool_confirm_request when a
	// session grant (auto_single for this chat and model) would let writes
	// like this one run without a click.
	SessionAutoConfirmOffer bool `json:"session_auto_confirm_offer,omitempty"`
	// ModelIdentityHash is, in chat.tool_confirm_request, the identity hash
	// of the tool model that asked. A session grant sends it back as
	// expected_identity_hash, so a model switch in between is rejected.
	// Empty when the identity is unknown; the client then offers no grant.
	ModelIdentityHash string `json:"model_identity_hash,omitempty"`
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
	// NotExecuted marks a chat.tool_result of a registry call that never
	// reached the tool runtime (tool not offered in this turn, unknown name,
	// per-step limit). It is stored with the call, so the write-trust check
	// of later turns does not count the call as a tool result.
	NotExecuted bool `json:"-"`
	// NoForeignText is that of the result and is stored with the call as well.
	NoForeignText bool `json:"-"`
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
	// ToolCatalog describes the tools the caller can use now.
	ToolCatalog(ctx context.Context, req ToolCatalogRequest) ToolCatalog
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
	// ChoiceStep is true for calls made in the tool-choice step (first-step
	// policy route); writes there always ask.
	ChoiceStep bool
	// WriteTrust is the write-trust state of the turn; nil always asks.
	WriteTrust *WriteTrustTurn
}

type ToolRuntimeResult struct {
	ResultStatus
	// Reason is why the call did not succeed. It is empty for a success and
	// for an outcome nobody knows.
	Reason ToolReason
	Result any
	// Summary is the text of the result, always without internals.
	Summary string
	// NoForeignText says that nothing in the result was written by third
	// parties. A result that says nothing can contain such text.
	NoForeignText bool
	AskUser       bool
	Question      string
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
