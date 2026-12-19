package database

import (
	"context"
	"fmt"
)

// SetUserPrimaryGearTx assigns one owned item to all requested activities.
// It records a correction ("this activity was done with gearID"): the gear on
// each primary row is replaced, so the previous primary gear leaves the
// activity. Other rows of gearID on those activities are dropped, so the gear
// is counted once. Return the distinct gear IDs to refresh after commit,
// including the target when usage changed. An assignment to the same gear
// still sets source=user. OLD identifies the actual displaced gear even after
// a concurrent upsert. Activity order keeps overlapping batches from locking
// rows in opposite order; the merge reads the upsert's output, so it only
// touches activities whose primary row this statement already holds.
func SetUserPrimaryGearTx(ctx context.Context, q Querier, userID, gearID string, activityIDs []string) ([]string, error) {
	if len(activityIDs) == 0 {
		return nil, ErrNotFound
	}
	var assigned, changed, merged int
	var previous []string
	err := q.QueryRow(ctx, `WITH owned AS (
		SELECT a.user_id, a.id AS activity_id, g.id AS gear_id
		FROM activities a JOIN gear g ON g.user_id = a.user_id AND g.id = $2
		WHERE a.user_id = $1 AND a.id = ANY($3::uuid[])
	), assigned AS (
		INSERT INTO activity_gear_assignments (user_id, activity_id, gear_id, role_key, source)
		SELECT user_id, activity_id, gear_id, 'primary', 'user' FROM owned
		WHERE (SELECT count(*) FROM owned) = cardinality($3::uuid[])
		ORDER BY activity_id
		ON CONFLICT (activity_id) WHERE role_key = 'primary'
		DO UPDATE SET gear_id = EXCLUDED.gear_id, source = EXCLUDED.source, updated_at = now()
		WHERE activity_gear_assignments.user_id = EXCLUDED.user_id
		RETURNING activity_id, OLD.gear_id AS previous_id
	), merged AS (
		DELETE FROM activity_gear_assignments d
		USING assigned
		WHERE d.activity_id = assigned.activity_id
		  AND d.user_id = $1
		  AND d.gear_id = $2
		  AND d.role_key <> 'primary'
		RETURNING d.id
	)
	SELECT count(*), count(*) FILTER (WHERE previous_id IS DISTINCT FROM $2::uuid),
	       array_agg(DISTINCT previous_id::text) FILTER (WHERE previous_id <> $2::uuid),
	       (SELECT count(*) FROM merged)
	FROM assigned`, userID, gearID, activityIDs).Scan(&assigned, &changed, &previous, &merged)
	if err != nil {
		return nil, fmt.Errorf("assign primary gear: %w", err)
	}
	if assigned != len(activityIDs) {
		return nil, ErrNotFound
	}
	if changed == 0 && merged == 0 {
		return nil, nil
	}
	return append(previous, gearID), nil
}
