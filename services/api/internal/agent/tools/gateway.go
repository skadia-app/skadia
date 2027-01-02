package tools

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

// Gateway is the only way to a tool. It lists the tools an access can use,
// runs reads, and prepares and runs writes; every step asks the same decision
// (Registry.decide) with the rights of the access the request names, as they
// are stored at that moment. It knows nothing about the transport: session and
// call IDs are opaque keys for audit and confirmation, and the caller decides
// how to ask the user.
//
// Writes are the four steps of the embedded ExecutionEnvelope: PrepareAction,
// ExecuteConfirmedAction, RecordDeclinedAction and GetActionStatus. The first
// two check the rights themselves. Declining and asking for the status stay
// possible after a right was taken away.
//
// What Read returns is finished: outcome, reason, a text without internals and
// whether third parties can have written part of it. The error next to it is
// for the log only. Finish does the same for the steps of a write.
type Gateway struct {
	*ExecutionEnvelope
	Limiter *ToolQuotaLimiter
}

func NewGateway(reg *Registry, deps *Deps) *Gateway {
	if deps == nil {
		deps = &Deps{}
	}
	return &Gateway{ExecutionEnvelope: NewExecutionEnvelope(reg, deps), Limiter: NewToolQuotaLimiterWithDB(deps.DB)}
}

// decision is one question to Registry.decide.
type decision struct {
	args json.RawMessage
	// schema replaces the input schema of the tool, for an earlier format.
	schema json.RawMessage
	// listing asks whether a tool can be offered at all. There are no
	// arguments yet, so a tool with an area per call counts as allowed as
	// soon as one of its areas is readable.
	listing bool
	access  agent.AccessRef
	rights  agent.AccessRights
	// admin and capability return why the caller or the installation cannot
	// run the tool. Nil skips the check.
	admin      func(*Tool) error
	capability func(*Tool) error
}

// refusal says why a tool is not available: a ToolUnavailable* reason and the
// error the caller of the tool gets.
type refusal struct {
	reason string
	err    error
}

// decide is the one decision about a tool. The catalog, reads, writes and the
// replay of earlier results all ask it. Nil means allowed.
func (r *Registry) decide(name string, q decision) *refusal {
	tool, ok := r.Get(name)
	if !ok {
		return &refusal{agent.ToolUnavailableUnknown, fmt.Errorf("%w: %s", agent.ErrUnknownTool, name)}
	}
	if no := r.existsFor(tool, q.access); no != nil {
		return no
	}
	// An external access without the change learns that before anything else,
	// or it would correct arguments or wait for a service for nothing.
	if !q.listing && q.access.IsExternal() && tool.Permission != PermissionRead && !tool.mayChange(q.access, q.rights) {
		denied := r.checkRights(tool, q)
		return &refusal{denied.Reason, denied}
	}
	if q.admin != nil {
		if err := q.admin(tool); err != nil {
			return &refusal{agent.ToolUnavailableAdminOnly, err}
		}
	}
	if q.capability != nil {
		if err := q.capability(tool); err != nil {
			return &refusal{agent.ToolUnavailableCapabilityUnavailable, err}
		}
	}
	// Invalid arguments keep their own error: a wrong value must not read
	// like a switched-off area.
	if !q.listing {
		schema := tool.inputFor(q.access)
		if q.schema != nil {
			schema = q.schema
		}
		if err := validateArgs(tool.Name, tool.inputHelpFor(q.access), schema, q.args); err != nil {
			return &refusal{"", err}
		}
	}
	if denied := r.checkRights(tool, q); denied != nil {
		return &refusal{denied.Reason, denied}
	}
	return nil
}

// existsFor refuses a tool that is not completely described or not meant for
// the access. The tools it depends on have to exist for the access as well.
func (r *Registry) existsFor(tool *Tool, access agent.AccessRef) *refusal {
	for _, name := range append([]string{tool.Name}, r.RequiresClosure(tool.Name)...) {
		t, ok := r.Get(name)
		if !ok {
			return &refusal{agent.ToolUnavailableUnknown, fmt.Errorf("%w: %s, which %s depends on", agent.ErrUnknownTool, name, tool.Name)}
		}
		if missing := t.undescribed(); len(missing) > 0 {
			return &refusal{agent.ToolUnavailableUnknown, fmt.Errorf("%w: %s does not say its %s", agent.ErrUnknownTool, name, strings.Join(missing, ", "))}
		}
		if !t.Audience.includes(access) {
			return &refusal{agent.ToolUnavailableNotForAccess, fmt.Errorf("%w: %s", agent.ErrToolNotForAccess, name)}
		}
	}
	return nil
}

