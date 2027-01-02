package tools

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// A decision and a submission use the same slot. Only the account may set
// an existing ID. A decline needs neither the tool nor any access rights.
type operationCall struct {
	OperationRequest
	id         int64
	decline    bool
	seen       string
	tool       *Tool
	payload    *PreparedWrite
	prepared   database.AgentOperation
	prepareErr error
	subject    workshop.Target
}

func (c *operationCall) filter() database.OperationFilter {
	return database.OperationFilter{AccessID: c.Access.ExternalID(), CallID: operationCallID(c.RequestID), Limit: 1}
}

func (e *ExecutionEnvelope) SubmitOperation(ctx context.Context, r OperationRequest) (OperationStatus, error) {
	ctx, err := e.operationAccount(ctx, r.UserID, r.Access)
	if err != nil || !r.Access.IsExternal() {
		return OperationStatus{}, agent.ErrToolForbidden
	}
	c := operationCall{OperationRequest: r}
	ctx, denied := e.authorizeOperation(ctx, &c)
	if c.tool != nil && c.tool.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.tool.Timeout)
		defer cancel()
	}
	if !requestIDPattern.MatchString(r.RequestID) {
		return OperationStatus{}, cmp.Or[error](denied, textNoRequestID)
	}
	if denied != nil && !c.mayCheckStatus(denied) {
		return OperationStatus{}, denied
	}
	rows, err := e.operations(ctx, r.UserID, c.filter())
	if err != nil {
		return OperationStatus{}, err
	}
	o, settled, err := c.resolve(rows)
	if denied != nil {
		if !settled {
			return OperationStatus{}, denied
		}
		return statusOnly(o), nil
	}
	if err != nil {
		return OperationStatus{}, err
	}
	if !settled {
		c.prepareErr = e.prepareOperation(ctx, &c)
		o, err = e.changeOperation(ctx, c)
		if err != nil {
			return OperationStatus{}, err
		}
	}
	if o.State != OperationExecuted {
		return statusOnly(o), nil
	}
	rights, err := e.rights(ctx, r.UserID, r.Access)
	if err != nil {
		return statusOnly(o), ErrOperationResultUnavailable
	}
	return e.programView(ctx, r.Access, o, rights), nil
}

// A live access may still check an identical request after losing a
// permission or an installation capability. Never return the result.
func (c *operationCall) mayCheckStatus(denied error) bool {
	refusal, ok := errors.AsType[*agent.AccessDeniedError](denied)
	knownAccess := ok && refusal.Reason != agent.ToolUnavailableRights
	if !knownAccess && !errors.Is(denied, agent.ErrFunctionUnavailable) {
		return false
	}
	schema := c.tool.ExternalWrite.CreateBatch
	if schema == nil {
		schema = c.tool.inputFor(c.Access)
	}
	return validateArgs(c.tool.Name, c.tool.Input, schema, c.Args) == nil
}

func (c *operationCall) matches(o database.AgentOperation) bool {
	return o.AccessID == c.Access.ExternalID() && o.RequestID == c.RequestID && o.ToolName == c.ToolName && o.Fingerprint == requestFingerprint(c.ToolName, c.Args)
}

func (e *ExecutionEnvelope) ApproveOperation(ctx context.Context, user string, id int64, seen string) (AccountOperation, error) {
	if seen == "" {
		return AccountOperation{}, agent.ToolInputError("missing preview hash")
	}
	return e.decideOperation(ctx, user, id, seen, false)
}

func (e *ExecutionEnvelope) DeclineOperation(ctx context.Context, user string, id int64) (AccountOperation, error) {
	return e.decideOperation(ctx, user, id, "", true)
}

