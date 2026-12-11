package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// Bulk value actions: one value_bulk lease job per user carries out one
// action over the open value items of many activities. Every item goes
// through the same write path as the single-activity value decision API.

// ValueBulkAction is the action of a value_bulk job.
type ValueBulkAction string

const (
	// ValueBulkAcknowledge confirms the open automatic corrections:
	// decisions of origin auto or device_rule.
	ValueBulkAcknowledge ValueBulkAction = "acknowledge"
	// ValueBulkApplySuggested applies the suggested source of each open
	// hint as a user decision.
	ValueBulkApplySuggested ValueBulkAction = "apply_suggested"
	// ValueBulkIgnore keeps the imported value of each open hint: a user
	// decision file.
	ValueBulkIgnore ValueBulkAction = "ignore"
	// ValueBulkRevertAuto takes back every automatic correction (origin
	// auto, open or acknowledged; UserDecision.Revert): the file value
	// applies and the finding stays open as a hint. A device_rule decision
	// stays with its rule.
	ValueBulkRevertAuto ValueBulkAction = "revert_auto"
)

// ValueBulkActions are the known actions.
var ValueBulkActions = []ValueBulkAction{
	ValueBulkAcknowledge, ValueBulkApplySuggested, ValueBulkIgnore, ValueBulkRevertAuto,
}

// MaxValueBulkActivityIDs caps the explicit activity list of a bulk
// request.
const MaxValueBulkActivityIDs = 5000

// valueBulkFallbackSQL excludes availability fallbacks (isValueFallbackReason):
// they keep their own single-activity actions.
var valueBulkFallbackSQL = fmt.Sprintf(`COALESCE(d.reason_code, '') NOT IN ('%s', '%s')`,
	valueReasonSourceUnavailable, valueReasonDEMUnavailable)

// valueBulkPredicates select the decision rows (alias d) an action acts on.
// ValueBulkRow.Selected is the same predicate on a re-read row; keep both
// in step. A user decision is never selected.
var valueBulkPredicates = map[ValueBulkAction]string{
	ValueBulkAcknowledge: `d.review_state = 'open' AND d.origin IN ('auto', 'device_rule') AND ` + valueBulkFallbackSQL,
	// An open hint: a shown hint without a decision.
	ValueBulkApplySuggested: `d.review_state = 'open' AND d.source IS NULL`,
	ValueBulkIgnore:         `d.review_state = 'open' AND d.source IS NULL`,
	ValueBulkRevertAuto:     `d.origin = 'auto' AND ` + valueBulkFallbackSQL,
}

// valueBulkScopeSQL limits the decision rows (alias d) to the selected
// activities ($3, NULL selects every row of the user) and their hidden parts
// (valueReviewPartsSQL): the list shows an activity whose open item sits on a
// hidden part, so selecting it acts on that item.
var valueBulkScopeSQL = `($3::uuid[] IS NULL OR d.activity_id IN (
		SELECT part.id FROM unnest($3::uuid[]) AS sel(id),
		LATERAL (` + valueReviewPartsSQL("sel.id", "$1::uuid") + `) part))`

// ValueBulkSelection is what a value_bulk job acts on: the user's decision
// rows of Metrics that match Action, limited to ActivityIDs and the parts
// hidden under them when set.
type ValueBulkSelection struct {
	UserID      string
	Action      ValueBulkAction
	Metrics     []valuecheck.Metric
	ActivityIDs []string
}

func (s ValueBulkSelection) args() (predicate string, metrics []string, ids []string, err error) {
	predicate, ok := valueBulkPredicates[s.Action]
	if !ok {
		return "", nil, nil, fmt.Errorf("unknown value bulk action %q", s.Action)
	}
	if len(s.Metrics) == 0 {
		return "", nil, nil, errors.New("value bulk selection without metrics")
	}
	metrics = make([]string, len(s.Metrics))
	for i, m := range s.Metrics {
		metrics[i] = string(m)
	}
	if len(s.ActivityIDs) > 0 {
		ids = s.ActivityIDs
	}
	return predicate, metrics, ids, nil
}

