package database

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// hasFusionReplayOrigin consults the owner-scoped audit row written in the
// fusion transaction. Unlike a FIT marker or donor identity, this records
// that the activity itself is a fusion. The audit survives source deletion.
func hasFusionReplayOrigin(ctx context.Context, q Querier, userID, activityID string) (bool, error) {
	var fusion bool
	if err := q.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM activity_edits WHERE activity_id=$1 AND user_id=$2 AND edit_type='fusion_merge'
	)`, activityID, userID).Scan(&fusion); err != nil {
		return false, fmt.Errorf("read fusion replay origin: %w", err)
	}
	return fusion, nil
}

// FusionFITReplayChanges lists populated metrics that the parser update
// would clear, or whose chosen session values would change. Callers must
// hold the activity postprocess lock through validation and attachment.
// Compare in the row's storage types so the same REAL value is not mistaken
// for a change solely because the parser represented it in float64.
func (db *DB) FusionFITReplayChanges(ctx context.Context, userID, activityID string, data *model.ActivityData, sessionColumns []string) ([]string, error) {
	keepOrigin, err := hasFusionReplayOrigin(ctx, db.Pool, userID, activityID)
	if err != nil {
		return nil, err
	}
	nulls, session := parserMetricProjection(data, parserMetricsOptions{
		includeSportAndModifiers: true,
		keepFusionOrigin:         keepOrigin,
	}, sessionColumns)
	projected, err := json.Marshal(session)
	if err != nil {
		return nil, fmt.Errorf("encode proposed fusion session metrics: %w", err)
	}
	rows, err := db.Pool.Query(ctx, `WITH candidate AS (
		SELECT to_jsonb(jsonb_populate_record(NULL::activities, $4::jsonb)) AS fields
	)
	SELECT field.key
	FROM activities a CROSS JOIN candidate
	CROSS JOIN LATERAL jsonb_each(to_jsonb(a)) AS field(key, value)
	WHERE a.id=$1 AND a.user_id=$2 AND field.value <> 'null'::jsonb
	  AND (field.key=ANY($3::text[]) OR ($4::jsonb ? field.key AND field.value IS DISTINCT FROM (candidate.fields -> field.key)))
	ORDER BY field.key`, activityID, userID, nulls, projected)
	if err != nil {
		return nil, fmt.Errorf("check fusion replay metrics: %w", err)
	}
	defer rows.Close()
	var changed []string
	for rows.Next() {
		var column string
		if err := rows.Scan(&column); err != nil {
			return nil, err
		}
		changed = append(changed, column)
	}
	return changed, rows.Err()
}

func parserMetricProjection(data *model.ActivityData, opts parserMetricsOptions, sessionColumns []string) (nulls []string, session map[string]any) {
	session = make(map[string]any)
	b := newSetBuilder(2)
	b.onSet = func(column string, value any) {
		if parserMetricIsNull(value) {
			nulls = append(nulls, column)
		} else if slices.Contains(sessionColumns, column) {
			session[column] = value
		}
	}
	setActivityParserMetrics(b, data, opts)
	return nulls, session
}

func parserMetricIsNull(value any) bool {
	if value == nil {
		return true
	}
	v := reflect.ValueOf(value)
	switch v.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Map, reflect.Interface:
		return v.IsNil()
	}
	return false
}
