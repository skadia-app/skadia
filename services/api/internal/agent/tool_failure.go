package agent

import (
	"context"
	"errors"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/rules"
)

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
	// ErrToolNotForAccess is a tool that exists, but not for the access of the
	// call, whatever the user switches on.
	ErrToolNotForAccess = errors.New("tool is not available for this access")
	// ErrFunctionUnavailable is a function this installation does not have.
	ErrFunctionUnavailable = errors.New("function is not available in this installation")
	ErrToolArguments       = errors.New("INVALID_ARGUMENT")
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

// ToolReason says why a call did not give what was asked for. Every caller of
// the tool core reads the same reasons. The chat shows and stores the older
// ReasonCode instead, which knows fewer of them.
type ToolReason string

const (
	ReasonInvalidInput ToolReason = "invalid_input"
	// ReasonAreaDisabled is a data area or a change the user did not allow.
	ReasonAreaDisabled ToolReason = "area_disabled"
	// ReasonToolUnavailable is a tool this access does not have at all.
	ReasonToolUnavailable ToolReason = "tool_unavailable"
	// ReasonNotInstalled is a function this installation does not have.
	ReasonNotInstalled ToolReason = "not_installed"
	// ReasonNoData is a service or a data set that gives no answer to this
	// call. The result says what is missing, and whether waiting helps.
	ReasonNoData            ToolReason = "no_data"
	ReasonRightsUnavailable ToolReason = "rights_unavailable"
	ReasonForbidden         ToolReason = "forbidden"
	ReasonConsentNeeded     ToolReason = "consent_needed"
	ReasonDeclined          ToolReason = "declined"
	ReasonQuotaExhausted    ToolReason = "quota_exhausted"
	ReasonCallConflict      ToolReason = "call_conflict"
	ReasonTimedOut          ToolReason = "timed_out"
	ReasonCancelled         ToolReason = "cancelled"
	ReasonInternal          ToolReason = "internal_error"
)

// runSQLTool answers a failed query with the hints of SQLDiagnostic.
const runSQLTool = "run_sql"

// FailedCall is the one translation of an error into what leaves the tool
// core: the outcome, the reason and a text without internals. The kind of the
// error decides, never its wording. The error itself is for the log only.
func FailedCall(access AccessRef, tool string, err error) ToolRuntimeResult {
	if tool != runSQLTool && readerRowTooLarge(err) {
		return ToolRuntimeResult{Outcome: OutcomeFailed, ReasonCode: "invalid_input", Reason: ReasonInvalidInput,
			Summary: readerSizeHint}
	}
	result := failedCall(access, err)
	if tool == runSQLTool && result.Outcome == OutcomeFailed {
		result.Summary = "The query failed."
		if code, hint, _ := SQLDiagnostic(err); code != "" {
			result.ReasonCode, result.Summary, result.Reason = code, hint, ReasonInvalidInput
			if access.IsExternal() && (errors.Is(err, sqlSource) || errors.Is(err, sqlCatalog) || errors.Is(err, sqlField)) {
				result.Summary += " Use describe_sql to check available tables and columns."
			}
			if code == string(sqlTimeout) {
				result.Reason = ReasonTimedOut
			}
		}
	}
	return result
}

func failedCall(access AccessRef, err error) ToolRuntimeResult {
	blocked := func(code string, reason ToolReason, text string) ToolRuntimeResult {
		return ToolRuntimeResult{Outcome: OutcomeBlocked, ReasonCode: code, Reason: reason, Summary: text}
	}
	failed := func(code string, reason ToolReason, text string) ToolRuntimeResult {
		return ToolRuntimeResult{Outcome: OutcomeFailed, ReasonCode: code, Reason: reason, Summary: text}
	}
	if denied, ok := errors.AsType[*AccessDeniedError](err); ok {
		reason, text := denied.explain(access)
		return blocked("unavailable", reason, text)
	}
	if _, ok := errors.AsType[ReaderUnavailableError](err); ok {
		return blocked("unavailable", ReasonNotInstalled, readerUnavailableMessage(access))
	}
	if _, ok := errors.AsType[FreeQueriesUnavailableError](err); ok {
		return blocked("unavailable", ReasonNotInstalled, freeQueriesUnavailableModelMessage)
	}
	input, invalid := errors.AsType[ToolInputError](err)
	switch {
	case errors.Is(err, ErrFunctionUnavailable):
		return blocked("unavailable", ReasonNotInstalled, "Error: this installation does not have what the tool needs. Trying again does not help; whoever runs the installation has to set it up.")
	case errors.Is(err, ErrToolNotForAccess):
		text := "Error: this tool is not available for this access. Trying again does not help."
		if errors.Is(err, ErrToolForbidden) {
			text = toolForbiddenMessage
		}
		return blocked("unavailable", ReasonToolUnavailable, text)
	case errors.Is(err, ErrToolNotOffered):
		return blocked("unavailable", ReasonToolUnavailable, "Error: tool is not available for this turn")
	case errors.Is(err, ErrReadAuditConflict), errors.Is(err, ErrConfirmationConflict):
		return blocked("call_conflict", ReasonCallConflict, toolFailedMessage)
	case errors.Is(err, context.DeadlineExceeded):
		return failed("timeout", ReasonTimedOut, "Error: tool execution timed out")
	case errors.Is(err, context.Canceled):
		return failed("cancelled", ReasonCancelled, "Error: tool execution cancelled")
	case invalid && input == ErrRoutePreviewGone:
		return failed("route_preview_gone", ReasonInvalidInput, input.Error())
	case invalid:
		return failed("invalid_input", ReasonInvalidInput, input.Error())
	case errors.Is(err, ErrUnknownTool):
		return failed("execution_failed", ReasonToolUnavailable, "Error: unknown tool")
	case errors.Is(err, ErrToolForbidden):
		return failed("execution_failed", ReasonForbidden, toolForbiddenMessage)
	case isArgumentError(err):
		return failed("execution_failed", ReasonInvalidInput, "Error: invalid tool arguments")
	}
	return failed("execution_failed", ReasonInternal, toolFailedMessage)
}

const (
	toolFailedMessage    = "Error: tool execution failed"
	toolForbiddenMessage = "Error: insufficient permissions"
)
