package importer

import (
	"context"
	"log/slog"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// RegisterRecordingSensors links committed rows to the owner's device registry.
// Mapping failures leave the recording intact but keep the rule source unavailable.
func RegisterRecordingSensors(ctx context.Context, db *database.DB, userID, activityID string, data *model.ActivityData, write database.RecordingWrite) bool {
	ok := !write.SkippedSensors && !write.SkippedApps
	sensors, apps := data.Sensors, data.DeveloperApps
	if write.SkippedSensors {
		sensors = nil
	}
	if write.SkippedApps {
		apps = nil
	}
	register := func(d model.DeviceUpsert) string {
		d.UserID, d.SeenAt = userID, data.StartedAt
		deviceID, err := db.UpsertHWDevice(ctx, d)
		if err != nil {
			slog.Error("upsert sensor device failed", "activity", activityID, "reason", importdiag.LogReason(err))
			return ""
		}
		return deviceID
	}
	for _, sensor := range sensors {
		if sensor.DeviceUpsert == nil {
			ok = false
			continue
		}
		deviceID := register(*sensor.DeviceUpsert)
		if deviceID == "" {
			ok = false
			continue
		}
		if err := db.SetSensorDeviceID(ctx, activityID, sensor, deviceID); err != nil {
			ok = false
			slog.Error("set sensor device id failed", "activity", activityID, "reason", importdiag.LogReason(err))
		}
	}
	for _, app := range apps {
		deviceID := register(model.DeviceUpsert{Type: "sensor", ProductName: app.AppName})
		if deviceID == "" {
			ok = false
			continue
		}
		if err := db.SetDeveloperAppDeviceID(ctx, activityID, app.ApplicationID, deviceID); err != nil {
			ok = false
			slog.Error("set developer app device id failed", "activity", activityID, "reason", importdiag.LogReason(err))
		}
	}
	return ok
}
