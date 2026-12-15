package database

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/rules"
)

// ApplyRuleText resolves edits against the locked activity so a concurrent
// manual edit cannot be lost between evaluation and the write. Return the
// stored value to the next rule only after the transaction commits.
func (db *DB) ApplyRuleText(ctx context.Context, userID, activityID, field string, edit rules.TextEdit, changes *RuleChanges) (string, bool, error) {
	var stored string
	var changed bool
	err := db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		if err := LockUserTagAutomationLifecycleTx(ctx, tx, userID); err != nil {
			return err
		}
		var title, description string
		var manual bool
		if err := tx.QueryRow(ctx, `SELECT COALESCE(title,''),COALESCE(description,''),COALESCE(title_is_manual,false)
 FROM activities WHERE user_id=$1 AND id=$2 FOR NO KEY UPDATE`, userID, activityID).Scan(&title, &description, &manual); err != nil {
			return err
		}
		current := title
		if field == "set_description" {
			current = description
			manual = false
		}
		value, reason := edit.Resolve(field, current, manual)
		if reason != "" {
			return nil
		}
		var row pgx.Row
		switch field {
		case "set_description":
			row = tx.QueryRow(ctx, `UPDATE activities SET description=$3
 WHERE user_id=$1 AND id=$2 AND (NOT $4 OR TRIM(COALESCE(description,''))='')
 AND description IS DISTINCT FROM $3 RETURNING description`, userID, activityID, value, edit.OnlyIfEmpty)
		case "set_name_template", "prepend_title", "append_title":
			row = tx.QueryRow(ctx, `UPDATE activities SET title=$3
 WHERE user_id=$1 AND id=$2 AND ($4 OR NOT COALESCE(title_is_manual,false))
 AND title IS DISTINCT FROM $3 RETURNING title`, userID, activityID, value, edit.OverwriteManual)
		default:
			return fmt.Errorf("unsupported rule text field %q", field)
		}
		if err := row.Scan(&stored); err != nil {
			return err
		}
		changed = true
		return nil
	})
	if err != nil {
		return "", false, fmt.Errorf("apply rule text: %w", err)
	}
	if changed && changes != nil {
		if field == "set_description" {
			changes.Sidecar = true
		} else {
			changes.FilePath = true
			changes.Sidecar = changes.Sidecar || edit.OverwriteManual
		}
	}
	return stored, changed, nil
}