func (e *ExecutionEnvelope) decideOperation(ctx context.Context, user string, id int64, seen string, decline bool) (AccountOperation, error) {
	ctx, err := e.operationAccount(ctx, user, agent.AccessRef{})
	if err != nil {
		return AccountOperation{}, err
	}
	if id <= 0 {
		return AccountOperation{}, ErrOperationNotFound
	}
	rows, err := e.operations(ctx, user, database.OperationFilter{ID: id, Limit: 1})
	if err != nil {
		return AccountOperation{}, err
	}
	if len(rows) == 0 {
		return AccountOperation{}, ErrOperationNotFound
	}
	o := rows[0]
	if o.State != OperationPending {
		return accountView(o), nil
	}
	c := operationCall{id: id, seen: seen, decline: decline, OperationRequest: storedOperationRequest(user, o)}
	if !decline {
		var authorized context.Context
		authorized, c.prepareErr = e.authorizeOperation(ctx, &c)
		if c.prepareErr == nil {
			ctx = authorized
			c.prepareErr = e.prepareOperation(ctx, &c)
		}
	}
	saved, err := e.changeOperation(ctx, c)
	return accountView(saved), err
}

func (e *ExecutionEnvelope) authorizeOperation(ctx context.Context, c *operationCall) (context.Context, error) {
	t, err := e.writeTool(c.ToolName)
	if err != nil {
		return ctx, err
	}
	if !t.allowsExternalWrite() {
		return ctx, agent.ErrToolNotForAccess
	}
	c.tool = t
	ctx, no := e.authorizeArgs(ctx, ToolExecutionRequest{UserID: c.UserID, Access: c.Access, ToolName: c.ToolName, Args: c.Args}, t.ExternalWrite.CreateBatch)
	if no != nil {
		return ctx, no.err
	}
	return ctx, nil
}

func (e *ExecutionEnvelope) prepareOperation(ctx context.Context, c *operationCall) error {
	if c.tool.Workshop {
		if err := c.validateWorkshopReferences(); err != nil {
			return err
		}
	}
	p, err := e.withServices(ctx, c.UserID).prepareWritePayload(dbaccount.AsReadOnly(ctx), c.tool, ConfirmableActionRequest{
		UserID: c.UserID, SessionID: c.Access.ExternalID(), ToolCallID: operationCallID(c.RequestID), ToolName: c.ToolName, Args: c.Args, Caller: CallerContext{Access: c.Access}})
	if err != nil {
		return err
	}
	if err := checkPreparedVersion(c.Args, p.Args); err != nil {
		return err
	}
	scopes := []string{}
	for _, s := range slices.Concat(e.Registry.RequiredAreas(c.ToolName), c.tool.ExternalWrite.ReadAreas, p.ExternalScopes) {
		scopes = append(scopes, string(s))
	}
	if len(c.tool.Rights.ByValue) > 0 {
		areas, _ := c.tool.Rights.areasFor(c.Args)
		for _, s := range areas {
			scopes = append(scopes, string(s))
		}
	}
	slices.Sort(scopes)
	scopes = slices.Compact(scopes)
	if err := missingScopes(c.ToolName, scopes, agent.AccessRightsFrom(ctx)); err != nil {
		return err
	}
	params, err := json.Marshal(p.SummaryParams)
	if err != nil {
		return err
	}
	o := database.AgentOperation{AccessID: c.Access.ExternalID(), ToolName: c.ToolName, RequestID: c.RequestID,
		Fingerprint: requestFingerprint(c.ToolName, c.Args), Scopes: scopes, Summary: p.Summary, Params: params,
		NeedsApproval: c.id != 0 || c.tool.ExternalWrite.Mode == ExternalApproval || p.RequireManualConfirm || p.ExternalApproval}
	if o.NeedsApproval && !c.tool.Workshop {
		o.Request = c.Args
		o.Preview, err = json.Marshal(p.Preview)
		if err != nil {
			return err
		}
		display, err := json.Marshal([]any{p.Args, p.Summary, params, o.Preview, p.ImmediateResult})
		if err != nil {
			return err
		}
		o.PreviewHash = requestFingerprint(c.ToolName, display)
	}
	c.payload = p
	c.prepared = o
	return nil
}

func checkPreparedVersion(args, prepared json.RawMessage) error {
	// Preparations can add the current revision, but never override one
	// supplied by the program, including on a second preparation days later.
	var original, current struct {
		Version *int `json:"expected_version"`
	}
	if json.Unmarshal(args, &original) != nil || json.Unmarshal(prepared, &current) != nil {
		return agent.ToolInputError("invalid change arguments")
	}
	if original.Version != nil && (current.Version == nil || *original.Version != *current.Version) {
		return database.ErrRuleVersionMismatch
	}
	return nil
}
