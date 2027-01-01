package tools

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

// A bound write stores its request, the one card that may release it and one
// deadline together with its audit slot. The slot alone then tells what became
// of it: a repeated call gets the stored outcome, and an entry whose process
// is gone is closed by whoever looks at it next. Nothing is ever run again to
// find out.

// BoundWrite marks a write tool whose reserved calls are bound.
type BoundWrite struct {
	// Request returns the checked request in one spelling. Two calls with the
	// same ID are the same request exactly when these are equal.
	Request func(args json.RawMessage) (json.RawMessage, error)
	// Prepare turns a request into the exact change, for the selection its
	// selection_ref names. Without it the tool has an ordinary PrepareWrite.
	Prepare func(ctx context.Context, deps *Deps, userID string, args json.RawMessage, selection *selectionReference) (*PreparedWrite, error)
	// PreparedSchema describes the arguments that are executed. No caller can
	// send them: they are only made by Prepare and read back from the entry.
	PreparedSchema json.RawMessage
	// Take locks and removes what the change uses up, as the account and before
	// the change itself, which finds it in WriteExecutionDeps.Taken. If the
	// change is not saved, nothing is used up.
	Take    func(ctx context.Context, db *database.DB, tx pgx.Tx, userID string, args json.RawMessage) ([]byte, error)
	Earlier *earlierInput
}

// earlierInput is the request format of a tool before selection_ref. It only
// finds the outcome of an earlier call and never starts a change.
type earlierInput struct {
	Schema json.RawMessage
	// Request reads the request from a call as well as from its entry. Nil, or
	// an error, means that the entries do not tell it.
	Request func(args json.RawMessage) (json.RawMessage, error)
}

const (
	boundRequestKey     = "request"
	boundRequestVersion = 1
	// reasonOutcomeUnknown closes an entry nobody can prove anything about.
	reasonOutcomeUnknown = "outcome_unknown"
)

type boundRequest struct {
	Version int             `json:"version"`
	Args    json.RawMessage `json:"args"`
	// Fingerprint tells requests apart that look the same once their keys are
	// masked. Entries without it are compared by their arguments.
	Fingerprint    string    `json:"fingerprint,omitempty"`
	ConfirmationID string    `json:"confirmation_id,omitempty"`
	ExpiresAt      time.Time `json:"expires_at,omitzero"`
}

func boundRequestOf(row *database.AgentAuditRow) (boundRequest, bool) {
	var stored struct {
		Request boundRequest `json:"request"`
	}
	ok := json.Unmarshal(row.Args, &stored) == nil && stored.Request.Version == boundRequestVersion && len(stored.Request.Args) > 0
	return stored.Request, ok
}

// requestFingerprint covers the tool and its request before it is masked,
// however the request is spelled.
func requestFingerprint(tool string, request json.RawMessage) string {
	if value, err := jsonschema.UnmarshalJSON(bytes.NewReader(request)); err == nil && !hasExtremeExponent(value) {
		if canonical, err := json.Marshal(exactJSONNumbers(value)); err == nil {
			request = canonical
		}
	}
	sum := sha256.Sum256(append([]byte(tool+"\x00"), request...))
	return hex.EncodeToString(sum[:])
}

// boundAuditArgs keeps the request apart from the arguments that are executed.
func boundAuditArgs(prepared json.RawMessage, request boundRequest) (json.RawMessage, error) {
	fields := map[string]json.RawMessage{}
	if err := json.Unmarshal(prepared, &fields); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	fields[boundRequestKey] = raw
	if raw, err = json.Marshal(fields); err != nil {
		return nil, err
	}
	return auditArgsJSON(raw), nil
}

func (e *ExecutionEnvelope) boundWrite(name string) *BoundWrite {
	if e == nil || e.Registry == nil {
		return nil
	}
	if tool, ok := e.Registry.Get(name); ok {
		return tool.Bound
	}
	return nil
}

func interactiveEntry(row *database.AgentAuditRow) bool {
	var detail actionDetail
	_ = json.Unmarshal(row.ResultDetail, &detail)
	return detail.Interactive
}

func (r boundRequest) card(row *database.AgentAuditRow) agent.WriteCard {
	return agent.WriteCard{
		UserID: row.UserID, SessionID: row.SessionID, ToolCallID: row.ToolCallID, Tool: row.ToolName,
		ActionID: formatActionID(row.ID), ConfirmationID: r.ConfirmationID, ExpiresAt: r.ExpiresAt, Interactive: interactiveEntry(row),
	}
}

