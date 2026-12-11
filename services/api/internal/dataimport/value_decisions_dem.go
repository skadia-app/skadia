package dataimport

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// markImportedDEMDecisionsFallbackTx turns the imported elevation decisions
// dem of a user into the dem_unavailable fallback, in the transaction that
// inserted them. The export carries the decision rows as they were, but not
// the stream rows: the imported activities get their streams from their
// original files, whose altitude is the recorded one. Until a stream write
// re-applies the elevation model (a reprocess of the imported file), the
// file value applies, as for any dem decision whose rewrite could not run:
// the row keeps the user's dem decision, carries reason dem_unavailable and
// an open review, and its applied value and the activity's elevation
// columns become the file values (kept when the file value is unknown); the
// elevation_source mirror says device.
//
// The account was empty before the import (ValidateAccount), so every dem
// row of the user belongs to an imported activity.
func markImportedDEMDecisionsFallbackTx(ctx context.Context, tx pgx.Tx, userID string) error {
	if _, err := tx.Exec(ctx, `
		WITH fb AS (
			UPDATE activity_value_decisions d
			SET reason_code        = 'dem_unavailable',
			    review_state       = 'open',
			    acknowledged_at    = NULL,
			    applied_value      = CASE WHEN d.file_value IS NOT NULL THEN d.file_value ELSE d.applied_value END,
			    applied_loss_value = CASE WHEN d.file_value IS NOT NULL THEN d.file_loss_value ELSE d.applied_loss_value END,
			    version            = d.version + 1
			WHERE d.user_id = $1 AND d.metric = 'elevation' AND d.source = 'dem'
			RETURNING d.activity_id, d.file_value, d.file_loss_value
		)
		UPDATE activities a
		SET elevation_gain_m = CASE WHEN fb.file_value IS NOT NULL THEN fb.file_value ELSE a.elevation_gain_m END,
		    elevation_loss_m = CASE WHEN fb.file_value IS NOT NULL THEN fb.file_loss_value ELSE a.elevation_loss_m END,
		    elevation_source = 'device'
		FROM fb
		WHERE a.id = fb.activity_id`, userID); err != nil {
		return fmt.Errorf("mark imported elevation model decisions as fallback: %w", err)
	}
	return nil
}
