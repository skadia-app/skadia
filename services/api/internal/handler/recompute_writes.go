package handler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// A device-only request reports a protected assignment. A broader run keeps
// the configured recorder and proceeds with the remaining scopes.
func (r *activityRecompute) assignRecorder(ctx context.Context, data *model.ActivityData, devicesOnly bool) error {
	d := data.RecordingDevice
	if d == nil || (model.IsExportedRecorder(d.Type, d.ManufacturerID, d.ProductID) && data.SourceDevice == "") {
		return nil
	}
	if err := r.h.DB.SetRuleSourcesUnavailable(ctx, r.userID, r.activityID, true, "recorder"); err != nil {
		return err
	}
	d.UserID, d.SeenAt = r.userID, data.StartedAt
	if err := r.h.DB.ReprocessRecordingDevice(ctx, r.activityID, *d, r.bulk); err != nil {
		if devicesOnly || !errors.Is(err, database.ErrRecorderConfigured) {
			return fmt.Errorf("reprocess recording device: %w", err)
		}
		slog.Warn("reprocess: kept configured recording device", "activity_id", r.activityID)
		return nil
	}
	return r.markSourcesReady(ctx, "recorder")
}

// Commit streams, track and any elevation decision together. If the elevation
// model lacks coverage, the decision falls back to the recorded altitude.
func (r *activityRecompute) replaceStreams(ctx context.Context, data *model.ActivityData) error {
	var demTotals database.TotalsChange
	err := r.h.DB.WithActivityStreamsLock(ctx, r.activityID, func(tx pgx.Tx) error {
		demStream, _, err := r.h.DB.ReapplyDEMToParsedStreamsTx(ctx, tx, r.activityID, data.Streams)
		if err != nil {
			return err
		}
		if err := r.h.replaceStreamsAndTrackTx(ctx, tx, r.activityID, r.userID, data); err != nil {
			return err
		}
		if demStream != database.DEMStreamUnchanged {
			ch, err := r.h.DB.ApplyActivityTotalsTx(ctx, tx, r.activityID, database.TotalsOptions{
				DEMStream:         demStream,
				AltitudeRewritten: true,
			})
			if err != nil {
				return fmt.Errorf("apply totals after DEM: %w", err)
			}
			demTotals = ch
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err := r.h.DB.AfterTotalsChange(ctx, demTotals); err != nil {
		return fmt.Errorf("after totals change: %w", err)
	}
	if len(data.RRIntervals) > 0 {
		if err := r.h.DB.InsertRRIntervals(ctx, r.activityID, data.RRIntervals); err != nil {
			slog.Error("reprocess: insert rr intervals failed", "id", r.activityID, "error", err)
		}
	}
	return nil
}

func (r *activityRecompute) replaceSensors(ctx context.Context, data *model.ActivityData) error {
	if err := r.h.DB.DeleteSensors(ctx, r.activityID); err != nil {
		return fmt.Errorf("delete sensors: %w", err)
	}
	if err := r.h.DB.InsertSensors(ctx, r.activityID, data.Sensors); err != nil {
		return fmt.Errorf("insert sensors: %w", err)
	}

	sensorsOK := true
	for _, sensor := range data.Sensors {
		if sensor.DeviceUpsert == nil {
			sensorsOK = false
			continue
		}
		sensor.DeviceUpsert.UserID = r.userID
		sensor.DeviceUpsert.SeenAt = data.StartedAt
		deviceID, err := r.h.DB.UpsertHWDevice(ctx, *sensor.DeviceUpsert)
		if err != nil {
			sensorsOK = false
			slog.Error("recompute: upsert sensor device failed", "error", err)
			continue
		}
		if deviceID == "" {
			sensorsOK = false
			continue
		}
		if err := r.h.DB.SetSensorDeviceID(ctx, r.activityID, sensor, deviceID); err != nil {
			sensorsOK = false
			slog.Error("recompute: set sensor device id failed", "error", err)
		}
	}

	if err := r.h.DB.DeleteDeveloperApps(ctx, r.activityID); err != nil {
		return fmt.Errorf("delete developer apps: %w", err)
	}
	if err := r.h.DB.InsertDeveloperApps(ctx, r.activityID, data.DeveloperApps); err != nil {
		return fmt.Errorf("insert developer apps: %w", err)
	}
	// Register Developer App Device FKs.
	for _, app := range data.DeveloperApps {
		deviceID, err := r.h.DB.UpsertHWDevice(ctx, model.DeviceUpsert{
			UserID:      r.userID,
			Type:        "sensor",
			ProductName: app.AppName,
			SeenAt:      data.StartedAt,
		})
		if err != nil {
			sensorsOK = false
			slog.Error("recompute: upsert developer app device failed", "error", err)
			continue
		}
		if deviceID == "" {
			sensorsOK = false
			continue
		}
		if err := r.h.DB.SetDeveloperAppDeviceID(ctx, r.activityID, app.ApplicationID, deviceID); err != nil {
			sensorsOK = false
		}
	}
	// A partial device mapping leaves the sensor inputs unavailable to rules.
	if !sensorsOK {
		return nil
	}
	return r.markSourcesReady(ctx, "sensors")
}

func (r *activityRecompute) replaceDetails(ctx context.Context, data *model.ActivityData) error {
	// When metrics are requested, their transaction owns laps and events.
	// A details-only run keeps its normal full replacement.
	detailBatch := &pgx.Batch{}
	detailBatch.Queue("DELETE FROM activity_splits WHERE activity_id = $1", r.activityID)
	detailBatch.Queue("DELETE FROM activity_split_summaries WHERE activity_id = $1", r.activityID)
	detailBatch.Queue("DELETE FROM activity_lengths WHERE activity_id = $1", r.activityID)
	detailBatch.Queue("DELETE FROM activity_climb_pro_events WHERE activity_id = $1", r.activityID)
	if !r.scope.writesMetrics() {
		detailBatch.Queue("DELETE FROM activity_events WHERE activity_id = $1", r.activityID)
	}
	detailBatch.Queue("DELETE FROM activity_sets WHERE activity_id = $1", r.activityID)
	detailBatch.Queue("DELETE FROM activity_jumps WHERE activity_id = $1", r.activityID)
	detailBatch.Queue("DELETE FROM activity_hr_data WHERE activity_id = $1", r.activityID)
	detailBatch.Queue("DELETE FROM activity_segment_laps WHERE activity_id = $1", r.activityID)
	br := r.h.DB.Pool.SendBatch(ctx, detailBatch)
	for range detailBatch.Len() {
		if _, err := br.Exec(); err != nil {
			br.Close()
			return fmt.Errorf("batch delete details: %w", err)
		}
	}
	br.Close()
	if err := r.h.DB.DeleteRecordedTimeInZones(ctx, r.activityID, data.Partial); err != nil {
		return err
	}

	// Parallel inserts via errgroup.
	g, gCtx := errgroup.WithContext(ctx)
	if !r.scope.writesMetrics() {
		g.Go(func() error { return r.h.DB.InsertLaps(gCtx, r.activityID, data.Laps) })
	}
	g.Go(func() error { return r.h.DB.InsertSplits(gCtx, r.activityID, data.Splits) })
	g.Go(func() error { return r.h.DB.InsertSplitSummaries(gCtx, r.activityID, data.SplitSummaries) })
	g.Go(func() error { return r.h.DB.InsertLengths(gCtx, r.activityID, data.Lengths) })
	g.Go(func() error { return r.h.DB.InsertClimbProEvents(gCtx, r.activityID, data.ClimbProEvents) })
	if !r.scope.writesMetrics() {
		g.Go(func() error { return r.h.DB.InsertActivityEvents(gCtx, r.activityID, data.Events) })
	}
	g.Go(func() error { return r.h.DB.InsertActivitySets(gCtx, r.activityID, data.Sets) })
	g.Go(func() error { return r.h.DB.InsertActivityJumps(gCtx, r.activityID, data.Jumps) })
	g.Go(func() error { return r.h.DB.InsertActivityHrData(gCtx, r.activityID, data.HrData) })
	g.Go(func() error { return r.h.DB.InsertActivitySegmentLaps(gCtx, r.activityID, data.SegmentLaps) })
	if err := g.Wait(); err != nil {
		return fmt.Errorf("insert details: %w", err)
	}

	// Developer field definitions (idempotent upsert)
	if len(data.DeveloperFieldDefs) > 0 {
		if err := r.h.DB.UpsertDeveloperFieldDefs(ctx, data.DeveloperFieldDefs); err != nil {
			slog.Warn("reprocess: upsert developer field defs failed", "id", r.activityID, "error", err)
		}
	}

	// Workout + link to activity
	if data.Workout != nil {
		workoutID, err := r.h.DB.UpsertWorkout(ctx, r.userID, *data.Workout, data.WorkoutSteps)
		if err != nil {
			slog.Warn("reprocess: upsert workout failed", "id", r.activityID, "error", err)
		} else if workoutID != "" {
			if err := r.h.DB.SetActivityWorkoutID(ctx, r.activityID, workoutID); err != nil {
				slog.Warn("reprocess: set activity workout id failed", "id", r.activityID, "error", err)
			}
		}
	}
	return nil
}

func (r *activityRecompute) saveTimeInZones(ctx context.Context, data *model.ActivityData) {
	if len(data.TimeInZoneData) > 0 {
		if err := r.h.DB.SaveTimeInZones(ctx, r.activityID, nil, nil, data.TimeInZoneData); err != nil {
			slog.Warn("reprocess: save time-in-zone failed", "id", r.activityID, "error", err)
		}
	}
	for lapID, zones := range data.LapTimeInZones {
		if err := r.h.DB.SaveTimeInZones(ctx, r.activityID, &lapID, nil, zones); err != nil {
			slog.Warn("reprocess: save lap time-in-zone", "err", err, "lap_id", lapID)
		}
	}
	for slID, zones := range data.SegmentLapTimeInZones {
		if err := r.h.DB.SaveTimeInZones(ctx, r.activityID, nil, &slID, zones); err != nil {
			slog.Warn("reprocess: save segment-lap time-in-zone", "err", err, "segment_lap_id", slID)
		}
	}
}

func (r *activityRecompute) updateMetrics(ctx context.Context, original *recomputeOriginal, rewriteSport bool) error {
	if !r.scope.writesMetrics() {
		// Totals depend on streams, timer events and sensor data.
		if r.scope.replacesChildRows() {
			if _, err := r.h.DB.ApplyActivityTotals(ctx, r.activityID, database.TotalsOptions{}); err != nil {
				return fmt.Errorf("apply totals: %w", err)
			}
		}
		return nil
	}

	// Only a requested, non-manual sport rewrite may sync the modifier tags.
	var err error
	if original.sidecar != nil {
		err = r.h.DB.UpdateSidecarActivityMetrics(ctx, r.activityID, original.data, database.SidecarMetricsOptions{
			IncludeSportAndModifiers: rewriteSport,
			ManualEntry:              original.info.FileFormat == "manual",
		})
	} else {
		err = r.h.DB.ReplayParserMetrics(ctx, r.activityID, original.info, original.data, rewriteSport, r.scope.doDetails)
	}
	if err != nil {
		return fmt.Errorf("update metrics: %w", err)
	}
	return nil
}
