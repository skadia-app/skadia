package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// totalsActivity is the activity row as ApplyActivityTotalsTx reads it.
type totalsActivity struct {
	UserID, ParentID   string
	IsParent           bool
	RecordingDeviceID  string
	OriginalFileFormat string
	PlatformLinked     bool
	Columns            totalsColumns
}

// defaultOrigins are the origins of file values that carry none: the class
// of the activity's original file, or platform for an activity that came
// from a platform without a file.
func (a totalsActivity) defaultOrigins() model.TotalsOrigins {
	return model.TotalsOrigins{}.OrDefault(a.OriginalFileFormat, a.PlatformLinked && a.OriginalFileFormat == "")
}

// multisportParentSQL is true when activity a is a multisport parent: it
// has child rows. Sources a legacy fusion hid under the merged
// activity through parent_id are not children; the fusion memberships
// tell them apart.
const multisportParentSQL = `EXISTS (
		SELECT 1 FROM activities c
		WHERE c.parent_id = a.id
		  AND NOT EXISTS (SELECT 1 FROM activity_fusion_memberships m
		                  WHERE m.merged_id = a.id AND m.source_id = c.id))`

// multisportParentIDSQL is activity a's multisport parent, NULL for a
// fusion source hidden under its merged activity. The database function
// skadia_reject_grouped_multisport_leg uses the same rule.
const multisportParentIDSQL = `(CASE WHEN EXISTS (
		SELECT 1 FROM activity_fusion_memberships m
		WHERE m.merged_id = a.parent_id AND m.source_id = a.id)
	THEN NULL ELSE a.parent_id::text END)`

func loadTotalsActivityForUpdate(ctx context.Context, tx pgx.Tx, activityID string) (totalsActivity, error) {
	return loadTotalsActivity(ctx, tx, activityID, true)
}

// platformLinkedSQL is true when activity a was imported from a platform
// (model.TotalsOrigins.OrDefault).
const platformLinkedSQL = `(a.komoot_tour_id IS NOT NULL OR a.strava_activity_id IS NOT NULL OR a.garmin_activity_id IS NOT NULL)`

// loadTotalsActivity reads the activity row; forUpdate locks it.
func loadTotalsActivity(ctx context.Context, q Querier, activityID string, forUpdate bool) (totalsActivity, error) {
	var a totalsActivity
	var parentID, deviceID, format, distSrc, elevSrc *string
	var moving *int32
	err := q.QueryRow(ctx, `
		SELECT a.user_id::text, `+multisportParentIDSQL+`,
		       `+multisportParentSQL+`,
		       a.recording_device_id::text, a.original_file_format,
		       `+platformLinkedSQL+`,
		       a.distance_m, a.elevation_gain_m, a.elevation_loss_m, a.moving_time_s,
		       a.avg_speed_ms, a.max_speed_ms, a.distance_source, a.elevation_source
		FROM activities a
		WHERE a.id = $1`+lockClause(forUpdate, " FOR UPDATE OF a"), activityID).Scan(
		&a.UserID, &parentID, &a.IsParent, &deviceID, &format, &a.PlatformLinked,
		&a.Columns.DistanceM, &a.Columns.ElevationGainM, &a.Columns.ElevationLossM, &moving,
		&a.Columns.AvgSpeedMS, &a.Columns.MaxSpeedMS, &distSrc, &elevSrc)
	if err != nil {
		return a, fmt.Errorf("load activity totals %s: %w", activityID, err)
	}
	a.ParentID = strOrEmpty(parentID)
	a.RecordingDeviceID = strOrEmpty(deviceID)
	a.OriginalFileFormat = strings.ToLower(strOrEmpty(format))
	if moving != nil {
		a.Columns.MovingTimeS = new(float64(*moving))
	}
	a.Columns.DistanceSource = strOrEmpty(distSrc)
	a.Columns.ElevationSource = strOrEmpty(elevSrc)
	return a, nil
}

