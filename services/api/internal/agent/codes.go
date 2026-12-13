package agent

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
)

// Codes of chat events. The browser renders chatPage.codes.<code> with the
// event's params; the event's text field (step, delta, error, question) is the
// English fallback for codes without a translation.
const (
	// chat.thinking
	CodeAnalyze   = "analyze"
	CodeReasoning = "reasoning"
	CodeHop       = "hop" // params: n, max

	// chat.progress
	CodeModelWait = "model_wait"

	// chat.error
	CodeChatDisabled          = "chat_disabled"
	CodeContextWindowExceeded = "context_window_exceeded"
	CodeContextWindowTooSmall = "context_window_too_small" // params: required, configured
	CodeTruncatedMaxTokens    = "truncated_max_tokens"
	CodeTruncatedReasoning    = "truncated_reasoning"
	CodeContentFilter         = "content_filter"
	CodeTimeout               = "timeout"
	CodeCancelled             = "cancelled"
	CodeLLMRoleDisabled       = "llm_role_disabled"
	CodeLLMRoleIncomplete     = "llm_role_incomplete"
	CodeQuotaExhausted        = "quota_exhausted"
	CodeRateLimited           = "rate_limited" // params: retry_after_s (optional)
	CodeProviderOverloaded    = "provider_overloaded"
	CodeUpstreamAuth          = "upstream_auth"
	CodeUpstreamRejected      = "upstream_rejected"
	CodeUnavailable           = "unavailable"
	CodeUnknown               = "unknown"

	// chat.done
	CodeReadFailed   = "read_failed"
	CodeReadDeclined = "read_declined"

	// chat.user_question
	CodeCreateMissingObject = "create_missing_object" // params: object, name (optional)
)

// Param names of the codes above.
const (
	ParamHopN        = "n"
	ParamHopMax      = "max"
	ParamRequired    = "required"
	ParamConfigured  = "configured"
	ParamRetryAfterS = "retry_after_s"
	ParamObject      = "object"
	ParamName        = "name"
)

// Object kinds of CodeCreateMissingObject (param "object").
const MissingObjectTag = "tag"

// MissingObjectKinds lists every value of the "object" param.
var MissingObjectKinds = []string{MissingObjectTag}

// AgentCodeSpec describes the params a code may carry.
type AgentCodeSpec struct {
	Code string
	// Event is the SSE event type that carries the code.
	Event string
	// Params are always sent.
	Params []string
	// OptionalParams are sent only when known.
	OptionalParams []string
}

// AgentCodes lists every code the agent and the chat handler send, with its
// params. Tests check it against the frontend translations.
func AgentCodes() []AgentCodeSpec {
	return []AgentCodeSpec{
		{Code: CodeReadFailed, Event: EventDone}, {Code: CodeReadDeclined, Event: EventDone},
		{Code: CodeAnalyze, Event: EventThinking},
		{Code: CodeReasoning, Event: EventThinking},
		{Code: CodeHop, Event: EventThinking, Params: []string{ParamHopN, ParamHopMax}},
		{Code: CodeModelWait, Event: EventProgress},
		{Code: CodeChatDisabled, Event: EventError},
		{Code: CodeContextWindowExceeded, Event: EventError},
		{Code: CodeContextWindowTooSmall, Event: EventError, Params: []string{ParamRequired, ParamConfigured}},
		{Code: CodeTruncatedMaxTokens, Event: EventError},
		{Code: CodeTruncatedReasoning, Event: EventError},
		{Code: CodeContentFilter, Event: EventError},
		{Code: CodeTimeout, Event: EventError},
		{Code: CodeCancelled, Event: EventError},
		{Code: CodeLLMRoleDisabled, Event: EventError},
		{Code: CodeLLMRoleIncomplete, Event: EventError},
		{Code: CodeQuotaExhausted, Event: EventError},
		{Code: CodeRateLimited, Event: EventError, OptionalParams: []string{ParamRetryAfterS}},
		{Code: CodeProviderOverloaded, Event: EventError},
		{Code: CodeUpstreamAuth, Event: EventError},
		{Code: CodeUpstreamRejected, Event: EventError},
		{Code: CodeUnavailable, Event: EventError},
		{Code: CodeUnknown, Event: EventError},
		{Code: CodeCreateMissingObject, Event: EventUserQuestion, Params: []string{ParamObject}, OptionalParams: []string{ParamName}},
	}
}

// English fallback texts of the progress codes.
const (
	ThinkingAnalyze   = "Analyzing question..."
	ThinkingReasoning = "Thinking..."
	ThinkingHopFmt    = "Step %d/%d..."
	// ModelWaitText is the fallback of chat.progress model_wait.
	ModelWaitText = "The model is still working. You can switch sessions or start a new one."
)

// Errors of a turn that ended without an answer. They are wrapped so the
// returned error keeps its detail while ChatErrorFor finds the cause.
var (
	ErrContextWindowExceeded = errors.New("chat request exceeds configured context window")
	ErrTruncatedMaxTokens    = errors.New("response truncated by the token limit")
	ErrTruncatedReasoning    = errors.New("response truncated during reasoning phase (max_tokens reached)")
	ErrContentFiltered       = errors.New("response blocked by the content filter")
)

// ChatErrorInfo is the browser-facing form of a chat failure: a code with
// params and an English fallback text. It never carries provider text.
type ChatErrorInfo struct {
	Code   string
	Params map[string]any
	Text   string
}