// checkRights applies the user's rights to a tool and to every tool it
// depends on.
func (r *Registry) checkRights(tool *Tool, q decision) *agent.AccessDeniedError {
	denied := &agent.AccessDeniedError{Tool: tool.Name, Reason: agent.ToolUnavailableDisabledByUser}
	allowed := true
	check := func(t *Tool, args json.RawMessage, listing bool) {
		if t.Permission != PermissionRead && !t.mayChange(q.access, q.rights) {
			denied.WriteDisabled = true
			if q.access.IsExternal() && t == tool {
				denied.ChangeArea = t.externalArea()
			}
			allowed = false
		}
		missing, ok := t.Rights.missing(q.rights, args, listing)
		unread := t.unreadOutside(q)
		if ok && len(unread) == 0 {
			return
		}
		allowed = false
		for _, area := range slices.Concat(unread, missing) {
			if !slices.Contains(denied.Areas, area) {
				denied.Areas = append(denied.Areas, area)
			}
		}
	}
	check(tool, q.args, q.listing)
	for _, name := range r.RequiresClosure(tool.Name) {
		if dep, ok := r.Get(name); ok {
			check(dep, nil, true)
		} else {
			allowed = false
		}
	}
	if allowed {
		return nil
	}
	if q.rights.Unavailable() {
		denied.Reason = agent.ToolUnavailableRights
	}
	return denied
}

// unreadOutside returns the areas that only a program has to be able to read.
func (t *Tool) unreadOutside(q decision) (areas []agent.ReadScope) {
	if q.access.IsExternal() {
		for _, area := range t.ExternalWrite.ReadAreas {
			if !q.rights.CanRead(area) {
				areas = append(areas, area)
			}
		}
	}
	return areas
}

// mayReplay reports whether an earlier call with these arguments would be
// allowed now, so that its stored result may be shown to the model again.
// Only the arguments are known, not the areas granted back then; what they do
// not decide is not replayed.
func (r *Registry) mayReplay(tool *Tool, args json.RawMessage, access agent.AccessRef, rights agent.AccessRights, saved savedPlaceCheck) bool {
	if tool.Replay == ReplayNever {
		return false
	}
	// A long list of IDs would fill the context of a small model.
	if enteredActivityIDs(args) > maxReplayedActivityIDs {
		return false
	}
	// What a used preview was planned from cannot be told from its key.
	if tool.Permission == PermissionRead && namesRoutePreview(args) {
		return false
	}
	// A value the tool no longer offers has no area, whatever is granted.
	if len(tool.Rights.ByValue) > 0 {
		if _, known := tool.Rights.areasFor(args); !known {
			return false
		}
	}
	if rights.CanReadEveryArea() {
		return true
	}
	// Which tables an earlier query read cannot be told from its text.
	if tool.Name == "run_sql" {
		return false
	}
	if len(tool.Rights.ByValue) > 0 && r.decide(tool.Name, decision{args: args, access: access, rights: rights}) != nil {
		return false
	}
	return rights.CanRead(agent.ScopeRoutes) || !namesSavedPlace(args, saved)
}

// authorize decides about one call and returns a context that carries the
// rights to the tool. It reads the rights from the store on every call.
func (e *ExecutionEnvelope) authorize(ctx context.Context, req ToolExecutionRequest) (context.Context, *refusal) {
	return e.authorizeArgs(ctx, req, nil)
}