// inWriteSlot runs fn while the slot of a call is locked. row is nil while the
// slot is free; it is not filtered, so an entry of another tool shows as well.
func (e *ExecutionEnvelope) inWriteSlot(ctx context.Context, userID, sessionID, toolCallID string, fn func(tx pgx.Tx, row *database.AgentAuditRow) error) error {
	if e == nil || e.Deps == nil || e.Deps.DB == nil || e.Deps.DB.Pool == nil {
		return errors.New("database is not configured")
	}
	tx, err := e.Deps.DB.BeginAuditSlot(ctx, userID, sessionID, toolCallID, true)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	row, err := e.Deps.DB.AuditSlotRow(ctx, tx, userID, sessionID, toolCallID)
	if err != nil {
		return err
	}
	if err := fn(tx, row); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// prepareBoundWrite looks for an earlier call before it prepares anything, and
// again under the same lock when it reserves the slot or gives up.
func (e *ExecutionEnvelope) prepareBoundWrite(ctx context.Context, tool *Tool, req ConfirmableActionRequest, interactive bool) (*PreparedAction, error) {
	request, err := tool.Bound.Request(req.Args)
	if err != nil {
		return nil, err
	}
	earlier, err := e.earlierWrite(ctx, tool, req, request, interactive)
	if earlier != nil || err != nil {
		return earlier, err
	}
	var action *PreparedAction
	var card agent.WriteCard
	payload, expires, err := e.boundPayload(ctx, tool, req)
	if err == nil {
		action, card, err = e.reserveBoundWrite(ctx, tool, req, request, payload, expires, interactive)
	}
	if err != nil {
		// Another process may have finished the same call in the meantime.
		if earlier, lookup := e.earlierWrite(ctx, tool, req, request, interactive); earlier != nil || lookup != nil {
			return earlier, lookup
		}
		return nil, err
	}
	if card.ConfirmationID == "" {
		return action, nil
	}
	return e.registerBoundWrite(ctx, tool, req, payload, action, card)
}

// boundPayload prepares the change without holding the slot. expires is the end
// of the selection it is based on.
func (e *ExecutionEnvelope) boundPayload(ctx context.Context, tool *Tool, req ConfirmableActionRequest) (payload *PreparedWrite, expires time.Time, err error) {
	prepare := tool.PrepareWrite
	if tool.Bound.Prepare != nil {
		selection, err := e.selectionOf(ctx, req)
		if err != nil {
			return nil, expires, err
		}
		expires = selection.expires
		prepare = func(ctx context.Context, deps *Deps, userID string, args json.RawMessage) (*PreparedWrite, error) {
			if err := selection.nameGear(ctx, deps, userID); err != nil {
				return nil, err
			}
			return tool.Bound.Prepare(ctx, deps, userID, args, selection)
		}
	}
	payload, err = e.withServices(ctx, req.UserID).preparePayload(dbaccount.AsReadOnly(ctx), tool, prepare, req)
	return payload, expires, err
}

// repeatEarlierInput answers a call in the format of an earlier version, if its
// slot is taken. The rights are those of today.
func (e *ExecutionEnvelope) repeatEarlierInput(ctx context.Context, tool *Tool, req ConfirmableActionRequest, interactive bool) (*PreparedAction, error) {
	earlier := tool.Bound.Earlier
	if earlier == nil || validateArgs(tool.Name, tool.Input, earlier.Schema, req.Args) != nil {
		return nil, nil
	}
	ctx, no := e.authorizeArgs(ctx, ToolExecutionRequest{UserID: req.UserID, Access: req.Caller.Access, ToolName: tool.Name, Args: req.Args, IsAdmin: req.Caller.IsAdmin}, earlier.Schema)
	if no != nil {
		return nil, no.err
	}
	var request json.RawMessage
	if earlier.Request != nil {
		var err error
		if request, err = earlier.Request(req.Args); err != nil {
			return nil, nil
		}
	}
	return e.earlierWrite(ctx, tool, req, request, interactive)
}

func (e *ExecutionEnvelope) earlierWrite(ctx context.Context, tool *Tool, req ConfirmableActionRequest, request json.RawMessage, interactive bool) (action *PreparedAction, err error) {
	err = e.inWriteSlot(ctx, req.UserID, req.SessionID, req.ToolCallID, func(tx pgx.Tx, row *database.AgentAuditRow) error {
		if row == nil {
			return nil
		}
		action, err = e.repeatedWrite(ctx, tx, tool, row, request, interactive)
		return err
	})
	if err != nil {
		return nil, slotError(ctx, err)
	}
	return action, nil
}

// slotError keeps an aborted wait from reading like an outcome of the write.
func slotError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return errDecisionUnknown
	}
	return err
}