// Event returns the chat.error event of the failure.
func (i ChatErrorInfo) Event(messageID string) SSEEvent {
	return SSEEvent{Type: EventError, ID: messageID, Code: i.Code, Params: i.Params, Error: i.Text}
}

// ChatErrorFor maps a chat failure to its code, params and English text.
func ChatErrorFor(err error) ChatErrorInfo {
	if err == nil {
		return ChatErrorInfo{Code: CodeUnknown, Text: "Chat unavailable: unknown error."}
	}
	if errors.Is(err, context.Canceled) {
		return ChatErrorInfo{Code: CodeCancelled, Text: "Chat cancelled."}
	}
	if isTimeout(err) {
		return ChatErrorInfo{Code: CodeTimeout, Text: "Chat unavailable: time limit exceeded. Please ask a smaller question."}
	}
	if errors.Is(err, ErrChatProfileDisabled) {
		return ChatErrorInfo{Code: CodeChatDisabled, Text: "Chat is currently disabled."}
	}
	if errors.Is(err, ErrLLMRoleDisabled) || errors.Is(err, ErrLLMRoleNotApproved) {
		return ChatErrorInfo{Code: CodeLLMRoleDisabled, Text: "Chat unavailable: the chat model is disabled."}
	}
	if errors.Is(err, ErrLLMRoleIncomplete) || errors.Is(err, ErrLLMRoleInvalid) {
		return ChatErrorInfo{Code: CodeLLMRoleIncomplete, Text: "Chat unavailable: the model configuration for chat is incomplete."}
	}
	if tooSmall, ok := errors.AsType[*ContextWindowTooSmallError](err); ok {
		return ChatErrorInfo{
			Code:   CodeContextWindowTooSmall,
			Params: map[string]any{ParamRequired: tooSmall.Required, ParamConfigured: tooSmall.Configured},
			Text:   fmt.Sprintf("Chat unavailable: the context window is too small (at least %d tokens required, %d configured).", tooSmall.Required, tooSmall.Configured),
		}
	}
	if errors.Is(err, ErrContextWindowExceeded) {
		return ChatErrorInfo{Code: CodeContextWindowExceeded, Text: "Chat unavailable: the request does not fit into the configured context window."}
	}
	if errors.Is(err, ErrTruncatedMaxTokens) {
		return ChatErrorInfo{Code: CodeTruncatedMaxTokens, Text: "The answer was cut off because the length limit was reached. Please ask a smaller question."}
	}
	if errors.Is(err, ErrTruncatedReasoning) {
		return ChatErrorInfo{Code: CodeTruncatedReasoning, Text: "The model used up its thinking budget before it could answer. Please ask a smaller question."}
	}
	if errors.Is(err, ErrContentFiltered) {
		return ChatErrorInfo{Code: CodeContentFilter, Text: "The answer was blocked by the model provider's content filter."}
	}
	switch code, wait := llmwire.Limit(err); code {
	case CodeRateLimited:
		return upstreamStatusError(http.StatusTooManyRequests, wait)
	case CodeQuotaExhausted:
		return ChatErrorInfo{Code: code, Text: "The model provider quota is exhausted. Check the available quota before trying again."}
	}
	if httpErr, ok := errors.AsType[*llmwire.UpstreamHTTPError](err); ok {
		return upstreamStatusError(httpErr.Status, httpErr.RetryAfter)
	}
	if streamErr, ok := errors.AsType[*llmwire.UpstreamStreamError](err); ok {
		return upstreamStatusError(streamErr.Status, 0)
	}
	return unavailableError()
}

func unavailableError() ChatErrorInfo {
	return ChatErrorInfo{Code: CodeUnavailable, Text: "Chat unavailable: the model or a tool is currently not reachable."}
}

// upstreamStatusError maps an HTTP status of the model provider; status 0
// (unknown) is unavailable.
func upstreamStatusError(status int, retryAfter time.Duration) ChatErrorInfo {
	switch {
	case status == http.StatusTooManyRequests:
		info := ChatErrorInfo{Code: CodeRateLimited, Text: "The model provider has received too many requests. Please try again shortly."}
		if retryAfter > 0 {
			seconds := int(math.Ceil(retryAfter.Seconds()))
			info.Params = map[string]any{ParamRetryAfterS: seconds}
			info.Text = "The model provider has received too many requests. Please try again in " + strconv.Itoa(seconds) + " s."
		}
		return info
	case status == http.StatusServiceUnavailable || status == statusProviderOverloaded:
		return ChatErrorInfo{Code: CodeProviderOverloaded, Text: "The model provider is currently overloaded. Please try again later."}
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return ChatErrorInfo{Code: CodeUpstreamAuth, Text: "Chat unavailable: signing in to the model provider failed. Please check the API key."}
	case status >= 400 && status < 500:
		return ChatErrorInfo{Code: CodeUpstreamRejected, Text: "The model provider rejected the request."}
	default:
		return unavailableError()
	}
}

// statusProviderOverloaded is the non-standard HTTP status some providers
// send when they are overloaded.
const statusProviderOverloaded = 529

func isTimeout(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	if netErr, ok := errors.AsType[net.Error](err); ok && netErr.Timeout() {
		return true
	}
	return false
}

// sendChatError sends the chat.error event of err.
func sendChatError(sink SSESink, messageID string, err error) {
	_ = sink.Send(ChatErrorFor(err).Event(messageID))
}
