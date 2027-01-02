package tools

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// accountWork is what the account itself does for a change, because the role of
// the tools reaches neither uploads nor origins nor the file store.
type accountWork interface {
	// openAttempt runs before the transaction of each attempt, and close after it,
	// whatever became of it.
	openAttempt(context.Context) (close func(), err error)
	// beginChange runs in the transaction before the tool. A result completes the
	// change without it.
	beginChange(context.Context, pgx.Tx) (result map[string]any, err error)
}

// KeepReceipt stores the file of a receipt. discard removes it again unless
// something refers to it by then.
type KeepReceipt func(ctx context.Context, userID, name, hash string, content []byte) (fileID string, discard func(), err error)

// receiptCall is one call of record_receipt. Its transaction has three parts: the
// account decides and creates the document, the tool records the equipment and
// its costs, and the account remembers the receipt.
type receiptCall struct {
	deps                 *Deps
	user, access, fileID string
	receipt              database.Receipt
	plan                 database.ReceiptPlan
	shares               workshop.ReceiptShares
	faulty               map[int]bool // positions with a problem of their own
	outcome              database.ReceiptOutcome
	// keepErr is why the file could not be stored. It only matters if the receipt
	// turns out to be new.
	keepErr error
}

// retryWorkshop reports whether another attempt can help. Its preparation begins
// again, so a file of a receipt that went missing is stored again too.
func (c *operationCall) retryWorkshop(writeErr, commitErr error) bool {
	if c.payload != nil && c.payload.account != nil {
		return database.RetryWorkshop(writeErr) || database.RetryWorkshop(commitErr) || errors.Is(writeErr, database.ErrReceiptFileGone)
	}
	return c.tool.retryWorkshop(writeErr, commitErr)
}

// refusedReceipt returns why a receipt was refused. That says what the workshop
// holds, so the access must still be allowed to know it after waiting for its turn.
// It also covers a refusal before the change, which has no payload.
func (e *ExecutionEnvelope) refusedReceipt(ctx context.Context, tx pgx.Tx, c *operationCall, refused error) error {
	if _, ok := errors.AsType[agent.ToolInputError](refused); !ok || c.tool == nil || c.tool.Name != recordReceiptTool {
		return refused
	}
	return cmp.Or(e.checkImportRights(ctx, tx, c), refused)
}

func (r *receiptCall) openAttempt(ctx context.Context) (func(), error) {
	done := func() {}
	if r.deps.KeepReceipt == nil {
		return done, agent.ErrFunctionUnavailable
	}
	file, err := r.deps.DB.AgentFile(ctx, r.user, r.access, r.fileID)
	if errors.Is(err, database.ErrAgentFileUnknown) {
		return done, agent.ToolInputError("file_id is unknown or expired, upload the file again")
	}
	if err != nil {
		return done, err
	}
	if file.Format != "pdf" {
		return done, agent.ToolInputError("the file is no PDF")
	}
	doc := &r.receipt.Document
	doc.FileHash, doc.FileSizeBytes, doc.FileID, r.keepErr = &file.Hash, int64(len(file.Content)), nil, nil
	needed, err := r.deps.DB.ReceiptNeedsFile(ctx, r.user, r.receipt)
	if err != nil || !needed {
		return done, err
	}
	id, discard, err := r.deps.KeepReceipt(ctx, r.user, doc.OriginalFilename, file.Hash, file.Content)
	if err != nil {
		r.keepErr = fmt.Errorf("store file of receipt: %w", err)
		return done, nil
	}
	doc.FileID = &id
	return discard, nil
}

func (r *receiptCall) beginChange(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
	var err error
	if r.outcome, err = database.BeginReceiptTx(ctx, tx, r.user, r.receipt); err != nil {
		if r.keepErr != nil && errors.Is(err, database.ErrReceiptFileGone) {
			return nil, r.keepErr
		}
		return nil, receiptError(err)
	}
	switch r.outcome.State {
	case database.ReceiptRecorded:
	case database.ReceiptSimilar:
		// The program may come back with the same file after asking the user.
		return receiptResult(r.outcome), nil
	default:
		return receiptResult(r.outcome), database.DoneWithReceiptFileTx(ctx, tx, r.user, r.access, r.fileID)
	}
	r.plan.DocumentID = r.outcome.DocumentID
	return nil, nil
}

func executeRecordReceipt(ctx context.Context, d *WriteExecutionDeps, userID string, _ json.RawMessage) (any, error) {
	r, ok := d.account.(*receiptCall)
	if !ok || r.access == "" || r.user != userID || r.outcome.State != database.ReceiptRecorded {
		return nil, agent.ErrToolForbidden
	}
	w, err := d.DB.WorkshopWriterTx(ctx, d.Tx, userID)
	if err != nil {
		return nil, receiptError(err)
	}
	if w == nil {
		return nil, errWorkshopInactive
	}
	if r.outcome.Entries, err = w.RecordReceipt(ctx, r.plan); err != nil {
		return nil, receiptError(err)
	}
	if _, err := dbaccount.FollowUp(ctx, d.Tx, func(account context.Context) error {
		return database.EndReceiptTx(account, d.Tx, r.user, r.access, r.receipt, r.fileID, r.outcome.DocumentID, r.outcome.Entries)
	}); err != nil {
		return nil, err
	}
	return receiptResult(r.outcome), nil
}