// repeatedWrite answers a call whose slot is taken. An open one stays with the
// call that reserved it: no second receiver, no new selection.
func (e *ExecutionEnvelope) repeatedWrite(ctx context.Context, tx pgx.Tx, tool *Tool, row *database.AgentAuditRow, request json.RawMessage, interactive bool) (*PreparedAction, error) {
	if row.ToolName != tool.Name || !sameRequest(tool, row, request) || interactiveEntry(row) != interactive && row.ResultStatus == string(ActionStatusPending) {
		return nil, fmt.Errorf("%w: audit slot already exists with different arguments (different tool or arguments)", agent.ErrConfirmationConflict)
	}
	if interactive {
		// Nothing is disclosed for a session that was deleted.
		if err := database.LockChatSession(ctx, tx, row.SessionID, row.UserID); errors.Is(err, pgx.ErrNoRows) {
			return nil, errDecisionUnknown
		} else if err != nil {
			return nil, err
		}
	}
	row, err := e.settleRow(ctx, tx, row, settlement{})
	if err != nil {
		return nil, err
	}
	return &PreparedAction{ActionID: formatActionID(row.ID), ToolName: row.ToolName, Status: ActionStatus(row.ResultStatus), Caller: callerFromDetail(row.ResultDetail)}, nil
}

func sameRequest(tool *Tool, row *database.AgentAuditRow, request json.RawMessage) bool {
	if stored, ok := boundRequestOf(row); ok {
		if stored.Fingerprint != "" {
			return stored.Fingerprint == requestFingerprint(tool.Name, request)
		}
		return jsonEqualRaw(stored.Args, request)
	}
	if tool.Bound.Earlier == nil || tool.Bound.Earlier.Request == nil {
		return false
	}
	stored, err := tool.Bound.Earlier.Request(row.Args)
	return err == nil && jsonEqualRaw(stored, request)
}

// reserveBoundWrite takes the free slot. The card it returns has to be
// registered next; it is empty when the call was finished or already there.
func (e *ExecutionEnvelope) reserveBoundWrite(ctx context.Context, tool *Tool, req ConfirmableActionRequest, request json.RawMessage, payload *PreparedWrite, expires time.Time, interactive bool) (action *PreparedAction, card agent.WriteCard, err error) {
	err = e.inWriteSlot(ctx, req.UserID, req.SessionID, req.ToolCallID, func(tx pgx.Tx, row *database.AgentAuditRow) error {
		if row != nil {
			action, err = e.repeatedWrite(ctx, tx, tool, row, request, interactive)
			return err
		}
		if interactive {
			// Nothing new is stored for a session that was deleted.
			if err := database.LockChatSession(ctx, tx, req.SessionID, req.UserID); errors.Is(err, pgx.ErrNoRows) {
				return errNotRegistered
			} else if err != nil {
				return err
			}
		}
		// The time is read after the wait for the locks.
		now, err := database.Clock(ctx, tx)
		if err != nil {
			return err
		}
		if !expires.IsZero() && !now.Before(expires) {
			return errNewPreviewNeeded
		}
		bound := boundRequest{Version: boundRequestVersion, Args: request, Fingerprint: requestFingerprint(tool.Name, request)}
		if payload.ImmediateResult == nil {
			if e.Deps.Confirm == nil {
				return errNoConfirmation
			}
			bound.ConfirmationID, bound.ExpiresAt = uuid.NewString(), now.Add(e.Deps.Confirm.BindTTL())
		}
		args, err := boundAuditArgs(payload.Args, bound)
		if err != nil {
			return err
		}
		detail, _ := json.Marshal(actionDetail{Caller: req.Caller, Interactive: interactive})
		claimed, row, err := e.Deps.DB.ClaimAuditSlot(ctx, tx, database.AgentAuditRow{
			UserID: req.UserID, SessionID: req.SessionID, ToolCallID: req.ToolCallID, ToolName: tool.Name, Args: args, ResultDetail: detail,
		})
		if err != nil {
			return err
		}
		if !claimed {
			return agent.ErrConfirmationConflict
		}
		action = &PreparedAction{ActionID: formatActionID(row.ID), ToolName: tool.Name, Status: ActionStatusPending, Caller: req.Caller}
		if payload.ImmediateResult == nil {
			card = bound.card(row)
			return nil
		}
		action.Status, action.ImmediateResult = ActionStatusExecuted, payload.ImmediateResult
		return e.Deps.DB.CompleteAudit(ctx, tx, row.ID, string(ActionStatusExecuted), actionDetailJSON(req.Caller, "", "", payload.ImmediateResult))
	})
	if err != nil {
		return nil, agent.WriteCard{}, slotError(ctx, err)
	}
	return action, card, nil
}

