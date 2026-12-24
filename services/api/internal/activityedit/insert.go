package activityedit

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/editor"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// InsertTrimmed inserts the activity of a recording trimmed to window. The row
// with the values of the part and the trim that explains them commit together,
// so the whole recording never shows and a resumed import finds the trim. As
// with any other trim, the caller stores the points of the whole recording, and
// discarding the trim brings its values back. A window that contains the whole
// recording inserts it without a trim. parentID is that of the multisport
// recording, empty for an activity of its own.
func InsertTrimmed(ctx context.Context, db *database.DB, userID string, recording *model.ActivityData, parentID string, window editor.Window) (*model.Activity, error) {
	part, err := Narrow(recording, window, recording.SportType, recording.SubType, false)
	if err != nil {
		return nil, fmt.Errorf("trim new activity: %w", err)
	}
	if !part.Partial {
		if parentID != "" {
			return db.InsertActivityWithParent(ctx, userID, recording, parentID)
		}
		return db.InsertActivity(ctx, userID, recording)
	}
	editData, err := database.TrimAuditData(part.StartedAt, part.EndedAt, database.NewTrimOriginal(recording))
	if err != nil {
		return nil, fmt.Errorf("encode trim of new activity: %w", err)
	}
	var inserted *model.Activity
	err = pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		if parentID != "" {
			inserted, err = db.InsertActivityWithParentTx(ctx, tx, userID, part, parentID)
		} else {
			inserted, err = db.InsertActivityTx(ctx, tx, userID, part)
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE activities SET has_edits = true WHERE id = $1`, inserted.ID); err != nil {
			return fmt.Errorf("mark new activity as edited: %w", err)
		}
		return insertWindowEdit(ctx, tx, inserted.ID, userID, editor.AuditEditTrim, editData)
	})
	if err != nil {
		return nil, err
	}
	return inserted, nil
}
