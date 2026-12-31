package database

import (
	"context"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5"
)

// GetActivitiesAsMapBatch loads one user's rule inputs for a chunk. Missing
// activities and IDs belonging to another user are absent from the result.
func (db *DB) GetActivitiesAsMapBatch(ctx context.Context, userID string, activityIDs []string) (map[string]map[string]any, error) {
	return getActivitiesAsMapBatch(ctx, db.Pool, userID, activityIDs, true)
}

// PreviewRuleInputs uses the caller's transaction and RLS context. Without
// includeGear it reads only activity data, for rules independent of gear.
func PreviewRuleInputs(ctx context.Context, tx pgx.Tx, userID string, ids []string, includeGear bool) (map[string]map[string]any, error) {
	return getActivitiesAsMapBatch(ctx, tx, userID, ids, includeGear)
}

func getActivitiesAsMapBatch(ctx context.Context, q dbQueryer, userID string, ids []string, includeGear bool) (map[string]map[string]any, error) {
	if userID == "" {
		return nil, ErrNotFound
	}
	inputs := make(map[string]map[string]any, len(ids))
	if len(ids) == 0 {
		return inputs, nil
	}
	rows, err := q.Query(ctx, activityRuleMapSQL(includeGear)+`
		WHERE a.user_id = $1 AND a.id = ANY($2::uuid[])`, userID, ids)
	if err != nil {
		return nil, fmt.Errorf("load activity rule inputs: %w", err)
	}
	defer rows.Close()
	ownedIDs := make([]string, 0, len(ids))
	for rows.Next() {
		input, err := scanActivityRuleMap(rows)
		if err != nil {
			return nil, err
		}
		if !includeGear {
			delete(input.fields, "gear_id")
			delete(input.fields, "gear_name")
		}
		inputs[input.id] = input.fields
		ownedIDs = append(ownedIDs, input.id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(ownedIDs) > 0 {
		if err := loadRuleInputMetadata(ctx, q, userID, ownedIDs, inputs); err != nil {
			return nil, err
		}
	}
	return inputs, nil
}

// LeaveLiftsOutOfClimbs corrects the climb fields of the rule inputs of
// activities with lifts: they count the stored climbs, which contain those
// ridden in a lift. It reads the recording of each of these activities, so only
// rules that use such a field call it. It reads nothing of another user.
func LeaveLiftsOutOfClimbs(ctx context.Context, q Querier, userID string, inputs map[string]map[string]any) error {
	given := activitiesWithLiftsAndClimbs(inputs)
	if len(given) == 0 {
		return nil
	}
	// The ID of an input can come from a request, in any notation of a UUID.
	rows, err := q.Query(ctx, `
		SELECT g.id, a.id::text
		FROM unnest($2::text[]) g(id)
		JOIN public.activities a ON a.id = g.id::uuid
		WHERE a.user_id = $1`, userID, given)
	if err != nil {
		return fmt.Errorf("load climbs of rule inputs: %w", err)
	}
	stored := make(map[string]string, len(given))
	ids := make([]string, 0, len(given))
	var id, storedID string
	if _, err := pgx.ForEachRow(rows, []any{&id, &storedID}, func() error {
		stored[id] = storedID
		ids = append(ids, storedID)
		return nil
	}); err != nil {
		return fmt.Errorf("load climbs of rule inputs: %w", err)
	}
	own, err := loadOwnClimbs(ctx, q, ids)
	if err != nil {
		return fmt.Errorf("load climbs of rule inputs: %w", err)
	}
	for id, storedID := range stored {
		var highest *int
		hasHC := false
		for _, climb := range own[storedID] {
			hasHC = hasHC || climb.Category == "HC"
			if category, err := strconv.Atoi(climb.Category); err == nil && (highest == nil || category < *highest) {
				highest = &category
			}
		}
		inputs[id]["climb_count"] = len(own[storedID])
		inputs[id]["climb_category_max"] = ruleValue(highest)
		inputs[id]["has_hc_climb"] = hasHC
	}
	return nil
}

func activitiesWithLiftsAndClimbs(inputs map[string]map[string]any) (ids []string) {
	for id, input := range inputs {
		if lifts, _ := input["lift_count"].(int); lifts > 0 && input["climb_count"] != 0 {
			ids = append(ids, id)
		}
	}
	return ids
}

// Publish a source only after reading all of its rows. An unavailable source
// stays absent, while a successful query with no data yields empty slices.
func loadRuleInputMetadata(ctx context.Context, q dbQueryer, userID string, ids []string, inputs map[string]map[string]any) error {
	if err := withOptionalSavepoint(ctx, q, func(sq dbQueryer) error {
		rows, err := sq.Query(ctx, `
			SELECT a.id::text,
			       ARRAY(SELECT DISTINCT kind FROM activity_sensors s, unnest(s.all_device_types) kind
			             WHERE s.activity_id = a.id AND kind IS NOT NULL ORDER BY kind),
			       ARRAY(SELECT DISTINCT used.device_id::text FROM (`+sensorUsesSQL()+`) used
			             WHERE used.activity_id = a.id ORDER BY used.device_id::text)
			FROM unnest($1::uuid[]) AS a(id)`, ids)
		if err != nil {
			return err
		}
		defer rows.Close()
		type sensors struct{ types, devices []string }
		byActivity := make(map[string]sensors)
		for rows.Next() {
			var id string
			var s sensors
			if err := rows.Scan(&id, &s.types, &s.devices); err != nil {
				return err
			}
			byActivity[id] = s
		}
		if err := rows.Err(); err != nil {
			return err
		}
		for id, input := range inputs {
			s := byActivity[id]
			input["has_sensor_type"] = s.types
			input["sensor_types"] = s.types
			input["sensor_device_ids"] = s.devices
		}
		return nil
	}); err != nil {
		return fmt.Errorf("load rule sensors: %w", err)
	}
	return withOptionalSavepoint(ctx, q, func(sq dbQueryer) error {
		efforts, err := getRuleSegmentEfforts(ctx, sq, userID, ids)
		if err != nil {
			return err
		}
		for id, input := range inputs {
			list := efforts[id]
			if list == nil {
				list = []map[string]any{}
			}
			input["segment_efforts"] = list
		}
		return nil
	})
}

// getRuleSegmentEfforts ranks each effort among those of the user that count.
// Equal times share a position, with gaps matching the number of strictly
// faster efforts.
//
// The efforts of the activity itself always take part, and those of the other
// recordings of its group never do. Otherwise a rule that leaves out the best
// time would change its own input, and the activity would count again the next
// time. Legs of the same multisport activity compare with each other, whatever
// the other recordings of the group have. The hidden source of a fused activity
// belongs to no group here: it compares with the result as well.
func getRuleSegmentEfforts(ctx context.Context, q dbQueryer, userID string, ids []string) (map[string][]map[string]any, error) {
	rows, err := q.Query(ctx, `
		WITH chunk_segments AS (
			SELECT DISTINCT segment_id
			FROM segment_efforts
			WHERE user_id = $1 AND activity_id = ANY($2::uuid[]) AND superseded_at IS NULL
		), efforts AS (
			SELECT se.activity_id, se.segment_id, se.elapsed_time_s, se.started_at, se.id,
			       counting.outing_id, counting.top_id,
			       `+effortCountsSQL("")+` AS counts,
			       `+distinctCountingEffortSQL("")+` AS counts_in_top,
			       `+distinctEffortSQL+` AS is_distinct
			FROM segment_efforts se
			JOIN chunk_segments cs ON cs.segment_id = se.segment_id`+effortCountingJoin+`
			WHERE se.user_id = $1 AND se.superseded_at IS NULL
		), ranked AS (
			SELECT activity_id, segment_id, elapsed_time_s, started_at, id,
			       1 + COUNT(*) FILTER (WHERE counts) OVER (PARTITION BY segment_id `+fasterEffortsFrame+`)
			         - COUNT(*) FILTER (WHERE counts) OVER (PARTITION BY segment_id, outing_id `+fasterEffortsFrame+`)
			         + COUNT(*) FILTER (WHERE counts_in_top) OVER (PARTITION BY segment_id, outing_id, top_id `+fasterEffortsFrame+`)
			         + COALESCE(SUM(is_distinct::int - counts_in_top::int) OVER (PARTITION BY segment_id, activity_id `+fasterEffortsFrame+`), 0) AS position
			FROM efforts
		)
		SELECT activity_id, segment_id, elapsed_time_s, position
		FROM ranked
		WHERE activity_id = ANY($2::uuid[])
		ORDER BY activity_id, started_at, id`, userID, ids)
	if err != nil {
		return nil, fmt.Errorf("load rule segment efforts: %w", err)
	}
	defer rows.Close()
	efforts := make(map[string][]map[string]any)
	for rows.Next() {
		var activityID, segmentID string
		var elapsed, rank int
		if err := rows.Scan(&activityID, &segmentID, &elapsed, &rank); err != nil {
			return nil, err
		}
		efforts[activityID] = append(efforts[activityID], map[string]any{
			"segment_id": segmentID, "elapsed_time_s": elapsed, "rank": rank,
		})
	}
	return efforts, rows.Err()
}

// fasterEffortsFrame limits a window to the strictly faster efforts.
const fasterEffortsFrame = `ORDER BY elapsed_time_s RANGE BETWEEN UNBOUNDED PRECEDING AND 1 PRECEDING`
