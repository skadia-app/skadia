package database

import (
	"context"
	"fmt"
)

// UserValueDecision is one user-origin value decision of an activity as it
// is kept in the activity metadata file.
type UserValueDecision struct {
	Metric           string
	Source           string
	SourceActivityID string
}

// ListUserValueDecisions returns the activity's decisions with origin
// 'user', ordered by metric. A group decision whose source activity is gone
// (the reference is NULL) cannot be re-applied and is left out.
func (db *DB) ListUserValueDecisions(ctx context.Context, activityID string) ([]UserValueDecision, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT metric, source, COALESCE(source_activity_id::text, '')
		FROM activity_value_decisions
		WHERE activity_id = $1
		  AND origin = 'user'
		  AND source IS NOT NULL
		  AND (source <> 'group' OR source_activity_id IS NOT NULL)
		ORDER BY metric`, activityID)
	if err != nil {
		return nil, fmt.Errorf("list user value decisions %s: %w", activityID, err)
	}
	defer rows.Close()
	var out []UserValueDecision
	for rows.Next() {
		var d UserValueDecision
		if err := rows.Scan(&d.Metric, &d.Source, &d.SourceActivityID); err != nil {
			return nil, fmt.Errorf("scan user value decision: %w", err)
		}
		out = append(out, d)
	}
	return out, rows.Err()
}
