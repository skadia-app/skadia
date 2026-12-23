package tools

import (
	"context"
	"fmt"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

// assistantWrite changes equipment on behalf of the assistant. For an account
// whose equipment is kept in the workshop, derived records a journal change in
// its own transaction, before the tool takes any lock; legacy writes in the
// tool's transaction. An error tells the user what to do next.
func assistantWrite(ctx context.Context, deps *WriteExecutionDeps, userID string, derived func(context.Context) error, legacy func() error) error {
	switched, err := deps.DB.WorkshopTakenOver(ctx, userID)
	switch {
	case err != nil:
	case switched:
		err = derived(database.WithWorkshopSource(ctx, database.WorkshopSourceAssistant))
	default:
		if err = database.RequireLegacyWorkshopTx(ctx, deps.Tx, userID); err == nil {
			err = legacy()
		}
	}
	return workshopToolError(err)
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