// authorizeArgs is authorize with a schema of its own for the arguments.
func (e *ExecutionEnvelope) authorizeArgs(ctx context.Context, req ToolExecutionRequest, schema json.RawMessage) (context.Context, *refusal) {
	if e == nil || e.Registry == nil {
		return ctx, &refusal{agent.ToolUnavailableUnknown, errNoRegistry}
	}
	ctx, err := e.account(ctx, req.UserID)
	if err != nil {
		return ctx, &refusal{agent.ToolUnavailableUnknown, err}
	}
	rights, _ := e.rights(ctx, req.UserID, req.Access)
	if rights.None() {
		// Not even the arguments are looked at.
		denied := &agent.AccessDeniedError{Tool: req.ToolName, Reason: agent.ToolUnavailableRights}
		return ctx, &refusal{denied.Reason, denied}
	}
	if no := e.Registry.decide(req.ToolName, decision{
		args:   req.Args,
		schema: schema,
		access: req.Access,
		rights: rights,
		admin: func(tool *Tool) error {
			return requireAdminAccess(ctx, e.Deps, req.UserID, req.IsAdmin, tool)
		},
		capability: func(tool *Tool) error { return requireToolCapabilities(ctx, e.Deps, tool) },
	}); no != nil {
		return ctx, no
	}
	return agent.WithAccessRights(agent.WithAccess(ctx, req.Access), rights), nil
}

// recheckRights asks once more for the stored rights of an authorized write,
// after its last wait. It reads them over the connection the write holds:
// waiting for another one of the same pool could block forever.
func (e *ExecutionEnvelope) recheckRights(ctx context.Context, tx pgx.Tx, tool *Tool, userID string, access agent.AccessRef, args json.RawMessage) (agent.AccessRights, *agent.AccessDeniedError) {
	rights, _ := e.Deps.Access.Rights(agent.ReadAccessIn(ctx, tx), userID, access)
	return rights, e.Registry.checkRights(tool, decision{args: args, access: access, rights: rights})
}

// Imports and receipts lock the account last, after saving the batch in the account
// role. Recheck both the change and any additional reads under that lock
// before the transaction can publish the result.
func (e *ExecutionEnvelope) checkImportRights(ctx context.Context, tx pgx.Tx, c *operationCall) error {
	if p := c.payload; p != nil && p.imports == nil && p.account == nil {
		return nil
	}
	return database.CheckImportRightTx(ctx, tx, c.UserID, c.Access.ExternalID(), func(a *database.ExternalAccess) bool {
		rights := agent.ExternalRights(a)
		q := decision{args: c.Args, access: c.Access, rights: rights}
		return e.Registry.checkRights(c.tool, q) == nil && missingScopes(c.ToolName, c.prepared.Scopes, rights) == nil
	})
}

// A decision uses the access of the stored request, never one supplied
// alongside the account holder's approval.
func storedOperationRequest(user string, o database.AgentOperation) OperationRequest {
	return OperationRequest{UserID: user, Access: agent.ExternalAccess(o.AccessID),
		RequestID: o.RequestID, ToolName: o.ToolName, Args: o.Request}
}

// Authorize reports whether a call is allowed now, without running it.
func (g *Gateway) Authorize(ctx context.Context, req ToolExecutionRequest) error {
	if _, no := g.authorize(ctx, req); no != nil {
		return no.err
	}
	return nil
}

// rights loads the rights in effect for an access: what the user granted it,
// less the scopes this installation cannot serve. With an error the rights say
// what is left without an answer.
func (e *ExecutionEnvelope) rights(ctx context.Context, userID string, access agent.AccessRef) (agent.AccessRights, error) {
	if e.Deps == nil {
		return agent.AccessLoader(nil).Rights(ctx, userID, access)
	}
	rights, err := e.Deps.Access.Rights(ctx, userID, access)
	for _, scope := range agent.ReadScopes() {
		if scope.RequiredCapability == "" || !rights.CanRead(scope.ID) {
			continue
		}
		if reason, _ := capabilityUnavailableReason(ctx, e.Deps, scope.RequiredCapability); reason != "" {
			rights = rights.Without(scope.ID)
		}
	}
	return rights, err
}

// Catalog lists the tools the access of the request can use now and gives a
// reason for every other tool. An error says that the rights could not be
// loaded, which is not the same as an access that may do nothing. The catalog
// then holds what is left: the public tools of the assistant, or none.
func (g *Gateway) Catalog(ctx context.Context, req agent.ToolCatalogRequest) (agent.ToolCatalog, error) {
	none := agent.ToolCatalog{Unavailable: map[string]string{}}
	if g == nil || g.Registry == nil {
		return none, errNoRegistry
	}
	ctx, err := g.account(ctx, req.UserID)
	if err != nil {
		return none, err
	}
	rights, err := g.rights(ctx, req.UserID, req.Access)
	if rights.None() {
		none.RightsUnavailable = true
		return none, err
	}
	deps := g.withServices(agent.WithAccess(ctx, req.Access), req.UserID).Deps
	return g.Registry.catalog(req, rights, func(tool *Tool) error {
		return requireToolCapabilities(ctx, g.Deps, tool)
	}, savedPlaces(deps)), err
}

