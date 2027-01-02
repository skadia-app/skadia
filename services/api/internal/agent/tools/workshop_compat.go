package tools

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

type workshopExecution func(context.Context, *WriteExecutionDeps, string, json.RawMessage) (any, error)

// Select the write path before the tool reads ownership or placement.
func workshopWrite(run workshopExecution) workshopExecution {
	return func(ctx context.Context, d *WriteExecutionDeps, owner string, args json.RawMessage) (any, error) {
		var err error
		d.workshop, err = d.DB.WorkshopWriterTx(ctx, d.Tx, owner)
		if err != nil {
			return nil, workshopToolError(err)
		}
		return run(ctx, d, owner, args)
	}
}

// assistantWrite keeps both the legacy path and the journal in the audit
// transaction. Only the chat may reach an account awaiting takeover.
func assistantWrite(ctx context.Context, deps *WriteExecutionDeps, userID string, derived func(*database.WorkshopWriter) error, legacy func() error) error {
	if deps.workshop != nil {
		return workshopToolError(derived(deps.workshop))
	}
	if err := database.RequireLegacyWorkshopTx(ctx, deps.Tx, userID); err != nil {
		return workshopToolError(err)
	}
	return workshopToolError(legacy())
}

var workshopToolExplanations = map[string]string{
	database.WorkshopConflictHistory: "the change alters recorded equipment history; ask the user to make it in the workshop, which previews its effects before saving",
	database.WorkshopConflictMount:   "the change needs a position or assembly the user chooses in the workshop",
	database.WorkshopConflictCost:    "a price needs a currency and payer; ask the user to record it as a booking in the workshop",
	database.WorkshopConflictLimit:   "the task or rotation has several limits and the user chooses the one to change in the workshop",
	database.WorkshopConflictReview:  "the change conflicts with the recorded equipment history; the user can review the issues in the workshop",
}

// workshopToolError explains a write the workshop has to decide, so the
// assistant can tell the user what to do instead of a bare error code.
func workshopToolError(err error) error {
	switch {
	case database.IsWorkshopBusy(err):
		return fmt.Errorf("WORKSHOP_BUSY: another equipment change is in progress; try again shortly")
	case database.IsWorkshopPreviewRequired(err):
		reason, _ := database.WorkshopConflictReason(err)
		return fmt.Errorf("WORKSHOP_REVIEW_REQUIRED: %s", workshopToolExplanations[reason])
	}
	return err
}
