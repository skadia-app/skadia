package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/rules"
)

// What a program outside of Skadia learns about its changes. Every answer says
// whether something was changed, and what to do if nobody knows.

const (
	// TextChangeUnknown is the answer whenever nobody knows the outcome.
	TextChangeUnknown = "Error: it is not known whether the change was made. Repeat the same call with the same request_id: it is never made twice."
	textNotChanged    = "Error: this call changed nothing, it failed in Skadia. The reason is in the log of the server."
	textNoRequestID   = agent.ToolInputError("request_id must have 8 to 64 characters out of letters, digits and . _ : -")
	textWaiting       = "Nothing has changed yet. The user has to approve this change in Skadia, nobody else can. " +
		"Tell the user, and ask get_change_status with this request_id for the outcome."
	textResultClosed = "The change was made. Its result is not shown, because this access, or Skadia itself, now lacks something the tool needs."
	textResultLater  = "The change was made. Its result cannot be read right now. Repeat the same call with the same request_id to get it: it is never made twice."
)

// changeMessages explain the states in which a change did not run.
var changeMessages = map[string]string{
	OperationPending:  textWaiting,
	OperationDeclined: "The user declined this change. Nothing was changed.",
	OperationExpired:  "Nobody approved this change in time. Nothing was changed. If it is still wanted, send it again with a new request_id.",
}

// impossibleChanges are refusals the caller can do something about. They have
// no text for the chat, where nobody reads the reason.
var impossibleChanges = []struct {
	cause error
	text  string
}{
	{database.ErrTagNameConflict, "a tag with this name already exists. Use that tag or another name."},
	{database.ErrSystemTagNameImmutable, "a tag that comes with Skadia keeps its name."},
	{database.ErrSystemRuleActionsImmutable, "a rule that comes with Skadia keeps its actions."},
	{database.ErrSystemRuleReadOnly, "this rule comes with Skadia and cannot be changed."},
	{database.ErrRuleReference, "a condition of the rule names something this account does not have."},
	{errRuleNotApplicable, "this rule cannot be applied to existing activities."},
}

// ImpossibleChange says why a change cannot be made as it was asked for, or
// returns nothing for any other error.
func ImpossibleChange(err error) string {
	for _, known := range impossibleChanges {
		if errors.Is(err, known.cause) {
			return known.text
		}
	}
	// The path and the code name the place in the rule, never a value in it.
	if invalid, ok := errors.AsType[*rules.ValidationError](err); ok {
		return fmt.Sprintf("the rule is not valid (%s at %s).", invalid.Code, invalid.Path)
	}
	if rules.IsSportTaxonomyValidationError(err) {
		return "a sport in the rule is unknown, or cannot be used this way."
	}
	return ""
}

// IsChange reports whether a call of the tool is a change, for which a program
// has to send a request ID.
func (g *Gateway) IsChange(name string) bool {
	if g == nil || g.Registry == nil {
		return false
	}
	tool, ok := g.Registry.Get(name)
	return ok && tool.Permission != PermissionRead
}

// Change makes or submits a change for a program outside of Skadia. Like Read
// it always returns what the program may know; the error is for the log.
func (g *Gateway) Change(ctx context.Context, req OperationRequest) (agent.ToolRuntimeResult, error) {
	var status OperationStatus
	args, err := changeArgs(req.Args)
	if err == nil {
		req.Args = args
		status, err = g.SubmitOperation(ctx, req)
	}
	var result agent.ToolRuntimeResult
	switch {
	case errors.Is(err, ErrOperationResultUnavailable):
		answer := describeStatus(status)
		answer["message"] = textResultLater
		result = runtimeResult(answer, agent.OutcomeSucceeded, "")
	case err != nil:
		result = failedChange(req, err)
	default:
		result = runtimeResult(g.describeChange(status), agent.OutcomeSucceeded, "")
	}
	result.NoForeignText = true
	return result, err
}

// changeArgs writes the numbers of a change in one form, as for a read, and
// refuses those no field of a tool can hold.
func changeArgs(args json.RawMessage) (json.RawMessage, error) {
	value, err := decodeReadArgs(args)
	if err != nil {
		return nil, agent.ArgumentError(err)
	}
	if holdsHugeNumber(value) {
		return nil, agent.ToolInputError("a number in the arguments is too large")
	}
	return json.Marshal(value)
}

func holdsHugeNumber(value any) bool {
	switch v := value.(type) {
	case json.Number:
		f, err := v.Float64()
		return err != nil || math.Abs(f) >= math.MaxInt64
	case []any:
		return slices.ContainsFunc(v, holdsHugeNumber)
	case map[string]any:
		for _, child := range v {
			if holdsHugeNumber(child) {
				return true
			}
		}
	}
	return false
}

// HasTool reports whether a name belongs to a tool. Any other name is text of
// the caller.
func (g *Gateway) HasTool(name string) bool {
	if g == nil || g.Registry == nil {
		return false
	}
	_, ok := g.Registry.Get(name)
	return ok
}