var errNoRegistry = errors.New("tool registry is not configured")

// ReadRequest is a call of a read or preview tool.
type ReadRequest struct {
	ToolExecutionRequest
	// CanAsk says that the caller can put a question to the user. Without
	// it a tool answers without external lookups that need consent.
	CanAsk bool
}

// ReadOutcome is the result of a read or, when Question is set, the question
// the user has to answer first.
type ReadOutcome struct {
	Result   agent.ToolRuntimeResult
	Question *ReadQuestion
}

// Finish completes the result of a call for whoever asked for it. After an
// error the result says what may be known about it, except that an outcome
// nobody knows stays unknown.
func (g *Gateway) Finish(req ToolExecutionRequest, result agent.ToolRuntimeResult, err error) agent.ToolRuntimeResult {
	if err != nil && result.Outcome != agent.OutcomeUnknown {
		result = agent.FailedCall(req.Access, req.ToolName, err)
	}
	if g != nil && g.Registry != nil {
		result.NoForeignText = !RegistryResultHasForeignText(g.Registry, req.ToolName, req.Args, result.Result)
		tool, known := g.Registry.Get(req.ToolName)
		result.PreviewOnly = known && tool.isPreview()
	}
	return result
}

// Read runs a read or preview tool: decision, hourly quota, time limit and
// audit. After an error, a refusal included, Result says what happened.
func (g *Gateway) Read(ctx context.Context, req ReadRequest) (ReadOutcome, error) {
	outcome, err := g.callRead(ctx, req)
	outcome.Result = g.Finish(req.ToolExecutionRequest, outcome.Result, err)
	return outcome, err
}

func (g *Gateway) callRead(ctx context.Context, req ReadRequest) (ReadOutcome, error) {
	// Consent is never an argument. A tool that checks its arguments itself
	// gets them as they are and refuses the unknown field.
	if g != nil && g.Registry != nil {
		if tool, ok := g.Registry.Get(req.ToolName); ok && tool.Permission == PermissionRead && !tool.StrictArgs {
			req.Args = withoutConsentArgs(req.Args)
		}
	}
	callCtx, no := g.authorize(ctx, req.ToolExecutionRequest)
	if no != nil {
		return ReadOutcome{}, no.err
	}
	tool, _ := g.Registry.Get(req.ToolName)
	var quota *ToolQuotaState
	if tool.RateLimitPerHour > 0 {
		state := g.Limiter.AllowContext(callCtx, req.UserID, quotaName(tool, req.Access), tool.RateLimitPerHour)
		quota = &state
		if !state.Allowed {
			return ReadOutcome{Result: runtimeResult(map[string]any{
				"status":          "rate_limited",
				"blocking_reason": "rate_limited",
				"rate_limit":      state,
			}, agent.OutcomeBlocked, "rate_limited")}, nil
		}
	}
	// Local hits return at once. Only audited tools never ask.
	canAsk := req.CanAsk && (tool.AuditMode == "" || tool.AuditMode == AuditNone)
	if tool.ExternalRead != nil && tool.ExternalRead.Policy == ExternalReadPolicyManualConfirm {
		if !canAsk {
			return ReadOutcome{Result: runtimeResult(consentMissing(req.Access), agent.OutcomeBlocked, "confirmation_required")}, nil
		}
		return ReadOutcome{Question: g.declaredQuestion(tool, req.ToolExecutionRequest, quota)}, nil
	}
	if canAsk {
		callCtx = withInteractiveExternalConfirm(callCtx)
	}
	value, err := g.runRead(callCtx, tool, req.ToolExecutionRequest)
	if needed, ok := errors.AsType[*errExternalReadConfirmNeeded](err); ok && needed != nil {
		return ReadOutcome{Question: &ReadQuestion{
			Purpose: needed.Purpose, Summary: needed.Summary, Preview: needed.Preview,
			gateway: g, req: req.ToolExecutionRequest, quota: quota, plan: needed.Plan,
		}}, nil
	}
	return finishRead(ctx, tool, value, quota, err)
}

