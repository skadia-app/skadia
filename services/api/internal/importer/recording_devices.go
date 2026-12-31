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
	linked := func(what string, err error) {
		if err != nil {
			ok = false
			slog.Error("link "+what+" device failed", "activity", activityID, "reason", importdiag.LogReason(err))
		}
	}
	for _, sensor := range sensors {
		if sensor.DeviceUpsert == nil {
			ok = false
			continue
		}
		d := *sensor.DeviceUpsert
		d.UserID, d.SeenAt = userID, data.StartedAt
		linked("sensor", db.LinkSensorDevice(ctx, activityID, sensor, d))
	}
	for _, app := range apps {
		d := model.DeviceUpsert{UserID: userID, Type: "sensor", ProductName: app.AppName, SeenAt: data.StartedAt}
		linked("developer app", db.LinkDeveloperAppDevice(ctx, activityID, app.ApplicationID, d))
	}
	return ok
}