var (
	errNotRegistered  = errors.New("confirmation registration failed")
	errNoConfirmation = errors.New("confirmation manager is not configured")
)

// registerBoundWrite shows the reserved write to its receiver, with the ID and
// the deadline of the reservation.
func (e *ExecutionEnvelope) registerBoundWrite(ctx context.Context, tool *Tool, req ConfirmableActionRequest, payload *PreparedWrite, action *PreparedAction, card agent.WriteCard) (*PreparedAction, error) {
	pending := agent.PendingConfirm{
		UserID: card.UserID, ActionID: card.ActionID, SessionID: card.SessionID, ToolCallID: card.ToolCallID, Tool: card.Tool,
		Args: payload.Args, Summary: payload.Summary, Metadata: actionDetailJSON(req.Caller, "", "", nil),
		ConfirmationID: card.ConfirmationID, ExpiresAt: card.ExpiresAt,
	}
	var err error
	if card.Interactive {
		if action.registration, err = e.Deps.Confirm.RegisterChat(ctx, pending); err == nil {
			action.Response = action.registration.Response()
		}
	} else {
		action.Response, err = e.Deps.Confirm.Register(ctx, &pending)
	}
	if err != nil {
		// Only this call could have shown the card, so nothing can run now.
		row := &database.AgentAuditRow{UserID: card.UserID, SessionID: card.SessionID, ToolCallID: card.ToolCallID}
		row.ID, _ = parseActionID(card.ActionID)
		return nil, errors.Join(e.closeNotStarted(ctx, row, errNotRegistered), err)
	}
	action.Summary, action.SummaryParams, action.Preview = payload.Summary, payload.SummaryParams, payload.Preview
	action.ExpiresAt = card.ExpiresAt
	action.Impact = tool.WriteImpactFor(payload.Args)
	action.Impact.RequireManualConfirm = action.Impact.RequireManualConfirm || payload.RequireManualConfirm
	return action, nil
}

// settlement is what the caller knows about an open write.
type settlement struct {
	// withdraw revokes an unused card. reason then says why.
	withdraw bool
	reason   string
	// notStarted is proof of the only possible executor that it did not and
	// will not start the write.
	notStarted error
}

// declinedSettlement is the answer of a caller without a chat card. Its own
// clock proves no expiry.
func declinedSettlement(reason string) settlement {
	if reason == agent.ConfirmSourceTimeout {
		return settlement{}
	}
	return settlement{withdraw: true, reason: reason}
}