// CountValueBulkActivities counts the activities with at least one row the
// selection acts on.
func (db *DB) CountValueBulkActivities(ctx context.Context, s ValueBulkSelection) (int64, error) {
	pred, metrics, ids, err := s.args()
	if err != nil {
		return 0, err
	}
	var n int64
	if err := db.Pool.QueryRow(ctx, `
		SELECT count(DISTINCT d.activity_id) FROM activity_value_decisions d
		WHERE d.user_id = $1::uuid
		  AND d.metric = ANY($2::text[])
		  AND `+valueBulkScopeSQL+`
		  AND `+pred, s.UserID, metrics, ids).Scan(&n); err != nil {
		return 0, fmt.Errorf("count value bulk activities: %w", err)
	}
	return n, nil
}

// ValueBulkBatchItem is an activity of a batch with the metrics whose rows
// matched the selection when the batch was listed.
type ValueBulkBatchItem struct {
	ActivityID string
	Metrics    []valuecheck.Metric
}

// ValueBulkBatch lists up to limit activities after cursor (in id order)
// with rows the selection acts on. The selection is evaluated again for
// every batch instead of storing an id list, so an item already carried out
// is not listed again.
func (db *DB) ValueBulkBatch(ctx context.Context, s ValueBulkSelection, cursor string, limit int) ([]ValueBulkBatchItem, error) {
	pred, metrics, ids, err := s.args()
	if err != nil {
		return nil, err
	}
	rows, err := db.Pool.Query(ctx, `
		SELECT d.activity_id::text, array_agg(d.metric)
		FROM activity_value_decisions d
		WHERE d.user_id = $1::uuid
		  AND d.metric = ANY($2::text[])
		  AND `+valueBulkScopeSQL+`
		  AND ($4 = '' OR d.activity_id > NULLIF($4, '')::uuid)
		  AND `+pred+`
		GROUP BY d.activity_id
		ORDER BY d.activity_id
		LIMIT $5`, s.UserID, metrics, ids, cursor, limit)
	if err != nil {
		return nil, fmt.Errorf("list value bulk batch: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (ValueBulkBatchItem, error) {
		var it ValueBulkBatchItem
		var ms []string
		if err := row.Scan(&it.ActivityID, &ms); err != nil {
			return it, err
		}
		// valueMetrics order, so the items of an activity run in a fixed
		// order.
		for _, m := range valueMetrics {
			for _, got := range ms {
				if got == string(m) {
					it.Metrics = append(it.Metrics, m)
				}
			}
		}
		return it, nil
	})
	if err != nil {
		return nil, fmt.Errorf("list value bulk batch: %w", err)
	}
	return out, nil
}

// ValueBulkRow is the stored state of one metric of an activity as a bulk
// item reads it again right before its write.
type ValueBulkRow struct {
	Exists     bool
	Source     valuecheck.Source
	Origin     valuecheck.DecisionOrigin
	ReviewOpen bool
	Fallback   bool
	Version    int
}

// Selected reports whether action acts on the row (valueBulkPredicates).
func (r ValueBulkRow) Selected(action ValueBulkAction) bool {
	if !r.Exists || r.Fallback {
		return false
	}
	switch action {
	case ValueBulkAcknowledge:
		return r.ReviewOpen && (r.Origin == valuecheck.OriginAuto || r.Origin == valuecheck.OriginDeviceRule)
	case ValueBulkApplySuggested, ValueBulkIgnore:
		return r.ReviewOpen && r.Source == ""
	case ValueBulkRevertAuto:
		return r.Origin == valuecheck.OriginAuto
	}
	return false
}

