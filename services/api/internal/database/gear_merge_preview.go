package database

import (
	"context"
	"fmt"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// MergeRecord is one of both records before they are merged.
type MergeRecord struct {
	Target  workshop.Target `json:"target"`
	Number  int64           `json:"number,omitempty"`
	Name    string          `json:"name"`
	Brand   string          `json:"brand,omitempty"`
	Model   string          `json:"model,omitempty"`
	TypeKey string          `json:"typeKey"`
	MergeUsage
}

// MergeUsage is the usage of one record or of the merged item.
type MergeUsage struct {
	Totals     map[workshop.Metric]workshop.Counter `json:"totals"`
	LastUsedAt *time.Time                           `json:"lastUsedAt,omitempty"`
}

// MergeSummary states what a merge does. Both ways to merge, the direct one
// and the workshop journal, describe themselves with it.
type MergeSummary struct {
	Source  MergeRecord `json:"source"`
	Primary MergeRecord `json:"primary"`
	// Result is the usage of the remaining item. It is missing while the
	// merge is blocked or waits for a decision.
	Result *MergeUsage `json:"result,omitempty"`
	// SharedActivities counts the activities recorded with both; each counts
	// once in Result.
	SharedActivities int `json:"sharedActivities"`
	// Moved counts what the remaining item takes over, by kind: activities,
	// documents, parts, maintenance, measurements, tasks, costs, setups,
	// rotations and rules.
	Moved map[string]int `json:"moved"`
	// KeepsAlias tells that the source stays as a retired alias. Otherwise
	// it is removed.
	KeepsAlias bool `json:"keepsAlias"`
}

// gearUsage counts the recorded activities of one item. An activity with
// several roles of the item counts once.
func gearUsage(ctx context.Context, q Querier, userID, gearID string) (MergeUsage, error) {
	rows, err := loadWorkshopAssignments(ctx, q, userID, []string{gearID})
	if err != nil {
		return MergeUsage{}, err
	}
	uses, err := workshop.ResolveUsage(rows, nil)
	if err != nil {
		return MergeUsage{}, fmt.Errorf("resolve gear usage: %w", err)
	}
	target := workshopGear(gearID)
	totals, err := workshop.NewUsageIndex(uses, time.UTC).Counters(workshop.CounterQuery{Target: target, Mode: workshop.Lifetime})
	if err != nil {
		return MergeUsage{}, fmt.Errorf("calculate gear totals: %w", err)
	}
	// The local days need the zone of the workshop account; the stored totals
	// compared here have no counterpart for them.
	delete(totals, workshop.UseDays)
	return MergeUsage{Totals: totals, LastUsedAt: lastUse(uses, target)}, nil
}

func lastUse(uses []workshop.Use, target workshop.Target) *time.Time {
	var last *time.Time
	for _, u := range uses {
		if u.Target == target && (last == nil || u.StartedAt.After(*last)) {
			last = &u.StartedAt
		}
	}
	return last
}

// sharedGearUse lists the activities recorded with both items: the same
// activity, or a whole session with one and its part with the other.
type sharedGearUse struct {
	activities []string
	// conflicting activities carry details, such as a corrected distance,
	// that contradict each other. mergeGearAssignmentsTx cannot unite them.
	conflicting []string
}

func loadSharedGearUse(ctx context.Context, q Querier, userID, primaryID, sourceID string) (sharedGearUse, error) {
	var s sharedGearUse
	rows, err := q.Query(ctx, `
 WITH own AS (
  SELECT g.*, a.parent_id FROM activity_gear_assignments g JOIN activities a ON a.id=g.activity_id
   WHERE g.user_id=$1 AND g.gear_id IN ($2,$3)
 )
 SELECT s.activity_id::text, (SELECT count(DISTINCT x.gear_id)>1 AND (
   count(DISTINCT x.slot_key)>1 OR count(DISTINCT x.quantity)>1 OR count(DISTINCT NULLIF(x.attributes,'{}'::jsonb))>1 OR
   count(DISTINCT x.start_offset_s)>1 OR count(DISTINCT x.end_offset_s)>1 OR COALESCE(max(x.start_offset_s)>max(x.end_offset_s),false) OR
   count(DISTINCT x.distance_m_override)>1 OR count(DISTINCT x.moving_time_s_override)>1)
  FROM own x WHERE x.activity_id=s.activity_id)
 FROM (SELECT DISTINCT activity_id,parent_id FROM own WHERE gear_id=$3) s
 WHERE EXISTS(SELECT FROM own p WHERE p.gear_id=$2 AND
  (p.activity_id=s.activity_id OR p.activity_id=s.parent_id OR p.parent_id=s.activity_id))
 ORDER BY s.activity_id`, userID, primaryID, sourceID)
	if err != nil {
		return s, fmt.Errorf("merge gear: shared activities: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var conflict bool
		if err := rows.Scan(&id, &conflict); err != nil {
			return s, fmt.Errorf("merge gear: shared activities: %w", err)
		}
		s.activities = append(s.activities, id)
		if conflict {
			s.conflicting = append(s.conflicting, id)
		}
	}
	return s, rows.Err()
}
