package tools

import (
	"context"
	"encoding/json"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

// Never queue for admission with a connection checked out. If a separate
// reader is needed, acquire it before the account transaction.
func (e *ExecutionEnvelope) changeOperation(ctx context.Context, c operationCall) (database.AgentOperation, error) {
	releaseSlot, err := admitAction(ctx)
	if err != nil {
		return database.AgentOperation{}, err
	}
	defer releaseSlot()
	var check func(context.Context) error
	if c.prepareErr == nil && c.payload != nil && c.payload.checkPending != nil {
		var release func()
		check, release, c.prepareErr = c.payload.checkPending(dbaccount.AsReadOnly(ctx))
		if release != nil {
			defer release()
		}
	}
	return e.attemptOperation(ctx, c, check)
}

func (e *ExecutionEnvelope) attemptOperation(ctx context.Context, c operationCall, check func(context.Context) error) (database.AgentOperation, error) {
	var prior completedWrite
	workshopAttempts := 0
	for attempt := 0; attempt <= actionCompletionAttempts; {
		// After the last attempt only inspect the locked slot. A caller that
		// disconnected may still have a committed change and follow-up work.
		probe := attempt == actionCompletionAttempts || ctx.Err() != nil
		row, done, err := e.operationAttempt(ctx, c, check, probe)
		if !probe && c.retryWorkshop(err, done.err) {
			workshopAttempts++
			if workshopAttempts >= database.WorkshopAttempts {
				return database.AgentOperation{}, database.ErrWorkshopBusy
			}
			c.prepareErr = e.prepareOperation(ctx, &c)
			continue
		}
		if done.err != nil {
			prior = done
			attempt++
			continue
		}
		if attempt > 0 {
			if err != nil && row.ID == 0 {
				return database.AgentOperation{}, ErrOperationUnknown
			}
			e.startUnreported(ctx, prior)
		}
		if err != nil {
			return database.AgentOperation{}, err
		}
		if err = done.saved.start(e.Deps.DB.Accounts, e.launchSaved); err != nil {
			return database.AgentOperation{}, ErrOperationUnknown
		}
		return row, nil
	}
	return database.AgentOperation{}, ErrOperationUnknown
}

// resolve checks the slot on the first lookup and again under lock before
// any preparation error. Another process may have completed the call or
// refreshed its preview.
func (c *operationCall) resolve(rows []database.AgentOperation) (database.AgentOperation, bool, error) {
	if len(rows) == 0 {
		if c.id != 0 {
			return database.AgentOperation{}, false, ErrOperationNotFound
		}
		return database.AgentOperation{}, false, nil
	}
	old := rows[0]
	if c.id == 0 {
		if !c.matches(old) {
			return database.AgentOperation{}, false, ErrOperationConflict
		}
		return old, true, nil
	}
	if old.ID != c.id {
		return database.AgentOperation{}, false, ErrOperationNotFound
	}
	return old, old.State != OperationPending || !c.decline && old.PreviewHash != c.seen, nil
}

func (e *ExecutionEnvelope) operationAttempt(ctx context.Context, c operationCall, check func(context.Context) error, probe bool) (database.AgentOperation, completedWrite, error) {
	if probe {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), actionCompletionTimeout)
		defer cancel()
	}
	var empty database.AgentOperation
	var done completedWrite
	db := e.Deps.DB
	f := c.filter()
	if !probe && c.prepareErr == nil && c.payload != nil && c.payload.account != nil {
		var closeWork func()
		closeWork, c.prepareErr = c.payload.account.openAttempt(ctx)
		defer closeWork()
	}
	tx, err := db.BeginAuditSlot(ctx, c.UserID, f.AccessID, f.CallID, true)
	if err != nil {
		return empty, done, err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	rows, err := database.AgentOperationsTx(ctx, tx, c.UserID, f)
	if err != nil {
		return empty, done, err
	}
	old, settled, err := c.resolve(rows)
	if settled || err != nil {
		return old, done, err
	}
	if probe {
		return empty, done, ErrOperationUnknown
	}
	if c.prepareErr != nil {
		return empty, done, e.refusedReceipt(ctx, tx, &c, c.prepareErr)
	}
	if c.decline {
		old.Preview = nil
		old.PreviewHash = ""
		if err = db.CompletePendingAuditWithSource(ctx, tx, old.ID, OperationDeclined, agent.ConfirmSourceDeclined, nil); err != nil {
			return empty, done, err
		}
		c.prepared = old
	} else {
		c.prepared.RequestedAt = old.RequestedAt
		done, err = e.applyOperation(ctx, tx, &c, check)
		if err != nil {
			return empty, done, err
		}
	}
	saved, cancel := context.WithTimeout(context.WithoutCancel(ctx), actionCompletionTimeout)
	defer cancel()
	row, err := c.save(saved, tx)
	if err != nil {
		return empty, done, err
	}
	done.commit(saved, tx)
	return row, done, nil
}

