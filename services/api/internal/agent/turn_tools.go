package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/rules"
)

// notExecutedToolResult is the tool result of a registry call over the
// per-step limit. The model may call the tool again in the next step.
const notExecutedToolResult = `{"status":"not_executed","reason":"per_step_limit"}`

// Keep call IDs paired with results even when a draft is rejected or skipped.
func callsForNextRequest(calls []pendingToolCall) []pendingToolCall {
	historyCalls := slices.Clone(calls)
	for i, c := range historyCalls {
		if c.Name == "dry_run_rule" {
			historyCalls[i].Args = string(PublicRulePreviewArgs(json.RawMessage(c.Args)))
		}
	}
	return historyCalls
}

// runTools pairs calls with results in delivery order. A user question ends
// the turn immediately, even when the response contains more calls.
func (t *chatTurn) runTools(ctx context.Context, res collectedStreamResult, routing bool) (askedUser bool, err error) {
	t.messages = append(t.messages, conversationMessage{
		Role:             "assistant",
		Content:          res.content,
		ToolCalls:        callsForNextRequest(res.toolCalls),
		ReasoningContent: res.reasoningContent,
		ReasoningDetails: res.reasoningDetails,
	})
	overLimit := registryCallsOverLimit(res.toolCalls, t.profile.MaxToolsPerTurn)
	exposure := t.exposure
	exposure.choosing = routing
	executedRegistryTool := false
	// Defer entity loads so they cannot evict tools needed later in this step.
	type entityLoad struct{ args, result string }
	var entityLoads []entityLoad
	for idx, call := range res.toolCalls {
		if content, isMeta, isErr := exposure.handleMetaCall(call); isMeta {
			t.messages = append(t.messages, conversationMessage{
				Role: "tool", Content: content, ToolCallID: call.ID, IsError: isErr, IsMeta: true,
			})
			continue
		}
		msg, raw, err := t.agent.executeToolCall(ctx, t.req, call, t.hops+1, t.sink, exposure, t.trust, &t.tools, overLimit[idx])
		if err != nil {
			return false, err
		}
		if msg.Role == "" {
			exposure.choosing = false
			return true, nil
		}
		if !overLimit[idx] {
			executedRegistryTool = true
			exposure.markCalled(call.Name)
			if call.Name == "resolve_entity" && !msg.IsError {
				entityLoads = append(entityLoads, entityLoad{call.Args, raw})
			}
		}
		t.messages = append(t.messages, msg)
	}
	exposure.choosing = false
	for _, load := range entityLoads {
		exposure.loadForEntity(load.args, load.result)
	}
	// A choice step that already ran a tool was the required first call.
	if routing && executedRegistryTool {
		t.forcePending = false
	}
	if !executedRegistryTool && t.metaSteps < maxMetaStepsPerTurn {
		t.metaSteps++
		return false, nil
	}
	t.hops++
	compressOldToolResults(t.messages)
	return false, t.sink.Send(SSEEvent{
		Type:   EventThinking,
		ID:     t.req.MessageID,
		Code:   CodeHop,
		Params: map[string]any{ParamHopN: t.hops, ParamHopMax: t.maxHops},
		Step:   fmt.Sprintf(ThinkingHopFmt, t.hops, t.maxHops),
	})
}

// registryCallsOverLimit marks, in delivered order, the registry tool calls
// of a step after the first maxCalls. Meta tool calls are never marked and do
// not count towards the limit.
func registryCallsOverLimit(calls []pendingToolCall, maxCalls int) []bool {
	if maxCalls <= 0 {
		maxCalls = 1
	}
	over := make([]bool, len(calls))
	registry := 0
	skipped := 0
	for idx, call := range calls {
		if isMetaTool(call.Name) {
			continue
		}
		if registry >= maxCalls {
			over[idx] = true
			skipped++
			continue
		}
		registry++
	}
	if skipped > 0 {
		slog.Info("chat tool calls over the per-step limit", "count", len(calls), "max", maxCalls, "not_executed", skipped)
	}
	return over
}

// publicToolCallArgs returns the arguments of a call that may be shown to the
// user, or nil.
func (a *Agent) publicToolCallArgs(name string, args json.RawMessage) json.RawMessage {
	if gate, ok := a.tools.(interface {
		PublicToolCallArgs(toolName string, args json.RawMessage) (json.RawMessage, bool)
	}); ok {
		if sanitized, include := gate.PublicToolCallArgs(name, args); include {
			return sanitized
		}
	}
	return nil
}

// resultHasForeignText reports whether a registry tool result can carry
// third-party text. Without a classifying runtime every result counts.
func (a *Agent) resultHasForeignText(toolName string, args json.RawMessage) bool {
	if isMetaTool(toolName) {
		return false
	}
	classifier, ok := a.tools.(ForeignTextClassifier)
	if !ok {
		return true
	}
	return classifier.ResultHasForeignText(toolName, args)
}

