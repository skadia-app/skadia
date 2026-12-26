package database

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// FileTotalsFromData returns the parsed totals of an activity file as file
// values for ApplyActivityTotals: distance, gain, loss, moving time and the
// speeds. A zero total is absent (nil), as for a new import, except for a
// metric whose origin is edited: a reprocess that replays a trimmed or split
// window derives the window's distance, moving time, gain and loss from its
// points, where zero is a value, as in the trim and split themselves. Of a
// part of a recording only those totals replace the stored ones; nil when
// there are none. Empty origins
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
	ft := &FileTotals{
		DistanceM:      pos(data.DistanceM),
		ElevationGainM: value(data.ElevationGainM, data.TotalsOrigins.Elevation),
		ElevationLossM: value(data.ElevationLossM, data.TotalsOrigins.Elevation),
		MovingTimeS:    value(float64(data.MovingTimeS), data.TotalsOrigins.MovingTime),
		AvgSpeedMS:     pos(data.AvgSpeedMS),
		MaxSpeedMS:     pos(data.MaxSpeedMS),
		Origins:        data.TotalsOrigins,
	}
	if data.TotalsOrigins.Distance == model.OriginEdited {
		ft.SetWindowDistance(data.DistanceM, data.AvgSpeedMS, data.MaxSpeedMS)
	}
	if data.Partial {
		for _, total := range []struct {
			metric valuecheck.Metric
			origin model.TotalsOrigin
		}{
			{valuecheck.MetricDistance, data.TotalsOrigins.Distance},
			{valuecheck.MetricElevation, data.TotalsOrigins.Elevation},
			{valuecheck.MetricMovingTime, data.TotalsOrigins.MovingTime},
		} {
			if total.origin == model.OriginEdited {
				ft.Only = append(ft.Only, total.metric)
			}
		}
		if len(ft.Only) == 0 {
			return nil
		}
	}
	return ft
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

// ReapplyDEMToParsedStreamsTx prepares freshly parsed stream points of an
// existing activity for storage while its elevation decision may be dem:
// every writer that stores parsed (recorded) altitude over the stored
// stream calls it in tx, under the activity's stream lock, before it
// writes streams.
//
// Without a dem decision streams stay as they are (DEMStreamUnchanged).
// With one (also one carrying the dem_unavailable fallback) the elevation
// model is applied with selectedDEMPolicy. Only a complete rewrite is kept
// (DEMStreamApplied): when a GPS row has no model value or no point was
// corrected, every row gets its parsed altitude back, including the rows
// without a position, and the result is DEMStreamUncorrected, so a
// partially covered rewrite that mixes model and recorded altitude is
// never stored. The caller passes the state as TotalsOptions.DEMStream
// (with AltitudeRewritten when it is not DEMStreamUnchanged) to the totals
// call that follows the write in the same transaction, so the stored
// altitude and the decision commit together. streams is changed in place.
//
// With a dem decision the activity's decision rows are locked before the
// function returns, so the lock order of ApplyActivityTotalsTx (stream lock
// → decision rows → activity row) holds although the stream write that
// follows updates the activity row (streams_rev) before the totals call.
func (db *DB) ReapplyDEMToParsedStreamsTx(ctx context.Context, tx pgx.Tx, activityID string, streams []model.StreamPoint) (DEMStreamState, DEMRewriteStats, error) {
	stats := DEMRewriteStats{Source: "none"}
	src, err := ElevationDecisionSourceTx(ctx, tx, activityID)
	if err != nil {
		return DEMStreamUnchanged, stats, err
	}
	if src != valuecheck.SourceDEM {
		return DEMStreamUnchanged, stats, nil
	}
	// Every writer that changes the decision source holds the stream lock
	// the caller holds, so the source read above stays valid.
	if _, err := loadValueRowsForUpdate(ctx, tx, activityID); err != nil {
		return DEMStreamUnchanged, stats, err
	}
	// applyDEMCorrection replaces AltitudeM pointers and never writes
	// through them, so the saved pointers keep the parsed values.
	parsed := make([]*float64, len(streams))
	for i := range streams {
		parsed[i] = streams[i].AltitudeM
	}
	stats, err = applyDEMCorrection(ctx, tx, streams, selectedDEMPolicy)
	if err != nil {
		return DEMStreamUnchanged, stats, fmt.Errorf("re-apply elevation model: %w", err)
	}
	if stats.Uncovered > 0 || stats.Corrected == 0 {
		for i := range streams {
			streams[i].AltitudeM = parsed[i]
		}
		return DEMStreamUncorrected, stats, nil
	}
	return DEMStreamApplied, stats, nil
}

// KeepRecordedAltitudeForParsedStreamsTx is ReapplyDEMToParsedStreamsTx
// for a writer that stores the parsed (recorded) altitude without trying
// the elevation model: the fallback of a writer whose totals call after
// the elevation model rewrite failed. Without a dem decision it returns
// DEMStreamUnchanged; with one it locks the decision rows (the lock order of
// ReapplyDEMToParsedStreamsTx) and returns DEMStreamUncorrected, which the
// caller passes to the totals call after its write, so the decision gets
// the dem_unavailable fallback together with the recorded altitude.
func (db *DB) KeepRecordedAltitudeForParsedStreamsTx(ctx context.Context, tx pgx.Tx, activityID string) (DEMStreamState, error) {
	src, err := ElevationDecisionSourceTx(ctx, tx, activityID)
	if err != nil {
		return DEMStreamUnchanged, err
	}
	if src != valuecheck.SourceDEM {
		return DEMStreamUnchanged, nil
	}
	if _, err := loadValueRowsForUpdate(ctx, tx, activityID); err != nil {
		return DEMStreamUnchanged, err
	}
	return DEMStreamUncorrected, nil
}