// save stores the new state of the change and tells the user when it waits.
func (c *operationCall) save(ctx context.Context, tx pgx.Tx) (database.AgentOperation, error) {
	store := database.UpdateAgentOperationTx
	if c.id == 0 {
		store = database.SaveAgentOperationTx
	}
	if err := store(ctx, tx, c.UserID, c.prepared); err != nil {
		return database.AgentOperation{}, err
	}
	rows, err := database.AgentOperationsTx(ctx, tx, c.UserID, c.filter())
	if err != nil {
		return database.AgentOperation{}, err
	}
	if len(rows) != 1 {
		return database.AgentOperation{}, ErrOperationNotFound
	}
	if c.id == 0 && rows[0].State == OperationPending {
		err = database.NotifyOperationWaitingTx(ctx, tx, c.UserID, rows[0])
	}
	return rows[0], err
}

func (e *ExecutionEnvelope) applyOperation(ctx context.Context, tx pgx.Tx, c *operationCall, check func(context.Context) error) (completedWrite, error) {
	var done completedWrite
	rights, denied := e.recheckRights(ctx, tx, c.tool, c.UserID, c.Access, c.Args)
	if denied != nil {
		return done, denied
	}
	if err := missingScopes(c.ToolName, c.prepared.Scopes, rights); err != nil {
		return done, err
	}
	if check != nil {
		if err := check(dbaccount.AsReadOnly(ctx)); err != nil {
			return done, err
		}
	}
	return e.executeOperation(agent.WithAccessRights(ctx, rights), tx, c)
}

func (e *ExecutionEnvelope) executeOperation(ctx context.Context, tx pgx.Tx, c *operationCall) (completedWrite, error) {
	db := e.Deps.DB
	var done completedWrite
	row := database.AgentAuditRow{ID: c.id, UserID: c.UserID, SessionID: c.Access.ExternalID(), ToolCallID: operationCallID(c.RequestID), ToolName: c.ToolName}
	if c.id == 0 {
		claimed, stored, err := db.ClaimAuditSlot(ctx, tx, row)
		if err != nil {
			return done, err
		}
		if !claimed {
			return done, ErrOperationConflict
		}
		row.ID = stored.ID
		c.prepared.RequestedAt = stored.RequestedAt
	}
	c.prepared.ID = row.ID
	if !c.tool.Workshop && c.prepared.NeedsApproval && (c.id == 0 || c.prepared.PreviewHash != c.seen) {
		return done, nil
	}
	finished := c.payload.ImmediateResult
	if c.payload.account != nil {
		var err error
		if finished, err = c.payload.account.beginChange(ctx, tx); err != nil {
			return done, err
		}
	}
	if !c.tool.Workshop && finished != nil {
		done.result = finished
	} else {
		done = e.runWrite(ctx, tx, c.tool, &row, c.payload, nil, c)
		if done.execErr != nil {
			return done, e.refusedReceipt(ctx, tx, c, done.execErr)
		}
	}
	if c.tool.Workshop && c.prepared.PreviewHash != "" {
		return done, nil
	}
	if err := e.checkImportRights(ctx, tx, c); err != nil {
		return done, err
	}
	result, err := json.Marshal(sanitizeAuditValue(done.result))
	if err != nil {
		return done, err
	}
	c.prepared.Request = nil
	c.prepared.Preview = nil
	c.prepared.PreviewHash = ""
	saved, cancel := context.WithTimeout(context.WithoutCancel(ctx), actionCompletionTimeout)
	defer cancel()
	if c.id != 0 {
		return done, db.CompletePendingAuditWithSource(saved, tx, row.ID, OperationExecuted, agent.ConfirmSourceUser, result)
	}
	return done, db.CompleteAudit(saved, tx, row.ID, OperationExecuted, result)
}