// settleRow decides about an entry whose slot is locked in tx. A stored outcome
// always wins. An open entry is only closed on proof, or as unknown once its
// deadline has passed without any. A failed read closes nothing.
func (e *ExecutionEnvelope) settleRow(ctx context.Context, tx pgx.Tx, row *database.AgentAuditRow, how settlement) (*database.AgentAuditRow, error) {
	if row.ResultStatus != string(ActionStatusPending) {
		return row, nil
	}
	caller := callerFromDetail(row.ResultDetail)
	finish := func(status ActionStatus, source, reason, errText string) (*database.AgentAuditRow, error) {
		if err := e.Deps.DB.CompletePendingAuditWithSource(ctx, tx, row.ID, string(status), source, actionDetailJSON(caller, reason, errText, nil)); err != nil {
			return nil, err
		}
		return e.Deps.DB.AuditSlotRow(ctx, tx, row.UserID, row.SessionID, row.ToolCallID)
	}
	unknown := func() (*database.AgentAuditRow, error) {
		return finish(ActionStatusError, "", reasonOutcomeUnknown, "outcome unknown")
	}
	bound, ok := boundRequestOf(row)
	if !ok {
		// An entry without its request has no stored deadline, and nothing runs
		// entries of that form.
		return unknown()
	}
	if e.Deps.Confirm == nil {
		return nil, errNoConfirmation
	}
	card := bound.card(row)
	state, answer, err := e.Deps.Confirm.ReadCard(ctx, tx, card)
	if err != nil {
		return nil, err
	}
	now, err := database.Clock(ctx, tx)
	if err != nil {
		return nil, err
	}
	expired := !now.Before(bound.ExpiresAt)
	unused := state == agent.CardPending || state == agent.CardConfirmed
	if unused && (how.withdraw || how.notStarted != nil) {
		if err := e.Deps.Confirm.WithdrawCard(ctx, tx, card); err != nil {
			return nil, err
		}
	}
	switch {
	case state == agent.CardDeclined:
		return finish(ActionStatusDeclined, agent.ConfirmSourceDeclined, answer.Source, "")
	case how.notStarted != nil:
		return finish(ActionStatusError, confirmedAuditSource(answer), "", how.notStarted.Error())
	case state == agent.CardTimeout, unused && expired:
		return finish(ActionStatusTimeout, agent.ConfirmSourceTimeout, agent.ConfirmSourceTimeout, "")
	case state == agent.CardRevoked, state == agent.CardConfirmed && how.withdraw:
		return finish(ActionStatusError, confirmedAuditSource(answer), agent.ConfirmSourceCancelled, "")
	case state == agent.CardCancelled, state == agent.CardPending && how.withdraw:
		reason := how.reason
		if reason == "" {
			reason = agent.ConfirmSourceCancelled
		}
		return finish(ActionStatusDeclined, declinedAuditSource(reason), reason, "")
	case expired:
		// The card is gone, was replaced or started a write that left no result.
		return unknown()
	}
	return row, nil
}

// settleWrite reads the outcome of a bound write under its slot lock and
// closes the entry where settleRow allows it.
func (e *ExecutionEnvelope) settleWrite(ctx context.Context, row *database.AgentAuditRow, how settlement) (settled *database.AgentAuditRow, err error) {
	err = e.inWriteSlot(ctx, row.UserID, row.SessionID, row.ToolCallID, func(tx pgx.Tx, current *database.AgentAuditRow) error {
		if current == nil || current.ID != row.ID {
			return pgx.ErrNoRows
		}
		settled, err = e.settleRow(ctx, tx, current, how)
		return err
	})
	if err != nil {
		return nil, err
	}
	return settled, nil
}

// settleCleanup settles within its own time, also after the caller left.
func (e *ExecutionEnvelope) settleCleanup(ctx context.Context, row *database.AgentAuditRow, how settlement) (*database.AgentAuditRow, error) {
	cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer stop()
	return e.settleWrite(cleanup, row, how)
}

// The request was checked before it was stored, where its keys are masked.
var storedRequestSchema = json.RawMessage(`{"type":"object"}`)

// executeBoundWrite runs a confirmed write. The card is used up in the
// transaction of the write itself, so a write that was rolled back leaves an
// unused card and a saved one an outcome.
func (e *ExecutionEnvelope) executeBoundWrite(ctx context.Context, tool *Tool, row *database.AgentAuditRow, owner *agent.ChatRegistration, existing existingActionFunc) (any, error) {
	bound, ok := boundRequestOf(row)
	if !ok {
		settled, err := e.settleWrite(ctx, row, settlement{})
		if err != nil {
			return nil, err
		}
		return existing(settled)
	}
	card, err := bound.confirmedCard(row, owner)
	if err != nil {
		return nil, err
	}
	caller := callerFromDetail(row.ResultDetail)
	ctx, no := e.authorizeArgs(ctx, ToolExecutionRequest{UserID: row.UserID, Access: caller.Access, ToolName: tool.Name, Args: bound.Args, IsAdmin: caller.IsAdmin}, storedRequestSchema)
	if no != nil {
		return nil, e.closeNotStarted(ctx, row, no.err)
	}
	ctx = database.WithWorkshopActionState(ctx)
	until := time.Now().Add(e.Deps.Confirm.BindTTL())
	if owner != nil {
		until = owner.WaitUntil()
	}
	admission, stop := context.WithDeadline(ctx, until)
	defer stop()
	select {
	case actionSlots <- struct{}{}:
		defer func() { <-actionSlots }()
	case <-admission.Done():
		return nil, admission.Err()
	}
	write := boundExecution{e: e, tool: tool, row: row, args: bound.Args, card: card, owned: owner != nil, caller: caller, existing: existing}
	for range actionCompletionAttempts {
		result, err, unclear := write.writeOnce(ctx, admission)
		if unclear == nil {
			return result, err
		}
		slog.Warn("assistant change: the outcome could not be saved", "action", row.ID, "error", unclear)
		if ctx.Err() != nil {
			break
		}
	}
	return nil, errDecisionUnknown
}