// ValueBulkRows reads the decision rows of one of the user's activities
// (no row: Exists false).
func (db *DB) ValueBulkRows(ctx context.Context, userID, activityID string) (map[valuecheck.Metric]ValueBulkRow, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT metric, COALESCE(source, ''), COALESCE(origin, ''), review_state IS NOT DISTINCT FROM 'open',
		       COALESCE(reason_code, ''), version
		FROM activity_value_decisions
		WHERE activity_id = $1 AND user_id = $2`, activityID, userID)
	if err != nil {
		return nil, fmt.Errorf("read value bulk rows: %w", err)
	}
	defer rows.Close()
	out := map[valuecheck.Metric]ValueBulkRow{}
	for rows.Next() {
		var m, src, origin, reason string
		r := ValueBulkRow{Exists: true}
		if err := rows.Scan(&m, &src, &origin, &r.ReviewOpen, &reason, &r.Version); err != nil {
			return nil, fmt.Errorf("read value bulk rows: %w", err)
		}
		r.Source = valuecheck.Source(src)
		r.Origin = valuecheck.DecisionOrigin(origin)
		r.Fallback = r.Source != "" && isValueFallbackReason(reason)
		out[valuecheck.Metric(m)] = r
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read value bulk rows: %w", err)
	}
	return out, nil
}

// CountOwnedActivities returns how many of ids are activities of userID
// (ids must be distinct).
func (db *DB) CountOwnedActivities(ctx context.Context, userID string, ids []string) (int, error) {
	var n int
	if err := db.Pool.QueryRow(ctx, `
		SELECT count(*) FROM activities WHERE user_id = $1::uuid AND id = ANY($2::uuid[])`,
		userID, ids).Scan(&n); err != nil {
		return 0, fmt.Errorf("count owned activities: %w", err)
	}
	return n, nil
}

// ValueBulkJobParams are the run_params of a value_bulk job. Without
// ActivityIDs the job acts on all of the user's matching rows; the
// selection is evaluated per batch, so no id list is stored.
type ValueBulkJobParams struct {
	// UserID must equal the job's user.
	UserID      string              `json:"user_id"`
	Action      ValueBulkAction     `json:"action"`
	Metrics     []valuecheck.Metric `json:"metrics"`
	ActivityIDs []string            `json:"activity_ids,omitempty"`
}

// ValueBulkJobCounts are stored in the job's metadata. Processed counts
// activities; Changed, Queued, Skipped and Errors count metric items (one
// metric of one activity).
//
// The counts are kept with the cursor, after every batch and while an item
// runs. A takeover after a crash repeats the activities after the stored
// cursor: an item written before the crash then no longer matches the
// selection and is not counted again, or counts as skipped when its
// activity is listed again for another metric. The end state is exact;
// the counts are a progress report.
type ValueBulkJobCounts struct {
	Action    ValueBulkAction `json:"action"`
	Processed int64           `json:"processed"`
	// Changed: written at once.
	Changed int64 `json:"changed"`
	// Queued: recorded as a value transition that the value_transition job
	// carries out (a re-read of the original file, the switch back from the
	// elevation model).
	Queued int64 `json:"queued"`
	// Skipped: no longer matched when re-read, nothing to apply, or refused
	// for a reason the item does not control (a changed version, a source
	// gone meanwhile, a split in progress).
	Skipped int64 `json:"skipped"`
	// Errors: the write failed.
	Errors int64 `json:"errors"`
}

type valueBulkJobMetadata struct {
	ValueBulk *ValueBulkJobCounts `json:"value_bulk,omitempty"`
}

// MarshalValueBulkMetadata returns the job metadata for counts.
func MarshalValueBulkMetadata(c ValueBulkJobCounts) []byte {
	b, _ := json.Marshal(valueBulkJobMetadata{ValueBulk: &c})
	return b
}

// ValueBulkCountsFromMetadata reads the counts a value_bulk job stored in
// its metadata; ok is false when there are none.
func ValueBulkCountsFromMetadata(metadata []byte) (ValueBulkJobCounts, bool, error) {
	if len(metadata) == 0 {
		return ValueBulkJobCounts{}, false, nil
	}
	var m valueBulkJobMetadata
	if err := json.Unmarshal(metadata, &m); err != nil {
		return ValueBulkJobCounts{}, false, err
	}
	if m.ValueBulk == nil {
		return ValueBulkJobCounts{}, false, nil
	}
	return *m.ValueBulk, true, nil
}