// historyHasForeignText reports whether a stored tool call of the history
// can have put third-party text in front of the model. Calls stored as not
// executed are skipped; every other stored call counts, an error result
// included, like a live call (see executeToolCall).
// ToolCalls already holds every stored call; ToolSteps is scanned as well
// as a fail-closed safety net (see ChatHistoryMessage).
func (a *Agent) historyHasForeignText(history []ChatHistoryMessage) bool {
	for _, item := range history {
		for _, call := range item.ToolCalls {
			if !call.NotExecuted && a.resultHasForeignText(call.Tool, call.Args) {
				return true
			}
		}
		for _, step := range item.ToolSteps {
			for _, call := range step {
				if !call.NotExecuted && a.resultHasForeignText(call.Tool, call.Args) {
					return true
				}
			}
		}
	}
	return false
}

// ToolInputError is a model-visible correction. Construct it only from fixed
// field names and reasons, never from an underlying error or raw arguments.
type ToolInputError string

func (e ToolInputError) Error() string { return string(e) }

// These errors decide what the model reads about a failed call. The wording of
// any other error says nothing about its cause and is never looked at.
var (
	ErrUnknownTool    = errors.New("unknown tool")
	ErrToolNotOffered = errors.New("tool is not available for this turn")
	// ErrToolForbidden is the one answer for entries that belong to somebody
	// else and entries that do not exist.
	ErrToolForbidden = errors.New("FORBIDDEN")
	ErrToolArguments = errors.New("INVALID_ARGUMENT")
)

type argumentError struct{ cause error }

func (e argumentError) Error() string   { return e.cause.Error() }
func (e argumentError) Unwrap() error   { return e.cause }
func (argumentError) Is(err error) bool { return err == ErrToolArguments }

// ArgumentError marks an error as caused by the arguments of the call. The
// model learns only that, not the text of the error.
func ArgumentError(err error) error {
	if err == nil {
		return nil
	}
	return argumentError{err}
}

// isArgumentError also knows the errors with which the database and the rules
// refuse a value of the call.
func isArgumentError(err error) bool {
	return errors.Is(err, ErrToolArguments) ||
		errors.Is(err, rules.ErrInvalidConditionValue) || errors.Is(err, rules.ErrInvalidActionParams) ||
		rules.IsSportTaxonomyValidationError(err) ||
		errors.Is(err, database.ErrRuleReference) || errors.Is(err, database.ErrInvalidRuleReference) ||
		errors.Is(err, database.ErrWorkshopInvalid) || errors.Is(err, database.ErrInvalidPurchaseDate) || database.IsUnreadableValue(err)
}

// ErrRoutePreviewGone is the one answer for every route preview that cannot
// be used. The preview may be gone because it was saved, so it does not ask
// for a new route right away.
const ErrRoutePreviewGone = ToolInputError("the route preview is no longer available; look whether the route is already saved before planning it again")

func (r *ToolRuntimeResult) setFailure(err error) {
	r.Summary = safeToolErrorSummary(err)
	if r.Outcome != OutcomeBlocked {
		r.Outcome = OutcomeFailed
		r.ReasonCode = "execution_failed"
	}
	_, denied := errors.AsType[*AccessDeniedError](err)
	_, noReader := errors.AsType[ReaderUnavailableError](err)
	_, noQueries := errors.AsType[FreeQueriesUnavailableError](err)
	input, invalid := errors.AsType[ToolInputError](err)
	switch {
	case denied, noReader, noQueries:
		r.Outcome, r.ReasonCode = OutcomeBlocked, "unavailable"
	case errors.Is(err, ErrReadAuditConflict), errors.Is(err, ErrConfirmationConflict):
		r.Outcome, r.ReasonCode = OutcomeBlocked, "call_conflict"
	case errors.Is(err, context.DeadlineExceeded):
		r.ReasonCode = "timeout"
	case errors.Is(err, context.Canceled):
		r.ReasonCode = "cancelled"
	case invalid && r.Outcome == OutcomeFailed:
		r.ReasonCode, r.Summary = "invalid_input", input.Error()
		if input == ErrRoutePreviewGone {
			r.ReasonCode = "route_preview_gone"
		}
	}
}

func safeToolErrorSummary(err error) string {
	if err == nil {
		return "Error: tool execution failed"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "Error: tool execution timed out"
	}
	if errors.Is(err, context.Canceled) {
		return "Error: tool execution cancelled"
	}
	if denied, ok := errors.AsType[*AccessDeniedError](err); ok {
		return denied.modelMessage()
	}
	if _, ok := errors.AsType[ReaderUnavailableError](err); ok {
		return readerUnavailableModelMessage
	}
	if _, ok := errors.AsType[FreeQueriesUnavailableError](err); ok {
		return freeQueriesUnavailableModelMessage
	}
	switch {
	case errors.Is(err, ErrToolNotOffered):
		return "Error: tool is not available for this turn"
	case errors.Is(err, ErrUnknownTool):
		return "Error: unknown tool"
	case errors.Is(err, ErrToolForbidden):
		return "Error: insufficient permissions"
	case isArgumentError(err):
		return "Error: invalid tool arguments"
	default:
		return "Error: tool execution failed"
	}
}

func marshalResult(value any) string {
	raw, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprint(value)
	}
	return string(raw)
}
