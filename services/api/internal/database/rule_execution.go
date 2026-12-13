package database

import "context"

// SetRuleSourcesUnavailable changes only the sources owned by this stage.
// Concurrent stages may finish in either order.
func (db *DB) SetRuleSourcesUnavailable(ctx context.Context, userID, activityID string, unavailable bool, sources ...string) error {
	if len(sources) == 0 {
		return nil
	}
	result, err := db.Pool.Exec(ctx, `UPDATE activities SET rule_unavailable_sources=ARRAY(
 SELECT DISTINCT k FROM unnest(rule_unavailable_sources || $3::text[]) k
 WHERE $4 OR k<>ALL($3::text[]) ORDER BY k)
 WHERE user_id=$1 AND id=$2`, userID, activityID, sources, unavailable)
	if err == nil && result.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}
