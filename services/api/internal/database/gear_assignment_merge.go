package database

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"
)

// GearAssignmentConflict contains only values of the owned gear being edited.
// Keep values out of the error string because callers may log it.
type GearAssignmentConflict struct {
	GearID string
	Field  string
	Values []string
}

func (*GearAssignmentConflict) Error() string { return "conflicting gear assignment values" }

// mergeGearAssignmentsTx keeps one assignment and combines compatible usage
// evidence. All callers hold the activity lock and roll back on conflict.
func mergeGearAssignmentsTx(ctx context.Context, tx Querier, userID, activityID, gearID, keepID string) error {
	var fields map[string][]json.RawMessage
	err := tx.QueryRow(ctx, `
 WITH assignments AS (
  SELECT * FROM activity_gear_assignments
  WHERE user_id=$1 AND activity_id=$2 AND gear_id=$3 FOR UPDATE
 ), vals AS (
  SELECT key, jsonb_agg(DISTINCT value ORDER BY value) AS choices
  FROM assignments a CROSS JOIN LATERAL jsonb_each(jsonb_build_object(
   'slot_key',a.slot_key, 'quantity',a.quantity, 'attributes',NULLIF(a.attributes,'{}'::jsonb),
   'start_offset_s',a.start_offset_s, 'end_offset_s',a.end_offset_s,
   'distance_m_override',a.distance_m_override, 'moving_time_s_override',a.moving_time_s_override)) v
  WHERE value <> 'null'::jsonb AND (SELECT count(*) FROM assignments)>1 GROUP BY key
 )
 SELECT jsonb_object_agg(key,choices) FROM vals`, userID, activityID, gearID).Scan(&fields)
	if err != nil {
		return fmt.Errorf("read assignment values: %w", err)
	}
	if len(fields) == 0 {
		return nil
	}
	merged := make(map[string]json.RawMessage, len(fields))
	for _, key := range slices.Sorted(maps.Keys(fields)) {
		values := fields[key]
		if len(values) > 1 {
			conflict := &GearAssignmentConflict{GearID: gearID, Field: key}
			if key != "attributes" && key != "slot_key" {
				for _, v := range values {
					conflict.Values = append(conflict.Values, string(v))
				}
			}
			return conflict
		}
		merged[key] = values[0]
	}
	if err := checkAssignmentOffsets(gearID, merged); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `
 UPDATE activity_gear_assignments a SET
  (slot_key,quantity,attributes,start_offset_s,end_offset_s,distance_m_override,moving_time_s_override,updated_at)=
  (SELECT m.slot_key,m.quantity,m.attributes,m.start_offset_s,m.end_offset_s,m.distance_m_override,m.moving_time_s_override,now()
   FROM jsonb_populate_record(a,$5::jsonb) m)
 WHERE a.user_id=$1 AND a.activity_id=$2 AND a.gear_id=$3 AND a.id=$4`, userID, activityID, gearID, keepID, merged)
	if err != nil {
		return fmt.Errorf("combine assignment values: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return ErrNotFound
	}
	_, err = tx.Exec(ctx, `DELETE FROM activity_gear_assignments WHERE user_id=$1 AND activity_id=$2 AND gear_id=$3 AND id<>$4`, userID, activityID, gearID, keepID)
	return err
}

// Only duplicate targets require per-item reconciliation. Ordinary batches
// keep a constant number of queries regardless of activity count.
func mergeDuplicateTargetsTx(ctx context.Context, tx pgx.Tx, userID, gearID string, activityIDs []string) (bool, error) {
	rows, err := tx.Query(ctx, `SELECT activity_id::text, (array_agg(id ORDER BY (role_key='primary') DESC, created_at,id))[1]::text
 FROM activity_gear_assignments WHERE user_id=$1 AND gear_id=$2 AND activity_id=ANY($3::uuid[])
 GROUP BY activity_id HAVING count(*)>1 ORDER BY activity_id`, userID, gearID, activityIDs)
	if err != nil {
		return false, err
	}
	type target struct{ Activity, Keep string }
	targets, err := pgx.CollectRows(rows, pgx.RowToStructByPos[target])
	if err != nil {
		return false, err
	}
	for _, t := range targets {
		if err := mergeGearAssignmentsTx(ctx, tx, userID, t.Activity, gearID, t.Keep); err != nil {
			return false, err
		}
	}
	return len(targets) > 0, nil
}

func checkAssignmentOffsets(gearID string, fields map[string]json.RawMessage) error {
	start, end := fields["start_offset_s"], fields["end_offset_s"]
	if start == nil || end == nil {
		return nil
	}
	var from, to int
	if err := json.Unmarshal(start, &from); err != nil {
		return err
	}
	if err := json.Unmarshal(end, &to); err != nil {
		return err
	}
	if from > to {
		return &GearAssignmentConflict{GearID: gearID, Field: "interval", Values: []string{string(start), string(end)}}
	}
	return nil
}