// quotaName is what the hourly limit of a tool counts. All external accesses
// of an account share one limit, and the assistant keeps its own.
func quotaName(tool *Tool, access agent.AccessRef) string {
	if access.IsExternal() {
		return "external:" + tool.Name
	}
	return tool.Name
}

// RunsAlone reports whether calls of a tool from outside run one at a time.
func (g *Gateway) RunsAlone(name string) bool {
	if g == nil || g.Registry == nil {
		return false
	}
	tool, ok := g.Registry.Get(name)
	return ok && tool.RunsAlone
}

// declaredQuestion asks before a tool runs that declares an external lookup.
func (g *Gateway) declaredQuestion(tool *Tool, req ToolExecutionRequest, quota *ToolQuotaState) *ReadQuestion {
	purpose := cmp.Or(tool.ExternalRead.Purpose, tool.Name)
	var args any
	if parsed, err := decodeReadArgs(req.Args); err == nil {
		args = sanitizeAuditValue(parsed)
	}
	return &ReadQuestion{
		Purpose: purpose, Summary: fmt.Sprintf("Run external query for %s (%s)?", tool.Name, purpose),
		Preview: map[string]any{"kind": "external_read", "purpose": purpose, "tool": tool.Name, "args": args},
		gateway: g, req: req, quota: quota,
	}
}

// ReadQuestion is an external lookup that waits for the user's consent. It
// can be answered once, by the caller; the model has no part in it.
type ReadQuestion struct {
	Purpose string
	Summary string
	Preview map[string]any

	gateway  *Gateway
	req      ToolExecutionRequest
	quota    *ToolQuotaState
	plan     any
	answered atomic.Bool
}

var errReadQuestionAnswered = errors.New("external lookup was already answered")

// Approve runs the tool with the lookup released. It checks the rights again
// and starts a new time limit; the quota was charged with the first run.
func (q *ReadQuestion) Approve(ctx context.Context) (ReadOutcome, error) {
	outcome, err := q.approve(ctx)
	outcome.Result = q.gateway.Finish(q.req, outcome.Result, err)
	return outcome, err
}

func (q *ReadQuestion) approve(ctx context.Context) (ReadOutcome, error) {
	if q.answered.Swap(true) {
		return ReadOutcome{}, errReadQuestionAnswered
	}
	callCtx, no := q.gateway.authorize(ctx, q.req)
	if no != nil {
		return ReadOutcome{}, no.err
	}
	tool, _ := q.gateway.Registry.Get(q.req.ToolName)
	value, err := q.gateway.runRead(withExternalReadApproval(callCtx, tool.Name, q.Purpose, q.plan), tool, q.req)
	return finishRead(ctx, tool, value, q.quota, err)
}

// Decline returns the result of a lookup the user did not release.
func (q *ReadQuestion) Decline(reason string) (agent.ToolRuntimeResult, error) {
	if q.answered.Swap(true) {
		return q.gateway.Finish(q.req, agent.ToolRuntimeResult{}, errReadQuestionAnswered), errReadQuestionAnswered
	}
	declined := declinedExternalRead(reason, q.Purpose)
	if q.quota != nil {
		declined = withToolQuotaState(declined, *q.quota)
	}
	return q.gateway.Finish(q.req, declinedRead(declined), nil), nil
}

func declinedExternalRead(reason, purpose string) any {
	return map[string]any{
		"status":          "declined",
		"detail_status":   "user_declined_external_read",
		"blocking_reason": "user_declined",
		"reason":          reason,
		"purpose":         purpose,
	}
}

func finishRead(ctx context.Context, tool *Tool, value any, quota *ToolQuotaState, err error) (ReadOutcome, error) {
	if status := contextBlockStatus(ctx, err); status != "" {
		return ReadOutcome{Result: interruptedRead(status)}, nil
	}
	if err != nil {
		return ReadOutcome{}, err
	}
	if quota != nil {
		value = withToolQuotaState(value, *quota)
	}
	return ReadOutcome{Result: completedRead(tool, value)}, nil
}

