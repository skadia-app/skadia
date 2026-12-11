package database

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// CarryOverDistanceDecisionTx copies the distance decision of fromID (the
// source a fused activity takes its GPS from) onto toID, the new merged
// activity, before toID's totals are evaluated. Only the
// decision (source, origin, rule device) and its review state travel; the
// file values, verdict and applied value are left for ApplyActivityTotalsTx,
// which must run on toID in the same transaction with File set. A group
// decision is not copied: its sibling is a member of the merged activity.
// toID must not have a distance row yet. It reports whether a decision was
// copied.
func CarryOverDistanceDecisionTx(ctx context.Context, tx pgx.Tx, fromID, toID string) (bool, error) {
	// version 0: the ApplyActivityTotalsTx call that follows always rewrites
	// the row (it stores the file values), which makes it version 1.
	tag, err := tx.Exec(ctx, `
		INSERT INTO activity_value_decisions (
			activity_id, user_id, metric, source, origin, rule_device_id,
			review_state, acknowledged_at, version)
		SELECT t.id, t.user_id, 'distance', d.source, d.origin, d.rule_device_id,
		       d.review_state, d.acknowledged_at, 0
		FROM activity_value_decisions d
		JOIN activities t ON t.id = $2 AND t.user_id = d.user_id
		WHERE d.activity_id = $1
		  AND d.metric = 'distance'
		  AND d.source IS NOT NULL
		  AND d.source <> 'group'`, fromID, toID)
	if err != nil {
		return false, fmt.Errorf("carry over distance decision %s -> %s: %w", fromID, toID, err)
	}
	return tag.RowsAffected() > 0, nil
}
