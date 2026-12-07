package database

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// FileTotalsFromData returns the parsed totals of an activity file as file
// values for ApplyActivityTotals: distance, gain, loss, moving time and the
// speeds. A zero total is absent (nil), as for a new import, except for a
// metric whose origin is edited: a reprocess that replays a trimmed or split
// window derives the window's moving time, gain and loss from its points,
// where zero is a value, as in the trim and split themselves. Empty origins
// are filled by the write path from the stored file format.
func FileTotalsFromData(data *model.ActivityData) *FileTotals {
	pos := func(v float64) *float64 {
		if v == 0 {
			return nil
		}
		return &v
	}
	value := func(v float64, origin model.TotalsOrigin) *float64 {
		if origin == model.OriginEdited {
			return &v
		}
		return pos(v)
	}
	return &FileTotals{
		DistanceM:      pos(data.DistanceM),
		ElevationGainM: value(data.ElevationGainM, data.TotalsOrigins.Elevation),
		ElevationLossM: value(data.ElevationLossM, data.TotalsOrigins.Elevation),
		MovingTimeS:    value(float64(data.MovingTimeS), data.TotalsOrigins.MovingTime),
		AvgSpeedMS:     pos(data.AvgSpeedMS),
		MaxSpeedMS:     pos(data.MaxSpeedMS),
		Origins:        data.TotalsOrigins,
	}
}

// ElevationDecisionSourceTx returns the source of the stored elevation
// decision of an activity, "" without one.
func ElevationDecisionSourceTx(ctx context.Context, q Querier, activityID string) (valuecheck.Source, error) {
	var src string
	err := q.QueryRow(ctx, `
		SELECT source FROM activity_value_decisions
		WHERE activity_id = $1 AND metric = $2 AND source IS NOT NULL`,
		activityID, string(valuecheck.MetricElevation)).Scan(&src)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read elevation decision: %w", err)
	}
	return valuecheck.Source(src), nil
}

// ValueFileUnknown reports whether the metric's decision row of an activity
// does not know the imported file value (file_origin NULL: a correction
// carried over from before value decisions, filled by the next metrics
// reprocess). Without a row the activity columns are the file values, so the
// value is known.
func (db *DB) ValueFileUnknown(ctx context.Context, activityID string, m valuecheck.Metric) (bool, error) {
	var unknown bool
	err := db.Pool.QueryRow(ctx, `
		SELECT file_origin IS NULL FROM activity_value_decisions
		WHERE activity_id = $1 AND metric = $2`,
		activityID, string(m)).Scan(&unknown)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read file value state: %w", err)
	}
	return unknown, nil
}

// ApplyDEMCorrectionToStreamsTx replaces the altitude of the GPS points of
// streams with the elevation model where it covers them and stays within
// the correction threshold (the rule of CorrectActivityElevationFromDEM),
// before the caller writes the streams in tx. It returns the number of
// corrected points and the source of the last correction.
func (db *DB) ApplyDEMCorrectionToStreamsTx(ctx context.Context, tx pgx.Tx, streams []model.StreamPoint) (int, string, error) {
	return applyDEMCorrection(ctx, tx, streams)
}

// applyParserMetricsTx writes the parser metrics of a reprocessed file and
// routes its totals through ApplyActivityTotalsTx in one transaction. The
// caller has opened tx; the stream lock and the decision rows are taken
// before the activity row (lock order of ApplyActivityTotalsTx), so the
// UPDATE cannot invert it.
func (db *DB) applyParserMetricsTx(ctx context.Context, tx pgx.Tx, activityID string, data *model.ActivityData, includeSportAndModifiers bool) (TotalsChange, error) {
	if err := LockActivityStreamsTx(ctx, tx, activityID); err != nil {
		return TotalsChange{ActivityID: activityID}, err
	}
	if _, err := loadValueRowsForUpdate(ctx, tx, activityID); err != nil {
		return TotalsChange{ActivityID: activityID}, err
	}
	query, args := buildActivityMetricsUpdateSQL(activityID, data, includeSportAndModifiers)
	if _, err := tx.Exec(ctx, query, args...); err != nil {
		return TotalsChange{ActivityID: activityID}, fmt.Errorf("update activity metrics: %w", err)
	}
	return db.ApplyActivityTotalsTx(ctx, tx, activityID, TotalsOptions{File: FileTotalsFromData(data)})
}

// afterParserMetrics refreshes what depends on the rewritten metrics once
// their transaction committed: AfterTotalsChange for the governed totals,
// else the gear usage alone (it also counts non-governed metrics such as
// the elapsed time).
func (db *DB) afterParserMetrics(ctx context.Context, activityID string, ch TotalsChange) error {
	if ch.EffectiveChanged {
		return db.AfterTotalsChange(ctx, ch)
	}
	return db.refreshGearUsageForActivity(ctx, activityID)
}
