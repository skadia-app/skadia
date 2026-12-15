package handler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"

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