// confirmedCard is the card that has to be used up. Without an owner nobody is
// asked, so an interactive card cannot be used.
func (r boundRequest) confirmedCard(row *database.AgentAuditRow, owner *agent.ChatRegistration) (agent.WriteCard, error) {
	card := r.card(row)
	if owner == nil {
		if card.Interactive {
			return card, errors.New("action requires Skadia confirmation")
		}
		return card, nil
	}
	if card = owner.Card(); card.ConfirmationID != r.ConfirmationID || card.ActionID != formatActionID(row.ID) {
		return card, errDecisionUnknown
	}
	return card, nil
}

type boundExecution struct {
	e        *ExecutionEnvelope
	tool     *Tool
	row      *database.AgentAuditRow
	args     json.RawMessage
	card     agent.WriteCard
	owned    bool
	caller   CallerContext
	existing existingActionFunc
	last     completedWrite // the latest attempt that reached its commit
}

// writeOnce makes one attempt. unclear means that nothing shows yet whether the write
// was saved. Getting the lock again proves that the transaction of an earlier
// attempt has ended, and an entry still open that it was rolled back.
func (w *boundExecution) writeOnce(ctx, admission context.Context) (result any, err, unclear error) {
	e, row := w.e, w.row
	tx, current, err := e.beginPendingAuditTx(admission, ToolExecutionRequest{UserID: row.UserID, SessionID: row.SessionID, ToolCallID: row.ToolCallID})
	switch {
	case err != nil && admission.Err() != nil:
		return nil, err, nil
	case err != nil:
		return nil, nil, err
	case tx == nil:
		e.startUnreported(ctx, w.last)
		result, err = w.existing(current)
		return result, err, nil
	}
	// The user can take a right back until the change starts.
	allowed := func() error {
		if denied := e.recheckRights(admission, tx, w.tool, row.UserID, w.caller.Access, w.args); denied != nil {
			return refusedWriteError{denied}
		}
		return nil
	}
	answer, args, err := e.Deps.Confirm.ConsumeCard(admission, tx, w.card, allowed)
	if err != nil {
		_ = tx.Rollback(context.WithoutCancel(ctx))
		return nil, w.cardRefused(ctx, err), nil
	}
	if err := w.tool.checkPreparedArgs(args); err != nil {
		_ = tx.Rollback(context.WithoutCancel(ctx))
		return nil, e.closeNotStarted(ctx, row, err), nil
	}
	var taken []byte
	if take := w.tool.Bound.Take; take != nil {
		// Taking can wait for another change, so the rights are read once more.
		if taken, err = take(admission, e.Deps.DB, tx, row.UserID, args); err == nil {
			err = allowed()
		}
		if err != nil {
			_ = tx.Rollback(context.WithoutCancel(ctx))
			if refused, ok := errors.AsType[refusedWriteError](err); ok {
				err = refused.error
			}
			return nil, e.closeNotStarted(ctx, row, err), nil
		}
	}
	done := e.completeWrite(ctx, tx, w.tool, row, args, taken, w.caller, confirmedAuditSource(answer))
	if done.execErr != nil {
		return nil, e.closeNotStarted(ctx, row, done.execErr), nil
	}
	if done.err != nil {
		w.last = done
		return nil, nil, done.err
	}
	return done.result, done.saved.start(e.Deps.DB.Accounts, e.launchSaved), nil
}

func (w *boundExecution) cardRefused(ctx context.Context, cause error) error {
	if refused, ok := errors.AsType[refusedWriteError](cause); ok {
		return w.e.closeNotStarted(ctx, w.row, refused.error)
	}
	if !errors.Is(cause, agent.ErrCardUnusable) {
		return cause
	}
	if !w.owned {
		return errors.New("action requires Skadia confirmation")
	}
	return errDecisionUnknown
}

type refusedWriteError struct{ error }

// closeNotStarted records a write that was refused or rolled back as a whole.
func (e *ExecutionEnvelope) closeNotStarted(ctx context.Context, row *database.AgentAuditRow, cause error) error {
	if _, err := e.settleCleanup(ctx, row, settlement{notStarted: cause}); err != nil {
		slog.Warn("assistant change: a refused write could not be closed", "action", row.ID, "error", err)
	}
	return cause
}
