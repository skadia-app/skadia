package database

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// GetActivitiesAsMapBatch loads one user's rule inputs for a chunk. Missing
// activities and IDs belonging to another user are absent from the result.
func (db *DB) GetActivitiesAsMapBatch(ctx context.Context, userID string, activityIDs []string) (map[string]map[string]any, error) {
	return getActivitiesAsMapBatch(ctx, db.Pool, userID, activityIDs)
}

// GetActivitiesAsMapBatchTx uses the caller's transaction and RLS context.
func (db *DB) GetActivitiesAsMapBatchTx(ctx context.Context, tx pgx.Tx, userID string, activityIDs []string) (map[string]map[string]any, error) {
	return getActivitiesAsMapBatch(ctx, tx, userID, activityIDs)
}

func getActivitiesAsMapBatch(ctx context.Context, q dbQueryer, userID string, ids []string) (map[string]map[string]any, error) {
	if userID == "" {
		return nil, ErrNotFound
	}
	inputs := make(map[string]map[string]any, len(ids))
	if len(ids) == 0 {
		return inputs, nil
	}
	rows, err := q.Query(ctx, activityRuleMapSQL+`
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

// Publish a source only after reading all of its rows. An unavailable source
// stays absent, while a successful query with no data yields empty slices.
func loadRuleInputMetadata(ctx context.Context, q dbQueryer, userID string, ids []string, inputs map[string]map[string]any) error {
	if err := withOptionalSavepoint(ctx, q, func(sq dbQueryer) error {
		rows, err := sq.Query(ctx, `
			SELECT s.activity_id,
			       COALESCE(array_agg(DISTINCT kind ORDER BY kind) FILTER (WHERE kind IS NOT NULL), '{}'),
			       COALESCE(array_agg(DISTINCT s.device_id::text ORDER BY s.device_id::text)
			           FILTER (WHERE s.device_id IS NOT NULL), '{}')
			FROM activity_sensors s
			LEFT JOIN LATERAL unnest(s.all_device_types) AS sensor(kind) ON true
			WHERE s.activity_id = ANY($1::uuid[])
			GROUP BY s.activity_id`, ids)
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
			s, ok := byActivity[id]
			if !ok {
				s = sensors{[]string{}, []string{}}
			}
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

// Rank before filtering to the chunk. Ties share the same position, with
// gaps matching the number of strictly faster efforts.
func getRuleSegmentEfforts(ctx context.Context, q dbQueryer, userID string, ids []string) (map[string][]map[string]any, error) {
	rows, err := q.Query(ctx, `
		WITH chunk_segments AS (
			SELECT DISTINCT segment_id
			FROM segment_efforts
			WHERE user_id = $1 AND activity_id = ANY($2::uuid[]) AND superseded_at IS NULL
		), ranked AS (
			SELECT se.activity_id, se.segment_id, se.elapsed_time_s, se.started_at, se.id,
			       rank() OVER (PARTITION BY se.segment_id ORDER BY se.elapsed_time_s) AS position
			FROM segment_efforts se
			JOIN chunk_segments cs ON cs.segment_id = se.segment_id
			WHERE se.user_id = $1 AND se.superseded_at IS NULL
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