// runRead runs the executor of an authorized call within the tool's time
// limit.
func (g *Gateway) runRead(ctx context.Context, tool *Tool, req ToolExecutionRequest) (any, error) {
	run := func(ctx context.Context) (any, error) {
		return g.executeReadTool(ctx, tool, req)
	}
	switch {
	case tool.AuditMode == AuditPreview && tool.ExecutePreview != nil:
		run = func(ctx context.Context) (any, error) { return g.executePreview(ctx, tool, req) }
	case tool.Permission != PermissionRead:
		return nil, ErrWriteToolRequiresEnvelope
	case tool.ExecuteRead == nil:
		return nil, fmt.Errorf("tool has no read executor: %s", tool.Name)
	case tool.AuditMode == AuditRead:
		run = func(ctx context.Context) (any, error) { return g.auditedRead(ctx, tool, req) }
	}
	// The chat answers at once. Any other caller counts its running calls and
	// learns from the return that the work is over.
	return runWithTimeout(ctx, tool.Timeout, !req.Access.IsAssistant(), run)
}

// runWithTimeout returns when the time is up or the caller is gone. With
// untilDone it returns only after run did, with the same error.
func runWithTimeout(ctx context.Context, limit time.Duration, untilDone bool, run func(context.Context) (any, error)) (any, error) {
	if limit > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, limit)
		defer cancel()
	}
	if untilDone {
		value, err := run(ctx)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return value, err
	}
	type outcome struct {
		value any
		err   error
	}
	done := make(chan outcome, 1)
	go func() {
		value, err := run(ctx)
		done <- outcome{value, err}
	}()
	select {
	case out := <-done:
		return out.value, out.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func contextBlockStatus(parent context.Context, err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, context.Canceled) {
		return "cancelled"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		if parent != nil && errors.Is(parent.Err(), context.Canceled) {
			return "cancelled"
		}
		return "timed_out"
	}
	return ""
}

// auditedRead records the call before it runs and its outcome afterwards.
func (g *Gateway) auditedRead(ctx context.Context, tool *Tool, req ToolExecutionRequest) (any, error) {
	args := req.Args
	var tables []string
	if tool.Name == "run_sql" {
		args, tables = runSQLAuditArgs(req.Args)
	}
	return g.runReserved(ctx, database.AgentAuditRow{
		UserID:     req.UserID,
		SessionID:  req.SessionID,
		ToolCallID: req.ToolCallID,
		ToolName:   tool.Name,
		Args:       args,
	}, func(int64) (any, json.RawMessage, error) {
		result, err := g.executeReadTool(ctx, tool, req)
		if tool.Name != "run_sql" {
			return result, nil, err
		}
		return result, runSQLAuditDetail(tables, runSQLResultRowCount(result), err), err
	})
}

// savedPlaceCheck reports whether a reference stands for one of the user's
// saved places. One that can no longer be resolved counts as such, and
// without a check every reference does.
type savedPlaceCheck func(ref string) bool

func savedPlaces(deps *Deps) savedPlaceCheck {
	return func(ref string) bool {
		place, err := loadPlace(deps, ref)
		return err != nil || place.Source == routeRefSourceUserLocation
	}
}

// namesSavedPlace reports whether call arguments contain a reference to one
// of the user's saved places. Arguments that cannot be read count as such.
func namesSavedPlace(args json.RawMessage, saved savedPlaceCheck) bool {
	if len(args) == 0 {
		return false
	}
	var decoded any
	if json.Unmarshal(args, &decoded) != nil {
		return true
	}
	return anyString(decoded, func(value string) bool {
		return strings.Contains(value, routeRefPrefix) && (saved == nil || saved(value))
	})
}

func anyString(value any, match func(string) bool) bool {
	switch v := value.(type) {
	case string:
		return match(v)
	case []any:
		return slices.ContainsFunc(v, func(item any) bool { return anyString(item, match) })
	case map[string]any:
		for _, item := range v {
			if anyString(item, match) {
				return true
			}
		}
	}
	return false
}

func (e *ExecutionEnvelope) account(ctx context.Context, userID string) (context.Context, error) {
	var accounts *dbaccount.Switch
	if e != nil && e.Deps != nil && e.Deps.DB != nil {
		accounts = e.Deps.DB.Accounts
	}
	return accounts.ToolAccount(ctx, userID)
}

// Both ordinary and audited reads get the same restricted identity. Services
// retain the caller's deadline and are bound to this invocation's account.
func (g *Gateway) executeReadTool(ctx context.Context, tool *Tool, req ToolExecutionRequest) (any, error) {
	return tool.ExecuteRead(dbaccount.AsReadOnly(ctx), g.withServices(ctx, req.UserID).Deps, req.UserID, req.Args)
}