func (g *Gateway) describeChange(status OperationStatus) map[string]any {
	out := describeStatus(status)
	if status.State == OperationPending && g.Deps != nil && g.Deps.ApprovalPage != nil {
		if page := g.Deps.ApprovalPage(); page != "" {
			out["approval_page"] = page
		}
	}
	return out
}

func describeStatus(status OperationStatus) map[string]any {
	out := map[string]any{
		"status": status.State, "request_id": status.RequestID, "tool": status.ToolName,
		"requested_at": status.RequestedAt.UTC().Format(time.RFC3339),
	}
	switch message := changeMessages[status.State]; {
	case message != "":
		out["message"] = message
	case status.State == OperationExecuted && len(status.Result) > 0:
		out["result"] = status.Result
	case status.State == OperationExecuted:
		out["message"] = textResultClosed
	}
	return out
}

func failedChange(req OperationRequest, err error) agent.ToolRuntimeResult {
	refused := func(reason agent.ToolReason, text string) agent.ToolRuntimeResult {
		return agent.ToolRuntimeResult{Outcome: agent.OutcomeBlocked, ReasonCode: "not_changed", Reason: reason, Summary: text}
	}
	switch {
	case errors.Is(err, ErrOperationUnknown), errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return agent.ToolRuntimeResult{Outcome: agent.OutcomeUnknown, ReasonCode: "outcome_unknown", Summary: TextChangeUnknown}
	case errors.Is(err, ErrOperationConflict):
		return refused(agent.ReasonCallConflict, "Error: nothing was changed, because this request_id already belongs to another change. Use a new request_id for every change.")
	case errors.Is(err, database.ErrPendingOperationLimit):
		return refused(agent.ReasonQuotaExhausted, "Error: nothing was changed. Too many changes of this access already wait for the user. Ask the user to decide about them in Skadia first.")
	case errors.Is(err, database.ErrRuleVersionMismatch):
		return refused(agent.ReasonInvalidInput, "Error: nothing was changed, because the rule is no longer the one you read. Read it again and send the change with a new request_id.")
	case errors.Is(err, database.ErrWorkshopBusy):
		return refused(agent.ReasonInternal, "Error: the workshop is busy. Nothing was changed. Retry with the same request_id.")
	case errors.Is(err, database.ErrPurgeInProgress):
		return refused(agent.ReasonInternal, "Error: nothing was changed, because Skadia is deleting data of this account right now. Try again later with the same request_id.")
	case errors.Is(err, agent.ErrToolForbidden), errors.Is(err, database.ErrNotFound):
		// Says the same about entries of somebody else and those that do not exist.
		return refused(agent.ReasonForbidden, "Error: nothing was changed, because this account has no such entry.")
	}
	if text := ImpossibleChange(err); text != "" {
		return refused(agent.ReasonInvalidInput, "Error: nothing was changed: "+text)
	}
	result := agent.FailedCall(req.Access, req.ToolName, err)
	if result.Reason == agent.ReasonInternal {
		result.Summary = textNotChanged
	} else if !strings.Contains(result.Summary, "nothing was changed") {
		result.Summary = "Error: this call changed nothing: " + strings.TrimPrefix(result.Summary, "Error: ")
	}
	return result
}

// GetChangeStatusTool lets a program follow its own changes. It has no area of
// its own: a result is only shown while the access may still do the change. A
// reader cannot reach the changes, so they come from a service of the call.
func GetChangeStatusTool() *Tool {
	return &Tool{
		Name:        "get_change_status",
		Group:       GroupCapabilities,
		Audience:    AudienceExternal,
		Rights:      rightsIn(agent.ScopePublic),
		ForeignText: ForeignTextNone,
		Description: "Look up what became of the changes of this access. With request_id it returns this one change, without it the last 20. " +
			"pending waits for the user in Skadia, executed was made, declined and expired were not.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"request_id":{"type":"string","pattern":"` + RequestIDPattern + `","description":"The request_id of the change."}},"additionalProperties":false}`),
		Permission:  PermissionRead,
		AuditMode:   AuditNone,
		ExecuteRead: func(_ context.Context, deps *Deps, _ string, raw json.RawMessage) (any, error) {
			var args struct {
				RequestID string `json:"request_id"`
			}
			if err := json.Unmarshal(raw, &args); err != nil {
				return nil, err
			}
			if deps.services == nil || deps.services.changes == nil {
				return nil, agent.ErrFunctionUnavailable
			}
			statuses, err := deps.services.changes(args.RequestID)
			if errors.Is(err, ErrOperationNotFound) {
				return map[string]any{"found": false, "changes": []any{}}, nil
			}
			if err != nil {
				return nil, err
			}
			changes := make([]map[string]any, len(statuses))
			for i, status := range statuses {
				changes[i] = describeStatus(status)
			}
			return map[string]any{"found": len(changes) > 0, "changes": changes}, nil
		},
	}
}
