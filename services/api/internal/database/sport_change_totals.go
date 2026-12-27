package database

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// ApplySportChange re-reads the owner, original, sport and edits under the
// stream and row locks. The caller holds the post-process lock across both
// these writes and the subsequent refresh of the derived results.
func (db *DB) ApplySportChange(ctx context.Context, c *SportChange, info *ReprocessInfo, recording *model.ActivityData) (*model.Activity, []string, error) {
	var act *model.Activity
	var segments []string
	var change TotalsChange
	limitWait := func(tx pgx.Tx) error { return boundSportLockWaitTx(ctx, tx) }
	err := db.withActivityStreamsLock(ctx, c.ActivityID, limitWait, func(tx pgx.Tx) error {
		current, err := c.lockRecordingTx(ctx, tx, info)
		if err != nil {
			return err
		}
		act, err = getActivity(ctx, tx, c.ActivityID)
		if err != nil {
			return err
		}
		segments, err = c.rememberSegmentsTx(ctx, tx, info.UserID)
		if err != nil {
			return err
		}

		var file *FileTotals
		if c.MovingTime {
			file, err = sportMovingTimeTx(ctx, tx, act, current, recording)
			if err != nil {
				return err
			}
		}
		change, err = db.ApplyActivityTotalsTx(ctx, tx, c.ActivityID, TotalsOptions{File: file, DerivedFollows: true})
		if err != nil {
			return err
		}
		return CheckGroupRestoreTx(ctx, tx, info.UserID)
	})
	if err != nil {
		return nil, nil, err
	}
	if err := db.AfterTotalsChange(ctx, change); err != nil {
		return nil, nil, err
	}
	// A previous attempt could have committed the totals but stopped before
	// updating usage. A retry no longer observes an effective change.
	if !change.EffectiveChanged {
		if _, err := db.RefreshGearUsageForActivityMetricChange(ctx, c.ActivityID, info.UserID); err != nil {
			return nil, nil, err
		}
	}
	return act, segments, nil
}

// The original was read outside the transaction. Only use it if the
// recording still belongs to the same account and has the same inputs.
func (c *SportChange) lockRecordingTx(ctx context.Context, tx pgx.Tx, info *ReprocessInfo) (*ReprocessInfo, error) {
	if err := CheckGroupRestoreTx(ctx, tx, info.UserID); err != nil {
		return nil, err
	}
	current, err := LockReprocessInfoTx(ctx, tx, info.UserID, c.ActivityID)
	if err != nil {
		return nil, err
	}
	if current == nil || current.ReprocessOriginal != info.ReprocessOriginal || current.ImportPending || current.TotalsUnavailable {
		return nil, ErrFusionOperationInProgress
	}
	return current, nil
}

func sportMovingTimeTx(ctx context.Context, tx pgx.Tx, act *model.Activity, info *ReprocessInfo, recording *model.ActivityData) (*FileTotals, error) {
	correction := &SportCorrection{SportType: info.SportType, SubType: info.SubType, Recording: recording}
	file, edited, err := recordingMovingTimeTx(ctx, tx, act.UserID, act.ID, correction)
	if err != nil || edited || recording != nil {
		return file, err
	}
	return storedMovingTimeTx(ctx, tx, act, info.Merged)
}

// A merged timeline is a new window. No one device timer bounds it.
func storedMovingTimeTx(ctx context.Context, tx pgx.Tx, act *model.Activity, merged bool) (*FileTotals, error) {
	points, err := getStreamPoints(ctx, tx, act.ID)
	if err != nil {
		return nil, fmt.Errorf("read movement points: %w", err)
	}
	if len(points) < 2 {
		return nil, nil
	}
	elapsed := activityutil.CalcRecordingTime(points)
	if act.ElapsedTimeS != nil {
		elapsed = *act.ElapsedTimeS
	}
	sub := ""
	if act.SubType != nil {
		sub = *act.SubType
	}
	var seconds int
	if !merged && act.TimerTimeS != nil {
		seconds = activityutil.DeviceBoundedMovingTime(points, act.SportType, sub, *act.TimerTimeS, elapsed)
	} else {
		seconds = activityutil.WindowMovingTime(points, act.SportType, sub, elapsed, nil)
	}
	return &FileTotals{MovingTimeS: new(float64(seconds)), Origins: model.TotalsOrigins{MovingTime: model.OriginParserDerived}, Only: []valuecheck.Metric{valuecheck.MetricMovingTime}}, nil
}

// ApplyFusionSportTx updates only the moving time input, before applying the
// merged totals and before a result file can be created.
func ApplyFusionSportTx(ctx context.Context, tx pgx.Tx, source *model.Activity, mergedID string, totals *FileTotals) (bool, error) {
	act, err := getActivity(ctx, tx, mergedID)
	if err != nil {
		return false, err
	}
	if source.MovingThreshold() != act.MovingThreshold() {
		file, err := storedMovingTimeTx(ctx, tx, act, true)
		if err != nil {
			return false, err
		}
		if file != nil {
			totals.MovingTimeS = file.MovingTimeS
			totals.Only = append(totals.Only, file.Only...)
		}
	}
	return queueSportChangeTx(ctx, tx, source, act, true)
}