func strOrEmpty(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func loadValueRowsForUpdate(ctx context.Context, tx pgx.Tx, activityID string) (map[valuecheck.Metric]valueRow, error) {
	return loadValueRows(ctx, tx, activityID, true)
}

// lockClause returns clause when lock is set.
func lockClause(lock bool, clause string) string {
	if lock {
		return clause
	}
	return ""
}

// loadValueRows reads the decision rows of an activity; forUpdate locks
// them.
func loadValueRows(ctx context.Context, q Querier, activityID string, forUpdate bool) (map[valuecheck.Metric]valueRow, error) {
	rows, err := q.Query(ctx, `
		SELECT metric, source, origin, source_activity_id::text, rule_device_id::text,
		       verdict, reason_code, reason_params,
		       file_value, file_loss_value, file_avg_speed_ms, file_max_speed_ms, file_origin,
		       applied_value, applied_loss_value, algorithm_version,
		       review_state, acknowledged_at, version
		FROM activity_value_decisions
		WHERE activity_id = $1
		ORDER BY metric`+lockClause(forUpdate, " FOR UPDATE"), activityID)
	if err != nil {
		return nil, fmt.Errorf("load value decisions: %w", err)
	}
	defer rows.Close()
	out := map[valuecheck.Metric]valueRow{}
	for rows.Next() {
		var r valueRow
		var metric string
		var source, origin, srcAct, ruleDev, verdict, reason, fileOrigin, review *string
		var params []byte
		if err := rows.Scan(&metric, &source, &origin, &srcAct, &ruleDev,
			&verdict, &reason, &params,
			&r.FileValue, &r.FileLossValue, &r.FileAvgSpeedMS, &r.FileMaxSpeedMS, &fileOrigin,
			&r.AppliedValue, &r.AppliedLossValue, &r.AlgorithmVersion,
			&review, &r.AcknowledgedAt, &r.Version); err != nil {
			return nil, fmt.Errorf("scan value decision: %w", err)
		}
		r.Exists = true
		if source != nil && origin != nil {
			r.Decision = &valueDecision{
				Source:           valuecheck.Source(*source),
				Origin:           valuecheck.DecisionOrigin(*origin),
				SourceActivityID: strOrEmpty(srcAct),
				RuleDeviceID:     strOrEmpty(ruleDev),
			}
		}
		r.Verdict = valuecheck.Verdict(strOrEmpty(verdict))
		r.ReasonCode = strOrEmpty(reason)
		if len(params) > 0 {
			if err := json.Unmarshal(params, &r.ReasonParams); err != nil {
				return nil, fmt.Errorf("decode reason params: %w", err)
			}
		}
		r.FileOrigin = model.TotalsOrigin(strOrEmpty(fileOrigin))
		r.ReviewState = strOrEmpty(review)
		out[valuecheck.Metric(metric)] = r
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("value decision rows: %w", err)
	}
	return out, nil
}

func loadTotalsSettings(ctx context.Context, q Querier, userID string) (totalsSettings, error) {
	s := totalsSettings{AutoCorrection: true}
	err := q.QueryRow(ctx, `
		SELECT enable_value_auto_correction FROM user_enrichment_settings WHERE user_id = $1`,
		userID).Scan(&s.AutoCorrection)
	if errors.Is(err, pgx.ErrNoRows) {
		return totalsSettings{AutoCorrection: true}, nil
	}
	if err != nil {
		return s, fmt.Errorf("load value settings: %w", err)
	}
	return s, nil
}

func loadDevicePolicies(ctx context.Context, q Querier, deviceID string) (map[valuecheck.Metric]valuecheck.DevicePolicy, error) {
	out := map[valuecheck.Metric]valuecheck.DevicePolicy{}
	if deviceID == "" {
		return out, nil
	}
	rows, err := q.Query(ctx, `SELECT metric, policy FROM device_value_rules WHERE device_id = $1`, deviceID)
	if err != nil {
		return nil, fmt.Errorf("load device value rules: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var m, p string
		if err := rows.Scan(&m, &p); err != nil {
			return nil, fmt.Errorf("scan device value rule: %w", err)
		}
		out[valuecheck.Metric(m)] = valuecheck.DevicePolicy(p)
	}
	return out, rows.Err()
}

// valueCheckResult returns the check result for the given file values,
// from the cache when its input hash matches, else computed and cached
// (prepareWrite), cached best effort (prepareRead, prepareDryRun) or not
// cached (preparePreview).
func valueCheckResult(ctx context.Context, tx pgx.Tx, activityID, userID string, file valuecheck.FileValues, altitudeIsDEM bool, mode prepareMode) (valuecheck.Result, error) {
	var cache ValueCheckCache = PgValueCheckCache{}
	key, err := ValueCheckKeyTx(ctx, tx, activityID, file, altitudeIsDEM)
	if err != nil {
		return valuecheck.Result{}, err
	}
	hash, cached, ok, err := cache.Get(ctx, tx, activityID)
	if err != nil {
		return valuecheck.Result{}, err
	}
	if ok && hash == key.Hash() {
		return cached, nil
	}
	ci, k, err := LoadValueCheckInputTx(ctx, tx, activityID, file, altitudeIsDEM)
	if err != nil {
		return valuecheck.Result{}, err
	}
	res := valuecheck.Check(ci)
	switch mode {
	case prepareWrite:
		if err := cache.Put(ctx, tx, activityID, userID, k.Hash(), res); err != nil {
			return valuecheck.Result{}, err
		}
	case prepareRead, prepareDryRun:
		storeValueCheckBestEffort(ctx, tx, cache, activityID, userID, k.Hash(), res)
	}
	return res, nil
}

// writeTotalsColumns updates the governed columns that differ.
func writeTotalsColumns(ctx context.Context, tx pgx.Tx, activityID string, old, col totalsColumns) error {
	var sets []string
	args := []any{activityID}
	add := func(name string, v any) {
		args = append(args, v)
		sets = append(sets, fmt.Sprintf("%s = $%d", name, len(args)))
	}
	if !floatPtrEqual(old.DistanceM, col.DistanceM) {
		add("distance_m", col.DistanceM)
	}
	if !floatPtrEqual(old.ElevationGainM, col.ElevationGainM) {
		add("elevation_gain_m", col.ElevationGainM)
	}
	if !floatPtrEqual(old.ElevationLossM, col.ElevationLossM) {
		add("elevation_loss_m", col.ElevationLossM)
	}
	if !floatPtrEqual(old.MovingTimeS, col.MovingTimeS) {
		var v *int64
		if col.MovingTimeS != nil {
			v = new(int64(*col.MovingTimeS))
		}
		add("moving_time_s", v)
	}
	if !floatPtrEqual(old.AvgSpeedMS, col.AvgSpeedMS) {
		add("avg_speed_ms", col.AvgSpeedMS)
	}
	if !floatPtrEqual(old.MaxSpeedMS, col.MaxSpeedMS) {
		add("max_speed_ms", col.MaxSpeedMS)
	}
	if old.DistanceSource != col.DistanceSource {
		add("distance_source", col.DistanceSource)
	}
	if old.ElevationSource != col.ElevationSource {
		add("elevation_source", col.ElevationSource)
	}
	if len(sets) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `UPDATE activities SET `+strings.Join(sets, ", ")+` WHERE id = $1`, args...); err != nil {
		return fmt.Errorf("write activity totals: %w", err)
	}
	return nil
}

// writeValueRow inserts the row or, when its content changed, updates it
// with version + 1.
func writeValueRow(ctx context.Context, tx pgx.Tx, activityID, userID string, m valuecheck.Metric, old, r valueRow) error {
	if old.Exists && old.sameContent(r) {
		return nil
	}
	var source, origin, srcAct, ruleDev *string
	if d := r.Decision; d != nil {
		source, origin = new(string(d.Source)), new(string(d.Origin))
		srcAct, ruleDev = nullString(d.SourceActivityID), nullString(d.RuleDeviceID)
	}
	var params []byte
	if len(r.ReasonParams) > 0 {
		b, err := json.Marshal(r.ReasonParams)
		if err != nil {
			return fmt.Errorf("encode reason params: %w", err)
		}
		params = b
	}
	args := []any{
		activityID, userID, string(m), source, origin, srcAct, ruleDev,
		nullString(string(r.Verdict)), nullString(r.ReasonCode), params,
		r.FileValue, r.FileLossValue, r.FileAvgSpeedMS, r.FileMaxSpeedMS, nullString(string(r.FileOrigin)),
		r.AppliedValue, r.AppliedLossValue, r.AlgorithmVersion,
		nullString(r.ReviewState), r.AcknowledgedAt,
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO activity_value_decisions (
			activity_id, user_id, metric, source, origin, source_activity_id, rule_device_id,
			verdict, reason_code, reason_params,
			file_value, file_loss_value, file_avg_speed_ms, file_max_speed_ms, file_origin,
			applied_value, applied_loss_value, algorithm_version,
			review_state, acknowledged_at)
		VALUES ($1, $2, $3, $4, $5, $6::uuid, $7::uuid, $8, $9, $10::jsonb,
		        $11, $12, $13, $14, $15, $16, $17, $18, $19, $20)
		ON CONFLICT (activity_id, metric) DO UPDATE SET
			source = EXCLUDED.source,
			origin = EXCLUDED.origin,
			source_activity_id = EXCLUDED.source_activity_id,
			rule_device_id = EXCLUDED.rule_device_id,
			verdict = EXCLUDED.verdict,
			reason_code = EXCLUDED.reason_code,
			reason_params = EXCLUDED.reason_params,
			file_value = EXCLUDED.file_value,
			file_loss_value = EXCLUDED.file_loss_value,
			file_avg_speed_ms = EXCLUDED.file_avg_speed_ms,
			file_max_speed_ms = EXCLUDED.file_max_speed_ms,
			file_origin = EXCLUDED.file_origin,
			applied_value = EXCLUDED.applied_value,
			applied_loss_value = EXCLUDED.applied_loss_value,
			algorithm_version = EXCLUDED.algorithm_version,
			review_state = EXCLUDED.review_state,
			acknowledged_at = EXCLUDED.acknowledged_at,
			version = activity_value_decisions.version + 1`, args...); err != nil {
		return fmt.Errorf("write value decision %s: %w", m, err)
	}
	return nil
}

func nullString(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
