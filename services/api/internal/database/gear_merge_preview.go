package database

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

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

// GearMergePreview is a merge outside the workshop journal. Digest confirms
// exactly these consequences.
type GearMergePreview struct {
	MergeSummary
	Conflicts        []string           `json:"conflicts"`
	ConflictingRules []GearMergeRuleRef `json:"conflictingRules,omitempty"`
	// RevokedDeliveryRules lists equipment usage rules whose confirmed
	// delivery of notifications and webhooks the merge revokes.
	RevokedDeliveryRules []GearMergeRuleRef `json:"revokedDeliveryRules"`
	Digest               string             `json:"digest,omitempty"`
}

// errGearMergePreviewed rolls a previewed merge back.
var errGearMergePreviewed = errors.New("gear merge previewed")

// describe records both items and what moves, before anything changes. It
// returns a fingerprint of all rows the merge touches.
func (p *GearMergePreview) describe(ctx context.Context, tx pgx.Tx, userID, primaryID, secondaryID string, shared sharedGearUse) (string, error) {
	for id, record := range map[string]*MergeRecord{primaryID: &p.Primary, secondaryID: &p.Source} {
		record.Target = workshopGear(id)
		// The stored totals are what the user sees now. They can include
		// usage without activities.
		var distance, gain, loss *float64
		var moving, elapsed, uses *int64
		if err := tx.QueryRow(ctx, `SELECT name,COALESCE(brand,''),COALESCE(model,''),type,total_distance_m,total_moving_time_s,total_time_s,
 total_elevation_gain_m,total_elevation_loss_m,total_activities FROM gear WHERE user_id=$1 AND id=$2`, userID, id).Scan(
			&record.Name, &record.Brand, &record.Model, &record.TypeKey, &distance, &moving, &elapsed, &gain, &loss, &uses); err != nil {
			return "", fmt.Errorf("merge gear: read item: %w", err)
		}
		record.Totals = map[workshop.Metric]workshop.Counter{
			workshop.DistanceM: storedCounter(distance), workshop.ElevationGainM: storedCounter(gain), workshop.ElevationLossM: storedCounter(loss),
			workshop.MovingTimeS: storedCounter(moving), workshop.ElapsedTimeS: storedCounter(elapsed), workshop.Uses: storedCounter(uses),
		}
		usage, err := gearUsage(ctx, tx, userID, id)
		if err != nil {
			return "", err
		}
		record.LastUsedAt = usage.LastUsedAt
	}
	p.SharedActivities = len(shared.activities)

	var activities, documents, parts, maintenance, tasks, costs, setups, rotations int
	if err := tx.QueryRow(ctx, `SELECT
 (SELECT count(DISTINCT activity_id) FROM activity_gear_assignments WHERE user_id=$1 AND gear_id=$2),
 (SELECT count(*) FROM gear_documents WHERE user_id=$1 AND gear_id=$2),
 (SELECT count(*) FROM gear_components WHERE user_id=$1 AND gear_id=$2),
 (SELECT count(*) FROM gear_service_events e JOIN gear_components c ON c.id=e.component_id WHERE c.user_id=$1 AND c.gear_id=$2),
 (SELECT count(*) FROM gear_service_intervals i JOIN gear_components c ON c.id=i.component_id WHERE c.user_id=$1 AND c.gear_id=$2),
 (SELECT count(*) FROM gear WHERE user_id=$1 AND id=$2 AND purchase_price IS NOT NULL),
 (SELECT count(*) FROM bike_setups WHERE gear_id=$2),
 (SELECT count(*) FROM chain_rotation_groups WHERE user_id=$1 AND gear_id=$2)`, userID, secondaryID).Scan(
		&activities, &documents, &parts, &maintenance, &tasks, &costs, &setups, &rotations); err != nil {
		return "", fmt.Errorf("merge gear: count references: %w", err)
	}
	p.Moved = map[string]int{"activities": activities, "documents": documents, "parts": parts, "maintenance": maintenance,
		"tasks": tasks, "costs": costs, "setups": setups, "rotations": rotations}

	ids := []string{primaryID, secondaryID}
	var tables []string
	for i, m := range slices.Concat([]gearMergeMove{{table: "gear", column: "id"}}, gearMergeMoves) {
		tables = append(tables, fmt.Sprintf(`SELECT %d n, '%[2]s.%[3]s=' || COALESCE(md5(string_agg(md5(r), '' ORDER BY md5(r))), '') hash
 FROM (SELECT to_jsonb(t)::text r FROM %[2]s t WHERE %[3]s = ANY($1::uuid[])) s`, i, m.table, m.column))
	}
	rows, err := tx.Query(ctx, `SELECT hash FROM (`+strings.Join(tables, " UNION ALL ")+`) q ORDER BY n`, ids)
	if err != nil {
		return "", fmt.Errorf("merge gear: read records: %w", err)
	}
	state, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return "", fmt.Errorf("merge gear: read records: %w", err)
	}
	return workshopDigest(state)
}

// conclude records the usage of the merged item and the digest of the merge.
func (p *GearMergePreview) conclude(ctx context.Context, tx pgx.Tx, userID, primaryID, state string) error {
	usage, err := gearUsage(ctx, tx, userID, primaryID)
	if err != nil {
		return err
	}
	p.Result = &usage
	p.Digest, err = workshopDigest(state, p)
	return err
}

func storedCounter[T int64 | float64](v *T) workshop.Counter {
	c := workshop.Counter{Source: workshop.FromActivities, Complete: true, Certainty: workshop.CertaintyExact}
	if v != nil {
		c.Value, c.Minimum = float64(*v), float64(*v)
	}
	return c
}

// gearUsage counts the recorded activities of one item.
func gearUsage(ctx context.Context, q Querier, userID, gearID string) (MergeUsage, error) {
	rows, err := loadWorkshopAssignments(ctx, q, userID, []string{gearID})
	if err != nil {
		return MergeUsage{}, err
	}
	return assignedUsage(rows, gearID)
}

// assignedUsage is gearUsage for the loaded assignments of the item. An
// activity with several roles of the item counts once.
func assignedUsage(rows []workshop.Assignment, gearID string) (MergeUsage, error) {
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