// ReplayParserMetrics commits the timing evidence and the metrics it
// supports together. An explicit details refresh replaces all events and
// laps. Otherwise preserve non-timer events, lap IDs and unrelated fields.
func (db *DB) ReplayParserMetrics(ctx context.Context, id string, info *ReprocessInfo, data *model.ActivityData, rewriteSport, details bool) error {
	var change TotalsChange
	apply := func(ctx context.Context, tx pgx.Tx) error {
		if err := LockActivityStreamsTx(ctx, tx, id); err != nil {
			return err
		}
		current, err := LockReprocessInfoTx(ctx, tx, info.UserID, id)
		if err != nil {
			return err
		}
		if current == nil || current.ReprocessOriginal != info.ReprocessOriginal || current.ImportPending {
			return errors.New("recording changed before metrics update")
		}
		if details {
			if err := ReplaceLapsTx(ctx, tx, id, data.Laps); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `DELETE FROM activity_events WHERE activity_id=$1`, id); err != nil {
				return err
			}
			if err := insertActivityEvents(ctx, tx, id, data.Events); err != nil {
				return err
			}
		} else {
			if err := ReconcileLapTimingTx(ctx, tx, id, data); err != nil {
				return err
			}
			if err := ReplaceTimerEventsTx(ctx, tx, id, data.Events, time.Time{}, time.Time{}); err != nil {
				return err
			}
		}
		keepOrigin, err := hasFusionReplayOrigin(ctx, tx, info.UserID, id)
		if err != nil {
			return err
		}
		// The sport can have been chosen since info was read.
		info.SportTypeIsManual, info.SportType, info.SubType = current.SportTypeIsManual, current.SportType, current.SubType
		info.IsElectric, info.IsIndoor, info.IsVirtual = current.IsElectric, current.IsIndoor, current.IsVirtual
		change, err = db.writeParserMetricsTx(ctx, tx, id, data, parserMetricsOptions{
			includeSportAndModifiers: rewriteSport && !current.SportTypeIsManual,
			keepFusionOrigin:         keepOrigin,
		})
		return err
	}
	var err error
	if rewriteSport {
		err = db.WithSystemModifierTagSyncSuspended(ctx, "metrics_sport_modifiers", []string{id}, apply)
	} else {
		err = db.WithActivityStreamsLock(ctx, id, func(tx pgx.Tx) error { return apply(ctx, tx) })
	}
	if err != nil {
		return err
	}
	return db.afterParserMetrics(ctx, id, change)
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
	return db.writeParserMetricsTx(ctx, tx, activityID, data, parserMetricsOptions{includeSportAndModifiers: includeSportAndModifiers})
}

func parserWindowChangedTx(ctx context.Context, tx pgx.Tx, activityID string, data *model.ActivityData) (bool, error) {
	var changed bool
	err := tx.QueryRow(ctx, `SELECT started_at IS DISTINCT FROM $2 OR ended_at IS DISTINCT FROM $3
		OR elapsed_time_s IS DISTINCT FROM $4 OR timer_time_s IS DISTINCT FROM $5
		FROM activities WHERE id=$1 FOR UPDATE`, activityID, data.StartedAt, nilIfZeroTime(data.EndedAt), nilIfZeroInt(data.ElapsedTimeS), data.TimerTimeS).Scan(&changed)
	return changed, err
}

func (db *DB) writeParserMetricsTx(ctx context.Context, tx pgx.Tx, activityID string, data *model.ActivityData, opts parserMetricsOptions) (TotalsChange, error) {
	changed, err := parserWindowChangedTx(ctx, tx, activityID, data)
	if err != nil {
		return TotalsChange{}, err
	}
	query, args := buildParserMetricsSQL(activityID, data, opts)
	if _, err := tx.Exec(ctx, query, args...); err != nil {
		return TotalsChange{ActivityID: activityID}, fmt.Errorf("update activity metrics: %w", err)
	}
	ch, err := db.ApplyActivityTotalsTx(ctx, tx, activityID, TotalsOptions{File: FileTotalsFromData(data)})
	if err != nil || !changed {
		return ch, err
	}
	return QueueWindowChangeTx(ctx, tx, ch)
}

// QueueWindowChangeTx schedules dependent work even when distance,
// elevation and movement stayed unchanged. The caller runs AfterTotalsChange
// after commit, which also propagates the new bounds to the parent.
func QueueWindowChangeTx(ctx context.Context, tx pgx.Tx, ch TotalsChange) (TotalsChange, error) {
	if !ch.RecomputeQueued {
		if err := enqueueDerivedRecomputeTx(ctx, tx, ch.ActivityID, ch.UserID, ch.Bulk); err != nil {
			return ch, err
		}
		ch.RecomputeQueued = true
	}
	ch.EffectiveChanged = true
	return ch, nil
}

// afterParserMetrics refreshes what depends on the rewritten metrics once
// their transaction committed: AfterTotalsChange for the governed totals,
// else the gear usage and the re-check of the recording group peers
// (AfterTotalsChange without an effective change).
func (db *DB) afterParserMetrics(ctx context.Context, activityID string, ch TotalsChange) error {
	if ch.EffectiveChanged {
		return db.AfterTotalsChange(ctx, ch)
	}
	if err := db.refreshGearUsageForActivity(ctx, activityID); err != nil {
		return err
	}
	return db.AfterTotalsChange(ctx, ch)
}
