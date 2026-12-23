package database

import (
	"context"
	"fmt"
)

// recordGearRemovalsTx remembers that the user took gearIDs[i] off
// activityIDs[i], so imports neither add nor propose it again. Items the
// activity still has in another role are not removed. Callers hold the activity
// locks.
func recordGearRemovalsTx(ctx context.Context, q Querier, userID string, activityIDs, gearIDs []string) error {
	if len(gearIDs) == 0 {
		return nil
	}
	if _, err := q.Exec(ctx, `
		INSERT INTO activity_gear_removals (activity_id, gear_id)
		SELECT r.activity_id, r.gear_id
		  FROM unnest($2::uuid[], $3::uuid[]) AS r(activity_id, gear_id)
		  JOIN activities a ON a.id = r.activity_id AND a.user_id = $1
		 WHERE NOT EXISTS (SELECT FROM activity_gear_assignments s
		                    WHERE s.activity_id = r.activity_id AND s.gear_id = r.gear_id)
		ON CONFLICT DO NOTHING`, userID, activityIDs, gearIDs); err != nil {
		return fmt.Errorf("remember removed gear: %w", err)
	}
	if _, err := q.Exec(ctx, `
		DELETE FROM workshop_assignment_reviews p
		 USING unnest($2::uuid[], $3::uuid[]) AS r(activity_id, gear_id)
		 WHERE p.user_id = $1 AND p.activity_id = r.activity_id AND p.gear_id = r.gear_id`, userID, activityIDs, gearIDs); err != nil {
		return fmt.Errorf("drop proposals of removed gear: %w", err)
	}
	return nil
}

// forgetGearRemovalsTx lifts the block when the user assigns gearIDs[i] to
// activityIDs[i] again.
func forgetGearRemovalsTx(ctx context.Context, q Querier, userID string, activityIDs, gearIDs []string) error {
	if _, err := q.Exec(ctx, `
		DELETE FROM activity_gear_removals r
		 USING activities a, unnest($2::uuid[], $3::uuid[]) AS d(activity_id, gear_id)
		 WHERE a.id = r.activity_id AND a.user_id = $1
		   AND r.activity_id = d.activity_id AND r.gear_id = d.gear_id`, userID, activityIDs, gearIDs); err != nil {
		return fmt.Errorf("forget removed gear: %w", err)
	}
	return nil
}

// moveGearRemovalsTx carries the user's entries of a merged item over to the
// item that stays. activityIDs is the set of source activities, locked by the caller.
func moveGearRemovalsTx(ctx context.Context, q Querier, userID, fromID, toID string, activityIDs []string) error {
	if _, err := q.Exec(ctx, `
		WITH moved AS (
			DELETE FROM activity_gear_removals r
			 USING activities a, gear g
			 WHERE a.id = r.activity_id AND a.user_id = $1 AND g.id = $3 AND g.user_id = $1
			   AND r.gear_id = $2 AND r.activity_id = ANY($4::uuid[])
			RETURNING r.activity_id, r.removed_at)
		INSERT INTO activity_gear_removals (activity_id, gear_id, removed_at)
		SELECT activity_id, $3, removed_at FROM moved
		ON CONFLICT DO NOTHING`, userID, fromID, toID, activityIDs); err != nil {
		return fmt.Errorf("move removed gear: %w", err)
	}
	// Target-only activities are outside the merge's locked set and stay untouched.
	if _, err := q.Exec(ctx, `
		DELETE FROM activity_gear_removals r
		 USING activity_gear_assignments s
		 WHERE s.user_id = $1 AND s.activity_id = r.activity_id AND s.gear_id = r.gear_id
		   AND s.source <> 'rule' AND r.gear_id = $2
		   AND r.activity_id = ANY($3::uuid[])`, userID, toID, activityIDs); err != nil {
		return fmt.Errorf("drop entries of assigned merged gear: %w", err)
	}
	return nil
}

// DropAssignedGearRemovalsTx deletes the user's entries for gear the activity
// has. They can arise when merging items or activities, or restoring an
// export, combines an activity that has the item with one it was removed from.
// activityID and gearID limit the cleanup to what was combined; "" means all.
// Gear a rule assigned after the removal keeps its entry: it was not the
// user's choice, so imports still leave the item out once the rule lets go.
func DropAssignedGearRemovalsTx(ctx context.Context, q Querier, userID, activityID, gearID string) error {
	if _, err := q.Exec(ctx, `
		DELETE FROM activity_gear_removals r
		 USING activity_gear_assignments s
		 WHERE s.user_id = $1 AND s.activity_id = r.activity_id AND s.gear_id = r.gear_id
		   AND s.source <> 'rule'
		   AND ($2 = '' OR s.activity_id = NULLIF($2, '')::uuid)
		   AND ($3 = '' OR s.gear_id = NULLIF($3, '')::uuid)`, userID, activityID, gearID); err != nil {
		return fmt.Errorf("drop entries of assigned gear: %w", err)
	}
	return nil
}
