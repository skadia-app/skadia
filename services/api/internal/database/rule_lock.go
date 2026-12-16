package database

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// GetRuleForUpdateTx holds the owner's rule until the caller has acted on its
// revision. Keep the same lock order as updating or deleting a rule.
func (db *DB) GetRuleForUpdateTx(ctx context.Context, tx pgx.Tx, id, userID string) (*model.AutomationRule, error) {
	if err := LockUserTagAutomationLifecycleTx(ctx, tx, userID); err != nil {
		return nil, err
	}
	return scanRule(tx.QueryRow(ctx, `SELECT `+ruleSelectCols+` FROM automation_rules WHERE id=$1 AND user_id=$2 FOR UPDATE`, id, userID))
}
