package database

import (
	"context"

	"github.com/jackc/pgx/v5"
)

func (db *DB) IncrementRuleAppliedBy(ctx context.Context, id, userID string, delta int) error {
	if delta <= 0 {
		return nil
	}
	return db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE automation_rules SET times_applied = times_applied + $3 WHERE id=$1 AND user_id=$2`, id, userID, delta)
		return err
	})
}

// RuleMetrics combines observations of one saved revision. A nil Matched
// only publishes warnings, for callers that execute actions in isolation.
type RuleMetrics struct {
	Matched                     *int
	Applied                     int
	Clear                       []string
	WarningCode, WarningMessage string
}

// PublishRuleMetrics updates the single warning slot and counters atomically.
// An unresolved warning of an unchecked family survives the run.
func (db *DB) PublishRuleMetrics(ctx context.Context, id, userID string, version int, m RuleMetrics) error {
	return db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
   UPDATE automation_rules SET
    times_applied = times_applied + $4,
    last_matched_count = COALESCE($5::int,last_matched_count),
    last_evaluated_at = CASE WHEN $5::int IS NULL THEN last_evaluated_at ELSE now() END,
    last_warning_code = CASE WHEN last_warning_code IS NULL OR last_warning_code = ANY($6::text[]) THEN NULLIF($7,'') ELSE last_warning_code END,
    last_warning_message = CASE WHEN last_warning_code IS NULL OR last_warning_code = ANY($6::text[]) THEN NULLIF($8,'') ELSE last_warning_message END,
    last_warning_at = CASE WHEN last_warning_code IS NULL OR last_warning_code = ANY($6::text[]) THEN CASE WHEN $7 <> '' THEN now() END ELSE last_warning_at END
   WHERE id=$1 AND user_id=$2 AND ($3::int=0 OR version=$3)`,
			id, userID, version, m.Applied, m.Matched, m.Clear, m.WarningCode, m.WarningMessage)
		return err
	})
}
